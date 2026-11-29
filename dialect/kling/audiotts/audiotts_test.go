package audiotts

// Fixtures, from https://kling.ai/document-api/api/video/avatar/text-to-speech (read 2026-11-20):
// testdata/request.json is the page's cURL example body as written; testdata/response.json is the page's
// response example with its "string" placeholders filled with minimal values (request id, task id, audio
// id, duration, deductions; task_status the documented succeed, message SUCCEED) and the URL the
// example's comment gives; its comments removed.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

func compact(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return compact(t, b)
}

func TestRequestRoundTrip(t *testing.T) {
	for _, body := range [][]byte{read(t, "request.json"),
		[]byte(`{"text":"你好","voice_id":"genshin_vindi2","voice_language":"zh","voice_speed":1.0,"callback_url":"https://example.com/cb"}`),
		[]byte(`{"text":"hi","voice_id":"oversea_male1","voice_language":"en"}`)} {
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if r.Model != "" {
			t.Errorf("model %q", r.Model)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) > 0 || len(d.Notes) > 0 {
			t.Fatal(string(body), d.Issues, d.Notes)
		}
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || out.Path != Path || out.Method != "POST" {
			t.Fatal(err, out)
		}
		if got := out.Body.Flat(); !bytes.Equal(got, body) {
			t.Errorf("round trip\nwant %s\ngot  %s", body, got)
		}
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Body: read(t, "request.json")})
	if r.Voice.Ref.ID != "oversea_male1" || r.Language != "en" || *r.Speed != 1 || r.Text == "" {
		t.Errorf("%+v", r)
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Body: []byte(`{"text":"a","text":"b"}`)}); err == nil {
		t.Error("a member named twice decoded")
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Body: []byte(`{"voice_speed":"fast"}`)}); err == nil {
		t.Error("a speed that is not a number decoded")
	}
	p, err := codec{}.Peek(&wire.Inbound{Body: read(t, "request.json")})
	if err != nil || p != (wire.Peek{}) {
		t.Error(p, err)
	}
}

func TestCheck(t *testing.T) {
	seed := int64(1)
	r := &neutral.SpeechRequest{Model: "kling-tts", Text: "hi", Language: "fr", Seed: &seed, Instructions: "slowly",
		Timestamps: []string{"word"}, Stream: neutral.FramingEvents, Deliver: neutral.DeliverData, Deferred: true,
		Voice:  &neutral.Voice{Reference: &neutral.Media{URL: "https://example.com/a.wav"}},
		Output: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"voice.reference", "input_unrepresentable"}, {"language", "value_unrepresentable"},
		{"output", "output_format_unrepresentable"}, {"stream", "field_unrepresentable"}, {"deliver", "field_unrepresentable"},
		{"seed", "field_unrepresentable"}, {"instructions", "field_unrepresentable"}, {"timestamps", "field_unrepresentable"},
		{"deferred", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
	if len(d.Notes) != 1 || d.Notes[0].Code != "model_not_on_wire" {
		t.Errorf("%v", d.Notes)
	}
	// required members; voice_language's remedy is the documented default
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.SpeechRequest{}, wire.EncodeOptions{}, d)
	for _, p := range []string{"text", "voice", "language"} {
		if !dialecttest.Has(d, p, "field_required") {
			t.Errorf("no field_required at %s: %v", p, d.Issues)
		}
	}
	for _, is := range d.Issues {
		if is.Path == "language" && (len(is.Actions) != 1 || string(is.Actions[0].Edits[0].After) != `"zh"`) {
			t.Errorf("%+v", is)
		}
	}
	// a URL is as asked
	speed := 3.0
	d = &wire.Diagnosis{}
	clean := &neutral.SpeechRequest{Text: "hi", Language: "zh", Speed: &speed, Deliver: neutral.DeliverURL,
		Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}}}
	codec{}.CheckRequest(clean, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 || len(d.Notes) != 1 || d.Notes[0].Code != "as_asked" {
		t.Error(d.Issues, d.Notes)
	}
	clean.Deliver = ""
	if n := testing.AllocsPerRun(100, func() { codec{}.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n > 0 {
		t.Errorf("a clean check allocates %v times", n)
	}
	// the speed is sent as given, never clamped
	out, _ := codec{}.EncodeRequest(clean, wire.EncodeOptions{})
	if !bytes.Contains(out.Body.Flat(), []byte(`"voice_speed":3`)) {
		t.Errorf("%s", out.Body.Flat())
	}
}

func TestResponse(t *testing.T) {
	body := read(t, "response.json")
	r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Job == nil || r.Job.ID != "task-1" || r.Job.Status != neutral.JobCompleted || r.Job.Detail != "succeed" {
		t.Errorf("%+v", r.Job)
	}
	if !strings.HasSuffix(r.Audio.URL, "output.mp3") || r.Seconds == nil || *r.Seconds != "4.32" || !r.Format.IsZero() || r.Usage != nil {
		t.Errorf("%+v", r)
	}
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(w.Body, body) {
		t.Errorf("round trip\nwant %s\ngot  %s", body, w.Body)
	}

	// a failed task: the message is the job's error
	failed := []byte(`{"code":0,"message":"SUCCEED","request_id":"r","data":{"task_id":"t","task_status":"failed","task_status_msg":"risk control","created_at":1,"updated_at":2}}`)
	r, err = codec{}.DecodeResponse(&wire.Response{Status: 200, Body: failed})
	if err != nil || r.Job.Status != neutral.JobFailed || r.Job.Error == nil || r.Job.Error.Message != "risk control" || r.Audio.URL != "" {
		t.Fatal(err, r)
	}
	w, _ = codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if !bytes.Equal(w.Body, failed) {
		t.Errorf("round trip\nwant %s\ngot  %s", failed, w.Body)
	}

	// two audios: task_result kept as it came, no Audio
	two := []byte(`{"code":0,"message":"SUCCEED","data":{"task_id":"t","task_status":"succeed","task_result":{"audios":[{"id":"a","url":"u1","duration":"1"},{"id":"b","url":"u2","duration":"2"}]}}}`)
	r, err = codec{}.DecodeResponse(&wire.Response{Status: 200, Body: two})
	if err != nil || r.Audio.URL != "" || r.Seconds != nil {
		t.Fatal(err, r)
	}
	w, _ = codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if !bytes.Equal(w.Body, two) {
		t.Errorf("round trip\nwant %s\ngot  %s", two, w.Body)
	}

	// a duration written as a number is written back so
	num := []byte(`{"code":0,"message":"SUCCEED","data":{"task_id":"t","task_status":"processing","task_result":{"audios":[{"id":"a","url":"u","duration":2.5}]}}}`)
	r, err = codec{}.DecodeResponse(&wire.Response{Status: 200, Body: num})
	if err != nil || *r.Seconds != "2.5" || r.Job.Status != neutral.JobRunning {
		t.Fatal(err, r)
	}
	w, _ = codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if !bytes.Equal(w.Body, num) {
		t.Errorf("round trip\nwant %s\ngot  %s", num, w.Body)
	}

	// a foreign answer: inline audio and a format are losses
	diag := &wire.Diagnosis{}
	one := 1
	_, err = codec{}.EncodeResponse(&neutral.SpeechResponse{Audio: neutral.Media{Data: []byte("x")},
		Format: neutral.AudioFormat{Channels: &one}}, wire.ResponseOptions{Diag: diag})
	if err != nil || len(diag.Issues) < 2 {
		t.Error(err, diag.Issues)
	}

	// truncated
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 200, Body: body[:len(body)-10]}); !errors.Is(err, wire.ErrTruncated) {
		t.Error(err)
	}
}

func TestErrors(t *testing.T) {
	e := codec{}.DecodeError(&wire.Response{Status: 429, Body: []byte(`{"code":1102,"message":"resource pack used up","request_id":"r"}`)})
	if e.Kind != neutral.ErrPayment || e.Message != "resource pack used up" {
		t.Errorf("%+v", e)
	}
	w := codec{}.EncodeError(e)
	jsontest.Same(t, "error", []byte(`{"code":1102,"message":"resource pack used up","request_id":"r"}`), w.Body)
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 400, Body: []byte(`{"code":1201,"message":"bad"}`)}); err == nil {
		t.Error("an error status decoded")
	}
}

func TestAudioBody(t *testing.T) {
	body := read(t, "response.json")
	b := codec{}.NewAudioBodyReader(bytes.NewReader(body), wire.StreamContext{}, wire.BodyLimits{})
	if f, err := b.Format(); err != nil || !f.IsZero() {
		t.Error(f, err)
	}
	got, err := io.ReadAll(b)
	if err != nil || len(got) != 0 {
		t.Error(got, err)
	}
	r, err := b.Response()
	if err != nil || r.Audio.URL == "" || *r.Seconds != "4.32" {
		t.Error(r, err)
	}
	b = codec{}.NewAudioBodyReader(bytes.NewReader(body), wire.StreamContext{}, wire.BodyLimits{Rest: 10})
	if _, err := b.Response(); !errors.Is(err, wire.ErrBodyTooLarge) {
		t.Error(err)
	}
}

func TestPassthrough(t *testing.T) {
	body := read(t, "response.json")
	out, err := codec{}.PatchBody(nil, body, &patch.Patch{}, nil)
	if err != nil || !bytes.Equal(out, body) {
		t.Error(err)
	}
	if _, err := (codec{}).PatchBody(nil, body, &patch.Patch{}, []patch.Member{{Name: "x"}}); err == nil {
		t.Error("usage members added to an answer with no usage")
	}
	if s, err := (codec{}).ScanBody(body); err != nil || s.Usage != nil {
		t.Error(s, err)
	}
}

func TestAPI(t *testing.T) {
	if TTS == nil || TTS.Name() != Name {
		t.Fatal("not registered")
	}
}

// TestCatalogFacts checks the facts the codec relies on the catalog for, through a model built here: the
// 1000-character limit and the [0.8, 2.0] speed range of the page.
func TestCatalogFacts(t *testing.T) {
	max := 1000
	m := &catalog.Model{ID: "kling-tts", Speech: &catalog.Speech{SpeechLimits: catalog.SpeechLimits{
		MaxInputCharacters: &max, MaxInputCountedAs: "code_points", Speed: &catalog.Range{Min: "0.8", Max: "2.0"}}}}
	speed := 2.5
	r := &neutral.SpeechRequest{Text: strings.Repeat("a", 1001), Language: "en", Speed: &speed,
		Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "oversea_male1"}}}
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{Model: m}, d)
	if !dialecttest.Has(d, "text", "prompt_too_long") || !dialecttest.Has(d, "speed", "value_unsupported") {
		t.Errorf("%v", d.Issues)
	}
}
