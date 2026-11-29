package video

// Fixtures are assembled from https://platform.minimax.io/docs/api-reference/video-generation-t2v.md ,
// .../video-generation-fl2v.md and .../video-generation-s2v.md (request examples with the schemas' other
// fields; the start response) and the example of .../video-generation-query.md (query_response.json).

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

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
	for _, f := range []string{"t2v_request.json", "fl2v_request.json", "s2v_request.json"} {
		body := read(t, f)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		d := &wire.Diagnosis{Check: true}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(f, err, d.Issues)
		}
		jsontest.Same(t, f, body, w.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Body: read(t, "fl2v_request.json")})
	if len(r.Inputs) != 2 || r.Inputs[1].Role != neutral.RoleLastFrame || *r.Seconds != 6 || r.Resolution != "1080P" {
		t.Errorf("%+v", r)
	}
}

func TestResponses(t *testing.T) {
	for _, f := range []string{"start_response.json", "query_response.json"} {
		body := read(t, f)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
		jsontest.Same(t, f, body, w.Body)
	}
	j, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "query_response.json")))
	if j.Status != neutral.JobCompleted || j.Videos[0].Media.FileID != "176844028768320" {
		t.Errorf("%+v", j)
	}
	j, _ = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"task_id":"1","status":"Queueing","base_resp":{"status_code":0,"status_msg":"success"}}`)))
	if j.Status != neutral.JobPending {
		t.Error(j.Status)
	}
	if id, ok := (codec{}).DecodePoll(codec{}.EncodePoll("176843862716480").Inbound()); !ok || id != "176843862716480" {
		t.Error(id, ok)
	}
	if w := (codec{}).EncodePoll("1"); w.Path != "v1/query/video_generation?task_id=1" {
		t.Error(w.Path)
	}
	if _, err := (codec{}).DecodeResponse(wire.JSONResponse([]byte(`{"task_id":"","base_resp":{"status_code":2013,"status_msg":"invalid params"}}`))); err == nil {
		t.Error("no error")
	}
}
