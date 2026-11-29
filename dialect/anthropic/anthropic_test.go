package anthropic

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// normalize expands the short forms: string content and system are one text block.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if s, ok := val.(string); ok && (k == "content" || k == "system") {
				if _, isMsg := x["role"]; isMsg || k == "system" || x["type"] == "tool_result" {
					x[k] = []any{map[string]any{"type": "text", "text": s}}
					continue
				}
			}
			x[k] = normalize(val)
		}
		return x
	case []any:
		for i := range x {
			x[i] = normalize(x[i])
		}
	}
	return v
}

func TestRequestRoundTrip(t *testing.T) {
	c, _ := wire.CodecOf[wire.Codec](Name)
	w := &wire.Inbound{Path: "v1/messages", Body: dialecttest.Read(t, "testdata/request_tools.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)

	// the neutral form is what an agent would read
	if r.Thinking == nil || r.Thinking.Mode != "adaptive" || r.Thinking.Level != "high" || r.Thinking.Display != "summarized" {
		t.Errorf("thinking %+v", r.Thinking)
	}
	if r.ServiceMode != "fast" || r.User != "u-123" || !r.Stream {
		t.Errorf("mode %q user %q stream %v", r.ServiceMode, r.User, r.Stream)
	}
	if len(r.Tools) != 3 || r.Tools[1].Builtin != "web_search" || r.Tools[2].Builtin != "mcp" {
		t.Errorf("tools %+v", r.Tools)
	}
	roles := []neutral.Role{}
	for _, m := range r.Messages {
		roles = append(roles, m.Role)
	}
	want := []neutral.Role{"user", "assistant", "tool", "user", "assistant", "user"}
	if len(roles) != len(want) {
		t.Fatalf("roles %v", roles)
	}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("roles %v", roles)
		}
	}
	if r.Extra.Of(Name)["context_management"] == nil || r.Extra.Of(Name)["service_tier"] == nil {
		t.Errorf("unmodeled fields not kept: %v", r.Extra)
	}
	last := r.Messages[4].Parts
	if last[3].Type != neutral.PartOpaque {
		t.Errorf("container_upload should be opaque, got %s", last[3].Type)
	}
}

func TestResponseRoundTrip(t *testing.T) {
	c, _ := wire.CodecOf[wire.Codec](Name)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response.json"), normalize)
	u := r.Usage
	if u.InputTokens != 5120 || u.CacheReadTokens != 3000 || u.CacheWriteTokens["1h"] != 1500 || u.ToolUses["web_search"] != 2 {
		t.Errorf("usage %+v", u)
	}
	if r.StopReason != neutral.StopToolCall {
		t.Errorf("stop %s", r.StopReason)
	}
}

func TestStream(t *testing.T) {
	c, _ := wire.CodecOf[wire.Codec](Name)
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream.sse"))
	if len(r.Parts) != 3 {
		t.Fatalf("parts %+v", r.Parts)
	}
	if r.Parts[0].Reasoning.Text != "Let me think about it." || r.Parts[0].Signature != "EqQBCgIYAhIM" {
		t.Errorf("reasoning %+v", r.Parts[0])
	}
	if r.Parts[1].Text != "Checking now." {
		t.Errorf("text %q", r.Parts[1].Text)
	}
	if string(r.Parts[2].ToolCall.Arguments) != `{"city": "Berlin"}` {
		t.Errorf("args %s", r.Parts[2].ToolCall.Arguments)
	}
	if r.StopReason != neutral.StopToolCall || r.Usage.OutputTokens != 89 || r.Usage.InputTokens != 35 {
		t.Errorf("stop %s usage %+v", r.StopReason, r.Usage)
	}
}

func view(t *testing.T, id string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model(id)
	if !ok {
		t.Fatalf("no %s", id)
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestEncodeWithCatalog(t *testing.T) {
	c, _ := wire.CodecOf[wire.Codec](Name)
	temp := 0.2
	req := &neutral.Request{
		Model: "claude-opus-5-5",
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"},
				{Type: neutral.PartAudio, Media: &neutral.Media{MIMEType: "audio/wav", Data: []byte{1}}}}},
			// a call without an id, as Gemini sends them, and its result
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{
				{Type: neutral.PartReasoning, Origin: "openai.responses", Reasoning: &neutral.Reasoning{Encrypted: "x"}},
				{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "f", Arguments: json.RawMessage(`{"a":1}`)}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{Name: "f",
				Content: []neutral.Part{{Type: neutral.PartText, Text: "ok"}}}}}},
		},
		Tools:       []neutral.Tool{{Builtin: "web_search"}, {Name: "f", Parameters: json.RawMessage(`{"type":"object"}`)}},
		Thinking:    &neutral.Thinking{Level: "max", Display: "summarized"},
		Temperature: &temp,
		ServiceMode: "fast",
	}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: view(t, "claude-opus-5-5")})
	var got map[string]any
	_ = json.Unmarshal(w.Body.Flat(), &got)
	if got["max_tokens"].(float64) != 128000 {
		t.Errorf("max_tokens %v", got["max_tokens"])
	}
	if _, ok := got["temperature"]; ok {
		t.Error("temperature should be dropped: Opus 5.5 takes only the default")
	}
	tools := got["tools"].([]any)
	if tools[0].(map[string]any)["type"] != "web_search_20260318" {
		t.Errorf("web search type %v", tools[0])
	}
	if got["output_config"].(map[string]any)["effort"] != "max" || got["thinking"].(map[string]any)["type"] != "adaptive" {
		t.Errorf("thinking %v %v", got["thinking"], got["output_config"])
	}
	msgs := got["messages"].([]any)
	call := msgs[1].(map[string]any)["content"].([]any)
	if len(call) != 1 {
		t.Errorf("foreign reasoning should be dropped: %v", call)
	}
	id := call[0].(map[string]any)["id"]
	res := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if id == "" || res["tool_use_id"] != id {
		t.Errorf("tool ids not paired: %v %v", id, res["tool_use_id"])
	}
	for _, want := range []struct{ path, code string }{{"temperature", "field_default_only"}, {"messages[0].parts[1]", "part_audio"},
		{"max_output_tokens", "max_tokens_required"}, {"messages[1].parts[1].tool_call.id", ""}} {
		if !dialecttest.Has(d, want.path, want.code) && !(want.code == "" && dialecttest.Has(d, "messages[1].parts[1]", "tool_call_id_required")) {
			t.Errorf("no issue %s at %s: %v", want.code, want.path, d.Issues)
		}
	}
}

func TestErrors(t *testing.T) {
	c, _ := wire.CodecOf[wire.Codec](Name)
	e := c.DecodeError(wire.JSONError(529, []byte(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)))
	if e.Kind != neutral.ErrOverloaded || e.Message != "Overloaded" {
		t.Errorf("%+v", e)
	}
	status, body := dialecttest.Wire(c.EncodeError(e))
	if status != 529 || !bytes.Contains(body, []byte("overloaded_error")) {
		t.Errorf("%d %s", status, body)
	}
}

func TestShellSides(t *testing.T) {
	c, _ := wire.CodecOf[wire.Codec](Name)
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, _ := cat.Model("claude-opus-5-5")
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	req := &neutral.Request{Model: "claude-opus-5-5", Tools: []neutral.Tool{{Builtin: "shell"}, {Builtin: "shell", Client: true}},
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}
	w, _ := dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: v})
	var got struct {
		Tools []struct{ Type, Name string } `json:"tools"`
	}
	_ = json.Unmarshal(w.Body.Flat(), &got)
	if len(got.Tools) != 2 || !strings.HasPrefix(got.Tools[0].Type, "code_execution_") || got.Tools[0].Name != "code_execution" ||
		!strings.HasPrefix(got.Tools[1].Type, "bash_") || got.Tools[1].Name != "bash" {
		t.Errorf("tools %+v", got.Tools)
	}
	back, err := c.DecodeRequest(w.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	if back.Tools[0].Builtin != "shell" || back.Tools[0].Client || back.Tools[1].Builtin != "shell" || !back.Tools[1].Client {
		t.Errorf("decoded %+v", back.Tools)
	}
}

func TestInferenceGeo(t *testing.T) {
	body := `{"model":"claude-opus-4-6","max_tokens":64,"inference_geo":"us","messages":[{"role":"user","content":"Hi"}]}`
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: "v1/messages", Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	if r.InferenceGeo != "us" || r.Extra.Of(Name)["inference_geo"] != nil {
		t.Fatalf("geo %q, extra %v", r.InferenceGeo, r.Extra.Of(Name))
	}
	w, _ := dialecttest.Encode(t, wire.Codec(codec{}), r, wire.EncodeOptions{})
	if !bytes.Contains(w.Body.Flat(), []byte(`"inference_geo":"us"`)) {
		t.Errorf("body %s", w.Body.Flat())
	}
}
