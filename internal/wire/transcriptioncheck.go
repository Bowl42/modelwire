package wire

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckTranscription reports what the catalog says of the model (opt.Model, viewed for the dialect)
// against a transcription request, as CheckImage does for an image request:
//
//   - operation_unsupported (Unsupported, model) for a task the model's tasks do not list
//     (speech_to_text, speech_translation), no action;
//   - input_unsupported (Unsupported) for a form of carrying the audio audio.input_forms does not list,
//     and for an input format no audio.input_formats entry may be (or a sample rate
//     audio.input_sample_rates does not list), no action;
//   - media_too_large (OverLimit) for audio larger than audio.max_input_sizes (by form) or
//     max_input_size, or max_input_bytes; Undecided where the size is over one reading of a unit the page
//     leaves open (MB: 10^6 or 2^20 bytes) and not the other; no action;
//   - count_over_limit (OverLimit) for more languages than transcription.max_languages (keep_first,
//     changes_generation_control; remove), more keywords than keywords.max_items, more known speakers
//     than diarization.known_speakers.max, more speakers than diarization.max_speakers (no action);
//   - value_unsupported (Unsupported) for a language transcription.languages does not list and a format
//     response_formats does not list (remove);
//   - field_unsupported for timings transcription.timestamps does not list (remove, removes_setting), and
//     request fields the model does not take (the prompt: changes_generation_control);
//   - prompt_too_long (OverLimit) for a prompt over transcription.prompt.max_characters (in code points),
//     no action;
//   - the request_fields and constraints that hold (field_unavailable, field_out_of_range, field_conflict
//     with one remove per side, field_ignored, fact_unstated, condition_undecided).
//
// The dialect's own rules (a task its endpoint does not do, a source form it cannot carry, timestamps that
// need another response format, keyword weights it has no field for) are the codec's:
// TimestampsNeedFormat, Unrep. No check measures the audio's length: the request states none.
func CheckTranscription(dialectName string, r *neutral.TranscriptionRequest, opt EncodeOptions, d *Diagnosis) {
	f := newMediaChecker(opt, d, opt.For(dialectName))
	if f == nil || r == nil {
		return
	}
	sent := transcriptionParameters(r)
	a := kindAttrs(opt, f.m, sent, r.Extra, r.Stream != neutral.FramingNone, r.Deferred, []string{"audio"}, []string{"text"})
	f.begin(sent, a)
	Disputes(f.m, r.Model, "", opt, d)
	Access(f.m, a, d)
	m := f.m
	if len(m.Tasks) > 0 {
		task := "speech_to_text"
		if r.Task == neutral.TaskTranslate {
			task = "speech_translation"
		}
		if !contains(m.Tasks, task) {
			f.issue(Unsupported, "operation_unsupported", "task", "tasks", nil, "%s does not do %s", m.ID, task)
		}
	}
	if au := m.Audio; au != nil {
		f.audioInput(au, r)
	}
	var tr catalog.Transcription
	if m.Transcription != nil {
		tr = m.Transcription.Under(a)
	}
	if tr.MaxLanguages != nil && len(r.Languages) > *tr.MaxLanguages {
		acts := []Action{Remove(ImpactRemovesSetting, "languages")}
		if *tr.MaxLanguages > 0 {
			acts = append([]Action{Set("keep_first", ImpactChangesGenerationControl, "languages", r.Languages[:*tr.MaxLanguages])}, acts...)
		}
		f.overLimit("count_over_limit", "languages", "transcription.max_languages", acts, "%d languages; %s takes at most %d", len(r.Languages), m.ID, *tr.MaxLanguages)
	}
	if len(tr.Languages) > 0 && !f.reported["languages"] {
		for i, l := range r.Languages {
			if !langTaken(tr.Languages, l) {
				p := "languages[" + strconv.Itoa(i) + "]"
				f.issue(Unsupported, "value_unsupported", p, "transcription.languages", []Action{Remove(ImpactRemovesSetting, p)}, "%s does not transcribe %s", m.ID, l)
			}
		}
	}
	if k := tr.Keywords; k != nil && k.MaxItems != nil && len(r.Keywords) > *k.MaxItems {
		f.overLimit("count_over_limit", "keywords", "transcription.keywords.max_items", nil, "%d keywords; %s takes at most %d", len(r.Keywords), m.ID, *k.MaxItems)
	}
	if dz := tr.Diarization; dz != nil && r.Speakers != nil {
		if ks := dz.KnownSpeakers; ks != nil && ks.Max != nil && len(r.Speakers.Known) > *ks.Max {
			f.overLimit("count_over_limit", "speakers.known", "transcription.diarization.known_speakers.max", nil,
				"%d known speakers; %s takes at most %d", len(r.Speakers.Known), m.ID, *ks.Max)
		}
		if dz.MaxSpeakers != nil && r.Speakers.Count != nil && *r.Speakers.Count > *dz.MaxSpeakers {
			f.overLimit("count_over_limit", "speakers.count", "transcription.diarization.max_speakers", nil,
				"%d speakers; %s tells at most %d apart", *r.Speakers.Count, m.ID, *dz.MaxSpeakers)
		}
	}
	if r.Format != "" && len(tr.ResponseFormats) > 0 && !contains(tr.ResponseFormats, r.Format) {
		f.issue(Unsupported, "value_unsupported", "format", "transcription.response_formats", []Action{Remove(ImpactChangesOutputFormat, "format")},
			"%s does not answer in %s (it answers in %s)", m.ID, r.Format, strings.Join(tr.ResponseFormats, ", "))
	}
	if len(tr.Timestamps) > 0 {
		for _, x := range r.Timestamps {
			if !contains(tr.Timestamps, x) {
				f.issue(Unsupported, "field_unsupported", "timestamps", "transcription.timestamps", []Action{Remove(ImpactRemovesSetting, "timestamps")},
					"%s gives no %s timings", m.ID, x)
				break
			}
		}
	}
	if p := tr.Prompt; p != nil && p.MaxCharacters != nil {
		if n := utf8.RuneCountInString(r.Prompt); n > *p.MaxCharacters {
			f.overLimit("prompt_too_long", "prompt", "transcription.prompt.max_characters", nil, "%d characters; %s takes at most %d", n, m.ID, *p.MaxCharacters)
		}
	}
	fs := map[string]mediaField{
		"language":                {"languages", len(r.Languages) > 0},
		"prompt":                  {"prompt", r.Prompt != ""},
		"response_format":         {"format", r.Format != ""},
		"timestamp_granularities": {"timestamps", len(r.Timestamps) > 0},
		"temperature":             {"temperature", r.Temperature != nil},
		"stream":                  {"stream", r.Stream != neutral.FramingNone},
		"diarize":                 {"diarize", r.Diarize != nil},
		"keywords":                {"keywords", len(r.Keywords) > 0},
		"known_speakers":          {"speakers.known", r.Speakers != nil && len(r.Speakers.Known) > 0},
		"user":                    {"user", r.User != ""},
	}
	impacts := map[string]Impact{"prompt": ImpactChangesGenerationControl, "keywords": ImpactChangesGenerationControl, "format": ImpactChangesOutputFormat}
	n := len(d.Issues)
	f.fields(fs, r.Extra)
	f.retune(n, impacts)
	f.pairs(r, fs, impacts)
}

// transcriptionParameters are the parameter values a transcription request's fields send, by catalog
// parameter key.
func transcriptionParameters(r *neutral.TranscriptionRequest) map[string]string {
	p := map[string]string{"response_format": r.Format}
	if len(r.Languages) == 1 {
		p["language"] = r.Languages[0]
	}
	if r.Temperature != nil {
		p["temperature"] = strconv.FormatFloat(*r.Temperature, 'f', -1, 64)
	}
	if r.Input.SampleRate != nil {
		p["sample_rate"] = strconv.Itoa(*r.Input.SampleRate)
	}
	return p
}

func transcriptionAttrs(r *neutral.TranscriptionRequest, m *catalog.Model, opt EncodeOptions) catalog.Attrs {
	return kindAttrs(opt, m, transcriptionParameters(r), r.Extra, r.Stream != neutral.FramingNone, r.Deferred, []string{"audio"}, []string{"text"})
}

// audioInput checks how the audio is carried, its format and its size.
func (f *mediaChecker) audioInput(au *catalog.Audio, r *neutral.TranscriptionRequest) {
	m := f.m
	form := ""
	switch {
	case r.Audio.URL != "":
		form = "url"
	case r.Audio.FileID != "":
		form = "file_id"
	case len(r.Audio.Data) > 0:
		form = "data"
	}
	if form != "" && len(au.InputForms) > 0 {
		taken := contains(au.InputForms, form)
		if form == "data" {
			taken = contains(au.InputForms, "upload") || contains(au.InputForms, "base64")
		}
		if !taken {
			f.issue(Unsupported, "input_unsupported", "audio", "audio.input_forms", nil, "%s does not take audio %s (it takes %s)",
				m.ID, formatText(form), strings.Join(au.InputForms, ", "))
		}
	}
	in := r.Input
	if !formatAsked(in) {
		in.Container = containerOfMIME(r.Audio.MIMEType)
	}
	if formatAsked(in) && len(au.InputFormats) > 0 && !anyFormatFits(au.InputFormats, in) {
		path := "input"
		if !formatAsked(r.Input) {
			path = "audio.mime_type"
		}
		f.issue(Unsupported, "input_unsupported", path, "audio.input_formats", nil, "%s does not read the format of the audio (it reads %s)", m.ID, formatWords(au.InputFormats))
	}
	if sr := r.Input.SampleRate; sr != nil && len(au.InputSampleRates) > 0 && !containsInt(au.InputSampleRates, *sr) {
		f.issue(Unsupported, "input_unsupported", "input.sample_rate", "audio.input_sample_rates", nil, "%s does not read audio at %d Hz (it reads %s)",
			m.ID, *sr, intsText(au.InputSampleRates))
	}
	if n := len(r.Audio.Data); n > 0 {
		f.audioSize(au, n)
	}
}

// audioSize checks n bytes of inline audio against the sizes the model takes inline: by form (upload,
// base64; which of the two the dialect sends is the codec's, so a size over one of them only is
// undecided), else max_input_size, and max_input_bytes.
func (f *mediaChecker) audioSize(au *catalog.Audio, n int) {
	m := f.m
	var sizes, facts []string
	for _, k := range [...]string{"upload", "base64"} {
		if s, ok := au.MaxInputSizes[k]; ok {
			sizes, facts = append(sizes, s), append(facts, "audio.max_input_sizes."+k)
		}
	}
	if len(sizes) == 0 && au.MaxInputSize != "" {
		sizes, facts = []string{au.MaxInputSize}, []string{"audio.max_input_size"}
	}
	overAll, overAny, open, at, over := true, false, false, -1, false
	for i, s := range sizes {
		x, o, ok := tooLarge(n, s)
		if !ok {
			overAll = false
			continue
		}
		overAll = overAll && x
		if x || o {
			overAny, open = true, open || o
			if at < 0 {
				at = i
			}
		}
	}
	switch {
	case len(sizes) > 0 && overAll:
		over = true
		f.overLimit("media_too_large", "audio", facts[at], nil, "%d bytes of audio; %s takes at most %s", n, m.ID, sizes[at])
	case overAny:
		why := "the page does not say whether its unit is a power of ten or of two"
		if !open {
			why = "it depends on whether the dialect uploads the audio or sends it as base64"
		}
		f.d.Add(Issue{Code: "media_too_large", Kind: Undecided, Scope: ScopeModel, Path: "audio",
			Message: "whether " + strconv.Itoa(n) + " bytes of audio are within " + m.ID + "'s limit of " + sizes[at] + " is not known: " + why,
			Source:  FactSource(m, facts[at], nil)})
	}
	if au.MaxInputBytes != nil && n > *au.MaxInputBytes && !over {
		f.overLimit("media_too_large", "audio", "audio.max_input_bytes", nil, "%d bytes of audio; %s takes at most %d", n, m.ID, *au.MaxInputBytes)
	}
}

func formatText(form string) string {
	switch form {
	case "url":
		return "by URL"
	case "file_id":
		return "by file id"
	}
	return "inline"
}

// containerOfMIME is the container a media type names, where it names one without doubt: audio/ogg is
// Ogg whatever its codec. "" for a type that leaves it open.
func containerOfMIME(t string) string {
	t, _, _ = strings.Cut(t, ";")
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "audio/wav", "audio/wave", "audio/x-wav", "audio/vnd.wave":
		return "wav"
	case "audio/mpeg", "audio/mp3":
		return "mpeg_audio"
	case "audio/ogg":
		return "ogg"
	case "audio/webm":
		return "webm"
	case "audio/flac", "audio/x-flac":
		return "flac"
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return "mp4"
	case "audio/aac":
		return "adts"
	case "audio/aiff", "audio/x-aiff":
		return "aiff"
	}
	return ""
}

// TimestampsNeedFormat is the issue of a dialect that gives timings only in one response format (OpenAI's
// timestamp_granularities need verbose_json) against a request asking timings in another (Invalid, at
// formatPath): set the format to value (changes_representation: the same transcript, in the form that
// carries timings).
func TimestampsNeedFormat(formatPath, value string, format string, a ...any) Issue {
	set := Set("set", ImpactChangesRepresentation, formatPath, value)
	set.Reason = "the response format that carries timings"
	return Issue{Code: "timestamps_need_format", Kind: Invalid, Scope: ScopeDialect, Path: formatPath, Message: fmt.Sprintf(format, a...),
		Actions: []Action{set}}
}
