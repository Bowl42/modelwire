// Package audiotts is the codec of Kling's text to speech API, kling.audio_tts: POST v1/audio/tts,
// relative to the base URL https://api-singapore.klingai.com (https://api-beijing.klingai.com in China),
// with a JSON body {text, voice_id, voice_language, voice_speed}, answered with a task object in Kling's
// {"code", "message", "request_id", "data"} envelope.
//
// The API takes no model id: a request's Model is not on the wire (CheckRequest notes it,
// model_not_on_wire, and the encoder ignores it); a decoded request has none.
//
// The request:
//
//   - text (required; "the maximum length of the text content is 1000 characters", a catalog fact,
//     speech.max_input_characters): Text.
//   - voice_id (required): Voice.Ref.ID. Voices are listed in Kling's voice guide (a catalog fact); the
//     API has no field for a reference recording or a mix.
//   - voice_language (required, default zh, values zh and en): Language, exactly those words. The page
//     marks it required and gives it a default; the encoder never fills it: a request with no Language
//     gets field_required with the documented default as the remedy.
//   - voice_speed (optional, default 1.0; "valid range: [0.8, 2.0], accurate to one decimal place; values
//     outside this range will be automatically rounded"): Speed, sent as given (never clamped; the range
//     is a catalog fact, speech.speed). A number written otherwise than Go writes it (1.0 for 1) is kept
//     as written so a same-dialect round trip gives the same bytes.
//   - Any other member stays in Extra under the dialect's name and is written back after these.
//
// There is no output format, sample rate, timing, instructions, seed, stream or end-user field: a request
// setting one is not representable. The answer carries the audio by URL: a request for inline data
// (Deliver data) is not representable, one for a URL is as asked.
//
// The answer's data is a task: task_id, task_status (submitted, processing, succeed, failed: the Job's
// status, the word kept as its Detail), task_status_msg (why a failed task failed: the Job's Error; on
// another task it stays in Extra), task_result.audios[{id, url, duration}] (one audio: Audio.URL, Seconds
// read exactly from the duration string, "unit: s", the audio's id and other members kept in Extra; a
// duration that is no number of seconds of 0 or more is no Seconds: it is kept as it came, and the
// answer's Usage holds only its Unread entry, "data.task_result.audios.0.duration"),
// final_unit_deduction, final_balance_deduction {quota, list_price}, created_at and updated_at (kept in
// Extra, written back in the documented order). An answer listing no audio or more than one keeps
// task_result as it came, with no Audio. The answer states no format (the example URL ending in .mp3 is
// not a statement of one): Format stays unknown. final_unit_deduction and final_balance_deduction are
// what the task cost the account, not a usage count: the answer has no other Usage.
//
// Not documented: a poll endpoint for this API. The page documents the creation only, its answer a task
// object with task_result; the general task query (GET tasks) "currently supports querying async tasks
// only" and its product_type values are video, image and try_on. So the codec implements no wire.Jobs:
// an answer read before its task finished has a Job that cannot be followed through this dialect.
// Whether the creation's answer always holds the finished task is not stated. A response header carrying
// the request id is not named (the id is in the body).
//
// Sources (read 2026-11-20): https://kling.ai/document-api/api/video/avatar/text-to-speech (the page's
// content as the documentation site loads it,
// https://s15-kling.klingai.com/kos/s101/nlav112918/api-doc/assets/api-CD8Ps-ws.js), the task query of
// https://kling.ai/document-api/api/ (its query-task-endpoints module), and the error codes klwire
// cites: https://kling.ai/document-api/api/get-started/error-codes .
package audiotts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/kling/internal/klwire"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	ipatch "github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

const (
	Name = "kling.audio_tts"
	// Path is relative to the base URL.
	Path = "v1/audio/tts"
	// DefaultLanguage is voice_language's documented default.
	DefaultLanguage = "zh"
)

// TTS is the Kling text to speech API (kling.audio_tts).
var TTS = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

var (
	_ wire.SpeechCodec = codec{}
	_ wire.BodyPatcher = codec{}
	_ wire.AudioBodies = codec{}
	_ wire.FieldPaths  = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the page names no header (the request id is in the body).
func (codec) RequestIDHeader() string { return "" }

// FieldPaths: voice_language (zh) and voice_speed (1.0), whose defaults the page states.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "language", Field: "voice_language"},
	{Path: "speed", Field: "voice_speed"},
}

// takes are the request fields the body carries or CheckRequest states rules for itself.
var takes = []string{"model", "text", "voice", "voices", "turns", "language", "speed", "output", "stream", "deliver", "extra"}

// CheckRequest states the dialect's rules (see the package doc) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if r.Model != "" {
		d.Note("model_not_on_wire", "model", "Kling text to speech takes no model id: %s is not sent", r.Model)
	}
	if r.Text == "" {
		d.Add(required("text", "Kling text to speech requires the text"))
	}
	if len(r.Turns) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "turns", wire.ImpactRemovesInput, "%s takes one text, no dialogue", Name))
	}
	if len(r.Voices) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "voices", wire.ImpactChangesGenerationControl, "%s takes one voice", Name))
	}
	switch v := r.Voice; {
	case v == nil || v.Ref == nil && v.Reference == nil && len(v.Mix) == 0:
		d.Add(required("voice", "Kling text to speech requires a voice_id"))
	case v.Reference != nil:
		d.Add(wire.VoiceUnrepresentable("voice.reference", false, "%s takes a voice by id only, no reference recording", Name))
	case len(v.Mix) > 0:
		d.Add(wire.VoiceUnrepresentable("voice.mix", false, "%s takes one voice by id, no mix", Name))
	}
	switch r.Language {
	case "zh", "en":
	case "":
		is := required("language", "Kling text to speech requires voice_language (zh or en; the page's default is zh)")
		is.Actions = []wire.Action{wire.Set("set", wire.ImpactChangesGenerationControl, "language", DefaultLanguage)}
		d.Add(is)
	default:
		d.Add(wire.Unrep("value_unrepresentable", "language", wire.ImpactChangesGenerationControl,
			"voice_language takes zh or en only"))
	}
	if !r.Output.IsZero() {
		d.Add(wire.OutputFormatUnrepresentable("output", "%s has no output format field", Name))
	}
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactChangesRepresentation, "%s answers whole, never streamed", Name))
	}
	switch r.Deliver {
	case neutral.DeliverData:
		d.Add(wire.Unrep("field_unrepresentable", "deliver", wire.ImpactChangesRepresentation, "%s gives the audio by URL only", Name))
	case neutral.DeliverURL:
		wire.AsAsked(d, "deliver", "the answer gives the audio by URL")
	}
	wire.UnsentFields(d, "Kling text to speech", r, takes)
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

func required(path, msg string) wire.Issue {
	return wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: path, Message: msg}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold): text, voice_id,
// voice_language, voice_speed, then the Extra members.
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	b.Set("text", r.Text)
	if r.Voice != nil && r.Voice.Ref != nil {
		b.Set("voice_id", r.Voice.Ref.ID)
	}
	if r.Language != "" {
		b.Set("voice_language", r.Language)
	}
	if r.Speed != nil {
		b.Set("voice_speed", number(*r.Speed, r.Extra))
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, nil
}

// speedMark is the private marker keeping voice_speed as written where Go writes it otherwise.
const speedMark = "voice_speed"

func formatNumber(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// number is voice_speed's JSON: as it was written where the request was read with the same value.
func number(v float64, x neutral.Extra) json.RawMessage {
	if s := mediawire.Mark(x, Name, speedMark); s != "" {
		if f, err := strconv.ParseFloat(s, 64); err == nil && f == v {
			return json.RawMessage(s)
		}
	}
	return json.RawMessage(formatNumber(v))
}

// parse reads a JSON object, refusing a member named twice (which one the API reads is not stated).
func parse(b []byte) (wirejson.Object, error) {
	it := jsonscan.Open(b)
	o := wirejson.Object{}
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		n := m.Name()
		if _, dup := o[n]; dup {
			return nil, fmt.Errorf("the body names %s twice", n)
		}
		o[n] = b[m.Start:m.End:m.End]
	}
	if err := it.Err(); err != nil {
		return nil, fmt.Errorf("the body is not a JSON object: %w", err)
	}
	return o, nil
}

// DecodeRequest reads a request strictly; members the codec does not read stay in Extra.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	o, err := parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.SpeechRequest{}
	if _, err := o.Take("text", &r.Text); err != nil {
		return nil, fmt.Errorf("%s request: text: %w", Name, err)
	}
	var voice string
	if ok, err := o.Take("voice_id", &voice); err != nil {
		return nil, fmt.Errorf("%s request: voice_id: %w", Name, err)
	} else if ok {
		r.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: voice, Origin: Name}}
	}
	if _, err := o.Take("voice_language", &r.Language); err != nil {
		return nil, fmt.Errorf("%s request: voice_language: %w", Name, err)
	}
	if raw, ok := o["voice_speed"]; ok && string(raw) != "null" {
		v, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return nil, fmt.Errorf("%s request: voice_speed: not a number: %s", Name, raw)
		}
		delete(o, "voice_speed")
		r.Speed = &v
		if string(raw) != formatNumber(v) {
			mediawire.SetMark(&r.Extra, Name, speedMark, string(raw))
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// Peek: the body names no model, and the request does not choose a stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	if _, err := parse(w.Body); err != nil {
		return wire.Peek{}, fmt.Errorf("%s request: %w", Name, err)
	}
	return wire.Peek{}, nil
}

// ---------------------------------------------------------------- answers

// Private Extra keys of a decoded answer: the audio object's members besides url and duration, and a
// duration written as a number (the page writes a string).
const (
	audioKey     = "@audio"
	durationMark = "duration_number"
)

// dataOrder is the documented order of the task's members after task_id, task_status and
// task_status_msg; other members follow in name order.
var dataOrder = []string{"task_status_msg", "task_result", "final_unit_deduction", "final_balance_deduction", "created_at", "updated_at"}

// DecodeResponse reads the answer: the task, its audio, and the members kept.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return decode(w.Body)
}

func decode(b []byte) (*neutral.SpeechResponse, error) {
	env, err := klwire.Open(b)
	if err != nil {
		if !json.Valid(b) && len(bytes.TrimSpace(b)) > 0 && isTruncated(b) {
			return nil, wire.Truncated(Name, "the end of the answer")
		}
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.SpeechResponse{Origin: Name}
	if len(env.Data) > 0 && string(env.Data) != "null" {
		o, err := wirejson.Parse(env.Data)
		if err != nil {
			return nil, fmt.Errorf("%s response: data: %w", Name, err)
		}
		if err := readTask(o, r); err != nil {
			return nil, err
		}
		mediawire.Keep(&r.Extra, Name, o.Rest())
	} else if env.Data != nil {
		mediawire.SetMark(&r.Extra, Name, "data", "null")
	}
	env.Keep(&r.Extra, Name)
	return r, nil
}

// durationName is where the audio's length is (neutral.UnreadCount.Name). It stands for the answer's
// Seconds, no count of the usage: its unread entry names no count (the zero neutral.UsageCount).
const durationName = "data.task_result.audios.0.duration"

// seconds reads the audio's length (klwire.Decimal): a number of seconds, 0 or more; str says it was a
// string.
func seconds(d []byte) (neutral.Decimal, bool, bool) {
	v, str, err := klwire.Decimal(d)
	return v, str, err == nil && v.Sign() >= 0
}

// isTruncated reports a body that is valid JSON up to its end and then stops.
func isTruncated(b []byte) bool {
	var v any
	err := json.Unmarshal(b, &v)
	return err != nil && err.Error() == "unexpected end of JSON input"
}

// readTask takes the task's members from o into r.
func readTask(o wirejson.Object, r *neutral.SpeechResponse) error {
	id, hasID := o.TakeRaw("task_id")
	st, hasStatus := o.TakeRaw("task_status")
	if hasID || hasStatus {
		j := &neutral.Job{}
		if hasID {
			if err := json.Unmarshal(id, &j.ID); err != nil {
				return fmt.Errorf("%s response: task_id: %w", Name, err)
			}
		}
		if hasStatus {
			if err := json.Unmarshal(st, &j.Detail); err != nil {
				return fmt.Errorf("%s response: task_status: %w", Name, err)
			}
			j.Status = klwire.Statuses[j.Detail]
		}
		if raw, ok := o["task_status_msg"]; ok && j.Status == neutral.JobFailed {
			var msg string
			if json.Unmarshal(raw, &msg) == nil {
				delete(o, "task_status_msg")
				j.Error = &neutral.Error{Kind: neutral.ErrOther, Message: msg, Origin: Name}
			}
		}
		r.Job = j
	}
	raw, ok := o["task_result"]
	if !ok {
		return nil
	}
	tr, err := wirejson.Parse(raw)
	if err != nil {
		return nil // not an object: kept as it came
	}
	var audios []json.RawMessage
	if a, ok := tr["audios"]; !ok || json.Unmarshal(a, &audios) != nil || len(audios) != 1 {
		return nil // no audio, or several: task_result kept as it came
	}
	a, err := wirejson.Parse(audios[0])
	if err != nil {
		return nil
	}
	if u, ok := a["url"]; ok {
		if json.Unmarshal(u, &r.Audio.URL) != nil {
			return nil
		}
		delete(a, "url")
	}
	if d, ok := a["duration"]; ok && !jsonscan.IsNull(d) {
		// the audio's length: one that is no number of seconds (0 or more) is no Seconds, kept as it came
		// and named in the answer's Usage's Unread; null states none and is kept as it came
		if v, str, ok := seconds(d); ok {
			delete(a, "duration")
			r.Seconds = &v
			if !str {
				mediawire.SetMark(&r.Extra, Name, durationMark, string(d))
			}
		} else {
			if r.Usage == nil {
				r.Usage = &neutral.Usage{}
			}
			r.Usage.AddUnread(durationName, d, neutral.UsageCount{})
		}
	}
	if len(a) > 0 {
		r.Extra.Set(Name, audioKey, mediawire.JSON(a))
	}
	delete(tr, "audios")
	if len(tr) == 0 {
		delete(o, "task_result")
	} else {
		o["task_result"] = mediawire.JSON(tr)
	}
	return nil
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	var data any = json.RawMessage(writeTask(r))
	if mediawire.Mark(r.Extra, Name, "data") == "null" && r.Job == nil && r.Audio.URL == "" && r.Seconds == nil {
		data = nil
	}
	w := wire.JSONResponse(klwire.Seal(data, r.Extra, Name))
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

// writeTask writes the task object: task_id, task_status, task_status_msg, task_result (the audio in
// audios), then the members kept, the documented ones in their order.
func writeTask(r *neutral.SpeechResponse) []byte {
	kept := mediawire.Wire(r.Extra, Name)
	job := r.Job
	if job == nil {
		job = &neutral.Job{Status: neutral.JobCompleted}
	}
	var b wirejson.Builder
	b.Set("task_id", job.ID)
	b.Set("task_status", klwire.WireStatus(job, r.Origin == Name, "succeed"))
	if job.Error != nil {
		b.Set("task_status_msg", job.Error.Message)
	}
	hasAudio := r.Audio.URL != "" || r.Seconds != nil || r.Extra.Of(Name)[audioKey] != nil
	for _, k := range dataOrder {
		if k == "task_result" {
			if hasAudio {
				b.Set("task_result", json.RawMessage(writeResult(r, kept["task_result"])))
			} else if raw, ok := kept[k]; ok {
				b.Set(k, raw)
			}
			continue
		}
		if raw, ok := kept[k]; ok && !b.Has(k) {
			b.Set(k, raw)
		}
	}
	b.Merge(kept)
	return b.Bytes()
}

// writeResult writes task_result: audios with the one audio (id and the kept members, url, duration),
// then task_result's kept members.
func writeResult(r *neutral.SpeechResponse, rest json.RawMessage) []byte {
	var a wirejson.Builder
	var own map[string]json.RawMessage
	_ = json.Unmarshal(r.Extra.Of(Name)[audioKey], &own)
	if id, ok := own["id"]; ok {
		a.Set("id", id)
	}
	if r.Audio.URL != "" {
		a.Set("url", r.Audio.URL)
	}
	if r.Seconds != nil {
		if n := mediawire.Mark(r.Extra, Name, durationMark); n != "" {
			if d, err := neutral.ParseDecimal(n); err == nil && d.Cmp(*r.Seconds) == 0 {
				a.Set("duration", json.RawMessage(n))
			}
		}
		if !a.Has("duration") {
			a.Set("duration", string(*r.Seconds))
		}
	}
	a.Merge(own)
	var tr wirejson.Builder
	tr.Set("audios", []json.RawMessage{a.Bytes()})
	var o map[string]json.RawMessage
	if json.Unmarshal(rest, &o) == nil {
		tr.Merge(o)
	}
	return tr.Bytes()
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return klwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return klwire.Encode(Name, e) }

// ---------------------------------------------------------------- whole answers as they arrive

// NewAudioBodyReader reads a whole answer. The answer carries the audio by URL only, so the body is small:
// it is read whole (limits.Rest bounds it) and Read yields no bytes. Format is unknown: neither the answer
// nor the request states one.
func (codec) NewAudioBodyReader(r io.Reader, _ wire.StreamContext, limits wire.BodyLimits) wire.AudioBodyReader {
	return &audioBody{r: r, limit: limits.Rest}
}

type audioBody struct {
	r     io.Reader
	limit int64
	resp  *neutral.SpeechResponse
	err   error
}

func (b *audioBody) load() error {
	if b.resp != nil || b.err != nil {
		return b.err
	}
	src := b.r
	if b.limit > 0 {
		src = io.LimitReader(b.r, b.limit+1)
	}
	data, err := io.ReadAll(src)
	switch {
	case err != nil:
		b.err = err
	case b.limit > 0 && int64(len(data)) > b.limit:
		b.err = fmt.Errorf("%s: %w", Name, wire.ErrBodyTooLarge)
	default:
		b.resp, b.err = decode(data)
	}
	return b.err
}

func (b *audioBody) Read(p []byte) (int, error) {
	if err := b.load(); err != nil {
		return 0, err
	}
	return 0, io.EOF
}

func (b *audioBody) Format() (neutral.AudioFormat, error) { return neutral.AudioFormat{}, nil }

func (b *audioBody) Response() (*neutral.SpeechResponse, error) {
	if err := b.load(); err != nil {
		return nil, err
	}
	return b.resp, nil
}

// ---------------------------------------------------------------- passthrough

// The answer names no model and carries no usage object, so a patch changes nothing and has nowhere to
// add usage members.

var errNoUsage = errors.New(Name + ": the answer carries no usage to add members to")

func (codec) PatchBody(dst, b []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	return b, nil
}

// answerSpec tells an answer: Kling's envelope with code 0 (any other code is the error body) and data.
var answerSpec = &ipatch.Spec{Identity: []ipatch.Ident{ipatch.Is("code", "0"), ipatch.Is("data")}}

// ScanBody tells an answer (answerSpec), in one pass over the top-level members that stops once it has
// both; the answer reports no usage and names no model. The audio's length, as the decoder reads it (the
// one audio's): one that is no number of seconds is named in the usage's Unread.
func (codec) ScanBody(b []byte) (wire.BodyScan, error) {
	bs, err := answerSpec.ScanBody(b)
	if err != nil {
		return bs, err
	}
	audios, ok := jsonscan.Path(b, "data", "task_result", "audios")
	if !ok {
		return bs, nil
	}
	var one []byte
	n := 0
	jsonscan.Elements(audios, 0, func(start, end int) bool {
		one, n = audios[start:end], n+1
		return n < 2
	})
	if n != 1 {
		return bs, nil
	}
	if d, ok := jsonscan.Find(one, "duration"); ok {
		if d = bytes.TrimSpace(d); !jsonscan.IsNull(d) {
			if _, _, ok := seconds(d); !ok {
				bs.AddUnread(durationName, d, neutral.UsageCount{})
			}
		}
	}
	return bs, nil
}

func (codec) ReportsModel() bool                      { return false }
func (codec) BodyReasoning(body []byte) (bool, error) { return false, nil }
