package wire

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

func transcriptionModel() *catalog.Model {
	tr := &catalog.Transcription{TranscriptionLimits: catalog.TranscriptionLimits{
		ResponseFormats: []string{"json", "text"},
		Timestamps:      []string{"segment"},
		MaxLanguages:    ptrTo(1),
		Languages:       []string{"en", "zh"},
		Prompt:          &catalog.TranscriptionPrompt{MaxCharacters: ptrTo(5)},
		Keywords:        &catalog.Keywords{MaxItems: ptrTo(1)},
		Diarization:     &catalog.Diarization{MaxSpeakers: ptrTo(2)},
	}}
	tr.Diarization.KnownSpeakers = &struct {
		Max         *int           `json:"max,omitempty"`
		ClipSeconds *catalog.Range `json:"clip_seconds,omitempty"`
		Note        string         `json:"note,omitempty"`
	}{Max: ptrTo(1)}
	return &catalog.Model{ID: "stt", Tasks: []string{"speech_to_text"},
		Audio: &catalog.Audio{InputForms: []string{"url"}, InputFormats: []catalog.AudioFormatEntry{{Value: "mp3", Format: "mp3"}, {Value: "wav", Format: "wav"}},
			InputSampleRates: []int{16000}, MaxInputSize: "1 MB"},
		Transcription: tr,
		RequestFields: map[string]bool{"temperature": false, "prompt": false},
	}
}

func checkTranscription(r *neutral.TranscriptionRequest, m *catalog.Model) *Diagnosis {
	d := &Diagnosis{Check: true}
	CheckTranscription("test.transcriptions", r, EncodeOptions{Model: m}, d)
	return d
}

// Every model-scope row of the transcription table.
func TestCheckTranscriptionTable(t *testing.T) {
	m := transcriptionModel()
	r := &neutral.TranscriptionRequest{
		Audio: neutral.Media{Data: make([]byte, 1<<20+1), MIMEType: "audio/ogg"}, Input: neutral.AudioFormat{SampleRate: ptrTo(8000)},
		Task: neutral.TaskTranslate, Languages: []string{"en", "fr"}, Prompt: "a long prompt", Keywords: []neutral.Keyword{{Text: "a"}, {Text: "b"}},
		Format: "srt", Timestamps: []string{"word"}, Temperature: ptrTo(0.2),
		Speakers: &neutral.SpeakerHints{Count: ptrTo(3), Known: []neutral.KnownSpeaker{{Name: "a"}, {Name: "b"}}},
	}
	d := checkTranscription(r, m)
	want(t, d, "task", "operation_unsupported", Unsupported, ScopeModel)
	want(t, d, "audio", "input_unsupported", Unsupported, ScopeModel)
	want(t, d, "audio.mime_type", "input_unsupported", Unsupported, ScopeModel)
	want(t, d, "input.sample_rate", "input_unsupported", Unsupported, ScopeModel)
	want(t, d, "audio", "media_too_large", OverLimit, ScopeModel)
	is := want(t, d, "languages", "count_over_limit", OverLimit, ScopeModel, "keep_first:changes_generation_control", "remove:removes_setting")
	if string(is.Actions[0].Edits[0].After) != `["en"]` {
		t.Errorf("keep_first: %s", is.Actions[0].Edits[0].After)
	}
	want(t, d, "keywords", "count_over_limit", OverLimit, ScopeModel)
	want(t, d, "speakers.known", "count_over_limit", OverLimit, ScopeModel)
	want(t, d, "speakers.count", "count_over_limit", OverLimit, ScopeModel)
	want(t, d, "format", "value_unsupported", Unsupported, ScopeModel, "remove:changes_output_format")
	want(t, d, "timestamps", "field_unsupported", Unsupported, ScopeModel, "remove:removes_setting")
	want(t, d, "prompt", "field_unsupported", Unsupported, ScopeModel, "remove:changes_generation_control")
	want(t, d, "prompt", "prompt_too_long", OverLimit, ScopeModel)
	want(t, d, "temperature", "field_unsupported", Unsupported, ScopeModel, "remove:removes_setting")

	// one language the model does not list
	d = checkTranscription(&neutral.TranscriptionRequest{Audio: neutral.Media{URL: "https://x/a.mp3"}, Languages: []string{"fr"}}, m)
	want(t, d, "languages[0]", "value_unsupported", Unsupported, ScopeModel, "remove:removes_setting")
	// within every fact
	ok := &neutral.TranscriptionRequest{Audio: neutral.Media{URL: "https://x/a.mp3", MIMEType: "audio/mpeg"}, Languages: []string{"zh-CN"}, Format: "json"}
	if d := checkTranscription(ok, m); len(d.Issues) != 0 {
		t.Errorf("within the facts: %v", codes(d))
	}
}

// A size over the decimal reading of MB but not the binary one is undecided; a binary unit is exact; a
// size by form that differs between upload and base64 decides only when over both.
func TestCheckTranscriptionSize(t *testing.T) {
	m := &catalog.Model{ID: "stt", Audio: &catalog.Audio{MaxInputSize: "25 MB"}}
	at := func(n int, m *catalog.Model) *Diagnosis {
		return checkTranscription(&neutral.TranscriptionRequest{Audio: neutral.Media{Data: make([]byte, n)}}, m)
	}
	if d := at(25_000_000, m); len(d.Issues) != 0 {
		t.Errorf("at the limit: %v", codes(d))
	}
	want(t, at(25_000_001, m), "audio", "media_too_large", Undecided, ScopeModel)
	want(t, at(25<<20+1, m), "audio", "media_too_large", OverLimit, ScopeModel)
	m.Audio.MaxInputSize = "20 MiB"
	want(t, at(20<<20+1, m), "audio", "media_too_large", OverLimit, ScopeModel)
	m.Audio.MaxInputSizes = map[string]string{"upload": "20 MiB", "base64": "10 MiB"}
	want(t, at(15<<20, m), "audio", "media_too_large", Undecided, ScopeModel)
	want(t, at(21<<20, m), "audio", "media_too_large", OverLimit, ScopeModel)
}

// catalog not_with: Invalid, model scope, one remove per side; ignored (whisper-1's stream).
func TestCheckTranscriptionConstraints(t *testing.T) {
	m := &catalog.Model{ID: "stt", Constraints: []catalog.Constraint{
		{Target: "request_fields.keywords", Effect: "not_with", With: "request_fields.diarize"},
		{Target: "request_fields.stream", Effect: "ignored"},
		{Target: "request_fields.timestamp_granularities", Effect: "unavailable", When: []catalog.Condition{{Attr: "parameters.response_format", Op: "is", String: "json"}}},
	}}
	r := &neutral.TranscriptionRequest{Keywords: []neutral.Keyword{{Text: "x"}}, Diarize: ptrTo(true), Stream: neutral.FramingEvents,
		Format: "json", Timestamps: []string{"word"}}
	d := checkTranscription(r, m)
	want(t, d, "keywords", "field_conflict", Invalid, ScopeModel, "remove:changes_generation_control", "remove:removes_setting")
	want(t, d, "stream", "field_ignored", Unsupported, ScopeModel, "remove:removes_setting")
	want(t, d, "timestamps", "field_unavailable", Unsupported, ScopeModel, "remove:removes_setting")
}

// Each action applies on a copy.
func TestApplyTranscriptionActions(t *testing.T) {
	m := transcriptionModel()
	r := &neutral.TranscriptionRequest{Audio: neutral.Media{URL: "https://x/a.mp3"}, Languages: []string{"zh", "en", "fr"}, Format: "srt"}
	before, _ := json.Marshal(r)
	d := checkTranscription(r, m)
	n := 0
	for _, is := range d.Issues {
		for _, a := range is.Actions {
			out, err := ApplyEdits(r, a.Edits)
			if err != nil {
				t.Fatalf("%s %s: %v", is.Code, a.Key, err)
			}
			n++
			switch is.Path + ":" + a.Key {
			case "languages:keep_first":
				if !reflect.DeepEqual(out.Languages, []string{"zh"}) {
					t.Errorf("keep_first: %v", out.Languages)
				}
			case "languages:remove":
				if out.Languages != nil {
					t.Errorf("remove: %v", out.Languages)
				}
			case "format:remove":
				if out.Format != "" {
					t.Error("format kept")
				}
			}
		}
	}
	if n < 3 {
		t.Errorf("%d actions", n)
	}
	if after, _ := json.Marshal(r); string(after) != string(before) {
		t.Error("Apply changed the request")
	}
	// a dialect's timestamps_need_format sets the format
	is := TimestampsNeedFormat("format", "json", "timings need verbose_json")
	out, err := ApplyEdits(r, is.Actions[0].Edits)
	if err != nil || out.Format != "json" || r.Format != "srt" {
		t.Errorf("set format: %v %v", out, err)
	}
}
