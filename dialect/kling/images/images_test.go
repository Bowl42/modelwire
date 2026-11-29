package images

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

// The samples are the request and response examples of Kling's API pages, comments removed; the
// responses' "string" placeholders of status and duration are given values.
func TestRequests(t *testing.T) {
	for _, tc := range []struct{ file, path string }{
		{"generate_request.json", "image-generation/kling-4.0"},
		{"series_request.json", "image-generation/kling-4.0"},
		{"long_request.json", "long-image-generation/kling-4.0"},
		{"long2_request.json", "long-image-generation/kling-4.0"},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: tc.path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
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
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: "image-generation/kling-4.0", Body: read(t, "generate_request.json")})
	if *r.N != 1 || r.Resolution != "2k" || r.AspectRatio != "1:1" || len(r.Inputs) != 1 || r.Inputs[0].Name != "dog" ||
		r.Inputs[0].Role != neutral.RoleReference {
		t.Errorf("%+v", r)
	}
}

func TestResponses(t *testing.T) {
	for _, file := range []string{"create_response.json", "poll_response.json"} {
		body := read(t, file)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(file, err)
		}
		w, _ := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "poll_response.json")))
	if r.Job.Status != neutral.JobCompleted || len(r.Images) != 1 || r.Images[0].Media.URL != "string" {
		t.Errorf("%+v", r)
	}
	c := codec{}
	p, err := c.DecodeJobs(wire.JSONResponse(read(t, "list_response.json")))
	if err != nil || len(p.Jobs) != 1 {
		t.Fatal(p, err)
	}
	w, _ := c.EncodeJobs(p)
	jsontest.Same(t, "list", read(t, "list_response.json"), w.Body)
	q, ok := c.DecodeList(c.EncodeList(&neutral.JobQuery{Status: neutral.JobRunning}).Inbound())
	if !ok || q.Status != neutral.JobRunning || len(q.Extra) != 0 {
		t.Errorf("%+v", q)
	}
}
