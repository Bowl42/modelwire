package tasks

import (
	"os"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// testdata (checked 2026-11-18): the request bodies of the cURL samples and the answers of
//   - https://docs.volcengine.com/docs/zh/ark/create-video-generation-task-api.md (*_request.json,
//     start_response.json)
//   - https://docs.volcengine.com/docs/zh/ark/get-video-generation-task-api.md (poll_video.json)
//   - https://docs.volcengine.com/docs/zh/ark/error-codes.md (error.json: the InvalidParameter row in the
//     error body shape).

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decode(t *testing.T, f string) *neutral.VideoRequest {
	t.Helper()
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: read(t, f)})
	if err != nil {
		t.Fatal(f, err)
	}
	return r
}

func TestRequests(t *testing.T) {
	for _, f := range []string{"reference_request.json", "edit_request.json", "extend_request.json", "first_frame_request.json",
		"frames_request.json", "base64_request.json", "text_request.json"} {
		r := decode(t, f)
		d := &wire.Diagnosis{Check: true}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || w.Path != Path {
			t.Fatalf("%s: %v %v", f, err, d.Issues)
		}
		jsontest.Same(t, f, read(t, f), w.Body.Flat())
	}
	r := decode(t, "frames_request.json")
	if len(r.Inputs) != 2 || r.Inputs[0].Role != neutral.RoleFirstFrame || r.Inputs[1].Role != neutral.RoleLastFrame ||
		*r.Seconds != 5 || r.AspectRatio != "adaptive" || !*r.Audio {
		t.Errorf("%+v", r)
	}
	r = decode(t, "edit_request.json")
	if r.Operation != neutral.VideoEdit || r.Inputs[0].Role != neutral.RoleSource || r.Seconds != nil {
		t.Errorf("%+v", r)
	}
	r = decode(t, "reference_request.json")
	if r.Operation != "" || len(r.Inputs) != 7 || r.Inputs[0].Role != neutral.RoleReference || r.Inputs[1].Kind != "video" {
		t.Errorf("%+v", r)
	}
}

func TestEncodeNeutral(t *testing.T) {
	s := 6.0
	r := &neutral.VideoRequest{Model: "doubao-seedance-2-0-260128", Prompt: "p", Seconds: &s, Size: "1280x720",
		Inputs: []neutral.MediaInput{{Role: neutral.RoleReference, Kind: "audio", Media: neutral.Media{URL: "https://example.com/a.mp3"}},
			{Role: neutral.RoleKeyframe, Kind: "image", Media: neutral.Media{URL: "https://example.com/k.png"}}}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "inputs[1]", "input_unrepresentable") || !dialecttest.Has(d, "size", "field_unrepresentable") {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "neutral", []byte(`{"model":"doubao-seedance-2-0-260128","content":[{"type":"text","text":"p"},
		{"type":"audio_url","audio_url":{"url":"https://example.com/a.mp3"},"role":"reference_audio"}],"duration":6}`), w.Body.Flat())
	if len(r.Inputs) != 2 || r.Size == "" {
		t.Error("the request was changed")
	}
}

// A source video of a generation goes as a reference_video, which reads back as a reference: the action
// makes it one. An unknown operation is invalid.
func TestIssues(t *testing.T) {
	r := &neutral.VideoRequest{Model: "m", Prompt: "p",
		Inputs: []neutral.MediaInput{{Role: neutral.RoleSource, Kind: "video", Media: neutral.Media{URL: "https://example.com/v.mp4", Filename: "v.mp4"}}}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "inputs[0].role", "input_role_unrepresentable") || !dialecttest.Has(d, "inputs[0].media.filename", "media_field_unrepresentable") {
		t.Fatal(d.Issues)
	}
	if a := d.Issues[0].Actions[0]; a.Edits[0].Op != wire.OpSet || string(a.Edits[0].After) != `"reference"` {
		t.Errorf("%+v", a)
	}
	jsontest.Same(t, "source video", []byte(`{"model":"m","content":[{"type":"text","text":"p"},
		{"type":"video_url","video_url":{"url":"https://example.com/v.mp4"},"role":"reference_video"}]}`), w.Body.Flat())
	d = &wire.Diagnosis{}
	bad := &neutral.VideoRequest{Prompt: "p", Operation: "remix"}
	codec{}.CheckRequest(bad, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "operation_unknown") || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("%v", d.Issues)
	}
	if _, err := (codec{}).EncodeRequest(bad, wire.EncodeOptions{}); err == nil {
		t.Error("an unknown operation should be refused")
	}
}

func TestResponses(t *testing.T) {
	c := codec{}
	for _, f := range []string{"start_response.json", "poll_video.json"} {
		j, err := c.DecodeResponse(wire.JSONResponse(read(t, f)))
		if err != nil {
			t.Fatal(f, err)
		}
		w, _ := c.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, f, read(t, f), w.Body)
	}
	j, _ := c.DecodeResponse(wire.JSONResponse(read(t, "poll_video.json")))
	if j.Status != neutral.JobCompleted || len(j.Videos) != 1 || *j.Videos[0].Seconds != 5 || j.Usage.OutputTokens != 0 ||
		j.Usage.Units["video_tokens"] != "108900" {
		t.Errorf("%+v %+v", j, j.Usage)
	}
	j, _ = c.DecodeResponse(wire.JSONResponse(read(t, "start_response.json")))
	if j.ID != "cgt-2026******-****" || j.Status != "" {
		t.Errorf("%+v", j)
	}
	failed := []byte(`{"id":"cgt-1","model":"doubao-seedance-2-0-260128","status":"failed","error":{"code":"OutputVideoSensitiveContentDetected","message":"The request failed because the output video may contain sensitive information."},"created_at":1779348818,"updated_at":1779348874}`)
	j, err := c.DecodeResponse(wire.JSONResponse(failed))
	// the code is a moderation code of https://docs.volcengine.com/docs/zh/ark/error-codes.md (checked 2026-11-20)
	if err != nil || j.Status != neutral.JobFailed || j.Error.Code != "OutputVideoSensitiveContentDetected" ||
		j.Error.Reason != neutral.ReasonModeration || j.Error.Category != "OutputVideoSensitiveContentDetected" {
		t.Fatalf("%+v %v", j, err)
	}
	w, _ := c.EncodeResponse(j, wire.ResponseOptions{})
	jsontest.Same(t, "failed", failed, w.Body)
	if id, ok := c.DecodePoll(c.EncodePoll("cgt-1").Inbound()); !ok || id != "cgt-1" {
		t.Error(id, ok)
	}
}

func TestErrors(t *testing.T) {
	c := codec{}
	e := c.DecodeError(wire.JSONError(400, read(t, "error.json")))
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "InvalidParameter" {
		t.Errorf("%+v", e)
	}
	if back := c.DecodeError(c.EncodeError(e)); !reflect.DeepEqual(back, e) {
		t.Errorf("%+v", back)
	}
}
