package filetrans

import (
	"bytes"
	"net/http"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples, from https://www.alibabacloud.com/help/en/model-studio/qwen-asr-api-reference ("DashScope
// asynchronous invocation"): request.json (the submit curl body), submit.json, running.json,
// succeeded.json, failed.json (the query answers) and result.json (the result file description's
// example), as the page shows them.

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequest(t *testing.T) {
	c := codec{}
	body := read(t, "request.json")
	r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Audio.URL != "{YOUR_AUDIO_URL}" {
		t.Fatalf("%+v", r)
	}
	w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
	w, _ = c.EncodeRequest(&neutral.TranscriptionRequest{Model: "qwen3-asr-flash-filetrans", Audio: neutral.Media{URL: "u"},
		Languages: []string{"en"}, Timestamps: []string{"word"}}, wire.EncodeOptions{})
	jsontest.Same(t, "neutral", []byte(`{"model":"qwen3-asr-flash-filetrans","input":{"file_url":"u"},"parameters":{"language":"en","enable_words":true}}`), w.Body.Flat())
	d = &wire.Diagnosis{}
	c.CheckRequest(&neutral.TranscriptionRequest{Audio: neutral.Media{URL: "u"}, Languages: []string{"en", "zh"}, Keywords: []neutral.Keyword{{Text: "x"}}}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "languages", "field_unrepresentable") || !dialecttest.Has(d, "keywords", "field_unrepresentable") {
		t.Error(d.Issues)
	}
}

func TestJobs(t *testing.T) {
	c := codec{}
	for _, tc := range []struct {
		file   string
		status neutral.JobStatus
	}{{"submit.json", neutral.JobPending}, {"running.json", neutral.JobRunning}, {"succeeded.json", neutral.JobCompleted}, {"failed.json", neutral.JobFailed}} {
		body := read(t, tc.file)
		r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Job.Status != tc.status {
			t.Errorf("%s: %+v", tc.file, r.Job)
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
	r, _ := c.DecodeResponse(&wire.Response{Status: 200, Body: read(t, "succeeded.json")})
	if r.Result == nil || r.Usage.Units["audio_in_duration"] != "3" {
		t.Errorf("%+v %+v", r.Result, r.Usage)
	}
	r, _ = c.DecodeResponse(&wire.Response{Status: 200, Body: read(t, "failed.json")})
	if r.Job.Error == nil || r.Job.Error.Code != "FILE_403_FORBIDDEN" {
		t.Errorf("%+v", r.Job)
	}
}

func TestScanBody(t *testing.T) {
	body := read(t, "succeeded.json")
	sc, err := codec{}.ScanBody(body)
	if err != nil || sc.Usage == nil || sc.Usage.Units["audio_in_duration"] != "3" {
		t.Errorf("%+v %v", sc, err)
	}
	out, err := codec{}.PatchBody(nil, body, nil, nil)
	if err != nil || string(out) != string(body) {
		t.Errorf("patched without a patch: %v", err)
	}
}

func TestResultFile(t *testing.T) {
	r, err := codec{}.ReadResultFile(bytes.NewReader(read(t, "result.json")), http.Header{}, wire.BodyLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Segments) != 2 || r.Seconds != nil || r.Text == "" {
		t.Fatalf("%+v", r)
	}
	s := r.Segments[0]
	if s.ID != "0" || s.Language != "en" || s.Emotion != "happy" || s.Start != 0.24 || s.End != 6.72 {
		t.Errorf("%+v", s)
	}
	if r.Words[0].Text != "Senior " || r.Words[0].SegmentID != "0" {
		t.Errorf("%+v", r.Words[0])
	}
	if string(r.Extra[Name]["audio_info"]) == "" {
		t.Errorf("%v", r.Extra)
	}
}

// The model never labels speakers: Diarize false is noted, true unrepresentable; a file name has no field.
func TestCheckDiarize(t *testing.T) {
	no, yes := false, true
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Audio: neutral.Media{URL: "https://x/a.wav", Filename: "a.wav"}, Diarize: &no}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "audio.filename", "media_field_unrepresentable") {
		t.Errorf("issues: %v", d.Issues)
	}
	if len(d.Notes) != 1 || d.Notes[0].Path != "diarize" || d.Notes[0].Code != "as_asked" {
		t.Errorf("notes: %v", d.Notes)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Audio: neutral.Media{URL: "https://x/a.wav"}, Diarize: &yes}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "diarize", "field_unrepresentable") || len(d.Notes) != 0 {
		t.Errorf("issues %v notes %v", d.Issues, d.Notes)
	}
}
