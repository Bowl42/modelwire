package speech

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

func num(s string) *json.Number { n := json.Number(s); return &n }

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Request samples are the endpoints' documented input examples: xai_tts_request.json from
// https://fal.ai/docs/model-api-reference/audio-api/xai-tts.md ("Input Example"), minimax28_request.json
// from https://fal.ai/models/fal-ai/minimax/speech-2.8-hd/llms.txt and eleven_v4_request.json from
// https://fal.ai/models/elevenlabs/tts/eleven-v4/llms.txt ("Full Example"), all read 2026-11-20.
func TestRequests(t *testing.T) {
	for _, tc := range []struct{ file, model string }{
		{"xai_tts_request.json", "xai/tts/v1"},
		{"minimax28_request.json", "fal-ai/minimax/speech-2.8-hd"},
		{"eleven_v4_request.json", "elevenlabs/tts/eleven-v4"},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.model, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Model != tc.model || !r.Deferred || r.Text == "" {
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
		if p, err := (codec{}).Peek(w.Inbound()); err != nil || p.Model != tc.model || p.Stream {
			t.Errorf("peek %+v %v", p, err)
		}
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "xai/tts/v1", Body: read(t, "xai_tts_request.json")})
	if r.Voice == nil || r.Voice.Ref.ID != "eve" || r.Language != "" || r.Extra.Of(Name)["language"] == nil {
		t.Errorf("auto is no language: %+v", r)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "fal-ai/minimax/speech-2.8-hd", Body: read(t, "minimax28_request.json")})
	if !strings.HasPrefix(r.Text, "Hello world!") || r.Extra.Of(Name)["output_format"] == nil {
		t.Errorf("%+v", r)
	}
	// The text read from prompt goes back there, without a model too.
	w, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if !bytes.Contains(w.Body.Flat(), []byte(`"prompt":"Hello world!`)) {
		t.Errorf("%s", w.Body.Flat())
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Method: "POST", Path: "xai/tts/v1", Body: []byte(`{"text":"a","text":"b"}`)}); err == nil {
		t.Error("a member named twice read")
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Method: "GET", Path: "xai/tts/v1/requests/r1/status"}); err == nil {
		t.Error("a poll read as a submit")
	}
}

// A request built from another dialect's: the commonest spellings without a model; a recording given as
// bytes goes as a data URL whose base64 is written while the body is sent.
func TestNeutral(t *testing.T) {
	speed, seed := 1.1, int64(7)
	r := &neutral.SpeechRequest{Model: "fal-ai/x", Text: "Hi", Instructions: "warm", Language: "en", Speed: &speed, Seed: &seed,
		Voice: &neutral.Voice{Reference: &neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFF....WAVE")}, ReferenceText: "ref"}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) != 0 {
		t.Fatal(d.Issues)
	}
	want := `{"audio_url":"data:audio/wav;base64,UklGRi4uLi5XQVZF","text":"Hi","reference_text":"ref","style_instructions":"warm",` +
		`"language":"en","speed":1.1,"seed":7}`
	jsontest.Same(t, "neutral", []byte(want), w.Body.Flat())
	if n := w.Body.Len(); n != int64(len(w.Body.Flat())) {
		t.Errorf("length %d", n)
	}
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || back.Voice == nil || back.Voice.Reference == nil || string(back.Voice.Reference.Data) != "RIFF....WAVE" ||
		back.Voice.ReferenceText != "ref" || *back.Speed != 1.1 || *back.Seed != 7 || back.Instructions != "warm" {
		t.Fatalf("%+v %v", back, err)
	}
	w2, _ := codec{}.EncodeRequest(back, wire.EncodeOptions{})
	if !bytes.Equal(w2.Body.Flat(), w.Body.Flat()) {
		t.Errorf("%s\n%s", w2.Body.Flat(), w.Body.Flat())
	}
}

// What fal's text-to-speech endpoints have no common field for is not representable; with a model, a field
// its parameters do not name is not either.
func TestCheck(t *testing.T) {
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.SpeechRequest{Text: "a", SSML: true, Turns: []neutral.SpeechTurn{{Speaker: "A", Text: "b"}},
		Voice:  &neutral.Voice{Mix: []neutral.VoiceWeight{{Voice: neutral.VoiceRef{ID: "x"}, Weight: 1}}},
		Output: neutral.AudioFormat{Container: "wav"}, Stream: neutral.FramingRaw, Timestamps: []string{"word"},
		Deliver: neutral.DeliverURL, User: "u"}, wire.EncodeOptions{}, d)
	for _, p := range []struct{ path, code string }{{"model", "model_required"}, {"turns", "field_unrepresentable"},
		{"voice", "input_unrepresentable"}, {"output", "output_format_unrepresentable"}, {"stream", "field_unrepresentable"},
		{"ssml", "field_unrepresentable"}, {"timestamps", "field_unrepresentable"}, {"deliver", "field_unrepresentable"},
		{"user", "field_unrepresentable"}} {
		if !dialecttest.Has(d, p.path, p.code) {
			t.Errorf("%s %s: %v", p.path, p.code, d.Issues)
		}
	}
	if len(d.Issues) != 9 {
		t.Error(d.Issues)
	}
	// MiniMax Speech 2.8's schema (from the models API): prompt, voice_setting, no speed or language field.
	m := &catalog.Model{ID: "fal-ai/minimax/speech-2.8-hd", Parameters: []catalog.Parameter{{Name: "prompt", Input: "text"},
		{Name: "voice_setting", Input: "json"}, {Name: "output_format", Values: []string{"url", "hex"}}}}
	speed := 1.2
	r := &neutral.SpeechRequest{Model: m.ID, Text: "a", Speed: &speed, Language: "en", Instructions: "calm",
		Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "Wise_Woman"}}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: m})
	if len(d.Issues) != 4 || !dialecttest.Has(d, "speed", "field_unrepresentable") || !dialecttest.Has(d, "language", "field_unrepresentable") ||
		!dialecttest.Has(d, "instructions", "field_unrepresentable") || !dialecttest.Has(d, "voice", "input_unrepresentable") {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "fitted", []byte(`{"prompt":"a"}`), w.Body.Flat())
	// A voice field typed as an object takes no name.
	m = &catalog.Model{ID: "async/tts-pro/v1.0", Parameters: []catalog.Parameter{{Name: "transcript", Input: "text"}, {Name: "voice", Input: "json"}}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.SpeechRequest{Model: m.ID, Text: "a", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "Jennie"}}}, wire.EncodeOptions{Model: m}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "voice", "input_unrepresentable") {
		t.Error(d.Issues)
	}
}

// Checking, a value the endpoint's parameter does not take is the model's issue, in the field it goes in.
func TestCheckValues(t *testing.T) {
	m := &catalog.Model{ID: "fal-ai/kling-video/v1/tts", Parameters: []catalog.Parameter{{Name: "text", Input: "text"},
		{Name: "voice_id", Values: []string{"genshin_vindi2", "AOT"}}, {Name: "voice_speed", Min: num("0.8"), Max: num("2")}}}
	speed := 0.5
	r := &neutral.SpeechRequest{Model: m.ID, Text: "a", Speed: &speed, Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "nova"}}}
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{Model: m}, d)
	if len(d.Issues) != 2 || !dialecttest.Has(d, "speed", "value_unsupported") || !dialecttest.Has(d, "voice.ref.id", "value_unsupported") ||
		d.Issues[0].Scope != wire.ScopeModel {
		t.Fatal(d.Issues)
	}
	speed = 1
	r.Voice.Ref.ID = "AOT"
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: m})
	if len(d.Issues) != 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "kling", []byte(`{"text":"a","voice_id":"AOT","voice_speed":1}`), w.Body.Flat())
}

// A clean request's check allocates nothing.
func TestCheckAllocs(t *testing.T) {
	speed := 1.0
	r := &neutral.SpeechRequest{Model: "xai/tts/v1", Text: "a", Speed: &speed, Language: "en", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "eve"}}}
	if n := testing.AllocsPerRun(100, func() { codec{}.CheckRequest(r, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}

// Result samples are the documented output examples of the pages TestRequests names; submit_response.json
// is the queue status example the image codec's tests use.
func TestResponses(t *testing.T) {
	for _, file := range []string{"submit_response.json", "xai_tts_result.json", "minimax28_result.json"} {
		body := read(t, file)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "submit_response.json")))
	if r.Job == nil || r.Job.ID != "blackforestlabs/flux-3-max/requests/019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6a7b" || r.Job.Status != neutral.JobPending {
		t.Errorf("%+v", r)
	}
	res := wire.JSONResponse(read(t, "xai_tts_result.json"))
	res.Headers.Set("X-Fal-Billable-Units", "0.061")
	r, _ = codec{}.DecodeResponse(res)
	if r.Job != nil || !strings.HasSuffix(r.Audio.URL, "xai_tts_output.mp3") || r.Usage.Units["billing_units"] != "0.061" {
		t.Errorf("%+v", r)
	}
	w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if w.Headers.Get("X-Fal-Billable-Units") != "0.061" {
		t.Error(w.Headers)
	}
	// A file with its media type (the File schema's content_type) states the format as far as the type fixes it;
	// its other members stay with it.
	body := []byte(`{"audio":{"url":"https://v3b.fal.media/files/b/x/speech.mp3","content_type":"audio/mpeg","file_name":"speech.mp3","file_size":31040},"duration_ms":1940}`)
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil || r.Format.Container != "mpeg_audio" || r.Format.Codec != "mp3" || r.Audio.MIMEType != "audio/mpeg" || r.Audio.Filename != "speech.mp3" {
		t.Fatalf("%+v %v", r, err)
	}
	w, _ = codec{}.EncodeResponse(r, wire.ResponseOptions{})
	jsontest.Same(t, "file", body, w.Body)
	// From another dialect: the audio's format names its media type; a job without audio is a status.
	w, _ = codec{}.EncodeResponse(&neutral.SpeechResponse{Audio: neutral.Media{URL: "https://example.com/a.wav"},
		Format: neutral.AudioFormat{Container: "wav"}}, wire.ResponseOptions{})
	jsontest.Same(t, "foreign", []byte(`{"audio":{"url":"https://example.com/a.wav","content_type":"audio/wav"}}`), w.Body)
	w, _ = codec{}.EncodeResponse(&neutral.SpeechResponse{Job: &neutral.Job{ID: "t1", Status: neutral.JobRunning}}, wire.ResponseOptions{})
	jsontest.Same(t, "foreign job", []byte(`{"status":"IN_PROGRESS","request_id":"t1"}`), w.Body)
	// An error.
	e := codec{}.DecodeError(wire.JSONError(422, []byte(`{"detail":[{"loc":["body","voice"],"msg":"Input should be 'eve'","type":"enum"}]}`)))
	if e.Kind != neutral.ErrInvalidRequest || e.Param != "voice" {
		t.Errorf("%+v", e)
	}
}

func TestPaths(t *testing.T) {
	c := codec{}
	id := "xai/tts/requests/r1"
	if got, ok := c.DecodePoll(c.EncodePoll(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	if got, ok := c.DecodeResult(c.EncodeResult(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	if got, ok := c.DecodeCancel(c.EncodeCancel(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	x, err := c.DecodeCancelled(wire.JSONResponse([]byte(`{"status":"OK"}`)))
	if err != nil || x.Done != neutral.CancelCancelled {
		t.Error(x, err)
	}
}

// A value read from one endpoint's field goes in another endpoint's own spelling when the model's
// parameters do not name the field it came in.
func TestFieldAcrossEndpoints(t *testing.T) {
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "fal-ai/minimax/speech-2.8-hd", Body: read(t, "minimax28_request.json")})
	if err != nil {
		t.Fatal(err)
	}
	m := &catalog.Model{ID: "xai/tts/v1", Parameters: []catalog.Parameter{{Name: "text", Input: "text"}, {Name: "voice"}}}
	r.Model = m.ID
	delete(r.Extra[Name], "output_format")
	delete(r.Extra[Name], "enable_safety_checker")
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{Model: m})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(w.Body.Flat(), []byte(`{"text":"Hello world!`)) {
		t.Errorf("%s", w.Body.Flat())
	}
}
