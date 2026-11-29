package videos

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

// The samples are the request and response examples of Kling's API pages, comments removed; the
// responses' "string" placeholders of status and duration are given values.
func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		file, path string
		op         neutral.VideoOperation
		inputs     int
	}{
		{"t2v_request.json", "text-to-video/kling-4.0", neutral.VideoGenerate, 0},
		{"i2v_request.json", "image-to-video/kling-4.0", neutral.VideoGenerate, 1},
		{"omni_request.json", "omni-video/kling-4.0", neutral.VideoGenerate, 3},
		{"elements_request.json", "omni-video/kling-3.0-omni", neutral.VideoGenerate, 4},
		{"edit_request.json", "omni-video/kling-3.0-omni", neutral.VideoEdit, 1},
		{"motion_request.json", "motion-control/kling-3.0", neutral.VideoGenerate, 2},
		{"voice_i2v_request.json", "image-to-video/kling-2.6", neutral.VideoGenerate, 2},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Operation != tc.op || len(r.Inputs) != tc.inputs || r.Prompt == "" {
			t.Errorf("%s: %+v", tc.file, r)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(tc.file, err, d.Issues)
		}
		if w.Path != tc.path {
			t.Errorf("%s: path %s", tc.file, w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: "omni-video/kling-3.0-omni", Body: read(t, "elements_request.json")})
	if in := r.Inputs[2]; in.Role != neutral.RoleUnspecified || in.Media.FileID != "162" || in.Name != "element_1" {
		t.Errorf("%+v", in)
	}
	if *r.Audio != true || *r.Seconds != 5 || r.Resolution != "1080p" {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Path: "image-to-video/kling-2.6", Body: read(t, "voice_i2v_request.json")})
	if in := r.Inputs[1]; in.Voice == nil || in.Voice.ID != "891495440020668439" || in.Voice.Origin != "kling.videos" || in.Kind != "audio" || in.Name != "1" {
		t.Errorf("%+v", in)
	}
	// without a decoded path, the inputs choose the operation
	for _, tc := range []struct {
		in   []neutral.MediaInput
		path string
	}{
		{nil, "text-to-video/m"},
		{[]neutral.MediaInput{{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}}}, "image-to-video/m"},
		{[]neutral.MediaInput{{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}}}, "omni-video/m"},
	} {
		w, err := codec{}.EncodeRequest(&neutral.VideoRequest{Model: "m", Prompt: "p", Inputs: tc.in}, wire.EncodeOptions{})
		if err != nil || w.Path != tc.path {
			t.Error(tc.path, w, err)
		}
	}
	extend := &neutral.VideoRequest{Model: "m", Operation: neutral.VideoExtend}
	if _, err := (codec{}).EncodeRequest(extend, wire.EncodeOptions{}); err == nil {
		t.Error("an extension encoded")
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(extend, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "operation_unrepresentable") {
		t.Error(d.Issues)
	}
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"create_response.json", "poll_response.json"} {
		body := read(t, file)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(file, err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if j.Status != neutral.JobCompleted || j.ID != "893605946402811985" || len(j.Videos) != 1 || *j.Videos[0].Seconds != 5.042 ||
		j.Usage.Units["video_out_seconds"] != "5" || j.Usage.Units["video_in_seconds"] != "8.03" {
		t.Errorf("%+v", j)
	}
	failed := []byte(`{"code":0,"message":"SUCCEED","request_id":"r","data":[{"id":"1","status":"failed","message":"risk control"}]}`)
	j, err := codec{}.DecodeResponse(wire.JSONResponse(failed))
	if err != nil || j.Status != neutral.JobFailed || j.Error.Message != "risk control" {
		t.Errorf("%+v %v", j, err)
	}
	w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
	jsontest.Same(t, "failed", failed, w.Body)
	// another dialect's finished job is written as a poll answer
	s := 6.0
	w, _ = codec{}.EncodeResponse(&neutral.VideoJob{Job: neutral.Job{ID: "x", Status: neutral.JobCompleted},
		Videos: []neutral.Video{{Media: neutral.Media{URL: "https://example.com/v.mp4"}, Seconds: &s}}}, wire.ResponseOptions{})
	jsontest.Same(t, "foreign", []byte(`{"code":0,"message":"SUCCEED","data":[{"id":"x","status":"succeeded",
		"outputs":[{"type":"video","url":"https://example.com/v.mp4","duration":"6"}]}]}`), w.Body)
}

func TestJobs(t *testing.T) {
	c := codec{}
	if id, ok := c.DecodePoll(c.EncodePoll("893605946402811985").Inbound()); !ok || id != "893605946402811985" {
		t.Error(id, ok)
	}
	body := read(t, "list_request.json")
	q, ok := c.DecodeList(&wire.Inbound{Method: "POST", Path: "tasks", Body: body})
	if !ok || q.Status != neutral.JobCompleted || *q.Page.Limit != 500 {
		t.Fatalf("%+v", q)
	}
	jsontest.Same(t, "list request", body, c.EncodeList(q).Body.Flat())
	p, err := c.DecodeJobs(wire.JSONResponse(read(t, "list_response.json")))
	if err != nil || len(p.Jobs) != 1 || !p.HasMore || p.Jobs[0].Created != 1781080778802 || p.Jobs[0].Status != neutral.JobCompleted {
		t.Fatalf("%+v %v", p, err)
	}
	w, _ := c.EncodeJobs(p)
	jsontest.Same(t, "list response", read(t, "list_response.json"), w.Body)
}

// Codes of https://kling.ai/document-api/api/get-started/error-codes (checked 2026-11-20): 1102, a
// prepaid resource pack used up or expired; 1303, concurrency or QPS over the resource package's limit;
// 1302, a rate limit the table does not place.
func TestErrors(t *testing.T) {
	body := []byte(`{"code":1102,"message":"resource pack exhausted","request_id":"r1"}`)
	e := codec{}.DecodeError(&wire.Response{Status: 429, Body: body})
	if e.Kind != neutral.ErrPayment || e.Reason != neutral.ReasonInsufficientBalance || e.Code != "1102" {
		t.Errorf("%+v", e)
	}
	for code, want := range map[string]neutral.RateLimitSource{"1303": neutral.RateLimitAccount, "1302": ""} {
		e := codec{}.DecodeError(&wire.Response{Status: 429, Body: []byte(`{"code":` + code + `,"message":"m"}`)})
		if e.Kind != neutral.ErrRateLimit || e.RateLimitSource != want {
			t.Errorf("%s: %+v", code, e)
		}
	}
	w := codec{}.EncodeError(e)
	if w.Status != 429 {
		t.Error(w.Status)
	}
	jsontest.Same(t, "error", body, w.Body)
	w = codec{}.EncodeError(&neutral.Error{Kind: neutral.ErrRateLimit, Message: "slow down"})
	jsontest.Same(t, "foreign error", []byte(`{"code":1302,"message":"slow down"}`), w.Body)
}
