package predictlongrunning

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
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

const path = "publishers/google/models/veo-3.1-generate-001:predictLongRunning"

// The samples are the REST request and response bodies of the Veo how-to pages, placeholders for numbers
// and base64 filled in and the pages' JSON typos (a stray colon, unclosed strings) fixed.
func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		file string
		op   neutral.VideoOperation
		n    int
	}{
		{"text_request.json", neutral.VideoGenerate, 0},
		{"image_request.json", neutral.VideoGenerate, 1},
		{"frames_request.json", neutral.VideoGenerate, 2},
		{"reference_request.json", neutral.VideoGenerate, 1},
		{"extend_request.json", neutral.VideoExtend, 1},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Operation != tc.op || len(r.Inputs) != tc.n || r.Model != "veo-3.1-generate-001" || r.Output == nil {
			t.Errorf("%s: %+v", tc.file, r)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(tc.file, err, d.Issues)
		}
		if w.Path != path {
			t.Errorf("path %s", w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: path, Body: read(t, "reference_request.json")})
	if *r.Seconds != 8 || r.AspectRatio != "16:9" || r.Resolution != "720p" || r.Inputs[0].Role != neutral.RoleReference ||
		len(r.Inputs[0].Media.Data) == 0 {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Path: path, Body: read(t, "frames_request.json")})
	if r.Inputs[0].Role != neutral.RoleFirstFrame || r.Inputs[1].Role != neutral.RoleLastFrame || r.Inputs[1].Media.URL != "gs://bucket/last-frame.png" {
		t.Errorf("%+v", r.Inputs)
	}
	// an edit is a source video with a mask; a reference without a type is an asset
	edit := &neutral.VideoRequest{Model: "m", Operation: neutral.VideoEdit, Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleSource, Kind: "video", Media: neutral.Media{URL: "gs://b/v.mp4", MIMEType: "video/mp4"}},
		{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "gs://b/m.png", MIMEType: "image/png"}}}}
	w, err := codec{}.EncodeRequest(edit, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	back, _ := codec{}.DecodeRequest(w.Inbound())
	if back.Operation != neutral.VideoEdit {
		t.Error(back.Operation)
	}
	ref := &neutral.VideoRequest{Model: "m", Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "gs://b/a.png"}},
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}}}}
	w, d := dialecttest.Encode(t, wire.VideoCodec(codec{}), ref, wire.EncodeOptions{})
	jsontest.Same(t, "reference", []byte(`{"instances":[{"prompt":"p","referenceImages":[{"image":{"gcsUri":"gs://b/a.png"},"referenceType":"asset"}]}]}`), w.Body.Flat())
	if len(d.Issues) != 1 || !dialecttest.Has(d, "inputs[1]", "input_unrepresentable") {
		t.Error(d.Issues)
	}
	extend := &neutral.VideoRequest{Model: "m", Operation: neutral.VideoExtend}
	if _, err := (codec{}).EncodeRequest(extend, wire.EncodeOptions{}); err == nil {
		t.Error("an extension without a source encoded")
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(extend, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "source_video_required") {
		t.Error(d.Issues)
	}
	// an input in the wrong form, and a second first frame, which replaces the first
	two := &neutral.VideoRequest{Model: "m", Prompt: "p", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "gs://b/a.png", Filename: "a.png"}},
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "gs://b/b.png"}}}}
	w, d = dialecttest.Encode(t, wire.VideoCodec(codec{}), two, wire.EncodeOptions{})
	jsontest.Same(t, "two", []byte(`{"instances":[{"prompt":"p","image":{"gcsUri":"gs://b/b.png"}}]}`), w.Body.Flat())
	if !dialecttest.Has(d, "inputs[0]", "input_unrepresentable") || !dialecttest.Has(d, "inputs[0].media.filename", "media_field_unrepresentable") {
		t.Error(d.Issues)
	}
}

func TestOperations(t *testing.T) {
	for _, file := range []string{"start_response.json", "poll_response.json"} {
		body := read(t, file)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if j.Status != neutral.JobCompleted || j.Model != "veo-3.1-generate-001" || j.Videos[0].Media.URL != "gs://BUCKET_NAME/TIMESTAMPED_FOLDER/sample_0.mp4" {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "start_response.json")))
	if j.Status != neutral.JobPending || j.ID == "" {
		t.Errorf("%+v", j)
	}
	failed := []byte(`{"name":"projects/p/locations/us-central1/publishers/google/models/m/operations/o","done":true,"error":{"code":3,"message":"bad prompt"}}`)
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(failed))
	if j.Status != neutral.JobFailed || j.Error.Kind != neutral.ErrInvalidRequest || j.Error.Type != "INVALID_ARGUMENT" {
		t.Errorf("%+v %+v", j, j.Error)
	}
	w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
	jsontest.Same(t, "failed", failed, w.Body)
	// the poll goes to the model the operation names, with the name in the body
	p := codec{}.EncodePoll(j.ID)
	if p.Path != "publishers/google/models/m:fetchPredictOperation" || p.Method != "POST" {
		t.Error(p.Path)
	}
	if id, ok := (codec{}).DecodePoll(p.Inbound()); !ok || id != j.ID {
		t.Error(id, ok)
	}
	if id, ok := (codec{}).DecodePoll(&wire.Inbound{Method: "POST", Path: "publishers/google/models/veo-3.1-generate-001:fetchPredictOperation",
		Body: read(t, "fetch_operation.json")}); !ok || id == "" {
		t.Error(id, ok)
	}
	e := codec{}.DecodeError(&wire.Response{Status: 429, Body: []byte(`{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED"}}`)})
	if e.Kind != neutral.ErrRateLimit || e.Type != "RESOURCE_EXHAUSTED" {
		t.Errorf("%+v", e)
	}
	ew := codec{}.EncodeError(e)
	jsontest.Same(t, "error", []byte(`{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED"}}`), ew.Body)
}

func TestCheckCatalog(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("veo-3.1-fast-generate-001")
	if !ok {
		t.Fatal("no model")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	s := 5.0
	r := &neutral.VideoRequest{Model: m.ID, Prompt: "p", Seconds: &s, Resolution: "4k", AspectRatio: "1:1"}
	w, d := dialecttest.Encode(t, wire.VideoCodec(codec{}), r, wire.EncodeOptions{Model: v})
	if len(d.Issues) != 3 { // 5 s, 4k and 1:1 are not offered by the fast model
		t.Fatalf("%v", d.Issues)
	}
	jsontest.Same(t, "fitted", []byte(`{"instances":[{"prompt":"p"}]}`), w.Body.Flat())
}
