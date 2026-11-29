package images

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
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

// Request samples are the "Full Example" inputs of the endpoints' pages (fal.ai/models/<id>/llms.txt).
func TestRequests(t *testing.T) {
	for _, tc := range []struct{ file, model string }{
		{"seedream55_request.json", "bytedance/seedream/v5.5/text-to-image"},
		{"seedream55_edit_request.json", "bytedance/seedream/v5.5/edit"},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.model, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(tc.file, err, d.Issues)
		}
		if w.Path != tc.model {
			t.Error(w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "bytedance/seedream/v5.5/edit", Body: read(t, "seedream55_edit_request.json")})
	if len(r.Inputs) != 3 || r.Inputs[0].Role != neutral.RoleSource || r.Extra.Of(Name)["image_size"] == nil || *r.N != 1 || r.Format != "png" {
		t.Errorf("%+v", r)
	}
	n := 2
	w, _ := codec{}.EncodeRequest(&neutral.ImageRequest{Model: "o/a", Prompt: "p", N: &n, Size: "1024x768", Deliver: neutral.DeliverData,
		Inputs: []neutral.MediaInput{{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}}}},
		wire.EncodeOptions{})
	jsontest.Same(t, "neutral", []byte(`{"prompt":"p","image_urls":["https://example.com/a.png"],"num_images":2,
		"image_size":{"width":1024,"height":768},"sync_mode":true}`), w.Body.Flat())
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || back.Size != "1024x768" || back.Deliver != neutral.DeliverData {
		t.Errorf("%+v %v", back, err)
	}
	// An endpoint whose parameters name image_url takes one image there.
	m := &catalog.Model{ID: "o/a/edit", Parameters: []catalog.Parameter{{Name: "image_url", Input: "text"}}}
	w, d := dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Model: m.ID, Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}},
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/b.png"}}}}, wire.EncodeOptions{Model: m})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "inputs[1]", "input_unrepresentable") {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "single", []byte(`{"prompt":"p","image_url":"https://example.com/a.png"}`), w.Body.Flat())
	// a reference goes in the images to edit, its role set to source; without a model there is no path
	w, d = dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Model: "o/a", Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/b.png"}}}}, wire.EncodeOptions{})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "inputs[0].role", "input_role_unrepresentable") {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "reference", []byte(`{"prompt":"p","image_urls":["https://example.com/b.png"]}`), w.Body.Flat())
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.ImageRequest{Prompt: "p"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "model", "model_required") {
		t.Error(d.Issues)
	}
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"submit_response.json", "seedream55_result.json"} {
		body := read(t, file)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "submit_response.json")))
	if r.Job == nil || r.Job.Status != neutral.JobPending || len(r.Images) != 0 {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "seedream55_result.json")))
	if r.Job != nil || len(r.Images) != 1 || r.Images[0].Media.URL == "" {
		t.Errorf("%+v", r)
	}
	// A result with file details and a single image, and an inline (sync_mode) one.
	for _, body := range []string{
		`{"image":{"url":"https://v3.fal.media/files/x.png","content_type":"image/png","file_name":"x.png","file_size":1024,"width":512,"height":512},"seed":7}`,
		`{"images":[{"url":"data:image/png;base64,iVBORw0KGgo=","content_type":"image/png","width":1,"height":1}],"has_nsfw_concepts":[false]}`,
	} {
		r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(body)))
		if err != nil || len(r.Images) != 1 {
			t.Fatal(err, r)
		}
		w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		jsontest.Same(t, body, []byte(body), w.Body)
	}
}

func TestPaths(t *testing.T) {
	c := codec{}
	id := "bytedance/seedream/requests/r1"
	if got, ok := c.DecodePoll(c.EncodePoll(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	if got, ok := c.DecodeResult(c.EncodeResult(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	if got, ok := c.DecodeCancel(c.EncodeCancel(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
}
