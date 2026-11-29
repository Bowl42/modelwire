// Package transcriptions is the codec of the OpenAI audio transcription and translation APIs:
// openai.audio_transcriptions (POST audio/transcriptions) and openai.audio_translations (POST
// audio/translations, into English), relative to https://api.openai.com/v1, with the variations Zhipu and
// OpenRouter state for the same wire. Sources, read 2026-11-20:
//
//   - https://developers.openai.com/api/reference/resources/audio/subresources/transcriptions/methods/create
//     (the multipart fields: file, model, chunking_strategy, include[], keywords[], known_speaker_names[] and
//     known_speaker_references[] (data URLs, ≤4), language, languages[], prompt, response_format json|text|
//     srt|verbose_json|vtt|diarized_json, default json, stream, temperature, timestamp_granularities[]
//     word|segment, default segment, which need verbose_json; the answers: json {text, languages, logprobs,
//     usage}, diarized_json {task, duration, text, segments, usage}, verbose_json {task, language,
//     duration, text, segments, words, usage}; usage is {type: tokens, input_tokens, output_tokens,
//     total_tokens, input_token_details} or {type: duration, seconds}; the examples, kept as fixtures);
//   - https://developers.openai.com/api/reference/resources/audio/subresources/transcriptions/streaming-events
//     (transcript.text.delta {delta, logprobs, segment_id}, transcript.text.segment {id, start, end, speaker,
//     text}, transcript.text.done {text, languages, logprobs, usage of the tokens kind});
//   - https://developers.openai.com/api/reference/resources/audio/subresources/translations/methods/create
//     (file, model, prompt, response_format json|text|srt|verbose_json|vtt, default json, temperature;
//     whisper-1 only);
//   - https://developers.openai.com/api/docs/guides/speech-to-text (streaming: deltas, then the done
//     event);
//   - https://docs.bigmodel.cn/api-reference/模型-api/语音转文本 and
//     https://docs.z.ai/api-reference/audio/audio-transcriptions (Zhipu, glm-asr-2512: file_base64,
//     hotwords, request_id, user_id; the answer {id, created, request_id, model, text}; stream events
//     {id, created, model, type, delta}, the stream ending with data: [DONE]);
//   - https://openrouter.ai/openapi.json, POST /audio/transcriptions (multipart with source_url, keyterms[],
//     diarize, session_id, trace, user; or JSON with input_audio {data, format} | {url, format}, keyterms,
//     diarize; response_format json|verbose_json; usage {cost (USD), input_tokens, output_tokens, seconds,
//     total_tokens}).
//
// Requests. The audio is the file (its type and base name as given), or Zhipu's file_base64 (Audio.Data,
// decoded), or OpenRouter's source_url (Audio.URL); OpenRouter's JSON form is kept as such (its format word
// kept with the request). Languages is language, or languages[] where it lists several; Keywords is
// keywords[], OpenRouter's keyterms or Zhipu's hotwords, written back under the name it came in (keywords[]
// by default). Format is text, json, srt or vtt; verbose_json and diarized_json are Format json, the
// former with Timestamps (or as decoded), the latter with Diarize (OpenRouter's diarize member is its own
// field). OpenAI's form has no diarization field: Diarize true needs Format json (diarized_json; another
// format, or none, is a field_conflict whose action sets json), Diarize false is what any other
// response_format gives, noted. Known speakers are names and data-URL references. User is OpenRouter's user or Zhipu's user_id.
// The members the codec does not model (include[], chunking_strategy, request_id, session_id, trace,
// provider) stay in Extra: a repeated one as a JSON array. A form field given twice that the dialect does
// not declare repeatable is an error, as a JSON member named twice is. Zhipu's hotwords are an array on its
// page; how a form carries it is not stated, and the codec reads and writes one part per item, as the
// other list fields go.
//
// Answers. A JSON answer is read whole (text, language or languages, duration as Seconds, segments, words,
// usage; logprobs, task and the members of other APIs in Extra); a text, srt or vtt answer is its body as
// Text (the body does not say which of the three; the request's response_format does). Usage reads the
// tokens kind (InputTokens, OutputTokens, InputByModality from input_token_details) and the seconds of the
// duration kind or OpenRouter's usage into Units["audio_in_duration"], exact from the number literal; an
// OpenRouter cost is Usage.Cost in USD. A count, seconds, cost or the answer's duration written as none
// (not a number, a negative one) is left out (Seconds nil) and named in Usage.Unread, kept as it came.
//
// Streams (transcriptions only; the translations reference has no stream). The text channel is the source
// (TextFromText): deltas append, transcript.text.segment events are segment annotations, each final; the
// done event states the whole text (where it carries one: Zhipu's documents only type and delta) and the
// usage. The start event is made before the first wire event, with the model the first event names
// (Zhipu) else the request's. A [DONE] line (Zhipu) ends the stream like the done event. The encoder writes
// data lines without an event name, as the reference's example does, never [DONE]; logprobs are not
// carried; an error event has no form on the page (the loss stream_error). Only the openai-python SDK
// states the stream's events beyond the page: nothing of it is used.
package transcriptions

import (
	"strconv"

	"github.com/Bowl42/modelwire/catalog"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The dialects' names and request paths, relative to https://api.openai.com/v1.
const (
	Name            = "openai.audio_transcriptions"
	TranslationName = "openai.audio_translations"
	Path            = "audio/transcriptions"
	TranslationPath = "audio/translations"
)

// Transcriptions is the OpenAI transcription API (openai.audio_transcriptions).
var Transcriptions = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](transcriber{})

// Translations is the OpenAI translation API (openai.audio_translations): transcripts in English.
var Translations = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{translate: true})

// codec is one of the two endpoints: transcriptions, or translations when translate. It is the
// translations codec as it is; transcriber adds the stream transcriptions have.
type codec struct{ translate bool }

// transcriber is the transcriptions codec: codec with the stream.
type transcriber struct{ codec }

var (
	_ wire.TranscriptionCodec   = codec{}
	_ wire.BodyPatcher          = codec{}
	_ wire.FieldPaths           = codec{}
	_ wire.TranscriptionCodec   = transcriber{}
	_ wire.TranscriptionStreams = transcriber{}
	_ wire.Patcher              = transcriber{}
)

func (c codec) Name() string {
	if c.translate {
		return TranslationName
	}
	return Name
}

func (c codec) path() string {
	if c.translate {
		return TranslationPath
	}
	return Path
}

func (codec) RequestIDHeader() string { return "x-request-id" }

// Form field names.
const (
	fieldTimestamps = "timestamp_granularities[]"
	fieldInclude    = "include[]"
	fieldNames      = "known_speaker_names[]"
	fieldRefs       = "known_speaker_references[]"
	fieldKeywords   = "keywords[]"
	fieldLanguages  = "languages[]"
	fieldKeyterms   = "keyterms[]"
	fieldKeytermsOR = "keyterms"
	fieldHotwords   = "hotwords"
)

// transcribeForm are the rules a transcription form is read with: the list fields repeat (OpenAI's, then
// OpenRouter's keyterms[] and keyterms, then Zhipu's hotwords); every other field is given once.
var transcribeForm = form.Options{Repeatable: []string{fieldTimestamps, fieldInclude, fieldNames, fieldRefs, fieldKeywords, fieldLanguages,
	fieldKeyterms, fieldKeytermsOR, fieldHotwords}}

// translateForm: the translation form has no list field.
var translateForm = form.Options{}

func (c codec) formOptions() form.Options {
	if c.translate {
		return translateForm
	}
	return transcribeForm
}

// FieldPaths are the request fields whose defaults the references state: response_format (json) as the
// neutral format word it is (verbose_json and diarized_json have none: they are json with what else the
// request asks), and temperature (0).
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "format", Field: "response_format", Format: true, Value: func(v any, _ *catalog.Model) (any, bool) {
		switch v {
		case "text", "json", "srt", "vtt":
			return v, true
		}
		return nil, false
	}},
	{Path: "temperature", Field: "temperature"},
}

// ---------------------------------------------------------------- checks

// CheckRequest states the dialect's rules: the task its endpoint does (else operation_unrepresentable),
// the audio inline (or, on transcriptions, by URL), the fields the endpoint has (translations: prompt,
// format, temperature), formats and timings the wire carries, and keyword weights, a speaker count and a
// target language it has no field for. With d.Check, also what the catalog says (wire.CheckTranscription).
func (c codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	name := c.Name()
	wire.ForeignExtra(d, "", r.Extra, name, opt.Dialect)
	switch {
	case c.translate && r.Task != neutral.TaskTranslate:
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "task",
			Message: "audio/translations translates into English; transcripts are openai.audio_transcriptions"})
	case !c.translate && r.Task == neutral.TaskTranslate:
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "task",
			Message: "audio/transcriptions transcribes; translations are openai.audio_translations"})
	}
	jsonForm := !c.translate && mark(r.Extra, Name, "form") == "json"
	if r.Target != "" {
		unrep(d, "target", wire.ImpactRemovesSetting, "the API names no target language (translations are into English)")
	}
	if !r.Input.IsZero() {
		unrep(d, "input", wire.ImpactRemovesSetting, "the API reads the audio's format from the file")
	}
	switch a := &r.Audio; {
	case a.FileID != "":
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio",
			Message: "the audio is uploaded (or given by URL), not by file id"})
	case a.Data == nil && a.URL == "":
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "audio", Message: "the audio is required"})
	case a.Data == nil && c.translate:
		d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "audio",
			Message: "audio/translations takes an uploaded file, not a URL"})
	}
	wire.UnsentMediaAt(d, func() string { return "audio" }, "the audio", &r.Audio, "data", "url", "mime_type", "filename")
	if c.translate {
		for _, f := range [...]struct {
			set  bool
			path string
		}{{len(r.Languages) > 0, "languages"}, {len(r.Keywords) > 0, "keywords"}, {len(r.Timestamps) > 0, "timestamps"},
			{r.Diarize != nil, "diarize"}, {r.Speakers != nil, "speakers"}, {r.User != "", "user"}} {
			if f.set {
				unrep(d, f.path, wire.ImpactRemovesSetting, "audio/translations has no field for it")
			}
		}
	} else {
		c.checkTranscription(r, jsonForm, d)
	}
	switch r.Format {
	case "", "text", "json", "srt", "vtt":
	default:
		d.Add(wire.Issue{Code: "value_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "format",
			Message: "the response formats are text, json, srt and vtt (and the API's own, in Extra)",
			Actions: []wire.Action{wire.Remove(wire.ImpactChangesOutputFormat, "format")}})
	}
	switch {
	case r.Stream == neutral.FramingNone:
	case r.Stream != neutral.FramingEvents || c.translate || jsonForm:
		d.Add(wire.Issue{Code: "stream_unsupported", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "stream",
			Message: name + " streams server-sent events of a multipart transcription request only",
			Actions: []wire.Action{wire.Remove(wire.ImpactChangesRepresentation, "stream")}})
	}
	if r.Deferred {
		unrep(d, "deferred", wire.ImpactRemovesSetting, "the API answers at once")
	}
	if d.Checking() {
		wire.CheckTranscription(name, r, opt, d)
	}
}

// checkTranscription checks the fields only transcriptions has.
func (c codec) checkTranscription(r *neutral.TranscriptionRequest, jsonForm bool, d *wire.Diagnosis) {
	if jsonForm && len(r.Languages) > 1 {
		unrep(d, "languages", wire.ImpactChangesGenerationControl, "the JSON form names one language")
	}
	for i := range r.Keywords {
		if r.Keywords[i].Weight != nil {
			d.Add(wire.Unrep("field_unrepresentable", "keywords["+strconv.Itoa(i)+"].weight", wire.ImpactChangesGenerationControl, "keywords have no weights"))
		}
	}
	diarizeField := mark(r.Extra, Name, "diarize") == "field"
	for i, t := range r.Timestamps {
		if t != "word" && t != "segment" {
			p := "timestamps[" + strconv.Itoa(i) + "]"
			d.Add(wire.Issue{Code: "value_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: p,
				Message: "timestamp granularities are word and segment", Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, p)}})
		}
	}
	if len(r.Timestamps) > 0 && r.Format != "json" {
		d.Add(wire.TimestampsNeedFormat("format", "json", "timestamp granularities come only in verbose_json, a json answer"))
	}
	if r.Diarize != nil && !*r.Diarize && !diarizeField {
		wire.AsAsked(d, "diarize", "the API labels speakers only in diarized_json, which is not asked")
	}
	if r.Diarize != nil && *r.Diarize && !diarizeField {
		if r.Format != "json" {
			// the request has no field for diarization: diarized_json, a json answer, is how it is asked
			a := wire.Set("set", wire.ImpactChangesRepresentation, "format", "json")
			a.Reason = "speaker labels come in diarized_json, a json answer"
			d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "diarize",
				Message: "speaker labels come only in diarized_json", Actions: []wire.Action{a}})
		}
		if len(r.Timestamps) > 0 {
			d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "timestamps",
				Message: "diarized_json carries no timestamp granularities", Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, "timestamps")}})
		}
	}
	if s := r.Speakers; s != nil {
		if s.Count != nil {
			unrep(d, "speakers.count", wire.ImpactRemovesSetting, "the API takes no speaker count")
		}
		if jsonForm && len(s.Known) > 0 {
			unrep(d, "speakers.known", wire.ImpactRemovesSetting, "the JSON form takes no known speakers")
		}
		for i := range s.Known {
			if s.Known[i].Reference.Data == nil {
				d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect,
					Path: "speakers.known[" + strconv.Itoa(i) + "].reference", Message: "a known speaker's reference goes as a data URL: its bytes are required"})
			}
		}
	}
}

// mark is the codec's private marker name in x (mediawire.Mark), without allocating where x holds none.
func mark(x neutral.Extra, dialect, name string) string {
	if len(x) == 0 || len(x[dialect]) == 0 {
		return ""
	}
	return mediawire.Mark(x, dialect, name)
}

// unrep reports a field the dialect has no place for.
func unrep(d *wire.Diagnosis, path string, impact wire.Impact, msg string) {
	d.Add(wire.Unrep("field_unrepresentable", path, impact, "%s", msg))
}

// ---------------------------------------------------------------- errors

func (c codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(c.Name(), w)
}

func (c codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(c.Name(), e))
}
