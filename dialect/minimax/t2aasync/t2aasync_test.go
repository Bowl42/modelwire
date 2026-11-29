package t2aasync

// Fixtures are the examples of https://platform.minimax.io/docs/api-reference/speech-t2a-async-create (Text
// Input and File Input requests, the start answer) and
// https://platform.minimax.io/docs/api-reference/speech-t2a-async-query (the poll answer), read 2026-11-20.

import (
	"errors"
	"net/http"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

func read(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decode(t testing.TB, body []byte) *neutral.SpeechRequest {
	t.Helper()
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRequests(t *testing.T) {
	for _, name := range []string{"request_text.json", "request_file.json"} {
		body := read(t, name)
		r := decode(t, body)
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) > 0 || len(d.Notes) > 0 {
			t.Fatal(name, d.Issues, d.Notes)
		}
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || out.Path != Path {
			t.Fatal(err)
		}
		jsontest.Same(t, name, body, out.Body.Flat())
	}
	r := decode(t, read(t, "request_text.json"))
	if !r.Deferred || r.Voice.Ref.ID != "English_expressive_narrator" || *r.Output.SampleRate != 32000 || *r.Output.Channels != 2 || r.Output.Codec != "mp3" {
		t.Errorf("%+v", r)
	}
	if p, err := (codec{}).Peek(&wire.Inbound{Body: read(t, "request_file.json")}); err != nil || p.Model != "speech-2.8-hd" || p.Stream {
		t.Error(p, err)
	}
}

func TestCheck(t *testing.T) {
	d := &wire.Diagnosis{}
	r := &neutral.SpeechRequest{Voice: &neutral.Voice{Mix: []neutral.VoiceWeight{{Voice: neutral.VoiceRef{ID: "a"}, Weight: 1}}},
		Timestamps: []string{"word"}, Stream: neutral.FramingEvents, Language: "en"}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"text", "field_required"}, {"voice", "input_unrepresentable"}, {"timestamps", "field_unrepresentable"},
		{"stream", "field_unrepresentable"}, {"language", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Error(want, d.Issues)
		}
	}
	for _, is := range d.Issues {
		if is.Path == "voice" && len(is.Actions) > 0 {
			t.Error("a required voice offered for removal")
		}
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.SpeechRequest{Text: "x", Timestamps: []string{"sentence"}}, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 || len(d.Notes) != 1 || d.Notes[0].Code != "as_asked" {
		t.Error(d.Issues, d.Notes)
	}
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, _ := cat.Model("speech-02-turbo")
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	d = &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(decode(t, read(t, "request_text.json")), wire.EncodeOptions{Model: v}, d)
	if len(d.Issues) > 0 {
		t.Error(d.Issues)
	}
}

func TestJobs(t *testing.T) {
	w := codec{}.EncodePoll("95157322514444")
	if w.Method != http.MethodGet || w.Path != QueryPath+"?task_id=95157322514444" {
		t.Fatal(w)
	}
	if id, ok := (codec{}).DecodePoll(w.Inbound()); !ok || id != "95157322514444" {
		t.Error(id, ok)
	}
	body := read(t, "response_start.json")
	r, err := T2AAsync.DecodeResponse(http.Header{}, body)
	if err != nil {
		t.Fatal(err)
	}
	if r.Job.ID != "95157322514444" || r.Job.Status != "" || r.Audio.FileID != "95157322514444" || r.Usage.Units["text_in_characters"] != "101" {
		t.Fatalf("%+v", r)
	}
	out, losses, err := T2AAsync.EncodeResponse(http.Header{}, r)
	if err != nil || len(losses) > 0 {
		t.Fatal(err, losses)
	}
	jsontest.Same(t, "start", body, out)
	body = read(t, "response_query.json")
	r, err = T2AAsync.DecodeResponse(http.Header{}, body)
	if err != nil || r.Job.Status != neutral.JobRunning || r.Job.Detail != "Processing" || r.Audio.FileID != "95157322514496" {
		t.Fatal(r, err)
	}
	out, _, _ = T2AAsync.EncodeResponse(http.Header{}, r)
	jsontest.Same(t, "query", body, out)
	r.Job.Status, r.Job.Detail = neutral.JobCompleted, ""
	out, _, _ = T2AAsync.EncodeResponse(http.Header{}, r)
	jsontest.Same(t, "done", []byte(`{"task_id":95157322514444,"status":"success","file_id":95157322514496,"base_resp":{"status_code":0,"status_msg":"success"}}`), out)
	_, err = T2AAsync.DecodeResponse(http.Header{}, []byte(`{"base_resp":{"status_code":1042,"status_msg":"invalid characters"}}`))
	var e *neutral.Error
	if !errors.As(err, &e) || e.Code != "1042" {
		t.Error(err)
	}
}

func TestPassthrough(t *testing.T) {
	rr, err := T2AAsync.ScanResponse(read(t, "response_start.json"))
	if err != nil || rr.Usage().Units["text_in_characters"] != "101" || rr.RawUsage() != nil {
		t.Fatal(err, rr)
	}
	if err := rr.AddUsage(patch.Member{Name: "cost", Value: []byte("1")}); err == nil {
		t.Error("a usage member added")
	}
	body := read(t, "response_query.json")
	got, err := patch.New(patch.Set(patch.Response, "task_token", []byte(`"t"`))).Body(T2AAsync, nil, body)
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "patched", []byte(`{"task_id":95157322514444,"status":"Processing","file_id":95157322514496,"base_resp":{"status_code":0,"status_msg":"success"},"task_token":"t"}`), got)
}

func TestFieldPaths(t *testing.T) {
	ps := codec{}.FieldPaths()
	if ps[1].Field != "audio_setting.audio_sample_rate" {
		t.Error(ps[1])
	}
	if v, ok := ps[1].Value("32000", nil); !ok || v != 32000 {
		t.Error(v, ok)
	}
}

// A voice by id with a transcript or another dialect's members has them reported: the body has no place
// for either.
func TestCheckVoiceRest(t *testing.T) {
	r := &neutral.SpeechRequest{Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}, ReferenceText: "a sample",
		Extra: neutral.Extra{"x.dialect": {"tone": []byte(`"warm"`)}}}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 2 || !dialecttest.Has(d, "voice.reference_text", "input_unrepresentable") || !dialecttest.Has(d, "voice.extra[x.dialect][tone]", "foreign_field") {
		t.Errorf("issues: %v", d.Issues)
	}
}
