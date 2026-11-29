package chatasync

// Fixtures are assembled from https://docs.bigmodel.cn/api-reference/模型-api/对话补全异步 (the request
// examples, with the tool kinds and fields of its schema), its AsyncResponse schema (accepted.json), the
// async-result schema of https://docs.bigmodel.cn/api-reference/模型-api/查询异步结果 (result.json) and
// the error example of https://docs.bigmodel.cn/cn/api/api-code (error.json).

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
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

func TestRequest(t *testing.T) {
	body := read(t, "request.json")
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "glm-5.3" || len(r.Messages) != 1 || len(r.Tools) != 3 {
		t.Fatalf("%+v", r)
	}
	r.Stream = true
	w, diag := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(diag.Issues) != 1 || !dialecttest.Has(diag, "stream", "field_unrepresentable") {
		t.Fatal(diag.Issues)
	}
	if w.Path != Path || w.Method != "POST" {
		t.Error(w.Path)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
	if p, _ := (codec{}).Peek(w.Inbound()); p.Model != "glm-5.3" {
		t.Error(p)
	}
}

func TestResponses(t *testing.T) {
	for _, f := range []string{"accepted.json", "result.json"} {
		body := read(t, f)
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(f, err)
		}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, f, body, openAIDefaults(t, w.Body))
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(read(t, "accepted.json")))
	if r.Job == nil || r.Job.ID != "20261118102030abc123" || r.Job.Status != neutral.JobRunning {
		t.Errorf("%+v", r.Job)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(read(t, "result.json")))
	if r.Job.Status != neutral.JobCompleted || len(r.Parts) != 2 || r.Parts[0].Type != neutral.PartReasoning ||
		r.Usage.InputTokens != 38 || r.StopReason != neutral.StopEnd {
		t.Errorf("%+v", r)
	}
	// a job of another dialect is written with this dialect's words
	w, _ := codec{}.EncodeResponse(&neutral.Response{Job: &neutral.Job{ID: "j1", Status: neutral.JobFailed, Detail: "failed"}}, wire.ResponseOptions{})
	jsontest.Same(t, "foreign job", []byte(`{"id":"j1","task_status":"FAIL"}`), w.Body)
	if id, ok := (codec{}).DecodePoll(codec{}.EncodePoll("j1").Inbound()); !ok || id != "j1" {
		t.Error(id, ok)
	}
}

// openAIDefaults drops the fields the Chat Completions codec writes with OpenAI's defaults (refusal,
// annotations, logprobs), which Zhipu leaves out.
func openAIDefaults(t *testing.T, b []byte) []byte {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	cs, _ := v["choices"].([]any)
	for _, c := range cs {
		c := c.(map[string]any)
		if c["logprobs"] == nil {
			delete(c, "logprobs")
		}
		m := c["message"].(map[string]any)
		if m["refusal"] == nil {
			delete(m, "refusal")
		}
		if a, ok := m["annotations"].([]any); ok && len(a) == 0 {
			delete(m, "annotations")
		}
	}
	out, _ := json.Marshal(v)
	return out
}

func TestErrors(t *testing.T) {
	body := read(t, "error.json")
	e := codec{}.DecodeError(&wire.Response{Status: 400, Body: body})
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "1214" {
		t.Errorf("%+v", e)
	}
	w := codec{}.EncodeError(e)
	if w.Status != 400 {
		t.Error(w.Status)
	}
	jsontest.Same(t, "error", body, w.Body)
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 429, Body: []byte(`{"error":{"code":"1113","message":"您的账户已欠费"}}`)}); err == nil {
		t.Error("no error")
	} else if e := err.(*neutral.Error); e.Kind != neutral.ErrPayment || e.Reason != neutral.ReasonInsufficientBalance {
		t.Error(e.Kind) // an unpaid account, not a rate limit
	}
}

func TestFit(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("glm-5.3")
	if !ok {
		t.Fatal("no glm-5.3 in the catalog")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	r := &neutral.Request{Model: "glm-5.3", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{Model: v})
	if err != nil || w.Path != Path {
		t.Fatal(err)
	}
}
