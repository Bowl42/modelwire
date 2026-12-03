package videos

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A job's start gives its id whatever else the answer holds.
func TestJobStart(t *testing.T) {
	j, err := codec{}.JobStart([]byte(`{"id":"j1","status":"pending","usage":"x","unsigned_urls":7}`))
	if err != nil || j.ID != "j1" || j.Status != neutral.JobPending || j.Detail != "pending" {
		t.Fatalf("%+v %v", j, err)
	}
	if _, err := (codec{}).JobStart([]byte(`{"status":"pending"}`)); err == nil {
		t.Error("a start without an id")
	}
}

// A poll whose usage is not one gives the job's state and outputs without usage, the block kept as it
// came, so that the answer encodes back the same.
func TestPollUsageNotOne(t *testing.T) {
	for _, c := range []struct{ status, usage string }{{"completed", `"x"`}, {"completed", `[1]`}, {"completed", `7`}, {"pending", `"x"`}} {
		status, usage := c.status, c.usage
		body := []byte(`{"id":"j1","polling_url":"/api/v1/videos/j1","status":"` + status + `","unsigned_urls":["https://cdn.example/a.mp4"],"usage":` + usage + `}`)
		j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatalf("%s: %v", usage, err)
		}
		if j.Status != statuses[status] || len(j.Videos) != 1 || j.Usage != nil || j.Extra.Of(Name)["usage"] == nil {
			t.Errorf("%s: %+v", usage, j)
		}
		d := &wire.Diagnosis{}
		out, err := codec{}.EncodeResponse(j, wire.ResponseOptions{Diag: d})
		if err != nil || len(d.Issues) > 0 || out.Status != 200 {
			t.Fatal(err, d.Issues, out.Status)
		}
		jsontest.Same(t, usage, body, out.Body)
	}
}
