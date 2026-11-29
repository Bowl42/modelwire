package wire

import (
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// Chat audio output (Request.OutputModalities, Request.Speech): how a chat codec maps a requested audio
// format to its wire values, and what its CheckRequest reports of the two fields. The rules are the
// same for every chat dialect; each states what its request carries (ChatAudio).

// AudioFormatValue is one value of a dialect's audio format field and the audio it is, as the dialect's
// documentation (or a catalog model's audio.output_formats entry) describes it: a part the description
// leaves empty is unknown.
type AudioFormatValue struct {
	Value  string
	Format neutral.AudioFormat
}

// AudioFit is how a format value's description fits a requested format.
type AudioFit uint8

const (
	// AudioFitNone: a part both state differs.
	AudioFitNone AudioFit = iota
	// AudioFitPartial: no part differs, and the description states some part the request states, but
	// leaves open another (it may be what was asked; no source says so). A description that states none
	// of the parts the request states (a WAV file, for a codec asked for) is no fit.
	AudioFitPartial
	// AudioFitExact: the description states every part the request states, with the same value.
	AudioFitExact
)

// FitAudioFormat says how a description (have) fits a requested format (want).
func FitAudioFormat(want, have neutral.AudioFormat) AudioFit {
	if want.Conflict(have) != "" {
		return AudioFitNone
	}
	open, agree := 0, 0
	for _, p := range [...][2]bool{
		{want.Container != "", have.Container != ""}, {want.Codec != "", have.Codec != ""}, {want.PCM != nil, have.PCM != nil},
		{want.SampleRate != nil, have.SampleRate != nil}, {want.Channels != nil, have.Channels != nil},
		{want.Bitrate != nil, have.Bitrate != nil},
	} {
		switch {
		case p[0] && p[1]:
			agree++
		case p[0]:
			open++
		}
	}
	switch {
	case open == 0:
		return AudioFitExact
	case agree > 0:
		return AudioFitPartial
	}
	return AudioFitNone
}

// PickAudioFormat returns the value whose description fits f best, the first in vals' order among equals
// (exact before partial); ambiguous is true where another value fits as well. fit is AudioFitNone where
// no value fits. A request that states nothing fits every value exactly: the first is returned, ambiguous.
func PickAudioFormat(f neutral.AudioFormat, vals []AudioFormatValue) (v AudioFormatValue, fit AudioFit, ambiguous bool) {
	for _, x := range vals {
		switch g := FitAudioFormat(f, x.Format); {
		case g > fit:
			v, fit, ambiguous = x, g, false
		case g == fit && g != AudioFitNone:
			ambiguous = true
		}
	}
	return v, fit, ambiguous
}

// AudioFormatValueOf returns the description of a wire value in a dialect's table (a decoder's reading of the
// value); false for a value the table does not hold.
func AudioFormatValueOf(value string, table []AudioFormatValue) (neutral.AudioFormat, bool) {
	for _, x := range table {
		if x.Value == value {
			return x.Format, true
		}
	}
	return neutral.AudioFormat{}, false
}

// RegistryAudioFormats is a dialect's documented table of format values, each given as the registry
// audio_formats word that describes it (value, word pairs): the description is the registry's. A word the
// registry does not define leaves the value undescribed (it fits only a request that states nothing).
func RegistryAudioFormats(pairs ...[2]string) []AudioFormatValue {
	reg := catalog.Vocabulary()
	out := make([]AudioFormatValue, len(pairs))
	for i, p := range pairs {
		out[i].Value = p[0]
		if def, ok := reg.AudioFormats[p[1]]; ok {
			out[i].Format = def.Describe()
		}
	}
	return out
}

// OutputAudioFormats are the values an encoder picks a format among: the catalog model's
// audio.output_formats where it lists any, each described by the catalog (a part the catalog leaves open
// taken from the dialect table's description of the same value), else the dialect's table. A value the
// dialect's table (its documented wire enum) does not hold is never offered: the catalog says what a
// value is, the dialect's definition which values exist (CatalogAudioFormatsOutside lists the others,
// which CheckChatAudio reports). A nil table (a dialect whose values are not documented) takes the
// catalog's as they are. m may be nil.
func OutputAudioFormats(m *catalog.Model, table []AudioFormatValue) []AudioFormatValue {
	if m == nil || m.Audio == nil || len(m.Audio.OutputFormats) == 0 {
		return table
	}
	out := make([]AudioFormatValue, 0, len(m.Audio.OutputFormats))
	for _, e := range m.Audio.OutputFormats {
		f := e.Describe(nil)
		t, ok := AudioFormatValueOf(e.Value, table)
		if !ok && table != nil {
			continue
		}
		out = append(out, AudioFormatValue{Value: e.Value, Format: f.Fill(t)})
	}
	if len(out) == 0 {
		return table
	}
	return out
}

// CatalogAudioFormatsOutside lists the values of the model's audio.output_formats that the dialect's
// table (its documented wire enum) does not hold: the catalog and the dialect's definition disagree, and
// such a value is never sent. Nil for a nil table or model.
func CatalogAudioFormatsOutside(m *catalog.Model, table []AudioFormatValue) []string {
	if m == nil || m.Audio == nil || table == nil {
		return nil
	}
	var out []string
	for _, e := range m.Audio.OutputFormats {
		if _, ok := AudioFormatValueOf(e.Value, table); !ok {
			out = append(out, e.Value)
		}
	}
	return out
}

// ChatAudio is what a chat dialect's request carries of audio output, for CheckChatAudio. The zero value
// is a dialect whose request carries none of it.
type ChatAudio struct {
	// Title names the API in messages (Chat Completions, generateContent).
	Title string
	// Modalities are the output modalities its request can name (catalog words); nil: it has no field
	// for them.
	Modalities []string
	// Speech: its request has speech settings at all (a voice, a format, Speech.Extra).
	Speech bool
	// Formats are its documented format values, in the documentation's order; nil: it has no format
	// field.
	Formats []AudioFormatValue
	// SampleRate, Channels and Bitrate: it carries that part of the format in a field of its own (else
	// only a format value whose description states it does).
	SampleRate, Channels, Bitrate bool
	// RequireFormat and RequireVoice: a request asking for audio (OutputModalities holds audio) must
	// state a format and a voice.
	RequireFormat, RequireVoice bool
}

// SeparateParts returns f without the parts the dialect carries in fields of their own: what its format
// value has to describe.
func (c ChatAudio) SeparateParts(f neutral.AudioFormat) neutral.AudioFormat {
	if c.SampleRate {
		f.SampleRate = nil
	}
	if c.Channels {
		f.Channels = nil
	}
	if c.Bitrate {
		f.Bitrate = nil
	}
	return f
}

// CheckChatAudio reports what keeps a chat request's OutputModalities and Speech from being sent to a
// dialect whose request carries what rules says (own: the dialects whose Extra the encoding writes, as
// for Foreign):
//
//   - field_unrepresentable for output modalities on a dialect with no field for them, and for speech
//     settings on one with none (remove);
//   - value_unrepresentable for an output modality the dialect cannot name (set to the ones it can, or
//     remove where none is left);
//   - input_unrepresentable (VoiceUnrepresentable) for a voice given as a recording or a mix;
//   - output_format_unrepresentable for a format no wire value describes (OutputFormatUnrepresentable),
//     and for a sample rate, channel count or bitrate neither a field nor the value carries; a value
//     that fits only in part (its description leaves open a part the request states), or one of several
//     that fit as well, is a note (output_format_partial, output_format_ambiguous): the first in order is
//     sent;
//   - format_required and voice_required (Required) for a request asking for audio without the format or
//     the voice the dialect requires, with set_default to the first format value the model (else the
//     dialect) lists, and to the model's default voice where the catalog states one;
//   - foreign_field for another dialect's speech settings in Extra.
//
// Checking with a model (opt.Model), it reports what the catalog says: value_unsupported for an output
// modality modalities.output does not list, for a voice (as CheckSpeech does) and for a format
// audio.output_formats has no entry for, or a sample rate, channel count or bitrate the model does not
// list.
func CheckChatAudio(rules ChatAudio, r *neutral.Request, opt EncodeOptions, d *Diagnosis, own ...string) {
	if len(r.OutputModalities) == 0 && r.Speech == nil {
		return
	}
	title := rules.Title
	if len(r.OutputModalities) > 0 {
		if rules.Modalities == nil {
			d.Add(Unrep("field_unrepresentable", "output_modalities", ImpactChangesOutputFormat, "a %s request does not name its output modalities", title))
		} else if keep, drop := splitModalities(r.OutputModalities, rules.Modalities); len(drop) > 0 {
			d.Add(Issue{Code: "value_unrepresentable", Kind: Unrepresentable, Scope: ScopeDialect, Path: "output_modalities",
				Message: "a " + title + " request cannot ask for " + strings.Join(drop, ", ") + " output",
				Actions: modalityActions(keep, title+" names")})
		}
	}
	for _, v := range CatalogAudioFormatsOutside(opt.Model, rules.Formats) {
		d.Note("catalog_format_unknown", "speech.format", "%s's catalog entry lists the format value %q, which %s does not define: it is never sent",
			opt.Model.ID, v, title)
	}
	wantsAudio := contains(r.OutputModalities, "audio") && rules.Modalities != nil
	s := r.Speech
	switch {
	case s != nil && !rules.Speech:
		d.Add(Unrep("field_unrepresentable", "speech", ImpactChangesOutputFormat, "a %s request has no speech settings", title))
	case s == nil && wantsAudio && (rules.RequireFormat || rules.RequireVoice):
		is := Issue{Code: "speech_required", Kind: Required, Scope: ScopeDialect, Path: "speech",
			Message: "a " + title + " request asking for audio states its " + requiredParts(rules)}
		def := neutral.ChatSpeech{}
		ok := true
		if rules.RequireFormat {
			def.Format, ok = defaultFormat(opt.Model, rules.Formats)
		}
		if rules.RequireVoice {
			v, has := defaultVoice(opt.Model)
			def.Voice, ok = v, ok && has
		}
		if ok {
			a := Set("set_default", ImpactChangesOutputFormat, "speech", def)
			a.Reason = "the first format and the default voice the catalog (else the API's documentation) lists"
			is.Actions = []Action{a}
		}
		d.Add(is)
	case s != nil:
		checkSpeechSettings(rules, s, wantsAudio, opt, d, own)
	}
	if d.Checking() && opt.Model != nil {
		checkChatAudioModel(r, opt, d, own)
	}
}

// checkSpeechSettings checks Speech on a dialect that has speech settings.
func checkSpeechSettings(rules ChatAudio, s *neutral.ChatSpeech, wantsAudio bool, opt EncodeOptions, d *Diagnosis, own []string) {
	title := rules.Title
	foreignExtra(d, "speech", s.Extra, own)
	v := s.Voice
	if v != nil {
		if v.Reference != nil || len(v.Mix) > 0 {
			d.Add(VoiceUnrepresentable("speech.voice", !rules.RequireVoice, "a %s request names a voice by its id; it takes no recording or mix of voices", title))
		}
		foreignExtra(d, "speech.voice", v.Extra, own)
	}
	if rules.RequireVoice && wantsAudio && (v == nil || v.Ref == nil && v.Reference == nil && len(v.Mix) == 0) {
		is := Issue{Code: "voice_required", Kind: Required, Scope: ScopeDialect, Path: "speech.voice",
			Message: "a " + title + " request asking for audio names a voice"}
		if dv, ok := defaultVoice(opt.Model); ok {
			a := Set("set_default", ImpactChangesGenerationControl, "speech.voice", dv)
			a.Reason = opt.Model.ID + "'s default voice"
			is.Actions = []Action{a}
		}
		d.Add(is)
	}
	f := s.Format
	value := rules.SeparateParts(f)
	switch {
	case rules.Formats == nil:
		if !value.IsZero() {
			d.Add(OutputFormatUnrepresentable("speech.format", "a %s request takes no audio format", title))
			return
		}
	case formatAsked(value):
		got, fit, ambiguous := PickAudioFormat(value, rules.Formats)
		switch {
		case fit == AudioFitNone:
			d.Add(OutputFormatUnrepresentable("speech.format", "no %s audio format is the format asked for", title))
			return
		case fit == AudioFitPartial:
			d.Note("output_format_partial", "speech.format", "%s is sent: its documentation leaves open a part of the format asked for", got.Value)
		case ambiguous:
			d.Note("output_format_ambiguous", "speech.format", "%s is sent, the first of the %s formats the request fits", got.Value, title)
		}
		value = got.Format
	case rules.RequireFormat && wantsAudio:
		is := Issue{Code: "format_required", Kind: Required, Scope: ScopeDialect, Path: "speech.format",
			Message: "a " + title + " request asking for audio states its format"}
		if def, ok := defaultFormat(opt.Model, rules.Formats); ok {
			a := Set("set_default", ImpactChangesOutputFormat, "speech.format", def.Fill(f))
			a.Reason = "the first format the catalog (else the API's documentation) lists"
			is.Actions = []Action{a}
		}
		d.Add(is)
		return
	}
	// the parts the format value does not state need a field of their own
	for _, p := range []struct {
		name  string
		set   bool
		field bool
		in    bool
	}{
		{"sample_rate", f.SampleRate != nil, rules.SampleRate, value.SampleRate != nil},
		{"channels", f.Channels != nil, rules.Channels, value.Channels != nil},
		{"bitrate", f.Bitrate != nil, rules.Bitrate, value.Bitrate != nil},
	} {
		if p.set && !p.field && !p.in {
			d.Add(OutputFormatUnrepresentable("speech.format."+p.name, "a %s request does not state the %s of its audio", title, strings.ReplaceAll(p.name, "_", " ")))
		}
	}
}

// checkChatAudioModel reports what the catalog says of the model against the request's audio output.
func checkChatAudioModel(r *neutral.Request, opt EncodeOptions, d *Diagnosis, own []string) {
	f := newMediaChecker(opt, d, opt.For(own[0]))
	if f == nil {
		return
	}
	m := f.m
	if mo := m.Modalities; mo != nil && mo.Output != nil && len(r.OutputModalities) > 0 {
		if keep, drop := splitModalities(r.OutputModalities, mo.Output); len(drop) > 0 {
			f.issue(Unsupported, "value_unsupported", "output_modalities", "modalities.output", modalityActions(keep, m.ID+" answers in"),
				"%s does not answer in %s", m.ID, strings.Join(drop, ", "))
		}
	}
	s := r.Speech
	if s == nil {
		return
	}
	if v := s.Voice; v != nil && v.Ref != nil {
		f.voiceRef("speech.voice.ref", v.Ref, false)
	}
	au := m.Audio
	if au == nil {
		return
	}
	if formatAsked(s.Format) && len(au.OutputFormats) > 0 && !anyFormatFits(au.OutputFormats, s.Format) {
		f.issue(Unsupported, "value_unsupported", "speech.format", "audio.output_formats", []Action{Remove(ImpactChangesOutputFormat, "speech.format")},
			"%s does not write the format asked for (it writes %s)", m.ID, formatWords(au.OutputFormats))
	}
	f.audioSetting("speech.format.sample_rate", "audio.output_sample_rates", "sample rate", au.OutputSampleRates, s.Format.SampleRate)
	f.audioSetting("speech.format.channels", "audio.output_channels", "channel count", au.OutputChannels, s.Format.Channels)
	f.audioSetting("speech.format.bitrate", "audio.output_bitrates", "bitrate", au.OutputBitrates, s.Format.Bitrate)
}

// splitModalities splits the modalities asked for into those listed and those not.
func splitModalities(asked, listed []string) (keep, drop []string) {
	for _, x := range asked {
		if contains(listed, x) {
			keep = append(keep, x)
		} else {
			drop = append(drop, x)
		}
	}
	return keep, drop
}

// modalityActions are the actions resolving modalities that cannot be asked for: set to the ones that can,
// or remove where none is left.
func modalityActions(keep []string, who string) []Action {
	if len(keep) == 0 {
		return []Action{Remove(ImpactChangesOutputFormat, "output_modalities")}
	}
	a := Set("set", ImpactChangesOutputFormat, "output_modalities", keep)
	a.Reason = "the modalities asked for that " + who
	return []Action{a, Remove(ImpactChangesOutputFormat, "output_modalities")}
}

// requiredParts names what a dialect requires of a request asking for audio.
func requiredParts(rules ChatAudio) string {
	switch {
	case rules.RequireFormat && rules.RequireVoice:
		return "format and voice"
	case rules.RequireFormat:
		return "format"
	}
	return "voice"
}

// defaultFormat is the format of the first value the model (else the dialect) lists.
func defaultFormat(m *catalog.Model, table []AudioFormatValue) (neutral.AudioFormat, bool) {
	vals := OutputAudioFormats(m, table)
	if len(vals) == 0 {
		return neutral.AudioFormat{}, false
	}
	return vals[0].Format, true
}

// defaultVoice is the model's default voice, where the catalog states one.
func defaultVoice(m *catalog.Model) (*neutral.Voice, bool) {
	if m == nil || m.Audio == nil || m.Audio.DefaultVoice == "" {
		return nil, false
	}
	return &neutral.Voice{Ref: &neutral.VoiceRef{ID: m.Audio.DefaultVoice}}, true
}
