// Package tts is the codec of DeepSeek's text to speech tool, deepseek.tts: POST v1/tools/tts (relative
// to https://api.deepseek.com) with a JSON body {text, voice_id, format, filter_markdown}, answered with
// the audio itself, streamed in the response body as it is synthesized.
//
// The tool takes no model id: it is a service of the deepseek provider (catalog service tts), and a
// request's Model is not on the wire (CheckRequest notes it, model_not_on_wire, and the encoder ignores
// it). text is the neutral Text (required); voice_id a voice by id (stella, the default, or tide);
// format the neutral Output through the table below (the API's default is wav); filter_markdown (default
// true) and any member the codec does not know stay in Extra under the dialect's name. There is no speed,
// language, instructions or timing field: a request setting them is not representable. One request's
// answer is the audio as raw bytes: a whole answer and a stream are the same body (the request cannot
// choose; the framing is raw, wire.Framings), so a request asking for events is not representable.
//
// format values (the dialect's documented table): wav returns audio/wav (a WAV file; its codec is not
// stated); pcm returns "raw 16-bit signed mono PCM at 24 kHz" with Content-Type audio/pcm (the byte order
// is not stated: the description leaves it open). A start event's format is what the response's
// Content-Type says (audio/pcm read as the pcm entry), filled with the asked format through the table
// (wav where the request names none).
//
// Usage: the answer reports none (billing is by the text's characters, which the request states).
//
// Not documented: the body of an error response (the guide lists only statuses: 400 no readable text or
// content review, 429, 503, 504); errors are read as the OpenAI-style error object DeepSeek's other APIs
// use, else the body as the message, the kind from the status, and written in that shape. A request id
// header is not named. The stream has no terminal marker: "if synthesis fails after the audio has
// started, the response is cut off", and a cut body cannot be told from a whole one, so the end of input
// is the end of the stream (never ErrTruncated).
//
// Sources (read 2026-11-20): https://api-docs.deepseek.com/guides/tts ,
// https://api-docs.deepseek.com/api/tts , https://api-docs.deepseek.com/quick_start/error_codes .
package tts

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/rawbytes"
	"github.com/Bowl42/modelwire/internal/speechwire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

const (
	Name = "deepseek.tts"
	// Path is relative to https://api.deepseek.com.
	Path = "v1/tools/tts"
	// DefaultFormat is the format the API answers in when the request names none.
	DefaultFormat = "wav"
	// pcmType is the Content-Type the API names its pcm answers with.
	pcmType = "audio/pcm"
)

// TTS is the DeepSeek text to speech API (deepseek.tts).
var TTS = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

type codec struct{}

var (
	_ wire.SpeechCodec   = codec{}
	_ wire.SpeechStreams = codec{}
	_ wire.Framings      = codec{}
	_ wire.Patcher       = codec{}
	_ wire.AudioBodies   = codec{}
	_ wire.FieldPaths    = codec{}
)

// Formats are the format values and what each is, in the reference's order.
var Formats = []wire.AudioFormatValue{
	{Value: "wav", Format: neutral.AudioFormat{Container: "wav"}},
	{Value: "pcm", Format: neutral.AudioFormat{Container: "none", Codec: "pcm",
		PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16}, SampleRate: ptr(24000), Channels: ptr(1)}},
}

func ptr[T any](v T) *T { return &v }

// FormatOf is what a format value is (the default where v is empty); ok false for a value the table does
// not list.
func FormatOf(v string) (neutral.AudioFormat, bool) {
	if v == "" {
		v = DefaultFormat
	}
	if x, ok := wire.AudioFormatValueOf(v, Formats); ok {
		return x, true
	}
	return neutral.AudioFormat{}, false
}

func (codec) Name() string            { return Name }
func (codec) RequestIDHeader() string { return "" }

// FieldPaths: format, as the format it describes, and voice_id.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "format", Format: true, Value: wire.OutputFormatValue(FormatOf)},
	{Path: "voice.ref.id", Field: "voice_id"},
}

// takes are the request fields the body carries (or the codec handles itself).
var takes = []string{"model", "text", "voice", "output", "stream", "extra"}

// asked is the format a request asks for, as the format field has to describe it (the bitrate has no
// field).
func asked(o neutral.AudioFormat) neutral.AudioFormat {
	o.Bitrate = nil
	return o
}

// pick is the format value for a request's output: "" where it asks for none (or none fits).
func pick(o neutral.AudioFormat, m *catalog.Model) (v string, fit wire.AudioFit, ambiguous bool) {
	f := asked(o)
	if f.IsZero() {
		return "", wire.AudioFitExact, false
	}
	x, fit, amb := wire.PickAudioFormat(f, wire.OutputAudioFormats(m, Formats))
	if fit == wire.AudioFitNone {
		return "", fit, false
	}
	return x.Value, fit, amb
}

// CheckRequest states the dialect's rules: the text is required, a voice is chosen by id, the format is
// one the table (or the model's catalog entry) describes; what the body has no field for is not
// representable. The model is noted as not sent.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if r.Model != "" {
		d.Note("model_not_on_wire", "model", "DeepSeek text to speech takes no model id: %s is not sent", r.Model)
	}
	if r.Text == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "text",
			Message: "DeepSeek text to speech requires the text"})
	}
	if v := r.Voice; v != nil && (v.Reference != nil || len(v.Mix) > 0) {
		d.Add(wire.VoiceUnrepresentable("voice", true, "DeepSeek text to speech takes a voice by id only"))
	}
	if r.Stream != neutral.FramingNone && r.Stream != neutral.FramingRaw {
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactChangesRepresentation,
			"DeepSeek text to speech answers with the audio's bytes only, never events"))
	}
	if r.Output.Bitrate != nil {
		d.Add(wire.OutputFormatUnrepresentable("output.bitrate", "DeepSeek text to speech has no bitrate"))
	}
	switch v, fit, amb := pick(r.Output, opt.Model); {
	case fit == wire.AudioFitNone:
		d.Add(wire.OutputFormatUnrepresentable("output", "no format value of DeepSeek text to speech is the format asked for"))
	case fit == wire.AudioFitPartial:
		d.Note("output_format_partial", "output", "format %s may be the format asked for: its description leaves open a part the request states", v)
	case amb && v != "":
		d.Note("output_format_ambiguous", "output", "several format values fit the format asked for; %s is sent", v)
	}
	wire.UnsentFields(d, "DeepSeek text to speech", r, takes)
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

// EncodeRequest renders the request: text, voice_id, format, then the Extra members (filter_markdown).
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	b.Set("text", r.Text)
	if r.Voice != nil && r.Voice.Ref != nil {
		b.Set("voice_id", r.Voice.Ref.ID)
	}
	if v, _, _ := pick(r.Output, opt.Model); v != "" {
		b.Set("format", v)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, nil
}

// parse reads a JSON object, refusing a member named twice.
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

// DecodeRequest reads a request; a format value the table does not list stays in Extra.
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
	if raw, ok := o["format"]; ok {
		var f string
		if s, isStr := jsonscan.String(raw); isStr {
			f = s
		}
		if x, ok := wire.AudioFormatValueOf(f, Formats); ok && f != "" {
			delete(o, "format")
			r.Output = x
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

// headerFormat is what a response's Content-Type says of the audio: audio/pcm is the pcm entry, as the
// reference names it.
func headerFormat(h http.Header) neutral.AudioFormat {
	if mt, _, err := mime.ParseMediaType(h.Get(wire.HeaderContentType)); err == nil && mt == pcmType {
		f, _ := FormatOf("pcm")
		return f
	}
	return wire.AudioFormatOf(h)
}

// startFormat is an answer's format: the Content-Type's, filled with the asked format through the table
// (the default where the request names none).
func startFormat(sc wire.StreamContext) neutral.AudioFormat {
	f := headerFormat(sc.Header)
	if req, ok := sc.Request.(*neutral.SpeechRequest); ok && req != nil {
		v, _, _ := pick(req.Output, sc.Model)
		if x, ok := wire.AudioFormatValueOf(orDefault(v), wire.OutputAudioFormats(sc.Model, Formats)); ok {
			f = f.Fill(x)
		}
	}
	return f
}

func orDefault(v string) string {
	if v == "" {
		return DefaultFormat
	}
	return v
}

// contentType is the Content-Type of audio in a format: its registered media type, audio/pcm for the
// documented pcm, else "".
func contentType(f neutral.AudioFormat) string {
	if t := wire.AudioMediaType(f); t != "" {
		return t
	}
	if pcm, _ := FormatOf("pcm"); wire.FitAudioFormat(pcm, f) == wire.AudioFitExact {
		return pcmType
	}
	return ""
}

// EncodeResponse writes the audio as the body, typed by its format; what the body cannot carry (usage,
// timings, a link, Extra) is reported.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	ct := contentType(r.Format)
	if ct == "" {
		ct = r.Audio.MIMEType
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	w := &wire.Response{Status: http.StatusOK, Headers: http.Header{wire.HeaderContentType: {ct}}, Body: r.Audio.Data}
	wire.Unread(Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

// DecodeResponse reads a whole answer: the body is the audio, its format what the Content-Type says.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return &neutral.SpeechResponse{Audio: neutral.Media{MIMEType: w.Headers.Get(wire.HeaderContentType), Data: w.Body},
		Format: headerFormat(w.Headers), Origin: Name}, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return apierror.DecodeResponse(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	status, b := apierror.Encode(Name, e)
	return wire.JSONError(status, b)
}

// ---------------------------------------------------------------- streams

// Framings: raw audio only.
func (codec) Framings() []neutral.StreamFraming { return []neutral.StreamFraming{neutral.FramingRaw} }

// StreamContentType is the media type of the raw audio ("" where none names it).
func (codec) StreamContentType(d wire.StreamDescriptor) string {
	if d.Format == nil {
		return ""
	}
	return contentType(*d.Format)
}

// NewEventDecoder reads the raw audio: the start event (the format), an audio event per piece read, the
// end at the end of input.
func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.SpeechEvent] {
	return &decoder{r: rawbytes.NewReader(r, sc.Buffers()), start: startFormat(sc)}
}

type decoder struct {
	r       *rawbytes.Reader
	start   neutral.AudioFormat
	started bool
	ended   bool
	raw     wire.RawEvent
}

func (d *decoder) Next() (neutral.SpeechEvent, error) {
	d.raw = wire.RawEvent{}
	if !d.started {
		d.started = true
		f := d.start
		return neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &f}, nil
	}
	if d.ended {
		return neutral.SpeechEvent{}, io.EOF
	}
	ev, err := d.r.Next()
	if err == io.EOF {
		d.ended = true
		return neutral.SpeechEvent{Type: neutral.SpeechEnd}, nil
	}
	if err != nil {
		return neutral.SpeechEvent{}, err
	}
	d.raw = ev
	return neutral.SpeechEvent{Type: neutral.SpeechAudio, Audio: ev.Data}, nil
}

func (d *decoder) Raw() wire.RawEvent { return d.raw }
func (d *decoder) Close()             { d.r.Close() }

// NewEventEncoder writes the audio's bytes as they come; what raw bytes cannot carry is a loss.
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.SpeechEvent] {
	return &encoder{w: w, opt: opt, d: d}
}

type encoder struct {
	w   io.Writer
	opt wire.ResponseOptions
	d   wire.StreamDescriptor
}

func (e *encoder) Write(ev neutral.SpeechEvent) error {
	switch ev.Type {
	case neutral.SpeechStart:
		return speechwire.CheckStart(e.d, &ev)
	case neutral.SpeechAudio:
		_, err := e.w.Write(ev.Audio)
		return err
	case neutral.SpeechTiming:
		return speechwire.Lose(e.opt, "speech_timing", "words", "raw audio carries no timings")
	case neutral.SpeechUsage:
		return speechwire.Lose(e.opt, "usage_field", "usage", "raw audio carries no usage")
	case neutral.SpeechEnd:
		if ev.Usage != nil || ev.Response != nil && ev.Response.Usage != nil {
			return speechwire.Lose(e.opt, "usage_field", "usage", "raw audio carries no usage")
		}
	case neutral.SpeechError:
		return speechwire.Lose(e.opt, "stream_error", "error", "raw audio carries no error")
	}
	return nil
}

func (e *encoder) Close() error { return nil }

// ---------------------------------------------------------------- whole answers as they arrive

// NewAudioBodyReader reads an answer's audio: the body is the audio.
func (codec) NewAudioBodyReader(r io.Reader, sc wire.StreamContext, limits wire.BodyLimits) wire.AudioBodyReader {
	return &audioBody{r: r, f: startFormat(sc)}
}

type audioBody struct {
	r io.Reader
	f neutral.AudioFormat
}

func (b *audioBody) Read(p []byte) (int, error)           { return b.r.Read(p) }
func (b *audioBody) Format() (neutral.AudioFormat, error) { return b.f, nil }

// Response passes over the audio not yet read; the answer holds nothing else.
func (b *audioBody) Response() (*neutral.SpeechResponse, error) {
	if _, err := io.Copy(io.Discard, b.r); err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	return &neutral.SpeechResponse{Format: b.f, Origin: Name}, nil
}

// ---------------------------------------------------------------- passthrough

// The answer is raw audio pieces, each content whose bytes are the media; nothing in it names a model or
// carries usage, so a patch changes nothing.

var errNoUsage = errors.New(Name + ": the answer carries no usage to add members to")

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return rawbytes.NewReader(r, buf)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return rawbytes.Writer{W: w} }

func (codec) ScanEvent(ev wire.RawEvent, u *neutral.Usage, sc *wire.Scan) error {
	sc.Content, sc.Complete = true, true
	sc.Media, sc.MediaEncoding = wire.Span{Start: 0, End: len(ev.Data)}, "raw"
	return nil
}

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	if len(add) > 0 {
		return wire.Patched{}, errNoUsage
	}
	return wire.Patched{}, nil
}

func (codec) PatchBody(dst, b []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	if len(add) > 0 {
		return nil, errNoUsage
	}
	return b, nil
}

// ScanBody takes any body: the answer is raw audio, with no shape to tell it by.
func (codec) ScanBody([]byte) (wire.BodyScan, error) { return wire.BodyScan{}, nil }

func (codec) ReportsModel() bool                      { return false }
func (codec) BodyReasoning(body []byte) (bool, error) { return false, nil }
