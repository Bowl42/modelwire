package tokenizer

// Fixtures are assembled from https://docs.bigmodel.cn/api-reference/模型-api/文本分词器: the request
// example with an image part and a tool of its schema (request.json), and the response schema
// (response.json).

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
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

func TestRoundTrips(t *testing.T) {
	body := read(t, "request.json")
	r, err := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "glm-5.3" || r.User != "user_123456" || len(r.Request.Messages) != 1 || len(r.Request.Tools) != 1 {
		t.Fatalf("%+v", r)
	}
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 {
		t.Fatal(err, d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())

	body = read(t, "response.json")
	resp, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	if c := resp.Count; c == nil || c.Tokens != 1180 || c.ByModality["image"] != 1024 || resp.Created != 1795480230 {
		t.Errorf("%+v", resp)
	}
	out, _ := codec{}.EncodeResponse(resp, wire.ResponseOptions{})
	jsontest.Same(t, "response", body, out.Body)
}

func TestFields(t *testing.T) {
	temp := 0.2
	r := &neutral.CountTokensRequest{Model: "glm-5.3", Request: &neutral.Request{Temperature: &temp,
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}}
	w, diag := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if len(diag.Issues) != 1 || !dialecttest.Has(diag, "request.temperature", "field_unrepresentable") {
		t.Fatal(diag.Issues)
	}
	jsontest.Same(t, "fields", []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}]}`), w.Body.Flat())
	if _, err := (codec{}).EncodeRequest(&neutral.CountTokensRequest{Model: "glm-5.3"}, wire.EncodeOptions{}); err == nil {
		t.Error("encoded without a chat request")
	}
}

// A web search the tokenizer's body has no place for is an issue, not a silent drop.
func TestCheckBuiltinTool(t *testing.T) {
	r := &neutral.CountTokensRequest{Model: "glm-5", Request: &neutral.Request{Model: "glm-5", Tools: []neutral.Tool{{Builtin: "web_search"}},
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Path != "request.tools[0]" || d.Issues[0].Code != "builtin_tool_unrepresentable" {
		t.Errorf("issues %v", d.Issues)
	}
}
