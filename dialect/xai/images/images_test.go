package images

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
	for _, tc := range []struct{ file, path string }{{"generate_request.json", GenerationsPath}, {"edit_request.json", EditsPath}} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.path, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) > 0 {
			t.Fatal(d.Issues)
		}
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if w.Path != tc.path {
			t.Errorf("path %s, want %s", w.Path, tc.path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"response.json", "poll_response.json"} {
		body := read(t, file)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if r.Job.Status != neutral.JobCompleted || r.Job.ID != "e5b1b4d4-7b6a-4a0e-9c0d-7f3c7d8a1b2c" || len(r.Images) != 1 {
		t.Errorf("%+v", r)
	}
	// a pending poll answers 202
	w, _ := codec{}.EncodeResponse(&neutral.ImageResponse{Job: &neutral.Job{ID: "x", Status: neutral.JobPending}}, wire.ResponseOptions{})
	if w.Status != 202 {
		t.Errorf("status %d", w.Status)
	}
	// a failed one carries the error
	r, _ = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"request_id":"x","status":"failed","error":{"code":"invalid_argument","message":"Prompt cannot be empty."}}`)))
	if r.Job.Status != neutral.JobFailed || r.Job.Error.Kind != neutral.ErrInvalidRequest {
		t.Errorf("%+v", r.Job)
	}
	// usage with the cost in ticks
	r, _ = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"data":[{"b64_json":"iVBORw0KGgo=","mime_type":"image/jpeg"}],
		"usage":{"cost_in_usd_ticks":200000000,"input_tokens":12,"input_tokens_details":{"cached_tokens":0,"image_tokens":0,"text_tokens":12},
		"output_tokens":1300,"output_tokens_details":{"image_tokens":1024,"reasoning_tokens":200,"text_tokens":76},"total_tokens":1312}}`)))
	if u := r.Usage; u.Cost.Amount != "0.02" || u.Cost.Currency != "USD" || u.ReasoningTokens != 200 || u.OutputByModality["image"] != 1024 || u.Units["images_out"] != "1" {
		t.Errorf("%+v %+v", u, u.Cost)
	}
	w, _ = codec{}.EncodeResponse(r, wire.ResponseOptions{})
	jsontest.Same(t, "usage", []byte(`{"data":[{"b64_json":"iVBORw0KGgo=","mime_type":"image/jpeg"}],
		"usage":{"cost_in_usd_ticks":200000000,"input_tokens":12,"input_tokens_details":{"cached_tokens":0,"image_tokens":0,"text_tokens":12},
		"output_tokens":1300,"output_tokens_details":{"image_tokens":1024,"reasoning_tokens":200,"text_tokens":76},"total_tokens":1312}}`), w.Body)
}

func TestPoll(t *testing.T) {
	w := codec{}.EncodePoll("e5b1")
	if w.Method != "GET" || w.Path != "images/e5b1" {
		t.Errorf("%+v", w)
	}
	if id, ok := (codec{}).DecodePoll(w.Inbound()); !ok || id != "e5b1" {
		t.Errorf("%s %v", id, ok)
	}
	if _, ok := (codec{}).DecodePoll(&wire.Inbound{Method: "POST", Path: GenerationsPath}); ok {
		t.Error("a generation is not a poll")
	}
}

func TestFit(t *testing.T) {
	cat, _ := embedded.Catalog()
	m, _ := cat.Model("grok-imagine-image-2.0")
	v, _ := m.For(Name)
	r := &neutral.ImageRequest{Model: "grok-imagine-image-2.0", Prompt: "p", Resolution: "4k", AspectRatio: "16:9", Quality: "high"}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: v})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "resolution", "") || !dialecttest.Has(d, "quality", "") {
		t.Fatalf("%v", d.Issues)
	}
	jsontest.Same(t, "fitted", []byte(`{"model":"grok-imagine-image-2.0","prompt":"p","aspect_ratio":"16:9"}`), w.Body.Flat())
}

// A reference image goes as an image to edit (its role set to source); a mask, a size have no place.
func TestIssues(t *testing.T) {
	r := &neutral.ImageRequest{Model: "grok-imagine-image-2.0", Prompt: "p", Size: "1024x1024", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}},
		{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://example.com/m.png"}},
	}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if !dialecttest.Has(d, "inputs[0].role", "input_role_unrepresentable") || !dialecttest.Has(d, "inputs[1]", "input_unrepresentable") ||
		!dialecttest.Has(d, "size", "field_unrepresentable") {
		t.Errorf("%v", d.Issues)
	}
	jsontest.Same(t, "edit", []byte(`{"model":"grok-imagine-image-2.0","prompt":"p","image":{"url":"https://example.com/a.png"}}`), w.Body.Flat())
}
