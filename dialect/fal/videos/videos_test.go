package videos

import (
	"encoding/json"
	"net/http"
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
		{"veo31_request.json", "fal-ai/veo3.1"},
		{"veo31_frames_request.json", "fal-ai/veo3.1/first-last-frame-to-video"},
		{"veo31_reference_request.json", "fal-ai/veo3.1/reference-to-video"},
		{"veo31_extend_request.json", "fal-ai/veo3.1/extend-video"},
		{"kling21_request.json", "fal-ai/kling-video/v2.1/master/image-to-video"},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.model, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Model != tc.model {
			t.Errorf("%s: model %q", tc.file, r.Model)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(tc.file, err, d.Issues)
		}
		if w.Path != tc.model || w.Method != http.MethodPost {
			t.Errorf("%s: %s %s", tc.file, w.Method, w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
		if p, err := (codec{}).Peek(w.Inbound()); err != nil || p.Model != tc.model {
			t.Errorf("peek %+v %v", p, err)
		}
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "fal-ai/veo3.1/first-last-frame-to-video",
		Body: read(t, "veo31_frames_request.json")})
	if len(r.Inputs) != 2 || r.Inputs[0].Role != neutral.RoleFirstFrame || r.Inputs[1].Role != neutral.RoleLastFrame ||
		*r.Seconds != 8 || *r.Audio != true || r.AspectRatio != "auto" {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "fal-ai/veo3.1/extend-video", Body: read(t, "veo31_extend_request.json")})
	if len(r.Inputs) != 1 || r.Inputs[0].Role != neutral.RoleSource || r.Inputs[0].Kind != "video" || *r.Seconds != 7 {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "fal-ai/kling-video/v2.1/master/image-to-video", Body: read(t, "kling21_request.json")})
	if *r.Seconds != 5 || r.Inputs[0].Role != neutral.RoleFirstFrame {
		t.Errorf("%+v", r)
	}
	// Built from another dialect's request: frames go in the default fields, the duration as a number.
	s := 6.0
	w, err := codec{}.EncodeRequest(&neutral.VideoRequest{Model: "fal-ai/x", Prompt: "p", Seconds: &s, Inputs: []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}},
		{Role: neutral.RoleLastFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/b.png"}},
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/c.png"}},
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/d.png"}}}}, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "neutral", []byte(`{"prompt":"p","image_url":"https://example.com/a.png","end_image_url":"https://example.com/b.png",
		"image_urls":["https://example.com/c.png","https://example.com/d.png"],"duration":6}`), w.Body.Flat())
	if _, err := (codec{}).EncodeRequest(&neutral.VideoRequest{Prompt: "p"}, wire.EncodeOptions{}); err == nil {
		t.Error("a request without a model encoded")
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.VideoRequest{Prompt: "p", Operation: neutral.VideoExtend}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "model", "model_required") || len(d.Notes) != 1 || d.Notes[0].Path != "operation" {
		t.Error(d.Issues, d.Notes)
	}
}

// With a catalog view whose parameters name the endpoint's fields, the frames and the duration take their
// spelling from it.
func TestFieldsFromModel(t *testing.T) {
	m := &catalog.Model{ID: "fal-ai/veo3.1/first-last-frame-to-video", Parameters: []catalog.Parameter{
		{Name: "first_frame_url", Input: "text"}, {Name: "last_frame_url", Input: "text"},
		{Name: "duration", Values: []string{"4s", "6s", "8s"}}}}
	s := 8.0
	r := &neutral.VideoRequest{Model: m.ID, Prompt: "p", Seconds: &s, Inputs: []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}},
		{Role: neutral.RoleLastFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/b.png"}},
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/c.png"}}}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: m})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "inputs[2]", "input_unrepresentable") {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "fitted", []byte(`{"prompt":"p","first_frame_url":"https://example.com/a.png",
		"last_frame_url":"https://example.com/b.png","duration":"8s"}`), w.Body.Flat())
}

// A duration the model's parameter does not take, in its spelling, is the model's issue.
func TestDurationCheck(t *testing.T) {
	m := &catalog.Model{ID: "fal-ai/veo3.1", Parameters: []catalog.Parameter{{Name: "duration", Values: []string{"4s", "6s", "8s"}}}}
	s := 5.0
	r := &neutral.VideoRequest{Model: m.ID, Prompt: "p", Seconds: &s}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: m})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "seconds", "value_unsupported") || d.Issues[0].Scope != wire.ScopeModel {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "fitted", []byte(`{"prompt":"p"}`), w.Body.Flat())
	s = 6
	if _, d = dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: m}); len(d.Issues) != 0 {
		t.Error(d.Issues)
	}
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"submit_response.json", "veo31_result.json", "veo31_extend_result.json"} {
		body := read(t, file)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "submit_response.json")))
	if j.ID != "blackforestlabs/flux-3-max/requests/019a1b2c-3d4e-7f80-9a1b-2c3d4e5f6a7b" || j.Status != neutral.JobPending {
		t.Errorf("%+v", j)
	}
	if w := (codec{}).EncodePoll(j.ID); w.Path != j.ID+"/status" || w.Method != "GET" {
		t.Error(w)
	}
	res := wire.JSONResponse(read(t, "veo31_result.json"))
	res.Headers.Set("X-Fal-Billable-Units", "8")
	j, _ = codec{}.DecodeResponse(res)
	if j.Status != neutral.JobCompleted || j.Videos[0].Media.URL == "" || j.Usage.Units["billing_units"] != "8" {
		t.Errorf("%+v", j)
	}
	w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
	if w.Headers.Get("X-Fal-Billable-Units") != "8" {
		t.Error(w.Headers)
	}
	// Status answers, with the fields the QueueStatus schema documents.
	for _, tc := range []struct {
		code int
		body string
		st   neutral.JobStatus
	}{
		{202, `{"status":"IN_PROGRESS","request_id":"r1","response_url":"https://queue.fal.run/fal-ai/veo3.1/requests/r1","status_url":"https://queue.fal.run/fal-ai/veo3.1/requests/r1/status","cancel_url":"https://queue.fal.run/fal-ai/veo3.1/requests/r1/cancel","logs":null,"metrics":{}}`, neutral.JobRunning},
		{200, `{"status":"COMPLETED","request_id":"r1","response_url":"https://queue.fal.run/fal-ai/veo3.1/requests/r1","status_url":"https://queue.fal.run/fal-ai/veo3.1/requests/r1/status","cancel_url":"https://queue.fal.run/fal-ai/veo3.1/requests/r1/cancel","logs":null,"metrics":{"inference_time":41.2}}`, neutral.JobCompleted},
		{200, `{"status":"COMPLETED","request_id":"r1","response_url":"https://queue.fal.run/fal-ai/veo3.1/requests/r1","status_url":"https://queue.fal.run/fal-ai/veo3.1/requests/r1/status","cancel_url":"https://queue.fal.run/fal-ai/veo3.1/requests/r1/cancel","error":"Runner disconnected","error_type":"runner_disconnected"}`, neutral.JobFailed},
		{200, `{"status":"COMPLETED","request_id":"r1","error":"cancelled","error_type":"client_cancelled"}`, neutral.JobCancelled},
	} {
		in := wire.JSONResponse([]byte(tc.body))
		in.Status = tc.code
		j, err := codec{}.DecodeResponse(in)
		if err != nil || j.Status != tc.st {
			t.Fatalf("%s: %+v %v", tc.body, j, err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		if w.Status != tc.code {
			t.Errorf("status %d", w.Status)
		}
		jsontest.Same(t, tc.body, []byte(tc.body), w.Body)
	}
	// From another dialect: a running job with a plain id.
	w, _ = codec{}.EncodeResponse(&neutral.VideoJob{Job: neutral.Job{ID: "a3d1", Status: neutral.JobRunning}}, wire.ResponseOptions{})
	jsontest.Same(t, "foreign", []byte(`{"status":"IN_PROGRESS","request_id":"a3d1"}`), w.Body)
}

func TestPaths(t *testing.T) {
	c := codec{}
	id := "fal-ai/veo3.1/requests/r1"
	if got, ok := c.DecodePoll(c.EncodePoll(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	if got, ok := c.DecodePoll(&wire.Inbound{Method: "GET", Path: "/" + id + "/status?logs=1"}); !ok || got != id {
		t.Error(got, ok)
	}
	if got, ok := c.DecodeResult(c.EncodeResult(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	if got, ok := c.DecodeCancel(c.EncodeCancel(id).Inbound()); !ok || got != id {
		t.Error(got, ok)
	}
	for _, w := range []*wire.Inbound{c.EncodePoll(id).Inbound(), c.EncodeCancel(id).Inbound()} {
		if _, ok := c.DecodeResult(w); ok {
			t.Errorf("%s %s taken for a result", w.Method, w.Path)
		}
	}
	if _, ok := c.DecodePoll(c.EncodeResult(id).Inbound()); ok {
		t.Error("a result taken for a poll")
	}
	if _, err := c.DecodeRequest(c.EncodePoll(id).Inbound()); err == nil {
		t.Error("a poll taken for a submit")
	}
}

func TestCancelAndErrors(t *testing.T) {
	c := codec{}
	for _, tc := range []struct {
		code int
		body string
		done neutral.CancelOutcome
	}{{200, `{"status":"OK"}`, neutral.CancelCancelled}, {202, `{"status":"CANCELLATION_REQUESTED"}`, ""}} {
		w := wire.JSONResponse([]byte(tc.body))
		w.Status = tc.code
		x, err := c.DecodeCancelled(w)
		if err != nil || x.Done != tc.done {
			t.Fatal(x, err)
		}
		back, _ := c.EncodeCancelled(x)
		if back.Status != tc.code {
			t.Error(back.Status)
		}
		jsontest.Same(t, tc.body, []byte(tc.body), back.Body)
	}
	if _, err := c.DecodeCancelled(wire.JSONError(400, []byte(`{"status":"ALREADY_COMPLETED"}`))); err == nil {
		t.Error("an already completed request read as cancelled")
	}
	for _, tc := range []struct {
		status int
		body   string
		kind   neutral.ErrorKind
	}{
		{422, `{"detail":[{"loc":["body","duration"],"msg":"Input should be '4s', '6s' or '8s'","type":"literal_error"}]}`, neutral.ErrInvalidRequest},
		{504, `{"detail":"Request timed out","error_type":"startup_timeout"}`, neutral.ErrTimeout},
		{404, `{"status":"NOT_FOUND"}`, neutral.ErrNotFound},
		{401, `{"detail":"Invalid key","type":"rejected_key"}`, neutral.ErrAuthentication},
		{429, `{"request_id":null,"error":"Queue is full"}`, neutral.ErrRateLimit},
	} {
		e := c.DecodeError(wire.JSONError(tc.status, []byte(tc.body)))
		if e.Kind != tc.kind || e.Message == "" {
			t.Errorf("%s: %+v", tc.body, e)
		}
		w := c.EncodeError(e)
		if w.Status != tc.status {
			t.Errorf("%s: %d", tc.body, w.Status)
		}
		jsontest.Same(t, tc.body, []byte(tc.body), w.Body)
	}
	e := c.DecodeError(wire.JSONError(422, []byte(`{"detail":[{"loc":["body","duration"],"msg":"m","type":"literal_error"}]}`)))
	if e.Param != "duration" || e.Code != "literal_error" {
		t.Errorf("%+v", e)
	}
	// Model Errors of https://fal.ai/docs/documentation/model-apis/errors.md (checked 2026-11-20), the
	// content_policy_violation example as shown, the others in its shape
	for _, tc := range []struct {
		body     string
		reason   neutral.ErrorReason
		category string
	}{
		{`{"detail":[{"loc":["body","prompt"],"msg":"The content could not be processed because it contained material flagged by a content checker.","type":"content_policy_violation","url":"https://docs.fal.ai/errors#content_policy_violation","input":"a prompt containing forbidden content","categories":["sexual"]}]}`,
			neutral.ReasonModeration, "sexual"},
		{`{"detail":[{"loc":["body","image_url"],"msg":"m","type":"file_download_error","url":"https://docs.fal.ai/errors#file_download_error","input":"https://example.com/a.png"}]}`,
			neutral.ReasonMediaFetch, ""},
		{`{"detail":[{"loc":["body","image_url"],"msg":"m","type":"unsupported_image_format","url":"https://docs.fal.ai/errors#unsupported_image_format","ctx":{"supported_formats":["png","jpeg"]}}]}`,
			neutral.ReasonUnsupportedInput, ""},
		{`{"detail":[{"loc":["body","audio_url"],"msg":"m","type":"unsupported_audio_format","url":"https://docs.fal.ai/errors#unsupported_audio_format"}]}`,
			neutral.ReasonUnsupportedInput, ""},
		{`{"detail":[{"loc":["body","video_url"],"msg":"m","type":"unsupported_video_format","url":"https://docs.fal.ai/errors#unsupported_video_format"}]}`,
			neutral.ReasonUnsupportedInput, ""},
		{`{"detail":[{"loc":["body","image_url"],"msg":"m","type":"image_load_error","url":"https://docs.fal.ai/errors#image_load_error"}]}`,
			"", ""},
	} {
		e := c.DecodeError(wire.JSONError(422, []byte(tc.body)))
		if e.Reason != tc.reason || e.Category != tc.category {
			t.Errorf("%s: %+v", tc.body, e)
		}
		jsontest.Same(t, tc.body, []byte(tc.body), c.EncodeError(e).Body)
	}
	var x map[string]any
	_ = json.Unmarshal(c.EncodeError(&neutral.Error{Kind: neutral.ErrRateLimit, Message: "slow down"}).Body, &x)
	if x["detail"] != "slow down" {
		t.Error(x)
	}
}
