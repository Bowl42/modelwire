// Package ttssync is the codec of Doubao Speech's speech synthesis V1 over HTTP, volcspeech.tts_sync
// (Volcano Engine, openspeech.bytedance.com): POST api/v1/tts answers once the whole text is synthesized,
// with the audio as base64 in one JSON object. The page marks it "not recommended" (the V3 APIs are); it
// does not take the 2.0 voices.
//
// # Authentication and model
//
// The page's authentication is "Authorization: Bearer;${token}" (the scheme and the token joined by a
// semicolon, no space): the signer's (the catalog's header auth with scheme Bearer and separator ";",
// auth.Header{Name: "Authorization", Scheme: "Bearer", Separator: ";", Key: token}; upstream.NewSigner
// builds it). The
// body carries app {appid, token, cluster} as well ("token: a fake token of no effect, any non-empty
// string"; cluster volcano_tts): the account's application, which the request keeps in Extra (member
// app) and which is required. The model is request.model (seed-tts-1.1, "better quality and latency than
// the default"; absent: the default model), the neutral Model.
//
// # Request
//
//   - request.text is the Text ("at most 1024 bytes of UTF-8"); request.text_type "ssml" marks SSML.
//   - request.reqid ("unique for every call, a UUID recommended", required) is kept in Extra (a private
//     marker, SetRequestID); request.operation is written as query, "the only operation over HTTP".
//   - audio.voice_type (required) is the voice by id; audio.encoding the Output through Formats (wav,
//     pcm, ogg_opus, mp3; default pcm, its layout not stated); audio.rate the sample rate (default 24000;
//     8000, 16000); audio.bitrate ("kb/s, default 160", MP3 only) the bitrate, in bits per second;
//     audio.speed_ratio ([0.1, 2], default 1) the Speed; audio.explicit_language the Language where it is
//     one language tag.
//   - user.uid (required) is the User.
//   - emotion, enable_emotion, emotion_scale, loudness_ratio, context_language, silence_duration,
//     with_timestamp (the page does not say where the answer carries the timestamps, so Timestamps has no
//     place), extra_param and any member the codec does not know stay in Extra under the dialect's name
//     (nested members under "@user", "@audio", "@request").
//
// # Answer
//
// {reqid, code, operation, message, sequence, data, addition {duration}}: code 3000 is success; data is
// the audio (base64); addition.duration ("the audio's length, ms", a string) is the exact Seconds (one
// that is no string of digits is no Seconds: it stays in Extra as it came, and the answer's Usage holds
// only its Unread entry, "addition.duration"); reqid, operation, sequence and the rest are kept in
// Extra. Any other code is an error: 3001 invalid request, 3003 concurrency over the limit, 3005 the
// backend busy, 3006 a reqid used again, 3010 text over the limit, 3011 invalid text, 3030 processing
// timed out, 3031 a processing error, 3032 waiting for audio timed out, 3040 a backend connection error,
// 3050 no such voice. Usage is not reported.
//
// The whole answer is read by AudioBodies too: the text is at most 1024 bytes, so the answer is bounded;
// the reader reads it (up to its limit) and decodes the audio once.
//
// Passthrough (wire.BodyPatcher): the answer reports no usage and names no model.
//
// Not documented: the HTTP status of an error answer (read from the body's code; written with the status
// of its kind); where with_timestamp's timestamps come in the answer.
//
// Source (read 2026-11-20): https://docs.volcengine.com/docs/zh/doubao-voice/http-one-timecompositenon-streaming-interface-v1-not-recommended.md
// (the page "大模型HTTP非流式接口-V1" of https://www.volcengine.com/docs/6561).
package ttssync

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

const (
	Name = "volcspeech.tts_sync"
	// Path is relative to https://openspeech.bytedance.com.
	Path = "api/v1/tts"
	// DefaultFormat and DefaultSampleRate are what the API makes where the request names none.
	DefaultFormat     = "pcm"
	DefaultSampleRate = 24000
	// Success is the code of an answer that succeeded.
	Success = 3000
)

// TTSSync is the Doubao Speech V1 HTTP speech synthesis API (volcspeech.tts_sync).
var TTSSync = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

var (
	_ wire.SpeechCodec = codec{}
	_ wire.AudioBodies = codec{}
	_ wire.BodyPatcher = codec{}
	_ wire.FieldPaths  = codec{}
)

const title = "Doubao Speech V1 synthesis"

// Formats are the audio.encoding values the page lists, each with what it is.
var Formats = []wire.AudioFormatValue{
	{Value: "wav", Format: neutral.AudioFormat{Container: "wav"}},
	{Value: "pcm", Format: neutral.AudioFormat{Container: "none", Codec: "pcm"}},
	{Value: "ogg_opus", Format: neutral.AudioFormat{Container: "ogg", Codec: "opus"}},
	{Value: "mp3", Format: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}},
}

// FormatOf is what an encoding value is (the default where v is empty).
func FormatOf(v string) (neutral.AudioFormat, bool) {
	if v == "" {
		v = DefaultFormat
	}
	return wire.AudioFormatValueOf(v, Formats)
}

// SetRequestID sets the reqid a request is sent with.
func SetRequestID(r *neutral.SpeechRequest, id string) {
	mediawire.SetMark(&r.Extra, Name, markReqID, id)
}

const (
	markUser    = "@user"
	markAudio   = "@audio"
	markRequest = "@request"
	markReqID   = "reqid"
)

func (codec) Name() string { return Name }

// RequestIDHeader is X-Tt-Logid, the server's log id of the request.
func (codec) RequestIDHeader() string { return vsapi.LogIDHeader }

// FieldPaths: encoding (as the format it describes), rate and speed_ratio, whose defaults the page states.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "audio.encoding", Format: true, Value: wire.OutputFormatValue(FormatOf)},
	{Path: "output.sample_rate", Field: "audio.rate", Format: true, Value: func(v any, _ *catalog.Model) (any, bool) {
		if x, ok := v.(float64); ok && x == float64(int(x)) {
			return int(x), true
		}
		return nil, false
	}},
	{Path: "speed", Field: "audio.speed_ratio"},
}

var takes = []string{"model", "text", "ssml", "voice", "language", "speed", "output", "deliver", "user", "extra"}

func pick(o neutral.AudioFormat, m *catalog.Model) (string, wire.AudioFit, bool) {
	o.SampleRate, o.Bitrate, o.Channels = nil, nil, nil
	if o.IsZero() {
		return "", wire.AudioFitExact, false
	}
	x, fit, amb := wire.PickAudioFormat(o, wire.OutputAudioFormats(m, Formats))
	if fit == wire.AudioFitNone {
		return "", fit, false
	}
	return x.Value, fit, amb
}

// languageTag reports whether s is one language tag (explicit_language also takes crosslingual and comma
// lists, which are not).
func languageTag(s string) bool {
	for i, p := range strings.Split(s, "-") {
		if p == "" || len(p) > 8 || i == 0 && (len(p) < 2 || len(p) > 3) {
			return false
		}
		for _, c := range p {
			letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
			if !letter && (i == 0 || c < '0' || c > '9') {
				return false
			}
		}
	}
	return true
}

func required(path, what string) wire.Issue {
	return wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: path, Message: title + " requires " + what}
}

// CheckRequest states the dialect's rules (see the package doc).
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if r.Text == "" {
		d.Add(required("text", "the text"))
	}
	if _, ok := r.Extra.Of(Name)["app"]; !ok {
		d.Add(required("extra["+Name+"][app]", "the application (app {appid, token, cluster})"))
	}
	if mediawire.Mark(r.Extra, Name, markReqID) == "" {
		d.Add(required("extra["+Name+"][@reqid]", "a request id unique for every call (request.reqid; ttssync.SetRequestID)"))
	}
	if r.User == "" && r.Extra.Of(Name)[markUser] == nil {
		d.Add(required("user", "a user id (user.uid)"))
	}
	switch v := r.Voice; {
	case v == nil || v.Ref == nil && v.Reference == nil && len(v.Mix) == 0:
		d.Add(required("voice", "a voice (audio.voice_type)"))
	case v.Reference != nil:
		d.Add(wire.VoiceUnrepresentable("voice.reference", false, "%s takes a voice by id only", title))
	case len(v.Mix) > 0:
		d.Add(wire.VoiceUnrepresentable("voice.mix", false, "%s does not mix voices", title))
	}
	if r.Language != "" && !languageTag(r.Language) {
		d.Add(wire.Unrep("value_unrepresentable", "language", wire.ImpactChangesGenerationControl, "explicit_language takes one language tag"))
	}
	if r.Output.Channels != nil {
		d.Add(wire.OutputFormatUnrepresentable("output.channels", "%s has no channel count", title))
	}
	if b := r.Output.Bitrate; b != nil && *b%1000 != 0 {
		d.Add(wire.OutputFormatUnrepresentable("output.bitrate", "audio.bitrate is in whole kb/s"))
	}
	switch v, fit, amb := pick(r.Output, opt.Model); {
	case fit == wire.AudioFitNone:
		d.Add(wire.OutputFormatUnrepresentable("output", "no audio.encoding value of %s is the format asked for", title))
	case fit == wire.AudioFitPartial:
		d.Note("output_format_partial", "output", "encoding %s may be the format asked for: its description leaves open a part the request states", v)
	case amb && v != "":
		d.Note("output_format_ambiguous", "output", "several encoding values fit the format asked for; %s is sent", v)
	}
	switch r.Deliver {
	case neutral.DeliverURL:
		d.Add(wire.Unrep("field_unrepresentable", "deliver", wire.ImpactChangesRepresentation, "%s answers with the audio's bytes only", title))
	case neutral.DeliverData:
		wire.AsAsked(d, "deliver", "the audio comes as data")
	}
	wire.UnsentFields(d, title, r, takes)
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

func object(x neutral.Extra, mark string) map[string]json.RawMessage {
	raw, ok := x.Of(Name)[mark]
	if !ok {
		return nil
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil
	}
	return o
}

func keep(x *neutral.Extra, mark string, o wirejson.Object) {
	if len(o) == 0 {
		return
	}
	var b wirejson.Builder
	b.Merge(o)
	x.Set(Name, mark, b.Bytes())
}

// EncodeRequest renders the request as it is: app (kept), user, audio, request.
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	if app, ok := r.Extra.Of(Name)["app"]; ok {
		b.Set("app", app)
	}
	var u wirejson.Builder
	if r.User != "" {
		u.Set("uid", r.User)
	}
	u.Merge(object(r.Extra, markUser))
	b.Set("user", json.RawMessage(u.Bytes()))
	var a wirejson.Builder
	if r.Voice != nil && r.Voice.Ref != nil {
		a.Set("voice_type", r.Voice.Ref.ID)
	}
	if v, _, _ := pick(r.Output, opt.Model); v != "" {
		a.Set("encoding", v)
	}
	if r.Speed != nil {
		a.Set("speed_ratio", *r.Speed)
	}
	if r.Output.SampleRate != nil {
		a.Set("rate", *r.Output.SampleRate)
	}
	if r.Output.Bitrate != nil {
		a.Set("bitrate", *r.Output.Bitrate/1000)
	}
	if r.Language != "" {
		a.Set("explicit_language", r.Language)
	}
	a.Merge(object(r.Extra, markAudio))
	b.Set("audio", json.RawMessage(a.Bytes()))
	var q wirejson.Builder
	if id := mediawire.Mark(r.Extra, Name, markReqID); id != "" {
		q.Set("reqid", id)
	}
	q.Set("text", r.Text)
	if r.SSML {
		q.Set("text_type", "ssml")
	}
	if r.Model != "" {
		q.Set("model", r.Model)
	}
	q.Set("operation", "query")
	q.Merge(object(r.Extra, markRequest))
	b.Set("request", json.RawMessage(q.Bytes()))
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, nil
}

// DecodeRequest reads a request; a member named twice is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	if p, _, _ := strings.Cut(strings.Trim(w.Path, "/"), "?"); p != "" && p != Path {
		return nil, fmt.Errorf("%s request: %s is not the dialect's path", Name, p)
	}
	r := &neutral.SpeechRequest{}
	if err := decode(w.Body, r); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	return r, nil
}

func decode(b []byte, r *neutral.SpeechRequest) error {
	o, err := vsapi.Parse(b)
	if err != nil {
		return err
	}
	if raw, ok := o.TakeRaw("user"); ok {
		u, err := vsapi.Parse(raw)
		if err != nil {
			return fmt.Errorf("user: %w", err)
		}
		if _, err := u.Take("uid", &r.User); err != nil {
			return fmt.Errorf("user.uid: %w", err)
		}
		keep(&r.Extra, markUser, u)
	}
	if raw, ok := o.TakeRaw("audio"); ok {
		a, err := vsapi.Parse(raw)
		if err != nil {
			return fmt.Errorf("audio: %w", err)
		}
		var voice string
		if ok, err := a.Take("voice_type", &voice); err != nil {
			return fmt.Errorf("audio.voice_type: %w", err)
		} else if ok {
			r.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: voice, Origin: Name}}
		}
		if v, ok := a["encoding"]; ok {
			if s, _ := jsonscan.String(v); s != "" {
				if f, ok := wire.AudioFormatValueOf(s, Formats); ok {
					r.Output = f
					delete(a, "encoding")
				}
			}
		}
		if v, ok := a["speed_ratio"]; ok {
			if f, err := strconv.ParseFloat(string(v), 64); err == nil {
				r.Speed = &f
				delete(a, "speed_ratio")
			}
		}
		if v, ok := a["rate"]; ok {
			if n, isInt := jsonscan.Int(v); isInt {
				r.Output.SampleRate = &n
				delete(a, "rate")
			}
		}
		if v, ok := a["bitrate"]; ok {
			if n, isInt := jsonscan.Int(v); isInt {
				bps := n * 1000
				r.Output.Bitrate = &bps
				delete(a, "bitrate")
			}
		}
		if v, ok := a["explicit_language"]; ok {
			if s, isStr := jsonscan.String(v); isStr && languageTag(s) {
				r.Language = s
				delete(a, "explicit_language")
			}
		}
		keep(&r.Extra, markAudio, a)
	}
	if raw, ok := o.TakeRaw("request"); ok {
		q, err := vsapi.Parse(raw)
		if err != nil {
			return fmt.Errorf("request: %w", err)
		}
		var id string
		if ok, err := q.Take("reqid", &id); err != nil {
			return fmt.Errorf("request.reqid: %w", err)
		} else if ok {
			mediawire.SetMark(&r.Extra, Name, markReqID, id)
		}
		if _, err := q.Take("text", &r.Text); err != nil {
			return fmt.Errorf("request.text: %w", err)
		}
		if v, ok := q["text_type"]; ok && string(v) == `"ssml"` {
			r.SSML = true
			delete(q, "text_type")
		}
		if _, err := q.Take("model", &r.Model); err != nil {
			return fmt.Errorf("request.model: %w", err)
		}
		if v, ok := q["operation"]; ok && string(v) == `"query"` {
			delete(q, "operation")
		}
		keep(&r.Extra, markRequest, q)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return nil
}

// Peek reads the model (request.model); the dialect does not stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	o, err := vsapi.Parse(w.Body)
	if err != nil {
		return wire.Peek{}, fmt.Errorf("%s request: %w", Name, err)
	}
	var p wire.Peek
	if raw, ok := o["request"]; ok {
		if v, ok := jsonscan.Find(raw, "model"); ok {
			p.Model, _ = jsonscan.String(v)
		}
	}
	return p, nil
}

// kinds classify the page's codes.
var kinds = map[int]neutral.ErrorKind{
	3001: neutral.ErrInvalidRequest, 3003: neutral.ErrRateLimit, 3005: neutral.ErrOverloaded, 3006: neutral.ErrInvalidRequest,
	3010: neutral.ErrInvalidRequest, 3011: neutral.ErrInvalidRequest, 3030: neutral.ErrTimeout, 3031: neutral.ErrServer,
	3032: neutral.ErrTimeout, 3040: neutral.ErrServer, 3050: neutral.ErrInvalidRequest,
}

// codes are the codes an error of another origin is written with, by kind.
var codes = map[neutral.ErrorKind]int{neutral.ErrInvalidRequest: 3001, neutral.ErrRateLimit: 3003, neutral.ErrOverloaded: 3005,
	neutral.ErrTimeout: 3030, neutral.ErrServer: 3031}

// errorOf is the error of a code and message.
func errorOf(status, code int, msg string) *neutral.Error {
	if status < 400 {
		status = 0 // an error inside an answer that succeeded
	}
	e := &neutral.Error{Status: status, Code: strconv.Itoa(code), Message: msg, Origin: Name}
	if k, ok := kinds[code]; ok {
		e.Kind = k
	} else if status >= 400 {
		e.Kind = wire.KindOfStatus(status)
	} else {
		e.Kind = neutral.ErrOther
	}
	return e
}

// answer is what an answer says.
type answer struct {
	code    int
	message string
	audio   []byte // data's base64 text
	rest    wirejson.Object
}

func readAnswer(b []byte) (answer, error) {
	o, err := vsapi.ParseLax(b)
	if err != nil {
		return answer{}, err
	}
	var a answer
	if _, err := o.Take("code", &a.code); err != nil {
		return answer{}, fmt.Errorf("code: %w", err)
	}
	if v, ok := o.TakeRaw("message"); ok {
		a.message, _ = jsonscan.String(v)
		if a.code == Success && a.message != "Success" {
			o["message"] = v // kept as it came
		}
	}
	if v, ok := o["data"]; ok && len(v) >= 2 && v[0] == '"' {
		a.audio = v[1 : len(v)-1]
		delete(o, "data")
	}
	a.rest = o
	return a, nil
}

// fill reads what an answer that succeeded says besides its audio into r.
func fill(a answer, r *neutral.SpeechResponse) error {
	if raw, ok := a.rest["addition"]; ok {
		add, err := vsapi.ParseLax(raw)
		if err != nil {
			return fmt.Errorf("addition: %w", err)
		}
		if v, ok := add["duration"]; ok && !jsonscan.IsNull(v) {
			// the audio's length (Seconds), which a call is billed by: one that is no count of
			// milliseconds is left out (no Seconds), named in the usage's Unread and kept as it came
			if ms, ok := millis(v); ok {
				sec := neutral.Decimal(mediawire.Shift(ms, -3))
				r.Seconds = &sec
				delete(add, "duration")
			} else {
				if r.Usage == nil {
					r.Usage = &neutral.Usage{}
				}
				r.Usage.AddUnread(durationName, v, neutral.UsageCount{})
			}
		}
		delete(a.rest, "addition")
		keep(&r.Extra, "@addition", add)
	}
	mediawire.Keep(&r.Extra, Name, a.rest.Rest())
	return nil
}

// durationName is where the audio's length is (neutral.UnreadCount.Name). It stands for the answer's
// Seconds, no count of the usage: its unread entry names no count (the zero neutral.UsageCount).
const durationName = "addition.duration"

// millis reads addition.duration, the audio's length: a string of decimal digits, in milliseconds.
func millis(v []byte) (string, bool) {
	s, isStr := jsonscan.String(v)
	return s, isStr && s != "" && strings.Trim(s, "0123456789") == ""
}

// DecodeResponse reads the answer; a code other than 3000 is the error.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	a, err := readAnswer(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if a.code != Success {
		e := errorOf(w.Status, a.code, a.message)
		wire.KeepMembers(e, w.Body, wire.BodyMember, "code", "message")
		return nil, e
	}
	r := &neutral.SpeechResponse{Origin: Name}
	if a.audio != nil {
		if r.Audio.Data, err = base64.StdEncoding.AppendDecode(nil, a.audio); err != nil {
			return nil, fmt.Errorf("%s response: data: %w", Name, err)
		}
	}
	if err := fill(a, r); err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	return r, nil
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	var b wirejson.Builder
	b.Set("code", Success)
	b.Set("message", "Success")
	if r.Audio.Data != nil {
		b.Set("data", json.RawMessage(`"`+base64.StdEncoding.EncodeToString(r.Audio.Data)+`"`))
	}
	if add := object(r.Extra, "@addition"); r.Seconds != nil || add != nil {
		var x wirejson.Builder
		if r.Seconds != nil {
			x.Set("duration", mediawire.Shift(string(*r.Seconds), 3))
		}
		x.Merge(add)
		b.Set("addition", json.RawMessage(x.Bytes()))
	}
	kept := mediawire.Wire(r.Extra, Name)
	for _, k := range wire.SortedKeys(kept) {
		b.Set(k, kept[k]) // kept members win: a message as it came
	}
	w := wire.JSONResponse(b.Bytes())
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

// DecodeError reads an error answer: the body's code and message.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	a, err := readAnswer(w.Body)
	if err != nil || a.code == 0 {
		e := errorOf(w.Status, 0, string(w.Body))
		e.Code = ""
		return e
	}
	e := errorOf(w.Status, a.code, a.message)
	wire.KeepMembers(e, w.Body, wire.BodyMember, "code", "message")
	return e
}

// EncodeError writes {code, message} with the status of the error's kind.
func (codec) EncodeError(e *neutral.Error) *wire.Response {
	code := codes[e.Kind]
	if e.Origin == Name {
		if n, err := strconv.Atoi(e.Code); err == nil {
			code = n
		}
	}
	if code == 0 {
		code = 3031
	}
	b := map[string]any{"code": code, "message": e.Message}
	out, _ := json.Marshal(wire.Merge(b, wire.KeptMembers(e, Name, wire.BodyMember)))
	return wire.JSONError(vsapi.HTTPStatus(Name, e), out)
}

// ---------------------------------------------------------------- whole answers

// NewAudioBodyReader reads the answer (bounded: its text is at most 1024 bytes) up to limits.Rest bytes
// (0: no bound) and decodes its audio once.
func (codec) NewAudioBodyReader(r io.Reader, sc wire.StreamContext, limits wire.BodyLimits) wire.AudioBodyReader {
	return &audioBody{r: r, limit: limits.Rest, sc: sc}
}

type audioBody struct {
	r     io.Reader
	limit int64
	sc    wire.StreamContext
	read  bool
	resp  *neutral.SpeechResponse
	audio []byte
	err   error
}

func (b *audioBody) load() error {
	if b.read {
		return b.err
	}
	b.read = true
	src := b.r
	if b.limit > 0 {
		src = io.LimitReader(b.r, b.limit+1)
	}
	all, err := io.ReadAll(src)
	switch {
	case err != nil:
		b.err = fmt.Errorf("%s response: %w", Name, err)
	case b.limit > 0 && int64(len(all)) > b.limit:
		b.err = fmt.Errorf("%s response: over %d bytes: %w", Name, b.limit, wire.ErrBodyTooLarge)
	default:
		var r *neutral.SpeechResponse
		if r, b.err = (codec{}).DecodeResponse(&wire.Response{Status: 200, Headers: b.sc.Header, Body: all}); b.err == nil {
			b.audio, r.Audio.Data = r.Audio.Data, nil
			r.Format = b.format()
			b.resp = r
		} else if errors.Is(b.err, io.ErrUnexpectedEOF) {
			b.err = wire.Truncated(Name, "the end of the answer")
		}
	}
	return b.err
}

// format is the asked format through the table, with the documented defaults (the answer does not state
// it); nothing without the request.
func (b *audioBody) format() neutral.AudioFormat {
	req, ok := b.sc.Request.(*neutral.SpeechRequest)
	if !ok || req == nil {
		return neutral.AudioFormat{}
	}
	v, fit, _ := pick(req.Output, b.sc.Model)
	if fit == wire.AudioFitNone {
		return neutral.AudioFormat{}
	}
	f, _ := FormatOf(v)
	rate := DefaultSampleRate
	if req.Output.SampleRate != nil {
		rate = *req.Output.SampleRate
	}
	f.SampleRate = &rate
	return f
}

func (b *audioBody) Read(p []byte) (int, error) {
	if err := b.load(); err != nil {
		return 0, err
	}
	if len(b.audio) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.audio)
	b.audio = b.audio[n:]
	return n, nil
}

func (b *audioBody) Format() (neutral.AudioFormat, error) { return b.format(), nil }

func (b *audioBody) Response() (*neutral.SpeechResponse, error) {
	if err := b.load(); err != nil {
		return nil, err
	}
	b.audio = nil
	return b.resp, nil
}

// ---------------------------------------------------------------- passthrough

var errNoUsage = errors.New(Name + ": the answer carries no usage to add members to")

func (codec) PatchBody(dst, b []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	return b, nil
}

// answerSpec tells an answer: code 3000 (success: any other code is the error body) and data.
var answerSpec = &patch.Spec{Identity: []patch.Ident{patch.Is("code", strconv.Itoa(Success)), patch.Is("data")}}

// ScanBody tells an answer (answerSpec), in one pass over the top-level members that stops once it has
// both; the answer reports no usage and names no model. The audio's length, as the decoder reads it: one
// that is no count of milliseconds is named in the usage's Unread.
func (codec) ScanBody(b []byte) (wire.BodyScan, error) {
	bs, err := answerSpec.ScanBody(b)
	if err != nil {
		return bs, err
	}
	if v, ok := vsapi.LastPath(b, "addition", "duration"); ok && !jsonscan.IsNull(v) {
		if v = bytes.TrimSpace(v); !millisOK(v) {
			bs.AddUnread(durationName, v, neutral.UsageCount{})
		}
	}
	return bs, nil
}

// millisOK reports whether v is a count of milliseconds (millis).
func millisOK(v []byte) bool {
	_, ok := millis(v)
	return ok
}

func (codec) ReportsModel() bool                 { return false }
func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }
