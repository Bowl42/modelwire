package imagegeneration

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples: the requests, start, poll and error bodies are copied from
// https://help.aliyun.com/zh/model-studio/wan-image-generation-and-editing-api-reference (wan2.7) and
// https://help.aliyun.com/zh/model-studio/wan-image-generation-api-reference (wan2.6-image);
// interleave_response.json is assembled from the latter's field list (content items of type text and
// image), as the page prints no interleaved answer.

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequests(t *testing.T) {
	for file, inputs := range map[string]int{"t2i_request.json": 0, "edit_request.json": 2, "bbox_request.json": 2,
		"edit26_request.json": 2, "interleave_request.json": 0} {
		body := read(t, file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(file, err)
		}
		if len(r.Inputs) != inputs || r.Prompt == "" || !r.Deferred {
			t.Errorf("%s: %+v", file, r)
		}
		w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(file, d.Issues)
		}
		if w.Path != Path || w.Headers.Get("X-Dashscope-Async") != "enable" {
			t.Errorf("%s: %+v", file, w)
		}
		jsontest.Same(t, file, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "interleave_request.json")})
	if r.Size != "1280x1280" || r.Resolution != "" {
		t.Errorf("size %q resolution %q", r.Size, r.Resolution)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "t2i_request.json")})
	if r.Resolution != "2K" || *r.N != 1 {
		t.Errorf("%+v", r)
	}
}

func TestForeignRequest(t *testing.T) {
	n := 2
	r := &neutral.ImageRequest{Model: "wan2.7-image", Prompt: "a cat", N: &n, Size: "1024x1024", Quality: "high",
		Inputs: []neutral.MediaInput{{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{URL: "https://x/a.png"}},
			{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://x/m.png"}}}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "inputs[1]", "input_unrepresentable") || !dialecttest.Has(d, "quality", "field_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}
	want := `{"model":"wan2.7-image","input":{"messages":[{"role":"user","content":[{"image":"https://x/a.png"},{"text":"a cat"}]}]},"parameters":{"n":2,"size":"1024*1024"}}`
	jsontest.Same(t, "foreign", []byte(want), w.Body.Flat())
}

func TestResponses(t *testing.T) {
	for file, images := range map[string]int{"start_response.json": 0, "poll_response.json": 1,
		"poll26_response.json": 2, "interleave_response.json": 2} {
		body := read(t, file)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(file, err)
		}
		if r.Job == nil || r.Job.ID == "" || len(r.Images) != images {
			t.Errorf("%s: %+v", file, r)
		}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(file, err)
		}
		jsontest.Same(t, file, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if r.Job.Status != neutral.JobCompleted || r.Usage.Units["images_out"] != "1" || r.Size != "2976x1408" ||
		r.Usage.InputTokens != 11015 || r.Images[0].Media.URL == "" {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "start_response.json")))
	if r.Job.Status != neutral.JobPending {
		t.Errorf("%+v", r.Job)
	}
	// From another dialect: one choice per image.
	w, err := codec{}.EncodeResponse(&neutral.ImageResponse{Images: []neutral.Image{{Media: neutral.Media{URL: "https://x/1.png"}}},
		Job: &neutral.Job{ID: "t1", Status: neutral.JobCompleted}}, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"output":{"task_id":"t1","task_status":"SUCCEEDED","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":[{"image":"https://x/1.png","type":"image"}]}}]}}`
	jsontest.Same(t, "foreign response", []byte(want), w.Body)
}

func TestErrorAndPoll(t *testing.T) {
	e := codec{}.DecodeError(&wire.Response{Status: 400, Body: read(t, "error.json")})
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "InvalidParameter" {
		t.Errorf("%+v", e)
	}
	jsontest.Same(t, "error", read(t, "error.json"), codec{}.EncodeError(e).Body)
	p := codec{}.EncodePoll("abc")
	if p.Method != "GET" || p.Path != "api/v1/tasks/abc" {
		t.Errorf("%+v", p)
	}
	if id, ok := (codec{}).DecodePoll(p.Inbound()); !ok || id != "abc" {
		t.Error(id, ok)
	}
	if lc, err := wire.CodecOf[wire.ImageCodec](Name); err != nil || lc.Name() != Name {
		t.Error(err)
	}
}
