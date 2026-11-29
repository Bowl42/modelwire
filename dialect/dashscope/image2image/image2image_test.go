package image2image

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsimage"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples: copied from https://help.aliyun.com/zh/model-studio/wanx-image-edit (imageedit_*),
// https://help.aliyun.com/zh/model-studio/wan-image-edit (i2i_*, start_response.json),
// https://help.aliyun.com/zh/model-studio/image-erase-completion-api-reference (erase_*, error.json),
// https://help.aliyun.com/zh/model-studio/qwen-mt-image-api (mt_*) and
// https://help.aliyun.com/zh/model-studio/wanx-sketch-to-image-api-reference (sketch_*).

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
		file          string
		form          string
		source, masks int
	}{
		{"imageedit_request.json", InputsBaseImageURL, 1, 1},
		{"i2i_request.json", InputsImages, 2, 0},
		{"erase_request.json", InputsImageURL, 1, 2},
		{"mt_request.json", InputsImageURL, 1, 0},
		{"sketch_request.json", InputsSketchURL, 1, 0},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if len(neutral.Inputs(r.Inputs, neutral.RoleSource)) != tc.source || len(neutral.Inputs(r.Inputs, neutral.RoleMask)) != tc.masks {
			t.Errorf("%s: %+v", tc.file, r.Inputs)
		}
		w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(tc.file, d.Issues)
		}
		if w.Path != Path || w.Headers.Get("X-Dashscope-Async") != "enable" {
			t.Errorf("%s: %+v", tc.file, w)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "erase_request.json")})
	if mediawire.Mark(r.Extra, Name, "inputs") != InputsImageURL || r.Inputs[2].Name != "foreground" {
		t.Errorf("%+v", r)
	}
}

func TestForeignRequest(t *testing.T) {
	src := neutral.MediaInput{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{URL: "https://x/a.png"}}
	mask := neutral.MediaInput{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://x/m.png"}}
	for _, tc := range []struct {
		inputs []neutral.MediaInput
		want   string
	}{
		{[]neutral.MediaInput{src}, `{"model":"m","input":{"prompt":"p","images":["https://x/a.png"]}}`},
		{[]neutral.MediaInput{src, mask}, `{"model":"m","input":{"prompt":"p","base_image_url":"https://x/a.png","mask_image_url":"https://x/m.png"}}`},
	} {
		w, d := dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Model: "m", Prompt: "p", Inputs: tc.inputs}, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(d.Issues)
		}
		jsontest.Same(t, "foreign", []byte(tc.want), w.Body.Flat())
	}
	if _, err := (codec{}).EncodeRequest(&neutral.ImageRequest{Prompt: "p"}, wire.EncodeOptions{}); err == nil {
		t.Error("no source taken")
	}
}

func TestResponses(t *testing.T) {
	for _, tc := range []struct {
		file   string
		status neutral.JobStatus
		images int
		form   string
	}{
		{"start_response.json", neutral.JobPending, 0, ""},
		{"imageedit_poll.json", neutral.JobCompleted, 1, dsimage.FormResults},
		{"i2i_poll.json", neutral.JobCompleted, 1, dsimage.FormResults},
		{"erase_poll.json", neutral.JobCompleted, 1, dsimage.FormOutputImageURL},
		{"erase_running.json", neutral.JobRunning, 0, ""},
		{"erase_failed.json", neutral.JobFailed, 0, ""},
		{"mt_poll.json", neutral.JobCompleted, 1, dsimage.FormImageURL},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Job == nil || r.Job.Status != tc.status || len(r.Images) != tc.images || mediawire.Mark(r.Extra, Name, "form") != tc.form {
			t.Errorf("%s: %+v", tc.file, r)
		}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		jsontest.Same(t, tc.file, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "mt_poll.json")))
	if r.Job.Error != nil {
		t.Errorf("a note taken for an error: %+v", r.Job.Error)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "erase_failed.json")))
	if r.Job.Error == nil || r.Job.Error.Kind != neutral.ErrServer {
		t.Errorf("%+v", r.Job.Error)
	}
}

func TestError(t *testing.T) {
	e := codec{}.DecodeError(&wire.Response{Status: 401, Body: read(t, "error.json")})
	if e.Kind != neutral.ErrAuthentication {
		t.Errorf("%+v", e)
	}
	jsontest.Same(t, "error", read(t, "error.json"), codec{}.EncodeError(e).Body)
}
