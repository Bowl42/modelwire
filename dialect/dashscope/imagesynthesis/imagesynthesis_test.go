package imagesynthesis

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples: every body is copied from https://help.aliyun.com/zh/model-studio/text-to-image-v2-api-reference.

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequests(t *testing.T) {
	for _, file := range []string{"request.json", "negative_request.json"} {
		body := read(t, file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(file, err)
		}
		if r.Prompt == "" || r.Size == "" || *r.N != 1 {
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
	_, d := dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Prompt: "x", Inputs: []neutral.MediaInput{{Role: neutral.RoleSource, Kind: "image"}}}, wire.EncodeOptions{})
	if len(d.Issues) != 1 {
		t.Error(d.Issues)
	}
	if _, err := (codec{}).EncodeRequest(&neutral.ImageRequest{}, wire.EncodeOptions{}); err == nil {
		t.Error("no prompt taken")
	}
}

func TestResponses(t *testing.T) {
	for _, tc := range []struct {
		file   string
		status neutral.JobStatus
		images int
	}{
		{"start_response.json", neutral.JobPending, 0}, {"poll_response.json", neutral.JobCompleted, 1},
		{"poll_failed.json", neutral.JobFailed, 0}, {"poll_partial.json", neutral.JobCompleted, 2},
		{"poll_expired.json", neutral.JobExpired, 0},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Job == nil || r.Job.Status != tc.status || len(r.Images) != tc.images {
			t.Errorf("%s: %+v", tc.file, r)
		}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		jsontest.Same(t, tc.file, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if r.Images[0].RevisedPrompt == "" || r.Usage.Units["images_out"] != "1" {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_failed.json")))
	if r.Job.Error == nil || r.Job.Error.Code != "InvalidParameter" || r.Job.Error.Kind != neutral.ErrInvalidRequest {
		t.Errorf("%+v", r.Job)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_partial.json")))
	if r.Images[1].Media.URL != "" || r.Images[1].Extra.Of(Name)["code"] == nil {
		t.Errorf("%+v", r.Images[1])
	}
}

func TestError(t *testing.T) {
	w := &wire.Response{Status: 401, Body: read(t, "error.json")}
	e := codec{}.DecodeError(w)
	if e.Kind != neutral.ErrAuthentication || e.Code != "InvalidApiKey" {
		t.Errorf("%+v", e)
	}
	if _, err := (codec{}).DecodeResponse(w); err == nil {
		t.Error("error status decoded as a response")
	}
	jsontest.Same(t, "error", read(t, "error.json"), codec{}.EncodeError(e).Body)
}
