package images

// Fixtures are assembled from https://docs.bigmodel.cn/api-reference/模型-api/图像生成 (the request example
// with the schema's other fields; the response schema), .../图像生成异步 (accepted.json) and
// .../查询异步结果 (result.json: the image task's result).

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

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
	body := read(t, "request.json")
	for _, path := range []string{Path, AsyncPath} {
		r, err := codec{}.DecodeRequest(&wire.Inbound{Path: path, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if r.Deferred != (path == AsyncPath) || r.Size != "1280x1280" || r.User != "user_123456" {
			t.Errorf("%+v", r)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || w.Path != path {
			t.Fatal(err, d.Issues, w.Path)
		}
		jsontest.Same(t, path, body, w.Body.Flat())
	}
	n := 2
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.ImageRequest{Model: "cogview-4", Prompt: "p", N: &n, Format: "png"}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 2 || !dialecttest.Has(d, "n", "field_unrepresentable") || !dialecttest.Has(d, "format", "field_unrepresentable") {
		t.Error(d.Issues)
	}
	// one image, by URL, is what Zhipu makes anyway: notes, no issues
	n = 1
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.ImageRequest{Model: "cogview-4", Prompt: "p", N: &n, Deliver: neutral.DeliverURL}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 0 || len(d.Notes) != 2 {
		t.Error(d.Issues, d.Notes)
	}
}

func TestResponses(t *testing.T) {
	for _, f := range []string{"response.json", "accepted.json", "result.json"} {
		body := read(t, f)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		jsontest.Same(t, f, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "result.json")))
	if r.Job.Status != neutral.JobCompleted || len(r.Images) != 1 {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "accepted.json")))
	if r.Job.ID != "20261118102030img001" || r.Job.Status != neutral.JobRunning {
		t.Errorf("%+v", r.Job)
	}
	if id, ok := (codec{}).DecodePoll(codec{}.EncodePoll("x1").Inbound()); !ok || id != "x1" {
		t.Error(id)
	}
}
