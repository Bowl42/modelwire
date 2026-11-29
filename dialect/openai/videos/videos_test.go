package videos

import (
	"net/http"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/form"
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

// Samples are the examples of OpenAI's API reference and video generation guide, and new-api's.
func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		file, path string
		op         neutral.VideoOperation
	}{
		{"generate_request.json", Path, neutral.VideoGenerate},
		{"edit_request.json", EditPath, neutral.VideoEdit},
		{"extend_request.json", ExtensionPath, neutral.VideoExtend},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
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
			t.Errorf("%s: path %s", tc.file, w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: ExtensionPath, Body: read(t, "extend_request.json")})
	if *r.Seconds != 8 || len(r.Inputs) != 1 || r.Inputs[0].Role != neutral.RoleSource || sourceID(r.Inputs[0]) != "video_abc123" {
		t.Errorf("%+v", r)
	}
	// a remix names the video in its path
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "videos/video_123/remix", Body: []byte(`{"prompt":"p"}`)})
	if err != nil || r.Operation != neutral.VideoEdit || sourceID(r.Inputs[0]) != "video_123" {
		t.Fatalf("%+v %v", r, err)
	}
	w, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if w.Path != "videos/video_123/remix" {
		t.Error(w.Path)
	}
	jsontest.Same(t, "remix", []byte(`{"prompt":"p"}`), w.Body.Flat())
	// an edit without the completed video's id has nothing to name
	edit := &neutral.VideoRequest{Operation: neutral.VideoEdit, Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleSource, Kind: "video", Media: neutral.Media{URL: "https://example.com/a.mp4"}}}}
	if _, err := (codec{}).EncodeRequest(edit, wire.EncodeOptions{}); err == nil {
		t.Error("an edit without a video id encoded")
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(edit, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "source_video_required") || !dialecttest.Has(d, "inputs[0]", "input_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}
	for _, is := range d.Issues {
		if is.Code == "source_video_required" && (is.Kind != wire.Required || len(is.Actions) != 0) {
			t.Errorf("%+v", is)
		}
	}
}

// The guide's multipart request: input_reference is the first frame, as a file.
func TestMultipart(t *testing.T) {
	var f form.Form
	f.Add("prompt", "She turns around and smiles, then slowly walks out of the frame.")
	f.Add("model", "sora-2-pro")
	f.Add("size", "1280x720")
	f.Add("seconds", "8")
	f.AddFile("input_reference", "sample_720p.jpeg", "image/jpeg", []byte{0xff, 0xd8, 0xff})
	body, ct, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	in := &wire.Inbound{Method: "POST", Path: Path, Headers: http.Header{"Content-Type": {ct}}, Body: body.Flat()}
	if p, err := (codec{}).Peek(in); err != nil || p.Model != "sora-2-pro" {
		t.Fatal(p, err)
	}
	r, err := codec{}.DecodeRequest(in)
	if err != nil || r.Model != "sora-2-pro" || *r.Seconds != 8 || r.Inputs[0].Role != neutral.RoleFirstFrame || r.Inputs[0].Media.MIMEType != "image/jpeg" {
		t.Fatalf("%+v %v", r, err)
	}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) > 0 || !form.IsMultipart(w.Headers.Get("Content-Type")) {
		t.Fatal(d.Issues, w.Headers)
	}
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || back.Prompt != r.Prompt || string(back.Inputs[0].Media.Data) != string(r.Inputs[0].Media.Data) {
		t.Errorf("%+v %v", back, err)
	}
	// from another dialect, a first frame by URL goes in the JSON form
	r = &neutral.VideoRequest{Model: "m", Prompt: "p", AspectRatio: "16:9", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}}}}
	w, d = dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "aspect_ratio", "field_unrepresentable") {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "url frame", []byte(`{"model":"m","prompt":"p","input_reference":{"image_url":"https://example.com/a.png"}}`), w.Body.Flat())
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"start_response.json", "poll_response.json", "poll_error_response.json"} {
		body := read(t, file)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if j.Status != neutral.JobCompleted || j.Videos[0].Media.URL != "https://example.com/video.mp4" || *j.Videos[0].Seconds != 5 || j.ExpiresAt != 1641081600 {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "start_response.json")))
	if j.Status != neutral.JobPending || j.ID != "video_123" || len(j.Videos) != 0 {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_error_response.json")))
	if j.Error == nil || j.Error.Code != "code" {
		t.Errorf("%+v", j)
	}
	e := codec{}.DecodeError(&wire.Response{Status: 404, Body: read(t, "error_body.json")})
	if e.Kind != neutral.ErrNotFound || e.Message != "Task not found" || e.Param != "task_id" {
		t.Errorf("%+v", e)
	}
}

func TestJobs(t *testing.T) {
	c := codec{}
	if id, ok := c.DecodePoll(c.EncodePoll("video_123").Inbound()); !ok || id != "video_123" {
		t.Error(id, ok)
	}
	if id, ok := c.DecodeCancel(c.EncodeCancel("video_123").Inbound()); !ok || id != "video_123" {
		t.Error(id, ok)
	}
	if _, ok := c.DecodePoll(c.EncodeCancel("video_123").Inbound()); ok {
		t.Error("a delete taken for a poll")
	}
	cw := c.EncodeContent("video_123", 0)
	if cw.Path != "videos/video_123/content" {
		t.Error(cw.Path)
	}
	if id, _, ok := c.DecodeContent(cw.Inbound()); !ok || id != "video_123" {
		t.Error(id, ok)
	}
	if _, _, ok := c.DecodeContent(&wire.Inbound{Method: "GET", Path: "videos/video_123/content?variant=thumbnail"}); ok {
		t.Error("a thumbnail taken for the job's output")
	}
	if _, ok := c.DecodePoll(cw.Inbound()); ok {
		t.Error("a content request taken for a poll")
	}
	x, err := c.DecodeCancelled(wire.JSONResponse(read(t, "delete_answer.json")))
	if err != nil || x.ID != "id" || x.Done != neutral.CancelDeleted {
		t.Fatal(x, err)
	}
	w, _ := c.EncodeCancelled(x)
	jsontest.Same(t, "delete", read(t, "delete_answer.json"), w.Body)

	limit := 20
	lw := c.EncodeList(&neutral.JobQuery{Page: &neutral.Page{After: "video_1", Limit: &limit, Order: "desc"}})
	if lw.Path != "videos?after=video_1&limit=20&order=desc" {
		t.Error(lw.Path)
	}
	if q, ok := c.DecodeList(lw.Inbound()); !ok || q.Page.After != "video_1" || *q.Page.Limit != 20 || q.Page.Order != "desc" {
		t.Error(q, ok)
	}
	p, err := c.DecodeJobs(wire.JSONResponse(read(t, "list_page.json")))
	if err != nil || len(p.Jobs) != 1 || p.Jobs[0].Status != neutral.JobCompleted || p.Jobs[0].Created != 1712697600 || p.HasMore {
		t.Fatalf("%+v %v", p, err)
	}
	pw, _ := c.EncodeJobs(p)
	jsontest.Same(t, "list", read(t, "list_page.json"), pw.Body)
}
