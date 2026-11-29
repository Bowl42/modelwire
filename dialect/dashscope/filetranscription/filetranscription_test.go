package filetranscription

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples, from https://www.alibabacloud.com/help/en/model-studio/fun-asr-recorded-speech-recognition-restful-api:
// request.json (basic call), hotwords_request.json (inline hotwords), submit.json, poll.json (success
// example) and result.json (recognition result, with the page's // comments and its "other content is
// omitted" note removed). poll_failed.json is the page's error example, which shows the output object
// bare: it is wrapped in {"output": ...} as the success example has it.

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequests(t *testing.T) {
	c := codec{}
	for _, f := range []string{"request.json", "hotwords_request.json"} {
		body := read(t, f)
		r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(f, err)
		}
		if r.Audio.URL != "{YOUR_AUDIO_URL}" || !r.Deferred {
			t.Fatalf("%s: %+v", f, r)
		}
		w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(f, d.Issues)
		}
		jsontest.Same(t, f, body, w.Body.Flat())
		if w.Headers.Get("X-Dashscope-Async") != "enable" {
			t.Errorf("%s: %v", f, w.Headers)
		}
	}
	r, _ := c.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "hotwords_request.json")})
	if len(r.Keywords) != 2 || r.Keywords[0].Text != "John Smith" || *r.Keywords[1].Weight != 5 {
		t.Errorf("%+v", r.Keywords)
	}
	// a request from another dialect: parameters always written
	on := true
	w, err := c.EncodeRequest(&neutral.TranscriptionRequest{Model: "paraformer-v2", Audio: neutral.Media{URL: "https://x/a.wav"}, Diarize: &on}, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "neutral", []byte(`{"model":"paraformer-v2","input":{"file_urls":["https://x/a.wav"]},"parameters":{"diarization_enabled":true}}`), w.Body.Flat())
	w, _ = c.EncodeRequest(&neutral.TranscriptionRequest{Model: "fun-asr", Audio: neutral.Media{URL: "u"}}, wire.EncodeOptions{})
	jsontest.Same(t, "empty parameters", []byte(`{"model":"fun-asr","input":{"file_urls":["u"]},"parameters":{}}`), w.Body.Flat())

	d := &wire.Diagnosis{}
	c.CheckRequest(&neutral.TranscriptionRequest{Audio: neutral.Media{Data: []byte{1}}, Task: neutral.TaskTranslate,
		Keywords: []neutral.Keyword{{Text: "a"}}, Stream: neutral.FramingEvents}, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"audio", "media_source_unrepresentable"}, {"task", "operation_unrepresentable"},
		{"keywords[0].weight", "field_required"}, {"stream", "stream_unsupported"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
	clean := &neutral.TranscriptionRequest{Model: "fun-asr", Audio: neutral.Media{URL: "u"}, Languages: []string{"en"}}
	if n := testing.AllocsPerRun(100, func() { c.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean check allocates %v times", n)
	}
}

func TestJobs(t *testing.T) {
	c := codec{}
	for _, tc := range []struct {
		file   string
		status neutral.JobStatus
		result bool
	}{{"submit.json", neutral.JobPending, false}, {"poll.json", neutral.JobCompleted, true}, {"poll_failed.json", neutral.JobFailed, false}} {
		body := read(t, tc.file)
		r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Job.Status != tc.status || (r.Result != nil) != tc.result {
			t.Errorf("%s: %+v %+v", tc.file, r.Job, r.Result)
		}
		d := &wire.Diagnosis{}
		w, err := c.EncodeResponse(r, wire.ResponseOptions{Diag: d})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		jsontest.Same(t, tc.file, body, w.Body)
		if len(d.Issues) > 0 {
			t.Errorf("%s: %v", tc.file, d.Issues)
		}
	}
	r, _ := c.DecodeResponse(&wire.Response{Status: 200, Body: read(t, "poll.json")})
	if r.Usage.Units["audio_in_duration"] != "9" {
		t.Errorf("%+v", r.Usage)
	}
	r, _ = c.DecodeResponse(&wire.Response{Status: 200, Body: read(t, "poll_failed.json")})
	if r.Job.Error == nil || r.Job.Error.Code != "FILE_DOWNLOAD_FAILED" || r.Job.Detail != "SUCCEEDED" {
		t.Errorf("%+v", r.Job)
	}
	if p := c.EncodePoll("abc"); p.Path != "api/v1/tasks/abc" || p.Method != "GET" {
		t.Errorf("%+v", p)
	}
	if id, ok := c.DecodePoll(&wire.Inbound{Method: "GET", Path: "/api/v1/tasks/abc"}); !ok || id != "abc" {
		t.Error(id, ok)
	}
}

func TestScanBody(t *testing.T) {
	body := read(t, "poll.json")
	sc, err := codec{}.ScanBody(body)
	if err != nil || sc.Usage == nil || sc.Usage.Units["audio_in_duration"] != "9" {
		t.Errorf("%+v %v", sc, err)
	}
	out, err := codec{}.PatchBody(nil, body, nil, nil)
	if err != nil || string(out) != string(body) {
		t.Errorf("patched without a patch: %v", err)
	}
}

func TestResultFile(t *testing.T) {
	body := read(t, "result.json")
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(body)
	_ = zw.Close()
	for _, tc := range []struct {
		r io.Reader
		h http.Header
	}{{bytes.NewReader(body), http.Header{}}, {bytes.NewReader(gz.Bytes()), http.Header{"Content-Encoding": {"gzip"}}}} {
		r, err := codec{}.ReadResultFile(tc.r, tc.h, wire.BodyLimits{})
		if err != nil {
			t.Fatal(err)
		}
		if r.Text != "Hello world, this is Alibaba Speech Lab." || *r.Seconds != "3.834" || len(r.Segments) != 1 || len(r.Words) != 2 {
			t.Fatalf("%+v", r)
		}
		s := r.Segments[0]
		if s.ID != "1" || s.Start != 0.1 || s.End != 3.82 || s.Speaker != "0" || *s.Channel != 0 || !s.Final {
			t.Errorf("%+v", s)
		}
		if w := r.Words[1]; w.Text != "world" || w.SegmentID != "1" || string(w.Extra[Name]["punctuation"]) != `", "` {
			t.Errorf("%+v", w)
		}
	}
	if _, err := (codec{}).ReadResultFile(bytes.NewReader(body), http.Header{}, wire.BodyLimits{Rest: 16}); err == nil {
		t.Error("a file past the bound read")
	}
}

// The result file always holds sentence and word timings: word and segment timings are noted as asked
// (nothing is sent for them), another granularity is unrepresentable.
func TestCheckTimestamps(t *testing.T) {
	for _, tc := range []struct {
		ts           []string
		issue, noted bool
	}{{[]string{"word"}, false, true}, {[]string{"word", "segment"}, false, true}, {[]string{"character"}, true, false}, {nil, false, false}} {
		d := &wire.Diagnosis{}
		r := &neutral.TranscriptionRequest{Model: "fun-asr", Audio: neutral.Media{URL: "u"}, Timestamps: tc.ts}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		noted := len(d.Notes) == 1 && d.Notes[0].Path == "timestamps" && d.Notes[0].Code == "as_asked"
		if dialecttest.Has(d, "timestamps", "field_unrepresentable") != tc.issue || noted != tc.noted || len(d.Issues) > 1 {
			t.Errorf("%v: issues %v notes %v", tc.ts, d.Issues, d.Notes)
		}
		if w, err := (codec{}).EncodeRequest(r, wire.EncodeOptions{}); err != nil || bytes.Contains(w.Body.Flat(), []byte("word")) {
			t.Errorf("%v: %v", tc.ts, err)
		}
	}
}
