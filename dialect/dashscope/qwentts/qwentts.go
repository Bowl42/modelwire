// Package qwentts is the codec of Model Studio's Qwen-TTS non-real-time speech synthesis,
// dashscope.qwen_tts: POST api/v1/services/aigc/multimodal-generation/generation (the path of
// dashscope.multimodal_generation, with another body) for qwen3-tts-flash. The answer is whole by default,
// server-sent events with X-DashScope-SSE: enable (Stream FramingEvents). The answer's shapes are
// dsspeech's ("streaming and non-streaming formats are identical"; the stream's chunks carry base64 audio,
// its last chunk the URL with data empty; the usage counts characters, and input_tokens and output_tokens,
// always 0 for Qwen3-TTS-Flash).
//
// Read from https://www.alibabacloud.com/help/en/model-studio/qwen-tts-api (2026-11-20).
//
// The request is {"model", "input": {"text", "voice", "language_type"}}:
//
//   - text (required, at most 600 characters, a catalog fact): Text.
//   - voice (required): Voice.Ref.ID.
//   - language_type, a language name (Chinese, English, German, Italian, Portuguese, Spanish, Japanese,
//     Korean, French, Russian): Language as its code (zh, en, de, it, pt, es, ja, ko, fr, ru); Auto, the
//     default, and any other value stay in Extra.
//
// The page names no other request field: no format, sample rate, speed, seed, instructions, SSML or
// timings, so a request asking any is unrepresentable. Nor a delivery field: a whole answer gives the audio
// by URL only ("in non-streaming mode, [data] is always an empty string"), a stream inline with the URL in
// its last chunk, so Deliver data is unrepresentable unless streamed; data in a stream, or a URL, is noted
// as asked. Not documented: the format of the stream's audio
// (the page's playback example plays 24 kHz 16-bit mono PCM, "adjust according to the audio format
// returned by the API", and the whole audio's URL is a .wav file): the start event states only what the
// catalog model says where its audio.output_formats lists exactly one format, else nothing.
package qwentts

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsspeech"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.qwen_tts"
	Path = "api/v1/services/aigc/multimodal-generation/generation"
)

// QwenTTS is the DashScope Qwen-TTS API (dashscope.qwen_tts).
var QwenTTS = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](theCodec)

type codec struct{ dsspeech.Common }

var theCodec = codec{dsspeech.Common{Dialect: dsspeech.Dialect{Name: Name, Start: startFormat}}}

var (
	_ wire.SpeechCodec   = codec{}
	_ wire.SpeechStreams = codec{}
	_ wire.Patcher       = codec{}
	_ wire.AudioBodies   = codec{}
)

// languages are language_type's values and their codes, in the page's order.
var languages = [...][2]string{{"Chinese", "zh"}, {"English", "en"}, {"German", "de"}, {"Italian", "it"},
	{"Portuguese", "pt"}, {"Spanish", "es"}, {"Japanese", "ja"}, {"Korean", "ko"}, {"French", "fr"}, {"Russian", "ru"}}

func languageType(code string) string {
	for _, l := range languages {
		if l[1] == code {
			return l[0]
		}
	}
	return ""
}

func languageCode(t string) string {
	for _, l := range languages {
		if l[0] == t {
			return l[1]
		}
	}
	return ""
}

// startFormat: the response headers, then the catalog model's one output format, where it lists one.
func startFormat(ctx wire.StreamContext) neutral.AudioFormat {
	f := wire.AudioFormatOf(ctx.Header)
	if m := ctx.Model; m != nil && m.Audio != nil && len(m.Audio.OutputFormats) == 1 {
		f = f.Fill(m.Audio.OutputFormats[0].Describe(nil))
	}
	return f
}

// CheckRequest states the dialect's rules (see the package doc) and, checking, what the catalog says.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name)
	unrep := func(path string, impact wire.Impact, what string) {
		d.Add(wire.Unrep("field_unrepresentable", path, impact, "%s has no field for %s", Name, what))
	}
	if r.Text == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "text", Message: "the text to synthesize is required"})
	}
	if len(r.Turns) > 0 {
		unrep("turns", wire.ImpactRemovesInput, "a dialogue")
	}
	if len(r.Voices) > 0 {
		unrep("voices", wire.ImpactChangesGenerationControl, "speakers' voices")
	}
	switch v := r.Voice; {
	case v == nil || v.Ref == nil && v.Reference == nil && len(v.Mix) == 0:
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "voice", Message: "a voice is required"})
	case v.Reference != nil:
		d.Add(wire.VoiceUnrepresentable("voice.reference", false, "%s takes a voice by id only, no reference recording", Name))
	case len(v.Mix) > 0:
		d.Add(wire.VoiceUnrepresentable("voice.mix", false, "%s takes one voice by id, no mix", Name))
	}
	if r.Language != "" && languageType(r.Language) == "" {
		d.Add(wire.Unrep("value_unrepresentable", "language", wire.ImpactRemovesSetting, "language_type names no language %s", r.Language))
	}
	if !r.Output.IsZero() {
		d.Add(wire.OutputFormatUnrepresentable("output", "%s has no format field", Name))
	}
	if r.SSML {
		unrep("ssml", wire.ImpactChangesRepresentation, "SSML")
	}
	if r.Instructions != "" {
		unrep("instructions", wire.ImpactChangesGenerationControl, "instructions")
	}
	if r.Speed != nil {
		unrep("speed", wire.ImpactChangesGenerationControl, "a speed")
	}
	if len(r.Timestamps) > 0 {
		unrep("timestamps", wire.ImpactRemovesSetting, "timings")
	}
	if r.Seed != nil {
		unrep("seed", wire.ImpactRemovesSetting, "a seed")
	}
	if r.Stream == neutral.FramingRaw || r.Stream == neutral.FramingJSONArray {
		is := wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: Name + " streams server-sent events only"}
		is.Actions = []wire.Action{wire.Set("set", wire.ImpactChangesRepresentation, "stream", neutral.FramingEvents)}
		d.Add(is)
	}
	switch {
	case r.Deliver == neutral.DeliverData && r.Stream == neutral.FramingNone:
		unrep("deliver", wire.ImpactChangesRepresentation, "inline audio in a whole answer (it gives a URL)")
	case r.Deliver == neutral.DeliverData:
		wire.AsAsked(d, "deliver", "a stream carries the audio inline")
	case r.Deliver == neutral.DeliverURL && r.Stream == neutral.FramingNone:
		wire.AsAsked(d, "deliver", "a whole answer gives the audio by URL")
	case r.Deliver == neutral.DeliverURL:
		wire.AsAsked(d, "deliver", "a stream's last chunk gives the whole audio's URL")
	}
	if r.Deferred {
		unrep("deferred", wire.ImpactChangesRepresentation, "a deferred answer")
	}
	if r.User != "" {
		unrep("user", wire.ImpactRemovesMetadata, "an end-user id")
	}
	if d.Checking() {
		wire.CheckSpeech(Name, r, opt, d)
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
	if r.Language != "" {
		t := languageType(r.Language)
		if t == "" {
			return nil, fmt.Errorf("%s: language_type names no language %s", Name, r.Language)
		}
		b.Input.Set("language_type", t)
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
	if raw, ok := e.Input["language_type"]; ok {
		var t string
		if json.Unmarshal(raw, &t) == nil {
			if c := languageCode(t); c != "" {
				r.Language = c
				delete(e.Input, "language_type")
			}
		}
	}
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
