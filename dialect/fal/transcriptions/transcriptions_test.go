package transcriptions

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Request samples are the endpoints' documented input examples: whisper_request.json from
// https://fal.ai/docs/model-api-reference/audio-api/whisper.md ("Input Example"), wizper_request.json from
// https://fal.ai/models/fal-ai/wizper/llms.txt and scribe_v2_request.json from
// https://fal.ai/models/fal-ai/elevenlabs/speech-to-text/scribe-v2/llms.txt ("Full Example"), all read
// 2026-11-20.
func TestRequests(t *testing.T) {
	for _, tc := range []struct{ file, model string }{
		{"whisper_request.json", "fal-ai/whisper"},
		{"wizper_request.json", "fal-ai/wizper"},
		{"scribe_v2_request.json", "fal-ai/elevenlabs/speech-to-text/scribe-v2"},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.model, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Model != tc.model || !r.Deferred || r.Audio.URL == "" {
			t.Errorf("%s: %+v", tc.file, r)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(tc.file, err, d.Issues)
		}
		if w.Path != tc.model || w.Method != http.MethodPost {
			t.Errorf("%s: %s %s", tc.file, w.Method, w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
		if p, err := (codec{}).Peek(w.Inbound()); err != nil || p.Model != tc.model {
			t.Errorf("peek %+v %v", p, err)
		}
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "fal-ai/whisper", Body: read(t, "whisper_request.json")})
	if r.Task != neutral.TaskTranscribe || r.Diarize == nil || *r.Diarize || r.Prompt != "" || r.Speakers != nil {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "fal-ai/elevenlabs/speech-to-text/scribe-v2", Body: read(t, "scribe_v2_request.json")})
	if len(r.Languages) != 1 || r.Languages[0] != "eng" || r.Diarize == nil || !*r.Diarize || len(r.Keywords) != 0 {
		t.Errorf("%+v", r)
	}
	// The language read from language_code goes back there, without a model too.
	w, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if !bytes.Contains(w.Body.Flat(), []byte(`"language_code":"eng"`)) {
		t.Errorf("%s", w.Body.Flat())
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Method: "POST", Path: "fal-ai/whisper", Body: []byte(`{"audio_url":"a","audio_url":"b"}`)}); err == nil {
		t.Error("a member named twice read")
	}
}

// A request built from another dialect's: the commonest spellings without a model; audio given as bytes goes
// as a data URL whose base64 is written while the body is sent.
func TestNeutral(t *testing.T) {
	yes, n := true, 3
	r := &neutral.TranscriptionRequest{Model: "fal-ai/x", Audio: neutral.Media{MIMEType: "audio/mpeg", Data: []byte("ID3abc")},
		Task: neutral.TaskTranslate, Languages: []string{"de"}, Prompt: "names", Keywords: []neutral.Keyword{{Text: "fal"}, {Text: "Wizper"}},
		Diarize: &yes, Speakers: &neutral.SpeakerHints{Count: &n}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) != 0 {
		t.Fatal(d.Issues)
	}
	want := `{"audio_url":"data:audio/mpeg;base64,SUQzYWJj","task":"translate","language":"de","prompt":"names",` +
		`"keyterms":["fal","Wizper"],"diarize":true,"num_speakers":3}`
	jsontest.Same(t, "neutral", []byte(want), w.Body.Flat())
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || string(back.Audio.Data) != "ID3abc" || back.Audio.MIMEType != "audio/mpeg" || back.Task != neutral.TaskTranslate ||
		len(back.Keywords) != 2 || *back.Speakers.Count != 3 {
		t.Fatalf("%+v %v", back, err)
	}
	w2, _ := codec{}.EncodeRequest(back, wire.EncodeOptions{})
	if !bytes.Equal(w2.Body.Flat(), w.Body.Flat()) {
		t.Errorf("%s\n%s", w2.Body.Flat(), w.Body.Flat())
	}
}

func TestCheck(t *testing.T) {
	w := 2
	temp := 0.2
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Audio: neutral.Media{FileID: "file-1"}, Languages: []string{"en", "de"},
		Keywords: []neutral.Keyword{{Text: "a", Weight: &w}}, Speakers: &neutral.SpeakerHints{Known: []neutral.KnownSpeaker{{Name: "A"}}},
		Format: "srt", Timestamps: []string{"word"}, Temperature: &temp, Stream: neutral.FramingEvents,
		Input: neutral.AudioFormat{Codec: "pcm"}}, wire.EncodeOptions{}, d)
	for _, p := range []struct{ path, code string }{{"model", "model_required"}, {"audio", "media_source_unrepresentable"},
		{"languages", "field_unrepresentable"}, {"keywords[0].weight", "field_unrepresentable"}, {"speakers.known", "field_unrepresentable"},
		{"format", "field_unrepresentable"}, {"timestamps", "field_unrepresentable"}, {"temperature", "field_unrepresentable"},
		{"stream", "field_unrepresentable"}, {"input", "field_unrepresentable"}} {
		if !dialecttest.Has(d, p.path, p.code) {
			t.Errorf("%s %s: %v", p.path, p.code, d.Issues)
		}
	}
	if len(d.Issues) != 10 {
		t.Error(d.Issues)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Model: "fal-ai/whisper"}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "audio", "field_required") {
		t.Error(d.Issues)
	}
	// Cohere Transcribe's schema: audio_url, language, no task, prompt or diarization.
	m := &catalog.Model{ID: "fal-ai/cohere-transcribe", Parameters: []catalog.Parameter{{Name: "audio_url", Input: "text"},
		{Name: "language", Values: []string{"en", "fr"}}, {Name: "punctuation"}}}
	yes := true
	r := &neutral.TranscriptionRequest{Model: m.ID, Audio: neutral.Media{URL: "https://example.com/a.mp3"}, Task: neutral.TaskTranslate,
		Prompt: "p", Diarize: &yes, Format: "json"}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{Model: m}, d)
	if len(d.Issues) != 3 || !dialecttest.Has(d, "task", "operation_unrepresentable") || !dialecttest.Has(d, "prompt", "field_unrepresentable") ||
		!dialecttest.Has(d, "diarize", "field_unrepresentable") || len(d.Notes) != 1 || d.Notes[0].Path != "format" {
		t.Fatal(d.Issues, d.Notes)
	}
	// Checking, a language the parameter does not list is the model's issue.
	r = &neutral.TranscriptionRequest{Model: m.ID, Audio: neutral.Media{URL: "https://example.com/a.mp3"}, Task: neutral.TaskTranscribe, Languages: []string{"ja"}}
	d = &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{Model: m}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "languages", "value_unsupported") || d.Issues[0].Scope != wire.ScopeModel ||
		len(d.Notes) != 1 || d.Notes[0].Path != "task" {
		t.Fatal(d.Issues, d.Notes)
	}
	r.Languages = []string{"fr"}
	out, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: m})
	if len(d.Issues) != 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "cohere", []byte(`{"audio_url":"https://example.com/a.mp3","language":"fr"}`), out.Body.Flat())
}

// A clean request's check allocates nothing.
func TestCheckAllocs(t *testing.T) {
	yes := true
	r := &neutral.TranscriptionRequest{Model: "fal-ai/whisper", Audio: neutral.Media{URL: "https://example.com/a.mp3"},
		Task: neutral.TaskTranscribe, Languages: []string{"en"}, Diarize: &yes}
	if n := testing.AllocsPerRun(100, func() { codec{}.CheckRequest(r, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}

// Result samples are the documented output examples of the pages TestRequests names; submit_response.json
// is the queue status example the image codec's tests use.
func TestResponses(t *testing.T) {
	for _, file := range []string{"submit_response.json", "whisper_result.json", "wizper_result.json", "scribe_v2_result.json"} {
		body := read(t, file)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	res := wire.JSONResponse(read(t, "whisper_result.json"))
	res.Headers.Set("X-Fal-Billable-Units", "1.5")
	r, _ := codec{}.DecodeResponse(res)
	if r.Job != nil || !strings.HasPrefix(r.Text, "María") || r.Usage.Units["billing_units"] != "1.5" || r.Extra.Of(Name)["chunks"] == nil {
		t.Errorf("%+v", r)
	}
	// An empty transcript is a result.
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "wizper_result.json")))
	if r.Job != nil || r.Text != "" {
		t.Errorf("%+v", r)
	}
	// fal-ai/speech-to-text answers without text (its output schema: output, partial).
	body := []byte(`{"output":"hello","partial":false}`)
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(body))
	if r.Text != "" || r.Job != nil {
		t.Errorf("%+v", r)
	}
	w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	jsontest.Same(t, "no text", body, w.Body)
	// From another dialect.
	w, _ = codec{}.EncodeResponse(&neutral.TranscriptionResponse{Text: "hi"}, wire.ResponseOptions{})
	jsontest.Same(t, "foreign", []byte(`{"text":"hi"}`), w.Body)
	w, _ = codec{}.EncodeResponse(&neutral.TranscriptionResponse{Job: &neutral.Job{ID: "t1", Status: neutral.JobPending}}, wire.ResponseOptions{})
	jsontest.Same(t, "foreign job", []byte(`{"status":"IN_QUEUE","request_id":"t1"}`), w.Body)
	var x map[string]any
	_ = json.Unmarshal(codec{}.EncodeError(&neutral.Error{Kind: neutral.ErrRateLimit, Message: "slow down"}).Body, &x)
	if x["detail"] != "slow down" {
		t.Error(x)
	}
}

func TestPaths(t *testing.T) {
	c := codec{}
	id := "fal-ai/whisper/requests/r1"
	if got, ok := c.DecodePoll(c.EncodePoll(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	if got, ok := c.DecodeResult(c.EncodeResult(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	if got, ok := c.DecodeCancel(c.EncodeCancel(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	if _, err := c.DecodeRequest(c.EncodePoll(id).Inbound()); err == nil {
		t.Error("a poll taken for a submit")
	}
}
