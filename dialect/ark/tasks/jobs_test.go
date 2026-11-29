package tasks

// list_response.json follows the response schema of
// https://docs.byteplus.com/en/docs/ModelArk/list-video-generation-tasks-api (a video task as the get
// example shows it).

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

func TestCancelAndList(t *testing.T) {
	w := codec{}.EncodeCancel("cgt-1")
	if id, ok := (codec{}).DecodeCancel(w.Inbound()); w.Method != "DELETE" || !ok || id != "cgt-1" {
		t.Error(w, id)
	}
	size := 10
	q := &neutral.JobQuery{Status: neutral.JobPending, IDs: []string{"a", "b"}, Page: &neutral.Page{Limit: &size}}
	w = codec{}.EncodeList(q)
	if w.Path != "contents/generations/tasks?filter.status=queued&filter.task_ids=a&filter.task_ids=b&page_size=10" {
		t.Error(w.Path)
	}
	if back, ok := (codec{}).DecodeList(w.Inbound()); !ok || back.Status != neutral.JobPending || *back.Page.Limit != 10 {
		t.Errorf("%+v", back)
	}
	body, err := os.ReadFile("testdata/list_response.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := codec{}.DecodeJobs(wire.JSONResponse(body))
	if err != nil || len(p.Jobs) != 1 || p.Jobs[0].Created != 1743414619 || p.Jobs[0].Status != neutral.JobCompleted {
		t.Fatalf("%v %+v", err, p)
	}
	out, _ := codec{}.EncodeJobs(p)
	jsontest.Same(t, "list", body, out.Body)
}

// list_doc_response.json is the list answer printed on
// https://docs.volcengine.com/docs/zh/ark/list-video-generation-tasks-api.md (checked 2026-11-18).
func TestListDocSample(t *testing.T) {
	body, err := os.ReadFile("testdata/list_doc_response.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := codec{}.DecodeJobs(wire.JSONResponse(body))
	if err != nil || len(p.Jobs) != 3 || p.Total == nil || *p.Total != 30 || p.Jobs[0].Model != "doubao-seedance-2-0-260128" ||
		p.Jobs[0].Created != 1779354227 || p.Jobs[0].Status != neutral.JobCompleted {
		t.Fatalf("%v %+v", err, p)
	}
	out, err := codec{}.EncodeJobs(p)
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "list", body, out.Body)
}

// DELETE answers without a body: it names no task and does not say whether it cancelled or deleted.
func TestCancelled(t *testing.T) {
	c, err := codec{}.DecodeCancelled(&wire.Response{Status: 200})
	if err != nil || c.ID != "" || c.Done != "" {
		t.Fatalf("%+v %v", c, err)
	}
	out, _ := codec{}.EncodeCancelled(&neutral.Cancellation{ID: "cgt-1"})
	if out.Status != 200 || len(out.Body) != 0 {
		t.Fatalf("%+v", out)
	}
}
