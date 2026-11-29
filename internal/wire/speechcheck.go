package wire

import (
	"encoding/json"
	"fmt"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/pricing"
)

// CheckSpeech reports what the catalog says of the model (opt.Model, viewed for the dialect) against a
// speech request, as CheckImage does for an image request:
//
//   - value_unsupported (Unsupported, model) for a voice that is neither a built-in voice (audio.voices)
//     nor of the form of the model's custom voices (audio.custom_voices.id_patterns), with set to the
//     model's default voice where audio.default_voice states one; a custom voice in a dialogue where
//     speech.multi_speaker.preset_voices_only says only built-in ones are taken, likewise;
//   - voice_foreign for a custom voice made elsewhere: Unsupported (endpoint scope) where
//     audio.custom_voices.scope is stated and the voice's known provider or site differs from the
//     target's; Undecided (endpoint scope) where its provenance is unknown or the scope unstated; no
//     action either way;
//   - count_over_limit (OverLimit) for more speakers than speech.multi_speaker.max_speakers, no action;
//   - value_unsupported (Unsupported) for an output format no audio.output_formats entry may be (remove,
//     changes_output_format), and for a sample rate, channel count or bitrate the model does not list
//     (remove, then set to the nearest listed value);
//   - value_unsupported (OverLimit) for a speed outside speech.speed (clamp to the bound passed,
//     changes_generation_control; remove);
//   - field_unsupported for timings speech.timestamps does not list (remove, removes_setting), and for
//     request fields the model does not take (instructions: remove, changes_generation_control);
//   - ssml_unsupported (Unsupported) for SSML text where speech.markup does not list ssml, no action;
//   - prompt_too_long (OverLimit) for text over speech.max_input_characters, counted as
//     max_input_counted_as says (billed: by speech.billed_characters, pricing.EstimateRequest's rule; a
//     count the rule leaves open makes no issue), no action;
//   - stream_unsupported (Unsupported) for a framing speech.stream_framings does not list, with set to each
//     listed framing (changes_representation: a gateway can reframe);
//   - value_unsupported for a language speech.languages does not list (remove);
//   - the request_fields and constraints that hold (field_unsupported, field_unavailable,
//     field_out_of_range, field_conflict, field_ignored, fact_unstated, condition_undecided).
//
// The dialect's own rules (a reference recording or a voice mix it has no field for, a format no wire
// value describes, timestamps that need a response format) are the codec's: VoiceUnrepresentable,
// OutputFormatUnrepresentable. Facts the catalog does not state make no issue.
func CheckSpeech(dialectName string, r *neutral.SpeechRequest, opt EncodeOptions, d *Diagnosis) {
	f := newMediaChecker(opt, d, opt.For(dialectName))
	if f == nil || r == nil {
		return
	}
	sent := speechParameters(r)
	a := kindAttrs(opt, f.m, sent, r.Extra, r.Stream != neutral.FramingNone, r.Deferred, []string{"text"}, []string{"audio"})
	f.begin(sent, a)
	Disputes(f.m, r.Model, "", opt, d)
	Access(f.m, a, d)
	m := f.m
	var sp catalog.Speech
	if m.Speech != nil {
		sp = m.Speech.Under(a)
	}
	f.speechVoices(r, &sp)
	if au := m.Audio; au != nil {
		if formatAsked(r.Output) && len(au.OutputFormats) > 0 && !anyFormatFits(au.OutputFormats, r.Output) {
			f.issue(Unsupported, "value_unsupported", "output", "audio.output_formats", []Action{Remove(ImpactChangesOutputFormat, "output")},
				"%s does not write the format asked for (it writes %s)", m.ID, formatWords(au.OutputFormats))
		}
		f.audioSetting("output.sample_rate", "audio.output_sample_rates", "sample rate", au.OutputSampleRates, r.Output.SampleRate)
		f.audioSetting("output.channels", "audio.output_channels", "channel count", au.OutputChannels, r.Output.Channels)
		f.audioSetting("output.bitrate", "audio.output_bitrates", "bitrate", au.OutputBitrates, r.Output.Bitrate)
	}
	if sp.Speed != nil && r.Speed != nil {
		if out, bound := outside(sp.Speed, *r.Speed); out {
			var acts []Action
			if bound != "" {
				acts = append(acts, Set("clamp", ImpactChangesGenerationControl, "speed", rawNumber(bound)))
			}
			acts = append(acts, Remove(ImpactRemovesSetting, "speed"))
			f.overLimit("value_unsupported", "speed", "speech.speed", acts, "speed %s is outside the range %s takes",
				strconv.FormatFloat(*r.Speed, 'f', -1, 64), m.ID)
		}
	}
	if ts := sp.Timestamps; ts != nil {
		for _, x := range r.Timestamps {
			if !contains(ts.Granularities, x) {
				f.issue(Unsupported, "field_unsupported", "timestamps", "speech.timestamps", []Action{Remove(ImpactRemovesSetting, "timestamps")},
					"%s gives no %s timings", m.ID, x)
				break
			}
		}
	}
	if r.SSML && sp.Markup != nil && !contains(sp.Markup, "ssml") {
		f.issue(Unsupported, "ssml_unsupported", "text", "speech.markup", nil, "%s takes no SSML", m.ID)
	}
	f.speechLength(r, &sp)
	if r.Stream != neutral.FramingNone && sp.StreamFramings != nil && !contains(sp.StreamFramings, string(r.Stream)) {
		var acts []Action
		for _, x := range sp.StreamFramings {
			a := Set("set", ImpactChangesRepresentation, "stream", x)
			a.Reason = "a framing " + m.ID + " streams in; a gateway can reframe it into the caller's"
			acts = append(acts, a)
		}
		f.issue(Unsupported, "stream_unsupported", "stream", "speech.stream_framings", acts, "%s does not stream %s", m.ID, r.Stream)
	}
	if r.Language != "" && len(sp.Languages) > 0 && !langTaken(sp.Languages, r.Language) {
		f.unsup("language", "speech.languages", ImpactRemovesSetting, "%s does not speak %s", m.ID, r.Language)
	}
	fs := map[string]mediaField{
		"instructions":    {"instructions", r.Instructions != ""},
		"speed":           {"speed", r.Speed != nil},
		"language":        {"language", r.Language != ""},
		"seed":            {"seed", r.Seed != nil},
		"response_format": {"output", !r.Output.IsZero()},
		"stream":          {"stream", r.Stream != neutral.FramingNone},
		"stream_format":   {"stream", r.Stream != neutral.FramingNone},
		"timestamps":      {"timestamps", len(r.Timestamps) > 0},
		"voice":           {"voice", r.Voice != nil},
		"user":            {"user", r.User != ""},
	}
	impacts := map[string]Impact{"instructions": ImpactChangesGenerationControl, "output": ImpactChangesOutputFormat, "voice": ImpactChangesGenerationControl}
	n := len(d.Issues)
	f.fields(fs, r.Extra)
	f.retune(n, impacts)
	f.pairs(r, fs, impacts)
}

// speechParameters are the parameter values a speech request's fields send, by catalog parameter key.
func speechParameters(r *neutral.SpeechRequest) map[string]string {
	p := map[string]string{"language": r.Language}
	if r.Voice != nil && r.Voice.Ref != nil {
		p["voice"] = r.Voice.Ref.ID
	}
	if r.Speed != nil {
		p["speed"] = strconv.FormatFloat(*r.Speed, 'f', -1, 64)
	}
	if r.Seed != nil {
		p["seed"] = strconv.FormatInt(*r.Seed, 10)
	}
	if r.Output.SampleRate != nil {
		p["sample_rate"] = strconv.Itoa(*r.Output.SampleRate)
	}
	return p
}

func speechAttrs(r *neutral.SpeechRequest, m *catalog.Model, opt EncodeOptions) catalog.Attrs {
	return kindAttrs(opt, m, speechParameters(r), r.Extra, r.Stream != neutral.FramingNone, r.Deferred, []string{"text"}, []string{"audio"})
}

// rawNumber is a catalog number as JSON, exactly as printed.
func rawNumber(s string) json.RawMessage { return json.RawMessage(s) }

// speechVoices checks the voice, a dialogue's voices and a mix's voices.
func (f *mediaChecker) speechVoices(r *neutral.SpeechRequest, sp *catalog.Speech) {
	if v := r.Voice; v != nil {
		if v.Ref != nil {
			f.voiceRef("voice.ref", v.Ref, false)
		}
		for k := range v.Mix {
			f.voiceRef("voice.mix["+strconv.Itoa(k)+"].voice", &v.Mix[k].Voice, false)
		}
	}
	presetOnly := sp.MultiSpeaker != nil && sp.MultiSpeaker.PresetVoicesOnly != nil && *sp.MultiSpeaker.PresetVoicesOnly
	for i := range r.Voices {
		if ref := r.Voices[i].Voice.Ref; ref != nil {
			f.voiceRef("voices["+strconv.Itoa(i)+"].voice.ref", ref, presetOnly)
		}
	}
	if ms := sp.MultiSpeaker; ms != nil && ms.MaxSpeakers != nil {
		n, path := speakers(r.Turns), "turns"
		if len(r.Voices) > n {
			n, path = len(r.Voices), "voices"
		}
		if n > *ms.MaxSpeakers {
			f.overLimit("count_over_limit", path, "speech.multi_speaker.max_speakers", nil, "%d speakers; %s takes at most %d", n, f.m.ID, *ms.MaxSpeakers)
		}
	}
}

// speakers counts a dialogue's distinct speakers, without allocating.
func speakers(turns []neutral.SpeechTurn) int {
	n := 0
	for i, t := range turns {
		seen := false
		for _, u := range turns[:i] {
			if u.Speaker == t.Speaker {
				seen = true
				break
			}
		}
		if !seen {
			n++
		}
	}
	return n
}

// voiceRef checks one voice reference at path. presetOnly: the voice is one of a dialogue, where only
// built-in voices are taken.
func (f *mediaChecker) voiceRef(path string, ref *neutral.VoiceRef, presetOnly bool) {
	au := f.m.Audio
	if au == nil {
		return
	}
	setDefault := func() []Action {
		if au.DefaultVoice == "" {
			return nil
		}
		a := Set("set", ImpactChangesGenerationControl, path, neutral.VoiceRef{ID: au.DefaultVoice})
		a.Reason = f.m.ID + "'s default voice"
		return []Action{a}
	}
	has, listed := au.HasVoice(ref.ID)
	if has {
		return
	}
	isCustom, patterned := au.CustomVoices.IsCustomID(ref.ID)
	custom := ref.Custom || isCustom
	if np := au.NoPresetVoices; np != nil && !custom {
		// the page says the model speaks only voices the caller creates: a voice not known as one is a preset
		is := Issue{Code: "value_unsupported", Kind: Unsupported, Scope: ScopeModel, Path: path, Actions: setDefault(),
			Message: fmt.Sprintf("%s has no preset voices (only created ones): %s is not one of them", f.m.ID, ref.ID),
			Source:  FactSource(f.m, "audio.no_preset_voices", []catalog.Source{np.Source})}
		f.d.Add(Settle(f.m, f.unstated, is))
		return
	}
	switch {
	case patterned && !isCustom && (custom || listed):
		// not a built-in voice, and not of the form of the model's own custom voices
		fact := "audio.custom_voices.id_patterns"
		if !ref.Custom {
			fact = "audio.voices"
		}
		f.issue(Unsupported, "value_unsupported", path, fact, setDefault(), "%s has no voice %s", f.m.ID, ref.ID)
		return
	case !custom:
		return // a voice the catalog does not list, of a form it does not state: unknown
	}
	if presetOnly {
		f.issue(Unsupported, "value_unsupported", path, "speech.multi_speaker.preset_voices_only", setDefault(),
			"%s speaks a dialogue in built-in voices only", f.m.ID)
		return
	}
	f.foreignVoice(path, ref)
}

// foreignVoice reports a custom voice that may belong elsewhere than the target.
func (f *mediaChecker) foreignVoice(path string, ref *neutral.VoiceRef) {
	scope := ""
	if cv := f.m.Audio.CustomVoices; cv != nil {
		scope = cv.Scope
	}
	target := ""
	if f.m.Provider != nil {
		target = f.m.Provider.Key
	}
	site := f.opt.Site
	kind, why := Undecided, ""
	switch {
	case ref.Provider == "" || target == "":
		why = "where it was made is not known"
	case ref.Provider != target:
		why = "it was made on " + ref.Provider
		if scope != "" {
			kind, why = Unsupported, why+", and "+f.m.ID+"'s custom voices are usable only in their "+scope
		}
	case ref.Site != "" && site != "" && ref.Site != site:
		why = "it was made on site " + ref.Site
		if scope == "site" {
			kind, why = Unsupported, why+", and "+f.m.ID+"'s custom voices are usable only on their site"
		}
	case scope == "site" && (ref.Site == "" || site == ""):
		why = "the site it was made on, or the target's, is not known"
	default:
		return // made where the request goes
	}
	if kind == Undecided && scope == "" && why != "where it was made is not known" {
		why += "; where a custom voice can be used is not stated"
	}
	f.d.Add(Issue{Code: "voice_foreign", Kind: kind, Scope: ScopeEndpoint, Path: path,
		Message: "custom voice " + ref.ID + ": " + why, Source: FactSource(f.m, "audio.custom_voices.scope", nil)})
}

// speechLength reports text over speech.max_input_characters, counted as the model counts it.
func (f *mediaChecker) speechLength(r *neutral.SpeechRequest, sp *catalog.Speech) {
	max := sp.MaxInputCharacters
	if max == nil {
		return
	}
	var n int64
	switch sp.MaxInputCountedAs {
	case "billed":
		rule := sp.BilledCharacters
		if rule == nil {
			return
		}
		text := neutral.SpeechRequest{Text: r.Text, SSML: r.SSML, Turns: r.Turns}
		est, err := pricing.EstimateRequest(&text, &catalog.Model{Speech: &catalog.Speech{SpeechLimits: catalog.SpeechLimits{BilledCharacters: rule}}})
		if err != nil || len(est.Missing) > 0 {
			return // a count the rule leaves open: unknown
		}
		for _, q := range est.Quantities {
			if q.Quantity.IsInt() && q.Quantity.Num().IsInt64() {
				n += q.Quantity.Num().Int64()
			}
		}
	case "code_points", "utf16_units", "bytes":
		n = countText(sp.MaxInputCountedAs, r.Text)
		for _, t := range r.Turns {
			n += countText(sp.MaxInputCountedAs, t.Text)
		}
	default:
		return // how the limit counts is unstated
	}
	if n > int64(*max) {
		path := "text"
		if r.Text == "" && len(r.Turns) > 0 {
			path = "turns"
		}
		f.overLimit("prompt_too_long", path, "speech.max_input_characters", nil, "%d characters; %s takes at most %d", n, f.m.ID, *max)
	}
}

// countText counts a text in code points, UTF-16 code units or UTF-8 bytes.
func countText(units, s string) int64 {
	switch units {
	case "bytes":
		return int64(len(s))
	case "utf16_units":
		var n int64
		for _, r := range s {
			if k := utf16.RuneLen(r); k > 0 {
				n += int64(k)
			} else {
				n++
			}
		}
		return n
	}
	return int64(utf8.RuneCountInString(s))
}

// VoiceUnrepresentable is the issue of a dialect that has no field for a voice the request chooses by a
// reference recording or a mix (input_unrepresentable, at path): remove (removes_input) where the dialect
// makes the voice optional (the API then speaks its default voice), no action where it requires one.
func VoiceUnrepresentable(path string, optional bool, format string, a ...any) Issue {
	is := Unrep("input_unrepresentable", path, ImpactRemovesInput, format, a...)
	if !optional {
		is.Actions = nil
	}
	return is
}

// OutputFormatUnrepresentable is the issue of a dialect no wire value of which describes the output format
// asked for (at path): remove (changes_output_format), the API then writes its default format.
func OutputFormatUnrepresentable(path string, format string, a ...any) Issue {
	return Unrep("output_format_unrepresentable", path, ImpactChangesOutputFormat, format, a...)
}
