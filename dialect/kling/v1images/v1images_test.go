package v1images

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
// responses' "string" placeholders of task_status are given values.
func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		inputs     int
	}{
		{Generations, "generations_request.json", 1},
		{OmniImage, "omni_request.json", 4},
		{OmniImage, "omni2_request.json", 4},
		{MultiImage2Image, "multi_request.json", 4},
	} {
		c := forName(tc.name)
		body := read(t, tc.file)
		r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: c.path(), Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if len(r.Inputs) != tc.inputs || r.Model == "" {
			t.Errorf("%s: %+v", tc.file, r)
		}
		d := &wire.Diagnosis{}
		c.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := c.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(tc.file, err, d.Issues)
		}
		if w.Path != c.path() {
			t.Error(w.Path)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
	r, _ := forName(OmniImage).DecodeRequest(&wire.Inbound{Path: "v1/images/omni-image", Body: read(t, "omni_request.json")})
	if in := r.Inputs[3]; in.Role != neutral.RoleUnspecified || in.Media.FileID != "829836802793406551" {
		t.Errorf("%+v", in)
	}
}

func TestResponses(t *testing.T) {
	c := forName(Generations)
	for _, file := range []string{"generations_create_response.json", "generations_poll_response.json"} {
		body := read(t, file)
		r, err := c.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(file, err)
		}
		w, _ := c.EncodeResponse(r, wire.ResponseOptions{})
		jsontest.Same(t, file, body, w.Body)
	}
	r, _ := c.DecodeResponse(wire.JSONResponse(read(t, "generations_poll_response.json")))
	if r.Job.Status != neutral.JobCompleted || len(r.Images) != 1 {
		t.Errorf("%+v", r)
	}
	p, err := c.DecodeJobs(wire.JSONResponse(read(t, "generations_list_response.json")))
	if err != nil || len(p.Jobs) != 1 || p.Jobs[0].Created != 1722769557708 {
		t.Fatal(p, err)
	}
	w, _ := c.EncodeJobs(p)
	jsontest.Same(t, "list", read(t, "generations_list_response.json"), w.Body)
	if id, ok := c.DecodePoll(c.EncodePoll("abc").Inbound()); !ok || id != "abc" {
		t.Error(id, ok)
	}
	n, l := 2, 30
	q, ok := c.DecodeList(c.EncodeList(&neutral.JobQuery{Page: &neutral.Page{Number: &n, Limit: &l}}).Inbound())
	if !ok || *q.Page.Number != 2 || *q.Page.Limit != 30 {
		t.Errorf("%+v", q)
	}
	if _, ok := c.DecodePoll(c.EncodeList(&neutral.JobQuery{}).Inbound()); ok {
		t.Error("a list taken for a poll")
	}
}
