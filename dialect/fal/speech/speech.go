// Package speech is the codec of fal's Queue API for text-to-speech endpoints, fal.queue_speech, under the
// base URL https://queue.fal.run: POST {endpoint id} submits the endpoint's own input (the model is the
// path, not a body field); GET {job id}/status polls the queue status; GET {job id} reads the result once
// the status is COMPLETED (wire.Results); PUT {job id}/cancel cancels (wire.Cancels). A job id is
// {owner}/{app}/requests/{request_id}, the submit answer's response_url under the base (see
// dialect/fal/internal/queue). Every request is deferred: a submit answers with the queued job
// (SpeechResponse.Job), the result with the endpoint's output. The queue does not stream an endpoint's
// output, so the codec has no stream.
//
// # Request
//
// Every fal endpoint has its own input schema; the codec writes the neutral request in the spellings fal's
// text-to-speech schemas use, read from every endpoint of the category the models API listed on
// 2026-11-20 (https://api.fal.ai/v1/models?category=text-to-speech&expand=openapi-3.0, 41 endpoints):
//
//	text                    text, prompt, script, transcript
//	voice by name           voice, voice_id
//	voice by recording      audio_url, reference_audio_url   (its transcript: reference_text)
//	instructions            style_instructions, voice_instruction
//	language                language, language_code
//	speed                   speed, voice_speed
//	seed                    seed
//
// Where several spellings exist, the catalog model (an offer's parameters, which the fal package reads
// from each endpoint's OpenAPI schema) says which the endpoint takes, the first it names winning (so text
// before prompt: on Qwen 3 TTS, which has both, prompt is a style prompt); a value the decoder read keeps
// its field unless the model's parameters do not name it; without a model the first spelling is written
// (or the field the value was read from). Where the model states parameters and names
// none of a value's spellings, the endpoint takes no such value: CheckRequest reports it. A voice by name
// goes only in a field the schema types as a string (async/tts-pro's voice is an object). A recording is a
// URL, or the bytes as a base64 data URL written lazily (fal's CDN page: file inputs are URLs, "some models
// also accept data URIs"; which ones is not documented). Values are written
// as they are: a language is the endpoint's own word for it (a BCP-47 or ISO 639 code on most endpoints, a
// language name on Qwen's), never translated; "auto" (in any case) is not a language and stays in Extra.
// With a model, a value its parameter's enum or range does not take is the model's issue
// (value_unsupported), since wire.CheckSpeech reads no parameter values.
//
// Not common to the category, so kept in Extra and reported where the neutral request sets them: the
// output format (an enum of the endpoint's own words, such as ElevenLabs' mp3_44100_128, MiniMax's url
// and hex, or xAI's codec object; no fal page gives a table), dialogue turns and speaker voices (Gemini's
// turns and speakers, VibeVoice's script), timestamps (ElevenLabs' boolean), SSML, delivery, user. A voice
// mix has no field anywhere.
//
// # Result
//
// Every output schema the listing's expansion returned has audio, a fal File ({url, content_type,
// file_name, file_size}, "content_type: the mime type of the file"), except two deprecated endpoints
// (fal-ai/maya/batch: audios, a list; fal-ai/maya/stream: no output schema); fal-ai/lux-tts (deprecated)
// and kotoba-technologies/kotoba-tts/v2/tts/ws (a WebSocket endpoint) came with no queue schema. Audio is
// what the codec reads: Audio (URL, or the
// bytes of a data URL; MIMEType from content_type) and Format as far as the media type fixes it
// (wire.AudioFormatOf). The rest of an output is endpoint-specific (MiniMax's duration_ms, HeyGen's and
// VibeVoice's duration, ElevenLabs' timestamps, Qwen's audio.duration, sample_rate, channels and bitrate,
// Zonos' seed, voice-design's custom_voice_id) and stays in Extra. The X-Fal-Billable-Units header counts
// as the billing_units meter (Usage.Units); the body states no usage, so Usage.Raw is nil.
//
// Not documented: a voice's provenance (fal's voice values are the endpoint's own); field defaults common
// to the dialect (each endpoint states its own in its schema, which the catalog's parameters carry), so the
// codec has no wire.FieldPaths.
//
// Sources (read 2026-11-20): https://fal.ai/docs/api-reference/inference-api/index.md and the queue
// operation pages under https://fal.ai/docs/api-reference/inference-api/queue/ ,
// https://fal.ai/docs/documentation/model-apis/fal-cdn.md ,
// https://fal.ai/docs/model-api-reference/audio-api/xai-tts.md ,
// https://fal.ai/models/fal-ai/minimax/speech-2.8-hd/llms.txt ,
// https://fal.ai/models/elevenlabs/tts/eleven-v4/llms.txt , and the endpoints' OpenAPI documents from
// https://api.fal.ai/v1/models?category=text-to-speech&expand=openapi-3.0 .
package speech

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/fal/internal/queue"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const Name = "fal.queue_speech"

// Speech is fal's queue for text-to-speech endpoints (fal.queue_speech).
var Speech = apis.New[neutral.SpeechRequest, neutral.SpeechResponse, neutral.SpeechEvent](codec{})

// codec is the fal.queue_speech codec.
type codec struct{}

var (
	_ wire.SpeechCodec = codec{}
	_ wire.Jobs        = codec{}
	_ wire.Results     = codec{}
	_ wire.Cancels     = codec{}
)

const title = "fal speech endpoints"

func (codec) Name() string { return Name }

// RequestIDHeader: fal names a request's id in x-fal-request-id.
func (codec) RequestIDHeader() string { return "x-fal-request-id" }

// The spellings of each value, commonest first, and the private mark the decoder keeps a value's field
// under.
var (
	textFields         = []string{"text", "prompt", "script", "transcript"}
	voiceFields        = []string{"voice", "voice_id"}
	referenceFields    = []string{"audio_url", "reference_audio_url"}
	referenceText      = []string{"reference_text"}
	instructionsFields = []string{"style_instructions", "voice_instruction"}
	languageFields     = []string{"language", "language_code"}
	speedFields        = []string{"speed", "voice_speed"}
	seedFields         = []string{"seed"}
)

const (
	markText         = "text"
	markVoice        = "voice"
	markReference    = "reference"
	markInstructions = "instructions"
	markLanguage     = "language"
	markSpeed        = "speed"
	// markFile keeps the members of the result's audio file the codec does not map (file_size, ...).
	markFile = "@audio_file"
)

// takes are the request fields the body carries (or the codec checks itself).
var takes = []string{"model", "text", "voice", "instructions", "language", "speed", "seed", "deferred", "extra"}

func pick(r *neutral.SpeechRequest, m *catalog.Model, mark string, fields []string) string {
	return queue.Pick(Name, m, r.Extra, mark, fields...)
}

// CheckRequest states the dialect's rules: the model (the endpoint id) is the path; each value goes in one
// of its spellings the endpoint takes; a voice is a name or a recording; what fal's text-to-speech
// schemas have no common field for is not representable. Checking, it adds what the catalog says of the
// model, and the values the endpoint's parameters do not take.
func (codec) CheckRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	m := opt.Model
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "the model (the endpoint id) is the request path; none given"})
	}
	untaken := func(path string, impact wire.Impact, what string) {
		d.Add(wire.Unrep("field_unrepresentable", path, impact, "%s takes no %s", m.ID, what))
	}
	if r.Text != "" && pick(r, m, markText, textFields) == "" {
		untaken("text", wire.ImpactRemovesInput, "text (text, prompt, script or transcript)")
	}
	if len(r.Turns) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "turns", wire.ImpactRemovesInput,
			"%s have no common field for a dialogue (send the endpoint's own, such as turns or script, in Extra)", title))
	}
	if v := r.Voice; v != nil {
		switch {
		case len(v.Mix) > 0:
			d.Add(wire.VoiceUnrepresentable("voice", true, "%s take no voice mix", title))
		case v.Ref != nil:
			if f := pick(r, m, markVoice, voiceFields); f == "" || !queue.TakesText(m, f) {
				d.Add(wire.VoiceUnrepresentable("voice", true, "%s takes no voice by name", m.ID))
			}
		case v.Reference != nil:
			if pick(r, m, markReference, referenceFields) == "" {
				d.Add(wire.VoiceUnrepresentable("voice", true, "%s takes no voice recording", m.ID))
			} else {
				wire.UnsentMedia(d, func() string { return "voice.reference" }, "a fal audio URL", v.Reference, "data", "url", "mime_type")
			}
		}
		if v.ReferenceText != "" && (v.Reference == nil || pick(r, m, "", referenceText) == "") {
			d.Add(wire.Unrep("field_unrepresentable", "voice.reference_text", wire.ImpactRemovesSetting,
				"the transcript of a recording goes in reference_text, beside a recording the endpoint takes"))
		}
	}
	if r.Instructions != "" && pick(r, m, markInstructions, instructionsFields) == "" {
		untaken("instructions", wire.ImpactChangesGenerationControl, "instructions (style_instructions or voice_instruction)")
	}
	if r.Language != "" && pick(r, m, markLanguage, languageFields) == "" {
		untaken("language", wire.ImpactRemovesSetting, "language (language or language_code)")
	}
	if r.Speed != nil && pick(r, m, markSpeed, speedFields) == "" {
		untaken("speed", wire.ImpactRemovesSetting, "speed (speed or voice_speed)")
	}
	if r.Seed != nil && pick(r, m, "", seedFields) == "" {
		untaken("seed", wire.ImpactRemovesSetting, "seed")
	}
	if !r.Output.IsZero() {
		d.Add(wire.OutputFormatUnrepresentable("output",
			"%s have no common output format field: each names formats in words of its own (send the endpoint's output_format in Extra)", title))
	}
	if r.Stream != neutral.FramingNone {
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactChangesRepresentation,
			"fal's queue answers with the endpoint's whole output; it does not stream"))
	}
	wire.UnsentFields(d, title, r, takes, "turns", "output", "stream")
	if d.Checking() {
		if m != nil {
			checkValues(r, m, d)
		}
		wire.CheckSpeech(Name, r, opt, d)
	}
}

// checkValues reports the values the model's parameters do not take, in the fields they go in.
func checkValues(r *neutral.SpeechRequest, m *catalog.Model, d *wire.Diagnosis) {
	if v := r.Voice; v != nil && v.Ref != nil {
		if f := pick(r, m, markVoice, voiceFields); f != "" {
			queue.CheckValue(d, m, "voice.ref.id", f, v.Ref.ID, wire.ImpactChangesGenerationControl)
		}
	}
	if f := pick(r, m, markLanguage, languageFields); f != "" {
		queue.CheckValue(d, m, "language", f, r.Language, wire.ImpactRemovesSetting)
	}
	if r.Speed != nil {
		if f := pick(r, m, markSpeed, speedFields); f != "" {
			queue.CheckValue(d, m, "speed", f, strconv.FormatFloat(*r.Speed, 'f', -1, 64), wire.ImpactRemovesSetting)
		}
	}
	if r.Seed != nil {
		queue.CheckValue(d, m, "seed", "seed", strconv.FormatInt(*r.Seed, 10), wire.ImpactRemovesSetting)
	}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold): each value in the
// field Pick chooses, a recording given as bytes as a data URL whose base64 is written while the body is
// sent, then the endpoint's own fields kept in Extra.
func (codec) EncodeRequest(r *neutral.SpeechRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the model (the endpoint id) is the request path; none given", Name)
	}
	m := opt.Model
	var b wirejson.Builder
	var ref neutral.Media
	refField := ""
	if v := r.Voice; v != nil && v.Reference != nil {
		if f := pick(r, m, markReference, referenceFields); f != "" {
			ref, refField = *v.Reference, f
			if ref.URL == "" && ref.Data != nil {
				b.Set(f, queue.DataURLPrefix(ref))
			} else {
				b.Set(f, dataurl.Of(ref))
			}
		}
	}
	set := func(mark string, fields []string, v any) {
		if f := pick(r, m, mark, fields); f != "" {
			b.Set(f, v)
		}
	}
	if r.Text != "" {
		set(markText, textFields, r.Text)
	}
	if v := r.Voice; v != nil {
		if v.Ref != nil {
			set(markVoice, voiceFields, v.Ref.ID)
		}
		if v.Reference != nil && v.ReferenceText != "" {
			set("", referenceText, v.ReferenceText)
		}
	}
	if r.Instructions != "" {
		set(markInstructions, instructionsFields, r.Instructions)
	}
	if r.Language != "" {
		set(markLanguage, languageFields, r.Language)
	}
	if r.Speed != nil {
		set(markSpeed, speedFields, *r.Speed)
	}
	if r.Seed != nil {
		set("", seedFields, *r.Seed)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	out := queue.Submit(r.Model, nil)
	out.Body = queue.Lazy(b.Bytes(), refField, ref)
	return out, nil
}

// DecodeRequest reads a submit: the endpoint id from the path, each value from the first of its spellings
// the body holds with a value of its type (the field kept for Pick); the rest, other spellings included,
// stays in Extra. A member named twice is an error. Every queue request answers with a job: Deferred.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.SpeechRequest, error) {
	if !queue.IsSubmit(w) {
		return nil, fmt.Errorf("%s: not a submit request: %s %s", Name, w.Method, w.Path)
	}
	o, err := queue.ParseStrict(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.SpeechRequest{Model: queue.ModelOf(w.Path), Deferred: true}
	str := func(mark string, fields []string, lang bool) string {
		for _, f := range fields {
			if lang {
				if s, ok := jsonscan.String(o[f]); ok && strings.EqualFold(s, "auto") {
					continue // "auto" is not a language: it stays in Extra
				}
			}
			if s, ok := queue.TakeString(o, f); ok {
				if mark != "" {
					queue.Remember(&r.Extra, Name, mark, f)
				}
				return s
			}
		}
		return ""
	}
	r.Text = str(markText, textFields, false)
	if id := str(markVoice, voiceFields, false); id != "" {
		r.Voice = &neutral.Voice{Ref: &neutral.VoiceRef{ID: id, Origin: Name}}
	} else if u := str(markReference, referenceFields, false); u != "" {
		m := dataurl.Parse(u)
		r.Voice = &neutral.Voice{Reference: &m}
		r.Voice.ReferenceText = str("", referenceText, false)
	}
	r.Instructions = str(markInstructions, instructionsFields, false)
	r.Language = str(markLanguage, languageFields, true)
	for _, f := range speedFields {
		if s, ok := queue.TakeFloat(o, f); ok {
			r.Speed = &s
			queue.Remember(&r.Extra, Name, markSpeed, f)
			break
		}
	}
	if n, ok := queue.TakeInt(o, "seed"); ok {
		r.Seed = &n
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// Peek reads the model from the path; a queue request does not stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	if !queue.IsSubmit(w) {
		return wire.Peek{}, fmt.Errorf("%s: not a submit request: %s", Name, w.Path)
	}
	return wire.Peek{Model: queue.ModelOf(w.Path)}, nil
}

func (codec) EncodePoll(id string) *wire.Outbound         { return queue.Poll(id) }
func (codec) DecodePoll(w *wire.Inbound) (string, bool)   { return queue.DecodePoll(w) }
func (codec) EncodeResult(id string) *wire.Outbound       { return queue.Result(id) }
func (codec) DecodeResult(w *wire.Inbound) (string, bool) { return queue.DecodeResult(w) }
func (codec) EncodeCancel(id string) *wire.Outbound       { return queue.Cancel(id) }
func (codec) DecodeCancel(w *wire.Inbound) (string, bool) { return queue.DecodeCancel(w) }
func (codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	return queue.DecodeCancelled(Name, w)
}
func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	return queue.EncodeCancelled(Name, c), nil
}

// DecodeResponse reads a queue status (the submit answer and each poll: Job) or a result (the endpoint's
// output: its audio file; the rest in Extra).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	u := queue.Usage(w)
	r := &neutral.SpeechResponse{Origin: Name, Usage: u}
	queue.StatusCode(w, &r.Extra, Name)
	if queue.IsStatus(o) {
		j := queue.ReadStatus(Name, o, &r.Extra)
		r.Job = &j
		mediawire.Keep(&r.Extra, Name, o.Rest())
		return r, nil
	}
	mediawire.SetMark(&r.Extra, Name, "result", "true")
	if raw, ok := o["audio"]; ok && len(raw) > 0 && raw[0] == '{' {
		delete(o, "audio")
		var x neutral.Extra
		if r.Audio, err = queue.ReadFile(Name, raw, &x); err != nil {
			return nil, fmt.Errorf("%s response: audio: %w", Name, err)
		}
		if fx := x.Of(Name); len(fx) > 0 {
			r.Extra.Set(Name, markFile, mediawire.JSON(fx)) // the file's own members (file_size, ...)
		}
		if r.Audio.MIMEType != "" {
			r.Format = wire.AudioFormatOf(http.Header{wire.HeaderContentType: {r.Audio.MIMEType}})
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// EncodeResponse writes a queue status where the answer is a job without audio, else a result; what of
// it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(c.Name(), r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(r *neutral.SpeechResponse) (*wire.Response, error) {
	var b wirejson.Builder
	hasAudio := r.Audio.URL != "" || r.Audio.Data != nil
	result := hasAudio || (r.Origin == Name && mediawire.Mark(r.Extra, Name, "result") == "true")
	if r.Job != nil && !result {
		queue.WriteStatus(Name, &b, r.Job, r.Origin, r.Extra)
	} else if hasAudio {
		a := r.Audio
		if a.MIMEType == "" && a.Data == nil {
			a.MIMEType = wire.AudioMediaType(r.Format)
		}
		b.Set("audio", queue.WriteFile(Name, a, fileExtra(r.Extra)))
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	w := queue.Respond(b.Bytes(), r.Extra, Name)
	queue.WriteUsage(w, r.Usage)
	return w, nil
}

// fileExtra is the audio file's own members the decoder kept.
func fileExtra(x neutral.Extra) neutral.Extra {
	raw, ok := x.Of(Name)[markFile]
	if !ok {
		return nil
	}
	var fx map[string]json.RawMessage
	if json.Unmarshal(raw, &fx) != nil {
		return nil
	}
	return neutral.Extra{Name: fx}
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return queue.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return queue.EncodeError(Name, e) }

// ReadMeta reads fal's retry hint (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.Retryable = ratelimit.FalNeedsRetry(h)
	return m
}
