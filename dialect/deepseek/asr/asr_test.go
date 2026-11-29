package asr

// Fixtures: the response is the example of https://api-docs.deepseek.com/api/asr (read 2026-11-20); the
// upload is the curl example's form (file=@speech.wav), built here with the form encoder.

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

const docResponse = `{
  "request_id": "0b8c1c7e-3c0e-4d0f-9d3a-5f2a6f7e8b90",
  "text": "What is the weather like in Shanghai today?",
  "duration_ms": 3200
}`

var wav = []byte("RIFF\x24\x00\x00\x00WAVEfmt ")

func upload(t *testing.T, extra ...string) *wire.Inbound {
	t.Helper()
	var f form.Form
	f.AddFile("file", "dir/speech.wav", "audio/wav", wav)
	for i := 0; i+1 < len(extra); i += 2 {
		f.Add(extra[i], extra[i+1])
	}
	b, ct, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return &wire.Inbound{Method: "POST", Path: Path, Headers: http.Header{"Content-Type": {ct}}, Body: b.Flat()}
}

func TestRequestRoundTrip(t *testing.T) {
	in := upload(t, "x_option", "1")
	r, err := codec{}.DecodeRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.Audio.Data, wav) || r.Audio.Filename != "speech.wav" || r.Audio.MIMEType != "audio/wav" ||
		string(r.Extra.Of(Name)["x_option"]) != "1" {
		t.Fatalf("%+v", r)
	}
	if &r.Audio.Data[0] != &in.Body[bytes.Index(in.Body, wav)] {
		t.Error("the file's bytes were copied")
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 || len(d.Notes) > 0 {
		t.Fatal(d.Issues, d.Notes)
	}
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || out.Path != Path {
		t.Fatal(err)
	}
	back, err := codec{}.DecodeRequest(out.Inbound())
	if err != nil || !bytes.Equal(back.Audio.Data, wav) || back.Audio.Filename != "speech.wav" || string(back.Extra.Of(Name)["x_option"]) != "1" {
		t.Fatal(err, back)
	}
	if p, err := (codec{}).Peek(in); err != nil || p != (wire.Peek{}) {
		t.Error(p, err)
	}
	if _, err := (codec{}).DecodeRequest(upload(t, "x", "1", "x", "2")); err == nil {
		t.Error("a field named twice decoded")
	}
}

func TestCheck(t *testing.T) {
	temp := 0.2
	r := &neutral.TranscriptionRequest{Model: "asr", Audio: neutral.Media{URL: "https://example.com/a.wav"}, Task: neutral.TaskTranslate,
		Languages: []string{"en"}, Prompt: "p", Format: "srt", Temperature: &temp, Stream: neutral.FramingEvents}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"audio", "media_source_unrepresentable"}, {"task", "operation_unrepresentable"},
		{"stream", "field_unrepresentable"}, {"languages", "field_unrepresentable"}, {"prompt", "field_unrepresentable"},
		{"format", "field_unrepresentable"}, {"temperature", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
	if len(d.Notes) != 1 || d.Notes[0].Code != "model_not_on_wire" {
		t.Error(d.Notes)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "audio", "field_required") {
		t.Error(d.Issues)
	}
	// the same issues in the same order every time
	var first []wire.Issue
	for i := 0; i < 5; i++ {
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if first == nil {
			first = d.Issues
		}
		for j := range first {
			if d.Issues[j].Path != first[j].Path {
				t.Fatal("issue order differs")
			}
		}
	}
}

func TestCheckService(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cat.Provider("deepseek")
	var m *catalog.Model
	for _, s := range p.Services {
		if s.Key == "asr" {
			if m, err = s.Target(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if m == nil {
		t.Fatal("no asr service in the catalog")
	}
	big := neutral.Media{MIMEType: "audio/wav", Data: make([]byte, 9<<20)}
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Audio: big}, wire.EncodeOptions{Model: m}, d)
	if !dialecttest.Has(d, "audio", "media_too_large") {
		t.Error(d.Issues)
	}
}

func TestResponse(t *testing.T) {
	r, err := ASR.DecodeResponse(http.Header{"Content-Type": {"application/json"}}, []byte(docResponse))
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "What is the weather like in Shanghai today?" || *r.Seconds != "3.2" || r.Usage.Units["audio_in_duration"] != "3.2" ||
		r.Usage.Raw != nil {
		t.Fatalf("%+v %+v", r, r.Usage)
	}
	b, losses, err := ASR.EncodeResponse(http.Header{}, r)
	if err != nil || len(losses) > 0 {
		t.Fatal(err, losses)
	}
	jsontest.Same(t, "response", []byte(docResponse), b)

	// a duration finer than a millisecond is not written
	s := neutral.Decimal("1.2345")
	if _, _, err := ASR.EncodeResponse(http.Header{}, &neutral.TranscriptionResponse{Text: "x", Seconds: &s}); err == nil {
		t.Error("a duration finer than milliseconds written")
	}
	for _, bad := range []string{`{"text":"x","text":"y"}`} { // a duration_ms that is no count: usageunread_test.go
		if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 200, Body: []byte(bad)}); err == nil {
			t.Error("decoded", bad)
		}
	}
	e := codec{}.DecodeError(&wire.Response{Status: 413, Body: []byte(`too large`)})
	if e.Kind != neutral.ErrTooLarge {
		t.Error(e)
	}
	if e := (codec{}).DecodeError(&wire.Response{Status: 408}); e.Kind != neutral.ErrTimeout {
		t.Error(e)
	}
	w := codec{}.EncodeError(&neutral.Error{Kind: neutral.ErrInvalidRequest, Message: "no file"})
	if w.Status != 400 || !strings.Contains(string(w.Body), "no file") {
		t.Error(w.Status, string(w.Body))
	}
}

func TestPassthrough(t *testing.T) {
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(docResponse))}
	raw, err := ASR.ReadRawResponse(resp)
	if err != nil {
		t.Fatal(err)
	}
	if u := raw.Usage(); u.Units["audio_in_duration"] != "3.2" || u.Raw != nil {
		t.Error(u)
	}
	if string(raw.Body()) != docResponse {
		t.Error("the body changed")
	}
	p := patch.New(patch.Delete(patch.Response, "request_id"))
	got, err := ASR.ScanResponse([]byte(docResponse), dialect.WithPatch(p))
	if err != nil || strings.Contains(string(got.Body()), "request_id") || !strings.Contains(string(got.Body()), "duration_ms") {
		t.Error(err, string(got.Body()))
	}
	if _, err := (codec{}).PatchBody(nil, []byte(docResponse), nil, []patch.Member{{Name: "x", Value: []byte("1")}}); err == nil {
		t.Error("members added to no usage object")
	}
}
