package batches

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// The action_* files are the cURL bodies and the answers of the Volcano Engine pages, one per Action
// (create-, get-, list-, update-, stop-, resume- and delete-batch-inference-job(s)-api);
// byteplus_get_response.json is GetBatchInferenceJob's answer on docs.byteplus.com.
func TestActionsRoundTrip(t *testing.T) {
	c := actionsCodec{}
	for op, action := range actions {
		name := map[neutral.ResourceOperation]string{neutral.OpCreate: "create", neutral.OpGet: "get", neutral.OpList: "list",
			neutral.OpUpdate: "update", neutral.OpCancel: "stop", neutral.OpResume: "resume", neutral.OpDelete: "delete"}[op]
		body := read(t, "action_"+name+"_request.json")
		r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: "?Action=" + action + "&Version=2024-01-01", Body: body})
		if err != nil {
			t.Fatal(name, err)
		}
		if r.Operation != op {
			t.Errorf("%s: operation %s", name, r.Operation)
		}
		d := &wire.Diagnosis{Check: true}
		c.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := c.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 {
			t.Fatal(name, err, d.Issues)
		}
		if w.Path != "?Action="+action+"&Version=2024-01-01" || w.Method != "POST" {
			t.Errorf("%s: %s %s", name, w.Method, w.Path)
		}
		jsontest.Same(t, name+" request", body, w.Body.Flat())

		resp := read(t, "action_"+name+"_response.json")
		br, err := c.DecodeResponse(wire.JSONResponse(resp))
		if err != nil {
			t.Fatal(name, err)
		}
		if br.Operation != op {
			t.Errorf("%s: answer operation %s", name, br.Operation)
		}
		out, err := c.EncodeResponse(br, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(name, err)
		}
		jsontest.Same(t, name+" response", resp, out.Body)
	}
}

func TestActionsFields(t *testing.T) {
	c := actionsCodec{}
	r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: "?Action=ListBatchInferenceJobs&Version=2024-01-01",
		Body: read(t, "action_list_request.json")})
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "doubao-seed-2-0-pro-260215" || r.Name != "批量推理任务" || *r.Page.Number != 1 || *r.Page.Limit != 10 || r.Page.Order != "desc" {
		t.Errorf("%+v %+v", r, r.Page)
	}
	br, err := c.DecodeResponse(wire.JSONResponse(read(t, "action_get_response.json")))
	if err != nil {
		t.Fatal(err)
	}
	b := br.Batches[0]
	if b.Status != neutral.JobCompleted || b.Detail != "Completed" || b.Model != "doubao-seed-2-0-pro-260215" ||
		b.Counts.Total != 2 || b.CreatedAt != 1726660001 ||
		b.Input.URL != "tos://my-bucket-name/batch-inference-job/dataset/my-job.jsonl" || b.Metadata["owner"] != "team-a" {
		t.Errorf("%+v", b)
	}
	// BytePlus answers in the same shape
	bp := read(t, "byteplus_get_response.json")
	if br, err = c.DecodeResponse(wire.JSONResponse(bp)); err != nil || br.Batches[0].Model != "doubao-pro-32k-240615" {
		t.Fatal(br, err)
	}
	out, _ := c.EncodeResponse(br, wire.ResponseOptions{})
	jsontest.Same(t, "byteplus", bp, out.Body)

	// operations that take only an id have no place for the rest
	w, d := dialecttest.Encode(t, c, &neutral.BatchRequest{Operation: neutral.OpCancel, ID: "bi-1", Name: "x"}, wire.EncodeOptions{})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "name", "field_unrepresentable") {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "cancel", []byte(`{"Id":"bi-1"}`), w.Body.Flat())
	// a list pages by number
	w, d = dialecttest.Encode(t, c, &neutral.BatchRequest{Operation: neutral.OpList, Page: &neutral.Page{After: "x"}}, wire.EncodeOptions{})
	if !dialecttest.Has(d, "page.after", "field_unrepresentable") {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "list", []byte(`{}`), w.Body.Flat())
	del := &neutral.BatchRequest{Operation: neutral.OpDelete}
	if _, err := c.EncodeRequest(del, wire.EncodeOptions{}); err == nil {
		t.Error("a delete without an id should fail")
	}
	d = &wire.Diagnosis{}
	c.CheckRequest(del, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "id", "id_required") {
		t.Error(d.Issues)
	}
	content := &neutral.BatchRequest{Operation: neutral.OpContent, ID: "bi-1"}
	if _, err := c.EncodeRequest(content, wire.EncodeOptions{}); err == nil {
		t.Error("content has no Action")
	}
	d = &wire.Diagnosis{}
	c.CheckRequest(content, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "operation_unsupported") {
		t.Error(d.Issues)
	}
	// an error in the OpenAPI's shape
	e := c.DecodeError(wire.JSONError(401, read(t, "error.json")))
	if e.Code != "SignatureDoesNotMatch" || e.Origin != ActionsName || e.Kind != neutral.ErrAuthentication {
		t.Errorf("%+v", e)
	}
}

func TestActionsJobContracts(t *testing.T) {
	c := actionsCodec{}
	w := c.EncodeCancel("bi-20240918194641-r2nwq")
	jsontest.Same(t, "stop", read(t, "action_stop_request.json"), w.Body.Flat())
	if id, ok := c.DecodeCancel(w.Inbound()); !ok || id != "bi-20240918194641-r2nwq" {
		t.Error(id, ok)
	}
	n, size := 1, 10
	q := &neutral.JobQuery{Status: neutral.JobCompleted, IDs: []string{"bi-20240918194641-r2nwq"}, Model: "doubao-seed-2-0-pro-260215",
		Page: &neutral.Page{Number: &n, Limit: &size}}
	lw := c.EncodeList(q)
	back, ok := c.DecodeList(lw.Inbound())
	if !ok || back.Status != q.Status || back.Model != q.Model || len(back.IDs) != 1 || *back.Page.Limit != 10 {
		t.Errorf("%+v", back)
	}
	resp := read(t, "action_list_response.json")
	p, err := c.DecodeJobs(wire.JSONResponse(resp))
	if err != nil || len(p.Jobs) != 1 || p.Jobs[0].Status != neutral.JobCompleted || *p.Total != 1 || p.HasMore ||
		p.Jobs[0].Model != "doubao-seed-2-0-pro-260215" || p.Jobs[0].Created == 0 {
		t.Fatalf("%+v %v", p, err)
	}
	out, err := c.EncodeJobs(p)
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "jobs", resp, out.Body)
}

func TestCancelled(t *testing.T) {
	c := actionsCodec{}
	got, err := c.DecodeCancelled(wire.JSONResponse(read(t, "action_stop_response.json")))
	if err != nil || got.Done != neutral.CancelCancelled {
		t.Fatalf("%+v %v", got, err)
	}
	out, err := c.EncodeCancelled(got)
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "stop", read(t, "action_stop_response.json"), out.Body)
}
