package image2video

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples: the request, the start answer and both poll answers are copied from
// https://help.aliyun.com/zh/model-studio/videoretalk-api; kf2v_request.json from
// https://help.aliyun.com/zh/model-studio/legacy-image-to-video-by-first-and-last-frame-api-reference.

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequest(t *testing.T) {
	body := read(t, "retalk_request.json")
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Operation != neutral.VideoEdit || len(r.Inputs) != 2 || r.Inputs[0].Kind != "video" || r.Inputs[1].Kind != "audio" ||
		r.Inputs[1].Role != neutral.RoleSource {
		t.Fatalf("%+v", r)
	}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	if w.Path != Path || w.Headers.Get(dsapi.AsyncHeader) != dsapi.Enable {
		t.Errorf("%+v", w)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
}

// A keyframe request decodes to its frames and prompt and encodes back as it came.
func TestKeyframeRequest(t *testing.T) {
	body := read(t, "kf2v_request.json")
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Prompt == "" || len(r.Inputs) != 2 || r.Inputs[0].Role != neutral.RoleFirstFrame || r.Inputs[1].Role != neutral.RoleLastFrame {
		t.Fatalf("%+v", r)
	}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
}

// A request of another dialect: the inputs go to their fields, what the API does not take is dropped.
func TestForeignRequest(t *testing.T) {
	r := &neutral.VideoRequest{Model: "videoretalk", Operation: neutral.VideoEdit, Prompt: "talk", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleSource, Kind: "video", Media: neutral.Media{URL: "https://example.com/v.mp4"}},
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/face.png"}},
		{Role: neutral.RoleLastFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/last.png"}},
	}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) != 2 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "request", []byte(`{"model":"videoretalk","input":{"video_url":"https://example.com/v.mp4",`+
		`"ref_image_url":"https://example.com/face.png"}}`), w.Body.Flat())
	if _, err := (codec{}).EncodeRequest(&neutral.VideoRequest{Model: "m", Operation: neutral.VideoEdit}, wire.EncodeOptions{}); err == nil {
		t.Error("an edit without its video")
	}
}

func TestResponses(t *testing.T) {
	for _, name := range []string{"start_response.json", "poll_response.json", "poll_failed.json"} {
		body := read(t, name)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(name, err)
		}
		w, err := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, name, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if j.Status != neutral.JobCompleted || len(j.Videos) != 1 || *j.Videos[0].Seconds != 7.2 || j.Usage.Units["video_out_seconds"] != "7.2" {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_failed.json")))
	if j.Status != neutral.JobFailed || j.Error == nil || j.Error.Code != "xxx" {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"output":{"task_id":"t","task_status":"PRE-PROCESSING"}}`)))
	if j.Status != neutral.JobRunning || j.Detail != "PRE-PROCESSING" {
		t.Errorf("%+v", j)
	}
	if id, ok := (codec{}).DecodePoll(codec{}.EncodePoll("t-1").Inbound()); !ok || id != "t-1" {
		t.Error(id)
	}
}

func TestError(t *testing.T) {
	e := codec{}.DecodeError(wire.JSONError(400, []byte(`{"request_id":"r","code":"InvalidFile.FPS","message":"Invalid video FPS. The video FPS must be 15 ~ 60."}`)))
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "InvalidFile.FPS" {
		t.Errorf("%+v", e)
	}
}
