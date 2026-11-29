package videov2

// list_response.json is the example of https://platform.minimax.io/docs/api-reference/video-generation-v2-list.md
// (three of its four items).

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

func TestCancelAndList(t *testing.T) {
	w := codec{}.EncodeCancel("424010985738629")
	if w.Method != "DELETE" || w.Path != "v2/video_generation/424010985738629" {
		t.Error(w)
	}
	if id, ok := (codec{}).DecodeCancel(w.Inbound()); !ok || id != "424010985738629" {
		t.Error(id, ok)
	}
	n, size := 2, 20
	q := &neutral.JobQuery{Status: neutral.JobFailed, IDs: []string{"a", "b"}, Model: "MiniMax-H3", Page: &neutral.Page{Number: &n, Limit: &size}}
	q.Extra.Set(Name, "filter.task_type", []byte(`"generation"`))
	w = codec{}.EncodeList(q)
	if w.Path != "v2/query/video_generation?filter.model=MiniMax-H3&filter.status=failed&filter.task_ids=a&filter.task_ids=b&filter.task_type=generation&page_num=2&page_size=20" {
		t.Error(w.Path)
	}
	back, ok := codec{}.DecodeList(w.Inbound())
	if !ok || back.Status != neutral.JobFailed || len(back.IDs) != 2 || *back.Page.Number != 2 {
		t.Errorf("%+v", back)
	}
	body := read(t, "list_response.json")
	p, err := codec{}.DecodeJobs(wire.JSONResponse(body))
	if err != nil || len(p.Jobs) != 3 || *p.Total != 476 || p.Jobs[1].Status != neutral.JobPending || p.Jobs[2].Error.Kind != neutral.ErrInvalidRequest {
		t.Fatalf("%v %+v", err, p)
	}
	out, _ := codec{}.EncodeJobs(p)
	jsontest.Same(t, "list", body, out.Body)
}

// The cancel answer is the example of https://platform.minimax.io/docs/api-reference/video-generation-v2-delete.md .
func TestCancelled(t *testing.T) {
	answer := `{"task_id":"424010985738629","action":"cancelled","status":"cancelled"}`
	c, err := codec{}.DecodeCancelled(wire.JSONResponse([]byte(answer)))
	if err != nil || c.ID != "424010985738629" || c.Done != neutral.CancelCancelled || c.Extra != nil {
		t.Fatalf("%+v %v", c, err)
	}
	out, _ := codec{}.EncodeCancelled(c)
	jsontest.Same(t, "cancel", []byte(answer), out.Body)
}
