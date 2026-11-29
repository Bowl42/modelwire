package videosynthesis

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples: the start, poll and error bodies and the t2v request are copied from
// https://help.aliyun.com/zh/model-studio/happyhorse-text-to-video-api-reference; the legacy requests from
// the text-to-video and image-to-video guides; the media requests are assembled from the field lists of
// the HappyHorse image-to-video and video-edit references and the wan2.7 image-to-video and
// reference-to-video references.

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
		file string
		op   neutral.VideoOperation
		n    int
	}{
		{"t2v_request.json", neutral.VideoGenerate, 0},
		{"i2v_request.json", neutral.VideoGenerate, 1},
		{"edit_request.json", neutral.VideoEdit, 2},
		{"extend_request.json", neutral.VideoExtend, 2},
		{"r2v_request.json", neutral.VideoGenerate, 3},
		{"legacy_i2v_request.json", neutral.VideoGenerate, 2},
		{"legacy_t2v_request.json", neutral.VideoGenerate, 0},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Operation != tc.op || len(r.Inputs) != tc.n {
			t.Errorf("%s: %s %d", tc.file, r.Operation, len(r.Inputs))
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
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "legacy_t2v_request.json")})
	if r.Size != "1280x720" || *r.Seconds != 15 {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "legacy_i2v_request.json")})
	if r.Inputs[0].Role != neutral.RoleFirstFrame || r.Inputs[1].Kind != "audio" || r.Inputs[1].Role != neutral.RoleSource {
		t.Errorf("%+v", r.Inputs)
	}
	// a neutral request from another dialect: media items, issues for what does not fit
	sec := 5.0
	w, d := dialecttest.Encode(t, codec{}, &neutral.VideoRequest{Model: "happyhorse-1.1-i2v", Prompt: "p", Seconds: &sec,
		Inputs: []neutral.MediaInput{{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{MIMEType: "image/png", Data: []byte{1}}},
			{Role: neutral.RoleKeyframe, Kind: "image", Media: neutral.Media{URL: "https://x/k.png"}}}}, wire.EncodeOptions{})
	if len(d.Issues) != 1 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "neutral", []byte(`{"model":"happyhorse-1.1-i2v","input":{"prompt":"p","media":[{"type":"first_frame","url":"data:image/png;base64,AQ=="}]},"parameters":{"duration":5}}`), w.Body.Flat())
	if _, err := (codec{}).EncodeRequest(&neutral.VideoRequest{Model: "m", Operation: neutral.VideoEdit}, wire.EncodeOptions{}); err == nil {
		t.Error("an edit without a source video encoded")
	}
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"start_response.json", "poll_response.json", "poll_failed.json", "poll_unknown.json"} {
		body := read(t, file)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if j.Status != neutral.JobCompleted || j.Videos[0].Media.URL == "" || *j.Videos[0].Seconds != 5 ||
		j.Usage.Units["video_out_seconds"] != "5" || j.Usage.Units["videos_out"] != "1" {
		t.Errorf("%+v %+v", j, j.Usage)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_failed.json")))
	if j.Status != neutral.JobFailed || j.Error.Code != "InvalidParameter" || j.Error.Kind != neutral.ErrInvalidRequest {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "start_response.json")))
	if j.Status != neutral.JobPending || j.ID == "" {
		t.Errorf("%+v", j)
	}
	// a job from another dialect
	w, _ := codec{}.EncodeResponse(&neutral.VideoJob{Job: neutral.Job{ID: "t", Status: neutral.JobRunning}}, wire.ResponseOptions{})
	jsontest.Same(t, "foreign", []byte(`{"output":{"task_id":"t","task_status":"RUNNING"}}`), w.Body)
}

func TestPollAndErrors(t *testing.T) {
	p := codec{}.EncodePoll("abc")
	if p.Method != "GET" || p.Path != "api/v1/tasks/abc" {
		t.Errorf("%+v", p)
	}
	if id, ok := (codec{}).DecodePoll(p.Inbound()); !ok || id != "abc" {
		t.Error(id, ok)
	}
	body := read(t, "error.json")
	e := codec{}.DecodeError(wire.JSONError(401, body))
	if e.Kind != neutral.ErrAuthentication || e.Code != "InvalidApiKey" || e.Status != 401 {
		t.Errorf("%+v", e)
	}
	w := codec{}.EncodeError(e)
	if w.Status != 401 {
		t.Error(w.Status)
	}
	jsontest.Same(t, "error", body, w.Body)
	if _, err := (codec{}).DecodeResponse(wire.JSONError(401, body)); err == nil {
		t.Error("no error")
	}
}
