// Package transcribe is the codec of the Gemini API's Interactions API read as transcription
// (google.transcribe, a sibling view of google.interactions): POST v1beta/interactions under
// https://generativelanguage.googleapis.com with generation_config.transcription_config, answered by an
// Interaction whose model_output step holds the transcript.
//
// Sources (read 2026-11-20):
//   - https://aistudio.google.com/docs/transcribe.md (the request: model, an input holding the audio,
//     generation_config.transcription_config with language_codes, custom_vocabulary (up to 1,000 terms)
//     and mode; mode is the string "verbatim" or "smart", or an object of type verbatim
//     (timestamp_granularities, diarization_mode) or smart (source_text, up to 64 KiB), verbatim the
//     default; the answer's transcript in steps[0].content[0].text with word_info annotations: text,
//     start_offset, end_offset, speaker)
//   - https://aistudio.google.com/docs/models/gemini-3.5-transcribe.md
//   - https://aistudio.google.com/api-reference/interactions-api/create-interaction.md (the request
//     body, TranscriptionConfig, the Content resource with AudioContent {type: audio, data, uri,
//     mime_type, channels, sample_rate, processing} and its example {"type": "audio", "data":
//     "BASE64_ENCODED_AUDIO", "mime_type": "audio/wav"}, the WordInfo annotation, the Interaction resource
//     and its Usage)
//   - https://aistudio.google.com/docs/api-errors.md (the error body {"error": {"code", "message"}}, the
//     error codes and their statuses)
//
// Audio. The audio is the one item of input: inline bytes as AudioContent's data (base64, written as a
// lazy segment of the body: no encoded copy), a link as AudioContent's uri (a Files API URI reads as
// Media.FileID, any other as Media.URL). The guide's own REST examples write an uploaded file as
// {"type": "file", "file_uri": ...}, an object the reference's Content does not list; it is read too,
// and written again where it was read (a private marker). The design notes (Wave 0.5) said the inline
// object was not shown on any page: the reference's Content resource shows it (AudioContent, with the
// example above), so inline bytes are written in that documented shape. AudioContent's sample_rate and
// channels are TranscriptionRequest.Input's; the audio's format is otherwise its mime_type.
//
// Mapping. language_codes are Languages, custom_vocabulary the Keywords (no weights: a weight is
// field_unrepresentable), mode's verbatim timestamp_granularities the Timestamps (the reference's one
// value: "word"), diarization_mode "speaker" Diarize. Smart mode (the string or the object, with its
// source_text) has no neutral field: it stays in Extra under transcription_config.mode, where the
// catalog's parameter transcription_config.mode reads it; timestamps or diarization with smart mode
// cannot be written (they are members of the verbatim object only) and are field_unrepresentable. The
// model is written as the neutral request names it; a body that names it models/{model} (the guide's
// examples) keeps the prefix by a private marker. stream is read as Stream and refused: not documented:
// how a transcription streams over the Interactions API (the guide sends real-time transcription to the
// Live API). background is not modelled either (not documented for transcription): Deferred is
// field_unrepresentable, and a body's background member stays in Extra.
//
// The answer. Text is the text of the model_output step's text content, Words its word_info annotations
// (start_offset and end_offset are durations such as "0.100s", read as seconds; speaker the label,
// spk_1, ...); an answer of another shape (several steps or contents, other annotations) keeps its steps
// as they came in Extra, with Text the texts of its model_output steps joined in order. No language, no
// duration and no segments are given. Usage is the Interaction's usage: total_input_tokens (with
// total_tool_use_tokens, as the google.interactions codec counts them) InputTokens, total_output_tokens
// and total_thought_tokens OutputTokens, the by-modality lists, each count Reported where present; no
// billed seconds are reported (no Units).
//
// Not documented: streaming and background runs of a transcription (above); RequestIDHeader names no
// header (the pages name none). The design's undocumented inline audio object is documented by the
// reference (above).
package transcribe

import (
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Name is the catalog dialect name.
const Name = "google.transcribe"

// Path is the request's path under https://generativelanguage.googleapis.com.
const Path = "v1beta/interactions"

type codec struct{}

// Transcribe is the Gemini Interactions API as transcription (google.transcribe).
var Transcribe = apis.New[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](codec{})

var (
	_ wire.TranscriptionCodec = codec{}
	_ wire.StrictDecoder      = codec{}
	_ wire.BodyPatcher        = codec{}
)

func (codec) Name() string            { return Name }
func (codec) RequestIDHeader() string { return "" }

// Private markers in Extra[Name]: what a same-dialect round trip writes again.
const (
	markModelPrefix = "@model_prefix" // the model was named models/{model}
	markInputObject = "@input_object" // input was one Content object, not an array
	markFile        = "@file"         // the audio was {"type": "file", "file_uri": ...}
	markAudio       = "@audio"        // the audio content's members the codec does not model (processing, ...)
)

// filesAPI reports whether a URI names a file the Files API stored
// (https://generativelanguage.googleapis.com/v1beta/files/{id}).
func filesAPI(uri string) bool {
	rest, ok := strings.CutPrefix(uri, "https://generativelanguage.googleapis.com/")
	return ok && strings.Contains("/"+rest, "/files/")
}

// ---------------------------------------------------------------- check

// CheckRequest states the dialect's rules: a model and audio are required; what the Interactions
// transcription request has no member for is unrepresentable. With d.Checking(), the catalog's facts
// (wire.CheckTranscription).
func (codec) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	issue := func(kind wire.Kind, code, path, msg string) {
		d.Add(wire.Issue{Code: code, Kind: kind, Scope: wire.ScopeDialect, Path: path, Message: msg})
	}
	unrep := func(code, path string, impact wire.Impact, msg string) {
		d.Add(wire.Unrep(code, path, impact, "%s", msg))
	}
	if r.Model == "" {
		issue(wire.Required, "field_required", "model", "the model is required")
	}
	a := &r.Audio
	switch {
	case len(a.Data) == 0 && a.URL == "" && a.FileID == "":
		issue(wire.Required, "field_required", "audio", "the audio is required: inline bytes or a URI")
	case a.Data != nil && (a.URL != "" || a.FileID != ""):
		issue(wire.Invalid, "media_source_conflict", "audio", "the audio is either inline bytes or a URI, not both")
	case a.Data != nil && a.MIMEType == "":
		issue(wire.Required, "field_required", "audio.mime_type", "inline audio needs its mime_type")
	case a.Data != nil && r.Extra.Of(Name)[markFile] != nil:
		issue(wire.Unrepresentable, "media_source_unrepresentable", "audio", "a file object carries a URI, not inline bytes")
	}
	if a.Title != "" || a.Context != "" || a.Detail != "" || a.Citations {
		unrep("field_unrepresentable", "audio", wire.ImpactRemovesSetting, "the audio content has no title, context, detail or citations")
	}
	if r.Task != "" && r.Task != neutral.TaskTranscribe {
		issue(wire.Unrepresentable, "operation_unrepresentable", "task", "the dialect transcribes; it does not translate")
	}
	if r.Target != "" {
		unrep("field_unrepresentable", "target", wire.ImpactRemovesSetting, "the dialect has no target language")
	}
	if r.Prompt != "" {
		unrep("field_unrepresentable", "prompt", wire.ImpactChangesGenerationControl, "the transcription config has no prompt")
	}
	if r.Temperature != nil {
		unrep("field_unrepresentable", "temperature", wire.ImpactRemovesSetting, "the transcription config has no temperature")
	}
	if r.Speakers != nil {
		unrep("field_unrepresentable", "speakers", wire.ImpactRemovesSetting, "the dialect takes no speaker count or known speakers")
	}
	if r.User != "" {
		unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "the dialect has no user field")
	}
	if r.Format != "" && r.Format != "text" {
		unrep("value_unsupported", "format", wire.ImpactChangesOutputFormat, "the answer is the transcript's text with word annotations")
	}
	f := r.Input
	if f.Container != "" || f.Codec != "" || f.PCM != nil || f.Bitrate != nil {
		unrep("field_unrepresentable", "input", wire.ImpactRemovesSetting, "the audio's format is its mime_type; only its sample_rate and channels are members")
	}
	for i, k := range r.Keywords {
		if k.Weight != nil {
			unrep("field_unrepresentable", "keywords["+strconv.Itoa(i)+"].weight", wire.ImpactChangesGenerationControl, "custom_vocabulary terms have no weights")
		}
	}
	for i, t := range r.Timestamps {
		if t != "word" {
			unrep("value_unsupported", "timestamps["+strconv.Itoa(i)+"]", wire.ImpactRemovesSetting, "timestamp_granularities takes word only")
		}
	}
	if (len(r.Timestamps) > 0 || r.Diarize != nil && *r.Diarize) && smartMode(r.Extra) {
		unrep("field_unrepresentable", "timestamps", wire.ImpactRemovesSetting,
			"smart mode takes no timestamp_granularities or diarization_mode (members of the verbatim mode only)")
	}
	if r.Diarize != nil && !*r.Diarize {
		unrep("field_unrepresentable", "diarize", wire.ImpactRemovesSetting,
			"diarization_mode has no value that turns diarization off; left out, the API's own default applies")
	}
	if r.Stream != neutral.FramingNone {
		issue(wire.Unrepresentable, "stream_unsupported", "stream", "not documented: how a transcription streams over the Interactions API")
	}
	if r.Deferred {
		unrep("field_unrepresentable", "deferred", wire.ImpactChangesRepresentation, "not documented: a background run of a transcription")
	}
	wire.ForeignExtra(d, "", r.Extra, Name, opt.Dialect)
	if d.Checking() {
		wire.CheckTranscription(Name, r, opt, d)
	}
}

// smartMode reports whether the request's kept transcription_config.mode is smart (the string, or an
// object of type smart).
func smartMode(x neutral.Extra) bool {
	tc := x.Of(Name)["transcription_config"]
	if len(tc) == 0 {
		return false
	}
	m, _, err := keptMode(tc)
	return err == nil && m == "smart"
}
