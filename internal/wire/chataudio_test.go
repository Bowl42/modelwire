package wire

import (
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

var chatFormats = []AudioFormatValue{
	{Value: "wav", Format: neutral.AudioFormat{Container: "wav"}},
	{Value: "aac", Format: neutral.AudioFormat{Codec: "aac"}},
	{Value: "opus", Format: neutral.AudioFormat{Codec: "opus"}},
	{Value: "ogg", Format: neutral.AudioFormat{Container: "ogg", Codec: "opus"}},
	{Value: "pcm16", Format: neutral.AudioFormat{Container: "none", Codec: "pcm"}},
}

// A value is picked by how its description fits: exact before partial, the first among equals, none on
// a conflict.
func TestPickAudioFormat(t *testing.T) {
	s16 := &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}
	for _, c := range []struct {
		name      string
		f         neutral.AudioFormat
		value     string
		fit       AudioFit
		ambiguous bool
	}{
		{"exact", neutral.AudioFormat{Container: "wav"}, "wav", AudioFitExact, false},
		{"exact over partial", neutral.AudioFormat{Container: "ogg", Codec: "opus"}, "ogg", AudioFitExact, false},
		{"ambiguous exact", neutral.AudioFormat{Codec: "opus"}, "opus", AudioFitExact, true},
		{"partial: layout unstated", neutral.AudioFormat{Container: "none", Codec: "pcm", PCM: s16}, "pcm16", AudioFitPartial, false},
		{"none", neutral.AudioFormat{Codec: "mp3"}, "", AudioFitNone, false},
		{"nothing asked", neutral.AudioFormat{}, "wav", AudioFitExact, true},
	} {
		v, fit, amb := PickAudioFormat(c.f, chatFormats)
		if v.Value != c.value || fit != c.fit || amb != c.ambiguous {
			t.Errorf("%s: %q %v %v, want %q %v %v", c.name, v.Value, fit, amb, c.value, c.fit, c.ambiguous)
		}
	}
}

// The model's entries come first, filled from the dialect's description of the same value; an entry whose
// value the dialect does not define (mp3 here) is not offered.
func TestOutputAudioFormats(t *testing.T) {
	if got := OutputAudioFormats(nil, chatFormats); len(got) != len(chatFormats) {
		t.Errorf("no model: %v", got)
	}
	m := &catalog.Model{ID: "m", Audio: &catalog.Audio{OutputFormats: []catalog.AudioFormatEntry{
		{Value: "pcm16", SampleRate: ptrTo(24000)}, {Value: "mp3", Format: "mp3"}}}}
	got := OutputAudioFormats(m, chatFormats)
	if len(got) != 1 || got[0].Value != "pcm16" || got[0].Format.Codec != "pcm" || *got[0].Format.SampleRate != 24000 {
		t.Errorf("model formats %+v", got)
	}
	if v, ok := AudioFormatValueOf("aac", chatFormats); !ok || v.Codec != "aac" {
		t.Errorf("value of aac: %+v %v", v, ok)
	}
}

// What a dialect without the fields, and one with them, reports of a chat request's audio output.
func TestCheckChatAudio(t *testing.T) {
	ask := func(s *neutral.ChatSpeech, mods ...string) *neutral.Request {
		return &neutral.Request{Model: "m", OutputModalities: mods, Speech: s}
	}
	ref := &neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy"}}

	// a dialect whose request carries none of it
	d := &Diagnosis{}
	CheckChatAudio(ChatAudio{Title: "X"}, ask(&neutral.ChatSpeech{Voice: ref}, "text"), EncodeOptions{}, d, "x")
	want(t, d, "output_modalities", "field_unrepresentable", Unrepresentable, ScopeDialect, "remove:changes_output_format")
	want(t, d, "speech", "field_unrepresentable", Unrepresentable, ScopeDialect, "remove:changes_output_format")

	rules := ChatAudio{Title: "Y", Modalities: []string{"text", "audio"}, Speech: true, Formats: chatFormats,
		RequireFormat: true, RequireVoice: true}

	// a modality it cannot name: set to the others, or remove
	d = &Diagnosis{}
	CheckChatAudio(rules, ask(&neutral.ChatSpeech{Voice: ref, Format: neutral.AudioFormat{Container: "wav"}}, "text", "image"), EncodeOptions{}, d, "y")
	is := want(t, d, "output_modalities", "value_unrepresentable", Unrepresentable, ScopeDialect, "set:changes_output_format", "remove:changes_output_format")
	if string(is.Actions[0].Edits[0].After) != `["text"]` {
		t.Errorf("set to %s", is.Actions[0].Edits[0].After)
	}
	if len(d.Issues) != 1 {
		t.Errorf("issues %v", codes(d))
	}

	// audio without its format and voice: one issue, a default where the catalog states one (the model's
	// first format the dialect defines: its mp3 is no value of this dialect's)
	d = &Diagnosis{}
	CheckChatAudio(rules, ask(nil, "text", "audio"), EncodeOptions{Model: speechModel()}, d, "y")
	is = want(t, d, "speech", "speech_required", Required, ScopeDialect, "set_default:changes_output_format")
	if got := string(is.Actions[0].Edits[0].After); got != `{"voice":{"ref":{"id":"alloy"}},"format":{"container":"wav"}}` {
		t.Errorf("default speech %s", got)
	}
	d = &Diagnosis{}
	CheckChatAudio(rules, ask(&neutral.ChatSpeech{}, "audio"), EncodeOptions{}, d, "y")
	want(t, d, "speech.voice", "voice_required", Required, ScopeDialect)
	want(t, d, "speech.format", "format_required", Required, ScopeDialect, "set_default:changes_output_format")

	// a recording or a mix, a format no value is, parts no value states, partial and ambiguous fits
	d = &Diagnosis{}
	CheckChatAudio(rules, ask(&neutral.ChatSpeech{Voice: &neutral.Voice{Reference: &neutral.Media{URL: "https://example.com/v.wav"}},
		Format: neutral.AudioFormat{Codec: "mp3"}}, "audio"), EncodeOptions{}, d, "y")
	want(t, d, "speech.voice", "input_unrepresentable", Unrepresentable, ScopeDialect)
	want(t, d, "speech.format", "output_format_unrepresentable", Unrepresentable, ScopeDialect, "remove:changes_output_format")
	d = &Diagnosis{}
	CheckChatAudio(rules, ask(&neutral.ChatSpeech{Voice: ref, Format: neutral.AudioFormat{Codec: "pcm",
		PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}, SampleRate: ptrTo(24000)}}, "audio"), EncodeOptions{}, d, "y")
	want(t, d, "speech.format.sample_rate", "output_format_unrepresentable", Unrepresentable, ScopeDialect, "remove:changes_output_format")
	if len(d.Notes) != 1 || d.Notes[0].Code != "output_format_partial" {
		t.Errorf("notes %+v", d.Notes)
	}
	d = &Diagnosis{}
	CheckChatAudio(rules, ask(&neutral.ChatSpeech{Voice: ref, Format: neutral.AudioFormat{Codec: "opus"}}, "audio"), EncodeOptions{}, d, "y")
	if len(d.Issues) != 0 || len(d.Notes) != 1 || d.Notes[0].Code != "output_format_ambiguous" {
		t.Errorf("ambiguous: %v %+v", codes(d), d.Notes)
	}
	// a rate the dialect carries in a field of its own is no issue
	d = &Diagnosis{}
	sep := rules
	sep.SampleRate = true
	CheckChatAudio(sep, ask(&neutral.ChatSpeech{Voice: ref, Format: neutral.AudioFormat{Container: "wav", SampleRate: ptrTo(16000)}}, "audio"), EncodeOptions{}, d, "y")
	if len(d.Issues) != 0 {
		t.Errorf("separate rate: %v", codes(d))
	}
	// another dialect's speech settings
	d = &Diagnosis{}
	CheckChatAudio(rules, ask(&neutral.ChatSpeech{Voice: ref, Format: neutral.AudioFormat{Container: "wav"},
		Extra: neutral.Extra{"z": {"lang": []byte(`"en"`)}}}, "audio"), EncodeOptions{}, d, "y")
	want(t, d, "speech.extra[z][lang]", "foreign_field", Unrepresentable, ScopeDialect, "remove:removes_metadata")
}

// Checking with a model: the catalog's output modalities, voices, formats and rates.
func TestCheckChatAudioModel(t *testing.T) {
	m := speechModel()
	m.Modalities = &catalog.Modalities{Input: []string{"text"}, Output: []string{"text", "audio"}}
	rules := ChatAudio{Title: "Y", Modalities: []string{"text", "audio", "image"}, Speech: true, Formats: chatFormats, SampleRate: true}
	r := &neutral.Request{Model: "tts", OutputModalities: []string{"audio", "image"}, Speech: &neutral.ChatSpeech{
		Voice:  &neutral.Voice{Ref: &neutral.VoiceRef{ID: "nova"}},
		Format: neutral.AudioFormat{Container: "wav", SampleRate: ptrTo(22050)}}}
	d := &Diagnosis{Check: true}
	CheckChatAudio(rules, r, EncodeOptions{Model: m}, d, "y")
	want(t, d, "output_modalities", "value_unsupported", Unsupported, ScopeModel, "set:changes_output_format", "remove:changes_output_format")
	want(t, d, "speech.voice.ref", "value_unsupported", Unsupported, ScopeModel, "set:changes_generation_control")
	want(t, d, "speech.format", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format")
	want(t, d, "speech.format.sample_rate", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format", "set:changes_output_format")
	// not checking: the dialect's rules only
	d = &Diagnosis{}
	CheckChatAudio(rules, r, EncodeOptions{Model: m}, d, "y")
	if len(d.Issues) != 0 {
		t.Errorf("not checking: %v", codes(d))
	}
}

// The catalog says what a format value is, the dialect's table which values exist: a catalog value the
// table does not hold is never offered to the encoder, and the check notes the disagreement.
func TestOutputAudioFormatsWithinTable(t *testing.T) {
	table := RegistryAudioFormats([2]string{"wav", "wav"}, [2]string{"pcm16", "pcm"})
	m := &catalog.Model{ID: "m", Audio: &catalog.Audio{OutputFormats: []catalog.AudioFormatEntry{
		{Value: "pcm", Format: "pcm"}, {Value: "pcm16", Format: "pcm"}, {Value: "wav", Format: "wav"}}}}
	vals := OutputAudioFormats(m, table)
	if len(vals) != 2 || vals[0].Value != "pcm16" || vals[1].Value != "wav" {
		t.Errorf("%+v", vals)
	}
	if out := CatalogAudioFormatsOutside(m, table); len(out) != 1 || out[0] != "pcm" {
		t.Errorf("%v", out)
	}
	var d Diagnosis
	CheckChatAudio(ChatAudio{Title: "T", Modalities: []string{"text", "audio"}, Speech: true, Formats: table},
		&neutral.Request{OutputModalities: []string{"audio"}, Speech: &neutral.ChatSpeech{Format: neutral.AudioFormat{Container: "wav"}}},
		EncodeOptions{Model: m}, &d)
	found := false
	for _, n := range d.Notes {
		found = found || n.Code == "catalog_format_unknown"
	}
	if !found {
		t.Errorf("no note: %+v", d.Notes)
	}
}
