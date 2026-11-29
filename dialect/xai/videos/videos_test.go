package videos

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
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

func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		file, path string
		op         neutral.VideoOperation
	}{
		{"generate_request.json", GenerationPath, neutral.VideoGenerate},
		{"frames_request.json", GenerationPath, neutral.VideoGenerate},
		{"reference_request.json", GenerationPath, neutral.VideoGenerate},
		{"edit_request.json", EditPath, neutral.VideoEdit},
		{"extend_request.json", ExtensionPath, neutral.VideoExtend},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.path, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if r.Operation != tc.op {
			t.Errorf("%s: %s", tc.file, r.Operation)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) > 0 {
			t.Fatal(tc.file, d.Issues)
		}
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if w.Path != tc.path {
			t.Errorf("path %s", w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: GenerationPath, Body: read(t, "reference_request.json")})
	if len(r.Inputs) != 5 || r.Inputs[4].Voice == nil || r.Inputs[4].Voice.ID != "leo" || r.Inputs[0].Role != neutral.RoleReference || *r.Seconds != 8 {
		t.Errorf("%+v", r)
	}
	// "seconds" and string durations are taken as the API takes them, and written back so
	r, err := codec{}.DecodeRequest(&wire.Inbound{Path: GenerationPath, Body: []byte(`{"model":"m","prompt":"p","seconds":"8"}`)})
	if err != nil || *r.Seconds != 8 {
		t.Fatal(err)
	}
	w, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "seconds", []byte(`{"model":"m","prompt":"p","seconds":"8"}`), w.Body.Flat())
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"start_response.json", "poll_response.json", "poll_failed.json"} {
		body := read(t, file)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if j.Status != neutral.JobCompleted || j.Videos[0].Media.URL == "" || j.Usage.Units["video_out_seconds"] != "6" {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_failed.json")))
	if j.Status != neutral.JobFailed || j.Error.Code != "invalid_argument" || j.Error.Kind != neutral.ErrInvalidRequest {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"status":"pending","progress":40}`)))
	if j.Status != neutral.JobRunning || *j.Progress != 40 {
		t.Errorf("%+v", j)
	}
	w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
	jsontest.Same(t, "pending", []byte(`{"status":"pending","progress":40}`), w.Body)
	if id, ok := (codec{}).DecodePoll(codec{}.EncodePoll("a3d1").Inbound()); !ok || id != "a3d1" {
		t.Error(id, ok)
	}
}

func TestFit(t *testing.T) {
	cat, _ := embedded.Catalog()
	m, _ := cat.Model("grok-imagine-video-1.5")
	v, _ := m.For(Name)
	s := 20.0
	r := &neutral.VideoRequest{Model: "grok-imagine-video-1.5", Prompt: "p", Seconds: &s, Resolution: "1080p",
		Inputs: []neutral.MediaInput{{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}}}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: v})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "seconds", "") || !dialecttest.Has(d, "resolution", "") { // 20 s is over 15; reference-to-video is not made at 1080p
		t.Fatalf("%v", d.Issues)
	}
	jsontest.Same(t, "fitted", []byte(`{"model":"grok-imagine-video-1.5","prompt":"p","reference_images":[{"url":"https://example.com/a.png"}]}`), w.Body.Flat())
}

// An edit takes one source video (the last is sent), keeps the source's length, and needs the video.
func TestIssues(t *testing.T) {
	s := 5.0
	r := &neutral.VideoRequest{Model: "m", Prompt: "p", Operation: neutral.VideoEdit, Seconds: &s, Inputs: []neutral.MediaInput{
		{Role: neutral.RoleSource, Kind: "video", Media: neutral.Media{URL: "https://example.com/a.mp4"}},
		{Role: neutral.RoleSource, Kind: "video", Media: neutral.Media{URL: "https://example.com/b.mp4"}},
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/f.png"}},
	}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	for _, x := range []struct{ path, code string }{{"inputs[0]", "input_unrepresentable"}, {"inputs[2]", "input_unrepresentable"}, {"seconds", "field_unrepresentable"}} {
		if !dialecttest.Has(d, x.path, x.code) {
			t.Errorf("no %s at %s: %v", x.code, x.path, d.Issues)
		}
	}
	jsontest.Same(t, "edit", []byte(`{"model":"m","prompt":"p","video":{"url":"https://example.com/b.mp4"}}`), w.Body.Flat())
	r.Inputs = r.Inputs[2:]
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "source_video_required") {
		t.Errorf("%v", d.Issues)
	}
	if _, err := (codec{}).EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("an edit without its video encoded")
	}
}
