// Package speechsynthesizer is the codec of Model Studio's non-real-time speech synthesis over HTTP,
// dashscope.speech_synthesizer: POST api/v1/services/audio/tts/SpeechSynthesizer, for the CosyVoice
// models (cosyvoice-v3.5-plus, cosyvoice-v3.5-flash, cosyvoice-v3-plus, cosyvoice-v3-flash, cosyvoice-v2)
// and the Qwen-Audio-TTS models (qwen-audio-3.0-tts-flash, qwen-audio-3.1-tts-flash, ...). The answer is
// whole by default, server-sent events with X-DashScope-SSE: enable (the request's Stream FramingEvents;
// the API has no raw framing). The answer's shapes are dsspeech's.
//
// Read from Alibaba Cloud Model Studio's pages (2026-11-20):
//   - https://help.aliyun.com/en/model-studio/qwen-audio-tts-http-api
//   - https://help.aliyun.com/en/model-studio/cosyvoice-tts-http-api
//
// The request is {"model", "input": {...}}; every field is in input:
//
//   - text (required): Text; enable_ssml true: SSML (enable_ssml false stays in Extra, as it came).
//   - voice (required): Voice.Ref.ID (system, cloned or designed voices alike; nothing in the id tells
//     which, so Custom is not set). A reference recording or a mix has no field.
//   - format mp3 (default) | pcm | wav | opus: Output's container and codec, through the table below (the
//     catalog model's audio.output_formats describe a value further where they list it). The pages say no
//     more of a value than its word: pcm is raw PCM samples of a layout the pages do not state, opus is
//     Opus of a container they do not state.
//   - sample_rate (Hz; 22050 default): Output.SampleRate. bit_rate (kbps, 32 default, opus only):
//     Output.Bitrate in bits per second (a bitrate that is not whole kbps has no form).
//   - rate (speech rate, 1.0 default): Speed. seed (0 default): Seed. instruction: Instructions.
//   - word_timestamp_enabled true (stream only): Timestamps ["word"]; the API gives no sentence timings.
//   - language_hints of one code: Language ("the current version processes only the first element");
//     a longer list stays in Extra.
//   - volume, pitch, enable_aigc_tag, aigc_propagator, aigc_propagate_id, hot_fix, enable_markdown_filter
//     and any other member stay in Extra (input), written back in place.
//
// Default formats, for the start event and FieldPaths: an omitted format is mp3 and an omitted sample_rate
// 22050 (both pages); bit_rate 32 kbps applies to opus only. The stream's start event states the asked
// format (the stream does not restate it): the format word's description, the asked sample rate (else
// 22050) and, for opus, the asked bitrate (else 32 kbps); without the request, nothing.
//
// Delivery has no request field: a whole answer carries the audio by URL only (output.audio.url, data
// empty), a stream carries it inline (base64 data in each chunk) and the whole audio's URL in its last
// chunk. A request for inline data (Deliver data) is unrepresentable unless streamed; data in a stream, or
// a URL, is noted as asked.
package speechsynthesizer

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsspeech"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.speech_synthesizer"
	Path = "api/v1/services/audio/tts/SpeechSynthesizer"
)

// SpeechSynthesizer is the DashScope SpeechSynthesizer API (dashscope.speech_synthesizer).
var SpeechSynthesizer = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](theCodec)

type codec struct{ dsspeech.Common }

// theCodec is the codec, with its dialect's stream rules.
var theCodec = codec{dsspeech.Common{Dialect: dsspeech.Dialect{Name: Name, Sentences: true, Start: startFormat}}}

var (
	_ wire.SpeechCodec   = codec{}
	_ wire.SpeechStreams = codec{}
	_ wire.Patcher       = codec{}
	_ wire.FieldPaths    = codec{}
	_ wire.AudioBodies   = codec{}
)

// Formats is the format field's documented values, described by the registry words of the same name.
var Formats = wire.RegistryAudioFormats([2]string{"mp3", "mp3"}, [2]string{"pcm", "pcm"}, [2]string{"wav", "wav"}, [2]string{"opus", "opus"})

// Documented defaults.
const (
	DefaultFormat      = "mp3"
	DefaultSampleRate  = 22050
	DefaultBitrateKbps = 32
)

func formatOf(v string) (neutral.AudioFormat, bool) { return wire.AudioFormatValueOf(v, Formats) }

// FieldPaths are the fields whose defaults the pages state: format (as the format it describes),
// sample_rate, bit_rate (kbps, as bits per second), rate and seed.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "output", Field: "input.format", Format: true, Value: wire.OutputFormatValue(formatOf)},
	{Path: "output.sample_rate", Field: "input.sample_rate", Format: true},
	{Path: "output.bitrate", Field: "input.bit_rate", Format: true, Value: func(v any, _ *catalog.Model) (any, bool) {
		f, ok := v.(float64)
		if !ok {
			return nil, false
		}
		return f * 1000, true
	}},
	{Path: "speed", Field: "input.rate"},
	{Path: "seed", Field: "input.seed"},
}

// startFormat is the asked format, through the table, with the documented defaults (see the package doc).
func startFormat(ctx wire.StreamContext) neutral.AudioFormat {
	f := wire.AudioFormatOf(ctx.Header)
	req, ok := ctx.Request.(*neutral.SpeechRequest)
	if !ok || req == nil {
		return f
	}
	value, ok := pick(req, ctx.Model)
	if !ok {
		return f
	}
	asked, _ := formatOf(value.Value)
	f = f.Fill(value.Format).Fill(asked)
	rate := DefaultSampleRate
	if req.Output.SampleRate != nil {
		rate = *req.Output.SampleRate
	}
	if f.SampleRate == nil {
		f.SampleRate = &rate
	}
	if value.Value == "opus" && f.Bitrate == nil {
		br := DefaultBitrateKbps * 1000
		if req.Output.Bitrate != nil {
			br = *req.Output.Bitrate
		}
		f.Bitrate = &br
	}
	return f
}

// pick is the format value a request asks (the default where it asks none); ok false where none fits.
func pick(r *neutral.SpeechRequest, m *catalog.Model) (wire.AudioFormatValue, bool) {
	want := neutral.AudioFormat{Container: r.Output.Container, Codec: r.Output.Codec, PCM: r.Output.PCM}
	vals := wire.OutputAudioFormats(m, Formats)
	if want.IsZero() {
		if v, ok := r.Extra.Of(Name)["input"]; ok {
			if raw, ok := jsonscan.Find(v, "format"); ok {
				s, _ := jsonscan.String(raw)
				for _, x := range vals {
					if x.Value == s {
						return x, true
					}
				}
				return wire.AudioFormatValue{Value: s}, true
			}
		}
		for _, x := range vals {
			if x.Value == DefaultFormat {
				return x, true
			}
		}
		f, _ := formatOf(DefaultFormat)
		return wire.AudioFormatValue{Value: DefaultFormat, Format: f}, true
	}
	v, fit, _ := wire.PickAudioFormat(want, vals)
	return v, fit == wire.AudioFitExact
}

// CheckRequest states the dialect's rules (see the package doc) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name)
	if r.Text == "" {
		d.Add(required("text", "the text to synthesize is required"))
	}
	if len(r.Turns) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "turns", wire.ImpactRemovesInput, "%s takes one text, no dialogue", Name))
	}
	if len(r.Voices) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "voices", wire.ImpactChangesGenerationControl, "%s takes one voice", Name))
	}
	switch v := r.Voice; {
	case v == nil || v.Ref == nil && v.Reference == nil && len(v.Mix) == 0:
		d.Add(required("voice", "a voice is required"))
	case v.Reference != nil:
		d.Add(wire.VoiceUnrepresentable("voice.reference", false, "%s takes a voice by id only, no reference recording", Name))
	case len(v.Mix) > 0:
		d.Add(wire.VoiceUnrepresentable("voice.mix", false, "%s takes one voice by id, no mix", Name))
	}
	checkOutput(r, opt, d)
	for _, ts := range r.Timestamps {
		if ts != "word" {
			d.Add(wire.Unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting, "%s gives word timings only", Name))
			break
		}
	}
	if len(r.Timestamps) > 0 && r.Stream == neutral.FramingNone {
		d.Add(wire.Unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting, "%s gives word timings in a stream only", Name))
	}
	if r.Stream == neutral.FramingRaw || r.Stream == neutral.FramingJSONArray {
		is := wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " streams server-sent events only"}
		is.Actions = []wire.Action{wire.Set("set", wire.ImpactChangesRepresentation, "stream", neutral.FramingEvents)}
		d.Add(is)
	}
	switch {
	case r.Deliver == neutral.DeliverData && r.Stream == neutral.FramingNone:
		d.Add(wire.Unrep("field_unrepresentable", "deliver", wire.ImpactChangesRepresentation, "a whole answer of %s gives the audio by URL only", Name))
	case r.Deliver == neutral.DeliverData:
		wire.AsAsked(d, "deliver", "a stream carries the audio inline")
	case r.Deliver == neutral.DeliverURL && r.Stream == neutral.FramingNone:
		wire.AsAsked(d, "deliver", "a whole answer gives the audio by URL")
	case r.Deliver == neutral.DeliverURL:
		wire.AsAsked(d, "deliver", "a stream's last chunk gives the whole audio's URL")
	}
	if r.Deferred {
		d.Add(wire.Unrep("field_unrepresentable", "deferred", wire.ImpactChangesRepresentation, "%s answers at once", Name))
	}
	if r.User != "" {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "%s takes no end-user id", Name))
	}
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
	}
}

func required(path, msg string) wire.Issue {
	return wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: path, Message: msg}
}

func checkOutput(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	o := r.Output
	if o.IsZero() {
		return
	}
	value := ""
	if o.Container != "" || o.Codec != "" || o.PCM != nil {
		v, ok := pick(r, opt.Model)
		if !ok {
			d.Add(wire.OutputFormatUnrepresentable("output", "no format value of %s is the format asked for", Name))
		} else {
			value = v.Value
		}
	}
	if o.Channels != nil {
		d.Add(wire.Unrep("field_unrepresentable", "output.channels", wire.ImpactChangesOutputFormat, "%s has no channel field", Name))
	}
	if o.Bitrate != nil {
		switch {
		case *o.Bitrate%1000 != 0:
			d.Add(wire.Unrep("field_unrepresentable", "output.bitrate", wire.ImpactChangesOutputFormat, "bit_rate is in whole kbps"))
		case value != "opus":
			d.Add(wire.Unrep("field_unrepresentable", "output.bitrate", wire.ImpactChangesOutputFormat, "bit_rate is taken only when the format is opus"))
		}
	}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b dsapi.EnvelopeBuilder
	if r.Text != "" {
		b.Input.Set("text", r.Text)
	}
	if r.Voice != nil && r.Voice.Ref != nil {
		b.Input.Set("voice", r.Voice.Ref.ID)
	}
	o := r.Output
	if o.Container != "" || o.Codec != "" || o.PCM != nil {
		v, ok := pick(r, opt.Model)
		if !ok {
			return nil, fmt.Errorf("%s: no format value is the format asked for", Name)
		}
		b.Input.Set("format", v.Value)
	}
	if o.SampleRate != nil {
		b.Input.Set("sample_rate", *o.SampleRate)
	}
	if o.Bitrate != nil {
		b.Input.Set("bit_rate", *o.Bitrate/1000)
	}
	if r.Speed != nil {
		b.Input.Set("rate", dsapi.Number(*r.Speed, "rate", r.Extra, Name))
	}
	if r.SSML {
		b.Input.Set("enable_ssml", true)
	}
	if len(r.Timestamps) > 0 {
		b.Input.Set("word_timestamp_enabled", true)
	}
	if r.Seed != nil {
		b.Input.Set("seed", *r.Seed)
	}
	if r.Language != "" {
		b.Input.Set("language_hints", []string{r.Language})
	}
	if r.Instructions != "" {
		b.Input.Set("instruction", r.Instructions)
	}
	h := wire.JSONHeader()
	if r.Stream != neutral.FramingNone {
		h.Set(dsapi.SSEHeader, dsapi.Enable)
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: h, Body: body.Bytes(b.Bytes(r.Model, r.Extra, Name))}, nil
}

// DecodeRequest reads a request strictly (a member named twice is an error); members the codec does not
// read stay in Extra.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	if err := dsaudio.CheckPath(Name, w.Path, Path); err != nil {
		return nil, err
	}
	if err := dsaudio.CheckDuplicates(Name, w.Body); err != nil {
		return nil, err
	}
	e, err := dsapi.ParseEnvelope(Name, w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.SpeechRequest{Model: e.Model, Text: e.Input.String("text")}
	if id := e.Input.String("voice"); id != "" {
		r.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: id, Origin: Name}}
	}
	if raw, ok := e.Input["format"]; ok {
		s, _ := jsonscan.String(raw)
		if f, ok := formatOf(s); ok {
			delete(e.Input, "format")
			r.Output = f
		}
	}
	var n int
	if ok, err := e.Input.Take("sample_rate", &n); err != nil {
		return nil, fmt.Errorf("%s: sample_rate: %w", Name, err)
	} else if ok {
		r.Output.SampleRate = &n
	}
	var kbps int
	if ok, err := e.Input.Take("bit_rate", &kbps); err != nil {
		return nil, fmt.Errorf("%s: bit_rate: %w", Name, err)
	} else if ok {
		bps := kbps * 1000
		r.Output.Bitrate = &bps
	}
	if v, ok := dsapi.TakeNumber(e.Input, "rate", &r.Extra, Name); ok {
		r.Speed = &v
	}
	if string(e.Input["enable_ssml"]) == "true" {
		delete(e.Input, "enable_ssml")
		r.SSML = true
	}
	if string(e.Input["word_timestamp_enabled"]) == "true" {
		delete(e.Input, "word_timestamp_enabled")
		r.Timestamps = []string{"word"}
	}
	var seed int64
	if ok, err := e.Input.Take("seed", &seed); err != nil {
		return nil, fmt.Errorf("%s: seed: %w", Name, err)
	} else if ok {
		r.Seed = &seed
	}
	if raw, ok := e.Input["language_hints"]; ok {
		var hints []string
		if err := json.Unmarshal(raw, &hints); err == nil && len(hints) == 1 {
			delete(e.Input, "language_hints")
			r.Language = hints[0]
		}
	}
	r.Instructions = e.Input.String("instruction")
	if w.Headers.Get(dsapi.SSEHeader) == dsapi.Enable {
		r.Stream = neutral.FramingEvents
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

// Peek reads the model; the stream is the X-DashScope-SSE header.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	p, err := peek.Body(w.Body, false)
	if err != nil {
		return p, err
	}
	if w.Headers.Get(dsapi.SSEHeader) == dsapi.Enable {
		p.Stream, p.Framing = true, neutral.FramingEvents
	}
	return p, nil
}
