package tasks

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// A task's start gives its id whatever else the answer holds that the poll's decoder refuses; an answer
// without an id, or with one that is not a string, is an error.
func TestJobStart(t *testing.T) {
	j, err := codec{}.JobStart([]byte(`{"id":"t1","status":"weird","usage":"x","content":7}`))
	if err != nil || j.ID != "t1" || j.Detail != "weird" || j.Status != "" {
		t.Fatalf("%+v %v", j, err)
	}
	if j, err := (codec{}).JobStart([]byte(`{"id":"t1","status":"queued","id":"t2"}`)); err != nil || j.ID != "t2" || j.Status != neutral.JobPending {
		t.Errorf("%+v %v", j, err)
	}
	for _, body := range []string{`{"status":"queued"}`, `{"id":7}`, `{"id":""}`, `{"id":null}`, `{"id":"t1"`, `["t1"]`, ``} {
		if j, err := (codec{}).JobStart([]byte(body)); err == nil {
			t.Errorf("%s: %+v", body, j)
		}
	}
}
