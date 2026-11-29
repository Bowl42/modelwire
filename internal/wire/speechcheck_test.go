package wire

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

func ptrTo[T any](v T) *T { return &v }

// want finds the issue at path with code and checks its kind, scope and actions (keys and impacts, in
// order); it returns the issue.
func want(t *testing.T, d *Diagnosis, path, code string, kind Kind, scope Scope, actions ...string) Issue {
	t.Helper()
	for _, is := range d.Issues {
		if is.Path != path || is.Code != code {
			continue
		}
		if is.Kind != kind || is.Scope != scope {
			t.Errorf("%s %s: kind %v scope %v, want %v %v (%s)", path, code, is.Kind, is.Scope, kind, scope, is.Message)
		}
		var got []string
		for _, a := range is.Actions {
			got = append(got, a.Key+":"+string(a.Impact))
		}
		if strings.Join(got, " ") != strings.Join(actions, " ") {
			t.Errorf("%s %s: actions %v, want %v", path, code, got, actions)
		}
		return is
	}
	t.Errorf("no %s issue at %s; have %v", code, path, codes(d))
	return Issue{}
}

func codes(d *Diagnosis) []string {
	var out []string
	for _, is := range d.Issues {
		out = append(out, is.Code+"@"+is.Path)
	}
	return out
}

func speechModel() *catalog.Model {
	return &catalog.Model{ID: "tts", Dialect: "test.speech", Provider: &catalog.Provider{Key: "p"},
		Audio: &catalog.Audio{
			Voices: []string{"alloy", "ash"}, DefaultVoice: "alloy",
			CustomVoices: &catalog.CustomVoices{IDPatterns: []string{"^voice_"}, Scope: "account"},
			OutputFormats: []catalog.AudioFormatEntry{{Value: "mp3", Format: "mp3"},
				{Value: "pcm", Container: "none", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}}},
			OutputSampleRates: []int{16000, 24000, 48000},
			OutputBitrates:    []int{64000, 128000},
		},
		Speech: &catalog.Speech{SpeechLimits: catalog.SpeechLimits{
			MaxInputCharacters: ptrTo(10), MaxInputCountedAs: "code_points",
			Markup:         []string{"latex"},
			Speed:          &catalog.Range{Min: "0.25", Max: "4.0"},
			MultiSpeaker:   &catalog.MultiSpeaker{MaxSpeakers: ptrTo(2), PresetVoicesOnly: ptrTo(true)},
			Timestamps:     &catalog.SpeechTimestamps{Granularities: []string{"word"}},
			StreamFramings: []string{"events"},
			Languages:      []string{"en", "zh"},
		}},
		RequestFields: map[string]bool{"instructions": false, "seed": false},
	}
}

func checkSpeech(r *neutral.SpeechRequest, m *catalog.Model, opt EncodeOptions) *Diagnosis {
	d := &Diagnosis{Check: true}
	opt.Model = m
	CheckSpeech("test.speech", r, opt, d)
	return d
}

// Every row of the speech table: code, kind, scope, actions and their impacts.
func TestCheckSpeechTable(t *testing.T) {
	m := speechModel()
	speed := 5.0
	r := &neutral.SpeechRequest{
		Text: "hello world, more than ten", SSML: true, Instructions: "calm", Seed: ptrTo(int64(1)),
		Voice:      &neutral.Voice{Ref: &neutral.VoiceRef{ID: "nova"}},
		Voices:     []neutral.SpeakerVoice{{Speaker: "a", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy"}}}, {Speaker: "b", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "voice_1", Custom: true}}}, {Speaker: "c"}},
		Speed:      &speed,
		Output:     neutral.AudioFormat{Container: "ogg", Codec: "opus", SampleRate: ptrTo(22050), Bitrate: ptrTo(96000)},
		Timestamps: []string{"sentence"},
		Stream:     neutral.FramingRaw,
		Language:   "fr-FR",
	}
	d := checkSpeech(r, m, EncodeOptions{})
	is := want(t, d, "voice.ref", "value_unsupported", Unsupported, ScopeModel, "set:changes_generation_control")
	if is.Source.Fact != "audio.voices" || string(is.Actions[0].Edits[0].After) != `{"id":"alloy"}` {
		t.Errorf("voice: %+v", is)
	}
	want(t, d, "voices[1].voice.ref", "value_unsupported", Unsupported, ScopeModel, "set:changes_generation_control")
	want(t, d, "voices", "count_over_limit", OverLimit, ScopeModel)
	want(t, d, "output", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format")
	is = want(t, d, "output.sample_rate", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format", "set:changes_output_format")
	if string(is.Actions[1].Edits[0].After) != "24000" {
		t.Errorf("nearest rate: %s", is.Actions[1].Edits[0].After)
	}
	want(t, d, "output.bitrate", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format", "set:changes_output_format")
	is = want(t, d, "speed", "value_unsupported", OverLimit, ScopeModel, "clamp:changes_generation_control", "remove:removes_setting")
	if string(is.Actions[0].Edits[0].After) != "4.0" {
		t.Errorf("clamp: %s", is.Actions[0].Edits[0].After)
	}
	want(t, d, "timestamps", "field_unsupported", Unsupported, ScopeModel, "remove:removes_setting")
	want(t, d, "instructions", "field_unsupported", Unsupported, ScopeModel, "remove:changes_generation_control")
	want(t, d, "seed", "field_unsupported", Unsupported, ScopeModel, "remove:removes_setting")
	want(t, d, "text", "ssml_unsupported", Unsupported, ScopeModel)
	want(t, d, "text", "prompt_too_long", OverLimit, ScopeModel)
	is = want(t, d, "stream", "stream_unsupported", Unsupported, ScopeModel, "set:changes_representation")
	if string(is.Actions[0].Edits[0].After) != `"events"` {
		t.Errorf("framing: %s", is.Actions[0].Edits[0].After)
	}
	want(t, d, "language", "value_unsupported", Unsupported, ScopeModel, "remove:removes_setting")
	if r.Speed != &speed || r.Voice.Ref.ID != "nova" {
		t.Error("checking changed the request")
	}

	// a request within every fact: no issue
	ok := &neutral.SpeechRequest{Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "ash"}}, Speed: ptrTo(1.0),
		Output: neutral.AudioFormat{Container: "none", Codec: "pcm", SampleRate: ptrTo(24000)}, Stream: neutral.FramingEvents, Language: "en-US"}
	if d := checkSpeech(ok, m, EncodeOptions{}); len(d.Issues) != 0 {
		t.Errorf("within the facts: %v", codes(d))
	}
	// facts the catalog does not state make no issue
	if d := checkSpeech(r, &catalog.Model{ID: "bare"}, EncodeOptions{}); len(d.Issues) != 0 {
		t.Errorf("no facts: %v", codes(d))
	}
}

// A voice of the custom form: foreign when made on another provider (Unsupported where the scope is
// stated, Undecided where not), Undecided where its provenance is unknown, nothing where it is the target's.
func TestCheckSpeechVoiceForeign(t *testing.T) {
	voice := func(ref neutral.VoiceRef) *neutral.SpeechRequest {
		return &neutral.SpeechRequest{Text: "hi", Voice: &neutral.Voice{Ref: &ref}}
	}
	m := speechModel()
	d := checkSpeech(voice(neutral.VoiceRef{ID: "voice_1", Provider: "q"}), m, EncodeOptions{})
	want(t, d, "voice.ref", "voice_foreign", Unsupported, ScopeEndpoint)
	d = checkSpeech(voice(neutral.VoiceRef{ID: "voice_1"}), m, EncodeOptions{})
	want(t, d, "voice.ref", "voice_foreign", Undecided, ScopeEndpoint)
	if d := checkSpeech(voice(neutral.VoiceRef{ID: "voice_1", Provider: "p"}), m, EncodeOptions{}); len(d.Issues) != 0 {
		t.Errorf("the target's own voice: %v", codes(d))
	}
	m.Audio.CustomVoices.Scope = ""
	d = checkSpeech(voice(neutral.VoiceRef{ID: "voice_1", Provider: "q"}), m, EncodeOptions{})
	want(t, d, "voice.ref", "voice_foreign", Undecided, ScopeEndpoint)
	m.Audio.CustomVoices.Scope = "site"
	d = checkSpeech(voice(neutral.VoiceRef{ID: "voice_1", Provider: "p", Site: "cn"}), m, EncodeOptions{Site: "intl"})
	want(t, d, "voice.ref", "voice_foreign", Unsupported, ScopeEndpoint)
	d = checkSpeech(voice(neutral.VoiceRef{ID: "voice_1", Provider: "p"}), m, EncodeOptions{Site: "intl"})
	want(t, d, "voice.ref", "voice_foreign", Undecided, ScopeEndpoint)
	// marked custom, but not of the model's custom form: no such voice
	d = checkSpeech(voice(neutral.VoiceRef{ID: "xyz", Custom: true, Provider: "p"}), m, EncodeOptions{})
	want(t, d, "voice.ref", "value_unsupported", Unsupported, ScopeModel, "set:changes_generation_control")
}

// A billed limit counts as the billing rule counts (Hani weighs 2); a rule that leaves a part of the request
// unstated leaves the count unknown, and no issue is made.
func TestCheckSpeechBilledLimit(t *testing.T) {
	m := &catalog.Model{ID: "tts", Speech: &catalog.Speech{SpeechLimits: catalog.SpeechLimits{MaxInputCharacters: ptrTo(5), MaxInputCountedAs: "billed",
		BilledCharacters: &catalog.BilledCharacters{Counts: "code_points", Weights: []catalog.ScriptWeight{{Script: "Hani", Weight: 2}}, SSML: "unstated"}}}}
	d := checkSpeech(&neutral.SpeechRequest{Text: "你好吗"}, m, EncodeOptions{})
	want(t, d, "text", "prompt_too_long", OverLimit, ScopeModel)
	if d := checkSpeech(&neutral.SpeechRequest{Text: "你好"}, m, EncodeOptions{}); len(d.Issues) != 0 {
		t.Errorf("4 billed characters: %v", codes(d))
	}
	if d := checkSpeech(&neutral.SpeechRequest{Text: "<speak>你好吗</speak>", SSML: true}, m, EncodeOptions{}); len(d.Issues) != 0 {
		t.Errorf("SSML counting unstated: %v", codes(d))
	}
	m.Speech.MaxInputCountedAs = "utf16_units"
	d = checkSpeech(&neutral.SpeechRequest{Text: "😀😀😀"}, m, EncodeOptions{})
	want(t, d, "text", "prompt_too_long", OverLimit, ScopeModel)
}

// The constraints the image checks leave to chat: not_with (Invalid, one remove per side) and ignored.
func TestCheckSpeechConstraints(t *testing.T) {
	m := &catalog.Model{ID: "tts", Constraints: []catalog.Constraint{
		{Target: "request_fields.instructions", Effect: "not_with", With: "request_fields.speed"},
		{Target: "request_fields.seed", Effect: "ignored"},
	}}
	d := checkSpeech(&neutral.SpeechRequest{Text: "x", Instructions: "calm", Speed: ptrTo(1.5), Seed: ptrTo(int64(3))}, m, EncodeOptions{})
	want(t, d, "instructions", "field_conflict", Invalid, ScopeModel, "remove:changes_generation_control", "remove:removes_setting")
	want(t, d, "seed", "field_ignored", Unsupported, ScopeModel, "remove:removes_setting")
}

// Each action of a speech issue applies on a copy: the request checked is unchanged.
func TestApplySpeechActions(t *testing.T) {
	m := speechModel()
	r := &neutral.SpeechRequest{Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "nova"}}, Speed: ptrTo(9.0),
		Output: neutral.AudioFormat{SampleRate: ptrTo(22050)}, Stream: neutral.FramingRaw}
	before, _ := json.Marshal(r)
	d := checkSpeech(r, m, EncodeOptions{})
	for _, is := range d.Issues {
		for _, a := range is.Actions {
			out, err := ApplyEdits(r, a.Edits)
			if err != nil {
				t.Errorf("%s %s: %v", is.Code, a.Key, err)
				continue
			}
			got, _ := ValueAt(out, is.Path)
			switch is.Path + ":" + a.Key {
			case "voice.ref:set":
				if !reflect.DeepEqual(got, &neutral.VoiceRef{ID: "alloy"}) {
					t.Errorf("default voice: %+v", got)
				}
			case "speed:clamp":
				if *out.Speed != 4 {
					t.Errorf("clamp: %v", *out.Speed)
				}
			case "speed:remove":
				if out.Speed != nil {
					t.Error("speed kept")
				}
			case "output.sample_rate:set":
				if *out.Output.SampleRate != 24000 {
					t.Errorf("rate: %v", *out.Output.SampleRate)
				}
			case "stream:set":
				if out.Stream != neutral.FramingEvents {
					t.Errorf("framing: %v", out.Stream)
				}
			}
		}
	}
	after, _ := json.Marshal(r)
	if string(before) != string(after) {
		t.Errorf("Apply changed the request:\n%s\n%s", before, after)
	}
}

func TestDialectScopeHelpers(t *testing.T) {
	is := VoiceUnrepresentable("voice", true, "no reference recordings")
	if is.Code != "input_unrepresentable" || is.Kind != Unrepresentable || is.Scope != ScopeDialect || len(is.Actions) != 1 || is.Actions[0].Impact != ImpactRemovesInput {
		t.Errorf("optional voice: %+v", is)
	}
	if is := VoiceUnrepresentable("voice", false, "x"); len(is.Actions) != 0 {
		t.Errorf("a required voice has no remove: %+v", is)
	}
	is = OutputFormatUnrepresentable("output", "x")
	if is.Code != "output_format_unrepresentable" || is.Scope != ScopeDialect || is.Actions[0].Impact != ImpactChangesOutputFormat {
		t.Errorf("format: %+v", is)
	}
	is = TimestampsNeedFormat("format", "json", "x")
	if is.Code != "timestamps_need_format" || is.Kind != Invalid || is.Scope != ScopeDialect || is.Actions[0].Key != "set" ||
		is.Actions[0].Impact != ImpactChangesRepresentation || string(is.Actions[0].Edits[0].After) != `"json"` {
		t.Errorf("timestamps: %+v", is)
	}
	if Differs.String() != "differs" {
		t.Error(Differs.String())
	}
}

// A model whose page states it has no preset voices: a voice not of its custom form is Unsupported, with
// the statement's page as the source; its own created voices still pass.
func TestCheckSpeechNoPresetVoices(t *testing.T) {
	voice := func(ref neutral.VoiceRef) *neutral.SpeechRequest {
		return &neutral.SpeechRequest{Text: "hi", Voice: &neutral.Voice{Ref: &ref}}
	}
	m := speechModel()
	m.Audio.Voices, m.Audio.DefaultVoice = nil, ""
	m.Audio.NoPresetVoices = &catalog.NoPresetVoices{Source: catalog.Source{Ref: "voices-page"}}
	d := checkSpeech(voice(neutral.VoiceRef{ID: "alloy"}), m, EncodeOptions{})
	is := want(t, d, "voice.ref", "value_unsupported", Unsupported, ScopeModel)
	if is.Source.Fact != "audio.no_preset_voices" || is.Source.Ref != "voices-page" {
		t.Errorf("source %+v", is.Source)
	}
	if d := checkSpeech(voice(neutral.VoiceRef{ID: "voice_1", Provider: "p"}), m, EncodeOptions{}); len(d.Issues) != 0 {
		t.Errorf("a created voice: %v", codes(d))
	}
	if d := checkSpeech(voice(neutral.VoiceRef{ID: "my-clone", Custom: true, Provider: "p"}), m, EncodeOptions{}); hasCode(d, "value_unsupported") && d.Issues[0].Source.Fact == "audio.no_preset_voices" {
		t.Errorf("a voice marked created: %v", codes(d))
	}
}

func hasCode(d *Diagnosis, code string) bool {
	for _, is := range d.Issues {
		if is.Code == code {
			return true
		}
	}
	return false
}
