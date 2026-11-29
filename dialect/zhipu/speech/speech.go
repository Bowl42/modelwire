// Package speech is the codec of Zhipu's text to speech, zhipu.audio_speech: POST audio/speech, relative to
// https://open.bigmodel.cn/api/paas/v4 (Z.ai documents no speech API).
//
// Request: {"model" (glm-tts), "input" (the text, at most 1024 characters), "voice", "speed", "volume",
// "response_format", "stream", "encode_format", "watermark_enabled"}; model, input and voice are required.
// voice is a system voice (tongtong, the default, chuichui, xiaochen, jam, kazi, douji, luodo) or a cloned
// voice's id: Voice.Ref.ID. speed (1.0 by default, [0.5, 2]) is Speed; volume (1.0 by default, (0, 10]),
// encode_format and watermark_enabled stay in Extra. response_format (pcm by default) is the output format,
// through the dialect's table: wav a WAV file, pcm raw PCM samples without a header. The page states no
// bit depth, sample encoding, byte order, channel count or rate of either (its 200 answer only suggests a
// sample rate of 24000 for playback), so those stay unknown, and a request stating them matches no value
// exactly: the value it fits in part is sent and noted (output_format_partial: the answer is not known to
// have the rate or layout asked, and its format claims none), output_format_unrepresentable where it
// contradicts both. The answer is always the audio's data: a request asking for data is noted as asked.
//
// Answer: the body is the audio file itself (the page types the 200 answer audio/wav, binary), read whole
// (DecodeResponse) or as it arrives (wire.AudioBodies), its format what the Content-Type says, else the
// asked response_format through the table (pcm where none was asked). It carries no usage, timing or model.
//
// Not implemented: the stream. With stream true the API answers an event stream of encoded audio chunks
// (base64, or hex with encode_format, PCM only), but the page documents neither the events' shape nor the
// PCM layout; a live sample is needed before it can be read or written. A request asking for a stream is
// refused (stream_unsupported); DecodeRequest still reads stream true as a request for events.
//
// Source (read 2026-11-20): https://docs.bigmodel.cn/api-reference/模型-api/文本转语音 (the OpenAPI
// definition behind it, https://docs.bigmodel.cn/openapi/openapi.json, path /paas/v4/audio/speech); errors
// are Zhipu's {"error": {"code", "message"}} (zpwire).
package speech

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/zhipu/internal/zpwire"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

const (
	Name = "zhipu.audio_speech"
	Path = "audio/speech"
)

// Speech is the Zhipu text to speech API (zhipu.audio_speech).
var Speech = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

var (
	_ wire.SpeechCodec = codec{}
	_ wire.AudioBodies = codec{}
	_ wire.FieldPaths  = codec{}
	_ wire.BodyPatcher = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the page names none.
func (codec) RequestIDHeader() string { return "" }

// Formats are the response_format values in the page's order, each described by the registry word that
// says what it is: wav a WAV file (its contents unstated), pcm raw PCM samples (their layout unstated).
var Formats = wire.RegistryAudioFormats([2]string{"wav", "wav"}, [2]string{"pcm", "pcm"})

// DefaultFormat is the response_format the API uses when the request names none.
const DefaultFormat = "pcm"

func formatOf(v string) (neutral.AudioFormat, bool) { return wire.AudioFormatValueOf(v, Formats) }

// FieldPaths are the fields whose defaults the page states: response_format as the format it is, voice,
// speed and stream.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "response_format", Format: true, Value: wire.OutputFormatValue(formatOf)},
	{Path: "voice.ref.id", Field: "voice"},
	{Path: "speed", Field: "speed"},
	{Path: "stream", Field: "stream", Value: func(v any, _ *catalog.Model) (any, bool) {
		b, ok := v.(bool)
		if !ok {
			return nil, false
		}
		if b {
			return neutral.FramingEvents, true
		}
		return neutral.FramingNone, true
	}},
}

// ---------------------------------------------------------------- requests

// CheckRequest states the dialect's rules: a text and a voice by id are required; the output format one a
// response_format value describes (a value that leaves a part of the asked format unstated is noted: the
// answer's format is then not known to be the one asked); no stream (undocumented, package doc), dialogue,
// SSML, instructions, language, timings, seed, delivery by link, deferral, end-user id, or other dialects'
// fields (Extra; a voice's Extra, which the body has no place for). Inline data, the only answer, is noted.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	issue := func(kind wire.Kind, code, path, msg string) {
		d.Add(wire.Issue{Code: code, Kind: kind, Scope: wire.ScopeDialect, Path: path, Message: msg})
	}
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if r.Text == "" && len(r.Turns) == 0 {
		issue(wire.Required, "field_required", "text", "input, the text to speak, is required")
	}
	if len(r.Turns) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "turns", wire.ImpactRemovesInput, "the API speaks one text, not a dialogue"))
	}
	switch v := r.Voice; {
	case v == nil || v.Ref == nil && v.Reference == nil && len(v.Mix) == 0:
		issue(wire.Required, "field_required", "voice", "voice is required")
	case v.Reference != nil:
		d.Add(wire.VoiceUnrepresentable("voice.reference", false, "the API takes a voice by id (a system or cloned voice), not a recording"))
	case len(v.Mix) > 0:
		d.Add(wire.VoiceUnrepresentable("voice.mix", false, "the API takes one voice by id, not a mix"))
	}
	if v := r.Voice; v != nil {
		if v.ReferenceText != "" {
			d.Add(wire.VoiceUnrepresentable("voice.reference_text", true, "the API takes a voice by id, not a recording's transcript"))
		}
		// the body has no place for a voice's members of any dialect
		wire.ForeignExtra(d, "voice", v.Extra)
	}
	if !r.Output.IsZero() {
		switch x, fit, _ := wire.PickAudioFormat(r.Output, wire.OutputAudioFormats(opt.Model, Formats)); fit {
		case wire.AudioFitNone:
			d.Add(wire.OutputFormatUnrepresentable("output", "no response_format (wav, pcm) is the format asked for"))
		case wire.AudioFitPartial:
			d.Note("output_format_partial", "output",
				"response_format %s may be the format asked for: the page states no sample rate, channel count or sample layout of it, and the request has no field for them", x.Value)
		}
	}
	if r.Deliver == neutral.DeliverData {
		wire.AsAsked(d, "deliver", "the API answers with the audio itself")
	}
	if r.Stream != neutral.FramingNone {
		issue(wire.Unrepresentable, "stream_unsupported", "stream",
			"the stream's events are not documented (their shape and the PCM layout need a live sample): only the whole answer is written")
	}
	for _, f := range [...]struct {
		set  bool
		path string
	}{{r.SSML, "ssml"}, {r.Instructions != "", "instructions"}, {r.Language != "", "language"}, {len(r.Timestamps) > 0, "timestamps"},
		{r.Seed != nil, "seed"}, {r.Deliver == neutral.DeliverURL, "deliver"}, {r.Deferred, "deferred"}, {len(r.Voices) > 0, "voices"},
		{r.User != "", "user"}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the speech API has no %s", f.path))
		}
	}
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

// formatValue is the response_format of the asked format: the best fitting value of the model's formats
// (else the table), "" for a format that states nothing (the API's default).
func formatValue(f neutral.AudioFormat, opt wire.EncodeOptions) string {
	if f.IsZero() {
		return ""
	}
	v, fit, _ := wire.PickAudioFormat(f, wire.OutputAudioFormats(opt.Model, Formats))
	if fit == wire.AudioFitNone {
		return ""
	}
	return v.Value
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Stream != neutral.FramingNone {
		return nil, fmt.Errorf("%s: the stream is not documented", Name)
	}
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("input", r.Text)
	if r.Voice != nil && r.Voice.Ref != nil {
		b.Set("voice", r.Voice.Ref.ID)
	}
	if r.Speed != nil {
		b.Set("speed", number(*r.Speed, "speed", r.Extra))
	}
	if v := formatValue(r.Output, opt); v != "" {
		b.Set("response_format", v)
	} else if !r.Output.IsZero() {
		return nil, fmt.Errorf("%s: no response_format is the format asked for", Name)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, nil
}

// number is a float as JSON: as it was read where the request was decoded from this dialect (1.0 stays
// 1.0), else in its shortest form.
func number(v float64, name string, x neutral.Extra) json.RawMessage {
	if s := mediawire.Mark(x, Name, name); s != "" {
		if f, err := strconv.ParseFloat(s, 64); err == nil && f == v {
			return json.RawMessage(s)
		}
	}
	return json.RawMessage(strconv.FormatFloat(v, 'f', -1, 64))
}

// DecodeRequest reads a request; a member named twice is an error. A response_format outside the table
// stays in Extra.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not a speech path: %s", Name, w.Path)
	}
	if err := unique(w.Body); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.SpeechRequest{Model: o.String("model")}
	if _, err := o.Take("input", &r.Text); err != nil {
		return nil, fmt.Errorf("%s request: input: %w", Name, err)
	}
	var voice string
	if ok, err := o.Take("voice", &voice); err != nil {
		return nil, fmt.Errorf("%s request: voice: %w", Name, err)
	} else if ok {
		r.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: voice, Origin: Name}}
	}
	if raw, ok := o["speed"]; ok && !jsonscan.IsNull(raw) {
		v, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return nil, fmt.Errorf("%s request: speed %s", Name, raw)
		}
		delete(o, "speed")
		r.Speed = &v
		if string(raw) != strconv.FormatFloat(v, 'f', -1, 64) {
			mediawire.SetMark(&r.Extra, Name, "speed", string(raw))
		}
	}
	if v, ok := jsonscan.String(o["response_format"]); ok {
		if f, ok := formatOf(v); ok {
			delete(o, "response_format")
			r.Output = f
		}
	}
	var stream bool
	if raw, ok := o["stream"]; ok {
		if err := json.Unmarshal(raw, &stream); err != nil {
			return nil, fmt.Errorf("%s request: stream: %w", Name, err)
		}
		if stream {
			delete(o, "stream")
			r.Stream = neutral.FramingEvents
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// unique checks that the JSON object b names no member twice.
func unique(b []byte) error {
	var seen []string
	it := jsonscan.Open(b)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		name := m.Name()
		for _, s := range seen {
			if s == name {
				return fmt.Errorf("%s named twice", name)
			}
		}
		seen = append(seen, name)
	}
	return it.Err()
}

// Peek reads the model and the stream flag; a body naming either twice is an error.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return peek.Body(w.Body, true) }

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, true)
}

// ---------------------------------------------------------------- responses

// DecodeResponse reads a whole answer: the body is the audio, its format what the Content-Type says (the
// asked format is not known here: NewAudioBodyReader reads it from the request).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return &neutral.SpeechResponse{Audio: neutral.Media{MIMEType: w.Headers.Get(wire.HeaderContentType), Data: w.Body},
		Format: wire.AudioFormatOf(w.Headers), Origin: Name}, nil
}

// EncodeResponse writes the audio as the body, typed by its media type (the format's, else
// application/octet-stream); what the dialect does not carry (timings, usage, a link) is reported to
// opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	if r.Audio.Data == nil && r.Audio.URL != "" {
		return nil, fmt.Errorf("%s: the answer is the audio itself, not a link", Name)
	}
	ct := r.Audio.MIMEType
	if ct == "" {
		ct = wire.AudioMediaType(r.Format)
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	w := &wire.Response{Status: 200, Headers: http.Header{wire.HeaderContentType: {ct}}, Body: r.Audio.Data}
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

// NewAudioBodyReader reads an answer as it arrives: its bytes are the audio. Its format is what the
// Content-Type says, filled from the asked response_format's description (pcm where none was asked) where
// the two do not contradict each other. Where the headers give a Content-Length, a body that ends short of
// it is truncated.
func (codec) NewAudioBodyReader(r io.Reader, ctx wire.StreamContext, limits wire.BodyLimits) wire.AudioBodyReader {
	a := &audioReader{r: r, ctx: ctx, want: -1}
	if ctx.Header != nil {
		if n, err := strconv.ParseInt(ctx.Header.Get("Content-Length"), 10, 64); err == nil && n >= 0 {
			a.want = n
		}
	}
	return a
}

type audioReader struct {
	r    io.Reader
	ctx  wire.StreamContext
	n    int64
	want int64
	err  error
}

func (a *audioReader) Read(p []byte) (int, error) {
	if a.err != nil {
		return 0, a.err
	}
	k, err := a.r.Read(p)
	a.n += int64(k)
	if err == io.EOF && a.want >= 0 && a.n < a.want {
		err = wire.Truncated(Name, "the end of the audio (Content-Length "+strconv.FormatInt(a.want, 10)+")")
	}
	if err != nil {
		a.err = err
	}
	return k, err
}

func (a *audioReader) Format() (neutral.AudioFormat, error) { return format(a.ctx), nil }

// format is the audio's format: the headers', filled from the asked one's where they agree.
func format(ctx wire.StreamContext) neutral.AudioFormat {
	f := wire.AudioFormatOf(ctx.Header)
	req, _ := ctx.Request.(*neutral.SpeechRequest)
	if req == nil {
		return f
	}
	v := formatValue(req.Output, wire.EncodeOptions{Model: ctx.Model})
	if v == "" {
		if !req.Output.IsZero() {
			return f
		}
		v = DefaultFormat
	}
	asked, ok := wire.AudioFormatValueOf(v, wire.OutputAudioFormats(ctx.Model, Formats))
	if !ok || f.Conflict(asked) != "" {
		return f
	}
	return f.Fill(asked)
}

func (a *audioReader) Response() (*neutral.SpeechResponse, error) {
	if a.err == nil {
		if _, err := io.Copy(io.Discard, readerFunc(a.Read)); err != nil {
			return nil, err
		}
	} else if a.err != io.EOF {
		return nil, a.err
	}
	var ct string
	if a.ctx.Header != nil {
		ct = a.ctx.Header.Get(wire.HeaderContentType)
	}
	return &neutral.SpeechResponse{Audio: neutral.Media{MIMEType: ct}, Format: format(a.ctx), Origin: Name}, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// ---------------------------------------------------------------- passthrough

// The answer is audio bytes: it names no model and reports no usage, and a patch changes nothing in it
// (adding usage members to it is an error).

func (codec) PatchBody(dst, b []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, fmt.Errorf("%s: the answer is audio, with no usage object to add members to", Name)
	}
	return b, nil
}

// ScanBody takes any body: the answer is the audio file, with no shape to tell it by.
func (codec) ScanBody([]byte) (wire.BodyScan, error) { return wire.BodyScan{}, nil }

func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

// ---------------------------------------------------------------- errors

// DecodeError reads {"error": {"code", "message"}}.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return zpwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return zpwire.Encode(Name, e) }
