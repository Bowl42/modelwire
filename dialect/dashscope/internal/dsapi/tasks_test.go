package dsapi

// The list answer is the example of https://help.aliyun.com/zh/model-studio/manage-asynchronous-tasks .

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

const list = `{"total":2,"data":[{"api_key_id":"15xxxx","caller_parent_id":"xxxxxxxxx","caller_uid":"xxxxxxxxx","gmt_create":1745568428109,"model_name":"wanx2.1-kf2v-plus","region":"cn-beijing","request_id":"1abfc3c8-dd25-98da-ad0b-xxxxxx","start_time":1745568428138,"status":"RUNNING","task_id":"50e2ccea-abc4-43d7-a0dc-xxxxxx","user_api_unique_key":"apikey:v1:aigc:image2video:video-synthesis:wanx2.1-kf2v-plus"},{"api_key_id":"15xxxx","caller_parent_id":"xxxxxxxxx","caller_uid":"xxxxxxxxx","end_time":1745568302481,"gmt_create":1745568293253,"model_name":"wanx2.1-t2i-turbo","region":"cn-beijing","request_id":"f6bf34d9-bf87-9e8b-9ed4-xxxxxx","start_time":1745568293273,"status":"SUCCEEDED","task_id":"3c777dbc-8cc6-4d80-aa90-xxxxxx","user_api_unique_key":"apikey:v1:aigc:text2image:image-synthesis:wanx2.1-t2i-turbo"}],"total_page":1,"page_no":1,"request_id":"f6756b7e-d0bb-9b74-813a-xxxxxx","page_size":10}`

func TestTasks(t *testing.T) {
	w := EncodeCancel("73205176")
	if id, ok := DecodeCancel(w.Inbound()); w.Method != "POST" || w.Path != "api/v1/tasks/73205176/cancel" || !ok || id != "73205176" {
		t.Error(w, id)
	}
	q := &neutral.JobQuery{Status: neutral.JobRunning, Model: "wanx2.1-kf2v-plus"}
	q.Extra.Set("x", "start_time", []byte(`"20250425160000"`))
	w = EncodeList("x", q)
	if w.Path != "api/v1/tasks?model_name=wanx2.1-kf2v-plus&start_time=20250425160000&status=RUNNING" {
		t.Error(w.Path)
	}
	if back, ok := DecodeList("x", w.Inbound()); !ok || back.Status != neutral.JobRunning || back.Model != q.Model {
		t.Errorf("%+v", back)
	}
	p, err := DecodeJobs("x", wire.JSONResponse([]byte(list)))
	if err != nil || len(p.Jobs) != 2 || p.Jobs[1].Status != neutral.JobCompleted || *p.Total != 2 || p.HasMore {
		t.Fatalf("%v %+v", err, p)
	}
	out, _ := EncodeJobs("x", p)
	jsontest.Same(t, "list", []byte(list), out.Body)
}

// The cancel answer is the example of the same page.
func TestCancelled(t *testing.T) {
	answer := `{"request_id": "45ac7f13-xxxx-xxxx-xxxx-e03c35068d83"}`
	c, err := DecodeCancelled("x", wire.JSONResponse([]byte(answer)))
	if err != nil || c.Done != neutral.CancelCancelled || c.ID != "" {
		t.Fatalf("%+v %v", c, err)
	}
	out, _ := EncodeCancelled("x", c)
	jsontest.Same(t, "cancel", []byte(answer), out.Body)
	if _, err := DecodeCancelled("x", wire.JSONError(400, []byte(`{"request_id":"r","code":"UnsupportedOperation","message":"Failed to cancel the task, please confirm if the task is in PENDING status."}`))); err == nil {
		t.Error("an error answer decodes as a cancellation")
	}
}
