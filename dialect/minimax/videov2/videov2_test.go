package videov2

// Fixtures are copied from the examples of https://platform.minimax.io/docs/api-reference/video-generation-v2-create.md
// (r2va, i2va; the silent example with the H3-Max extra, callback_url and response_format added),
// .../video-generation-v2-regeneration.md (both forms, aigc_watermark added), .../video-generation-v2-h3-context-ir.md
// (t2va), .../video-generation-v2-query.md (the video, H3-Context-IR (its prompt shortened) and failed
// examples; query_flat.json is the flat form of a running task) and .../video-generation-v2-delete.md.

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

func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		file, path string
		op         neutral.VideoOperation
	}{
		{"r2va_request.json", GenerationPath, neutral.VideoGenerate}, {"i2va_request.json", GenerationPath, neutral.VideoGenerate},
		{"silent_request.json", GenerationPath, neutral.VideoGenerate}, {"regen_task_request.json", RegenerationPath, neutral.VideoRegenerate},
		{"regen_base_request.json", RegenerationPath, neutral.VideoRegenerate}, {"contextir_request.json", ContextIRPath, neutral.VideoRevisePrompt},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Operation != tc.op {
			t.Error(tc.file, r.Operation)
		}
		d := &wire.Diagnosis{Check: true}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || w.Path != tc.path {
			t.Fatal(tc.file, err, d.Issues, w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: GenerationPath, Body: read(t, "r2va_request.json")})
	if len(r.Inputs) != 2 || r.Inputs[1].Kind != "audio" || r.Inputs[1].Role != neutral.RoleReference || *r.Seconds != 5 {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Path: RegenerationPath, Body: read(t, "regen_base_request.json")})
	if r.Inputs[0].Role != neutral.RoleSource {
		t.Errorf("%+v", r)
	}
	// a base video is only for regeneration
	r.Operation = neutral.VideoGenerate
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "inputs[0]", "input_unrepresentable") {
		t.Error(d.Issues)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.VideoRequest{Operation: neutral.VideoExtend, Prompt: "p", Seed: new(int64)}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "operation_invalid") || !dialecttest.Has(d, "seed", "field_unrepresentable") {
		t.Error(d.Issues)
	}
}

func TestResponses(t *testing.T) {
	for _, f := range []string{"start_response.json", "query_video.json", "query_contextir.json", "query_failed.json",
		"query_flat.json", "delete_response.json"} {
		body := read(t, f)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(f, err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, f, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "query_video.json")))
	if j.Status != neutral.JobCompleted || *j.Videos[0].Seconds != 5 || j.Usage.Units["video_out_seconds"] != "5" ||
		j.Usage.Units["images_in"] != "1" || j.Usage.InputTokens != 13500 {
		t.Errorf("%+v %+v", j, j.Usage)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "query_contextir.json")))
	if j.RevisedPrompt == "" || len(j.Videos) != 0 {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "query_failed.json")))
	if j.Status != neutral.JobFailed || j.Error.Kind != neutral.ErrInvalidRequest || j.Error.Code != "1026" {
		t.Errorf("%+v", j.Error)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "delete_response.json")))
	if j.Status != neutral.JobCancelled || j.ID != "424010985738629" {
		t.Errorf("%+v", j)
	}
	if id, ok := (codec{}).DecodePoll(codec{}.EncodePoll("424010985738629").Inbound()); !ok || id != "424010985738629" {
		t.Error(id)
	}
}

func TestFit(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("MiniMax-H3-Lite")
	if !ok {
		t.Fatal("no MiniMax-H3-Lite in the catalog")
	}
	v, _ := m.For(Name)
	s := 20.0
	r := &neutral.VideoRequest{Model: "MiniMax-H3-Lite", Prompt: "A paper boat on a pond.", Seconds: &s, Resolution: "2K"}
	_, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: v})
	if !dialecttest.Has(d, "seconds", "") && !dialecttest.Has(d, "resolution", "") {
		t.Fatal(d.Issues) // 20 s and 2K are outside H3-Lite's modes
	}
}
