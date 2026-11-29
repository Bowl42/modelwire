package textgeneration

// The testdata are the samples of Model Studio's pages (checked 2026-11-18): request_stream.json and
// request_long_document.json from https://help.aliyun.com/zh/model-studio/qwen-api-via-dashscope,
// response.json from https://help.aliyun.com/zh/model-studio/text-generation, response_cached.json from
// https://help.aliyun.com/zh/model-studio/context-cache, stream_search.sse from
// https://help.aliyun.com/zh/model-studio/web-search (the page prints each event on one line; here each
// field has its line). error.json has the documented body shape ({"request_id", "code", "message"}) with
// a message the error-code page lists (https://help.aliyun.com/zh/model-studio/error-code).

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	_ "github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

func codecT(t *testing.T) wire.Codec {
	t.Helper()
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRequestRoundTrip(t *testing.T) {
	c := codecT(t)
	w := &wire.Inbound{Method: "POST", Path: Path, Headers: http.Header{"X-Dashscope-Sse": {"enable"}},
		Body: dialecttest.Read(t, "testdata/request_stream.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, nil)
	if !r.Stream || len(r.System) != 1 || r.System[0].Text != "You are a helpful assistant." || len(r.Messages) != 1 {
		t.Errorf("request %+v", r)
	}
	out, _ := c.EncodeRequest(r, wire.EncodeOptions{})
	if out.Headers.Get("X-Dashscope-Sse") != "enable" || out.Path != Path {
		t.Errorf("wire %+v", out)
	}
	if p, err := c.Peek(w); err != nil || !p.Stream || p.Model != "qwen-plus" {
		t.Errorf("peek %+v %v", p, err)
	}
}

func TestLongDocument(t *testing.T) {
	c := codecT(t)
	w := &wire.Inbound{Method: "POST", Path: Path, Body: dialecttest.Read(t, "testdata/request_long_document.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, nil)
	if len(r.System) != 2 || r.System[1].Type != neutral.PartDocument || r.System[1].Media.FileID != "{FILE_ID}" {
		t.Errorf("system %+v", r.System)
	}
}

func TestResponses(t *testing.T) {
	c := codecT(t)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response.json"), nil)
	if r.ID != "09dceb20-ae2e-999b-85f9-xxxxxx" || r.StopReason != neutral.StopEnd || len(r.Parts) != 1 ||
		r.Usage.InputTokens != 26 || r.Usage.OutputTokens != 66 {
		t.Errorf("response %+v", r)
	}
	r = dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response_cached.json"), nil)
	if r.Usage.CacheReadTokens != 2048 || r.Usage.InputTokens != 3019 {
		t.Errorf("usage %+v", r.Usage)
	}
}

func TestStream(t *testing.T) {
	c := codecT(t)
	stream := dialecttest.Read(t, "testdata/stream_search.sse")
	r := dialecttest.StreamRoundTrip(t, c, stream)
	if len(r.Parts) != 1 || !strings.HasPrefix(r.Parts[0].Text, "根据现有") || !strings.HasSuffix(r.Parts[0].Text, "出行安排。") {
		t.Errorf("parts %+v", r.Parts)
	}
	if r.StopReason != neutral.StopEnd || r.Usage == nil || r.Usage.OutputTokens != 284 || r.Usage.ToolUses["web_search"] != 1 {
		t.Errorf("end %+v usage %+v", r, r.Usage)
	}
	for _, cut := range dialecttest.Cuts(stream, 2) {
		dialecttest.Truncated(t, c, cut)
	}
}

// A stream without incremental_output repeats everything so far; the decoder gives the same deltas.
func TestCumulativeStream(t *testing.T) {
	c := codecT(t)
	ev := func(id int, text, finish string) string {
		b, _ := json.Marshal(map[string]any{"output": map[string]any{"choices": []any{map[string]any{
			"message": map[string]any{"content": text, "role": "assistant"}, "finish_reason": finish}}},
			"usage": map[string]any{"input_tokens": 3, "output_tokens": id, "total_tokens": 3 + id}, "request_id": "r"})
		return "id:1\nevent:result\n:HTTP_STATUS/200\ndata:" + string(b) + "\n\n"
	}
	// the page's illustration of the two forms: "I", "I like", "I like apple", "I like apple."
	stream := ev(1, "I", "null") + ev(2, "I like", "null") + ev(3, "I like apple", "null") + ev(4, "I like apple.", "stop")
	r := dialecttest.Accumulate(t, dialecttest.Events(t, c, strings.NewReader(stream)))
	if len(r.Parts) != 1 || r.Parts[0].Text != "I like apple." {
		t.Errorf("parts %+v", r.Parts)
	}
}

func TestErrors(t *testing.T) {
	c := codecT(t)
	body := dialecttest.Read(t, "testdata/error.json")
	e := c.DecodeError(wire.JSONError(400, body))
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "InvalidParameter" || e.Status != 400 ||
		e.Type != "902fee3b-f7f0-9a8c-96a1-6b4ea25af114" {
		t.Errorf("error %+v", e)
	}
	w := c.EncodeError(e)
	if w.Status != 400 || !wire.JSONEqual(w.Body, body) {
		t.Errorf("encoded %d %s", w.Status, w.Body)
	}
	if _, err := c.DecodeResponse(wire.JSONError(400, body)); !errors.As(err, new(*neutral.Error)) {
		t.Errorf("decode error status: %v", err)
	}
	// an error event ends a stream
	stream := "id:1\nevent:error\n:HTTP_STATUS/400\ndata:" + string(bytes.Join(bytes.Fields(body), nil)) + "\n\n"
	d := c.NewEventDecoder(strings.NewReader(stream), wire.StreamContext{})
	ev, err := d.Next()
	if err != nil || ev.Type != neutral.EventError || ev.Error.Code != "InvalidParameter" {
		t.Errorf("event %+v %v", ev, err)
	}
	if _, err := d.Next(); err != io.EOF {
		t.Errorf("after error: %v", err)
	}
}

// A request from another dialect: tools, thinking, a breakpoint, the output limit.
func TestEncodeNeutral(t *testing.T) {
	c := codecT(t)
	budget, on := 2048, true
	maxOut := 100
	strict := true
	req := &neutral.Request{Model: "qwen-plus",
		System: []neutral.Part{{Type: neutral.PartText, Text: "long prefix", Cache: &neutral.Cache{}}},
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "weather?"}}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{
				{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: "use the tool"}},
				{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "call_1", Name: "get_weather", Arguments: json.RawMessage(`{"location":"Hangzhou"}`)}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "call_1",
				Content: []neutral.Part{{Type: neutral.PartText, Text: "sunny"}}}}}},
		},
		Tools:           []neutral.Tool{{Name: "get_weather", Parameters: json.RawMessage(`{"type":"object"}`)}, {Builtin: "web_search"}},
		Thinking:        &neutral.Thinking{On: &on, Budget: &budget},
		Output:          &neutral.OutputFormat{Type: "json_schema", Name: "w", Schema: json.RawMessage(`{"type":"object"}`), Strict: &strict},
		MaxOutputTokens: &maxOut, Stream: true, User: "u1",
	}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	// the tool result takes its call's name; the user has no field
	if len(d.Issues) != 2 || !dialecttest.Has(d, "messages[2].parts[0].tool_result.name", "") || !dialecttest.Has(d, "user", "field_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}
	want := `{"model":"qwen-plus","input":{"messages":[
		{"role":"system","content":[{"type":"text","text":"long prefix","cache_control":{"type":"ephemeral"}}]},
		{"role":"user","content":"weather?"},
		{"role":"assistant","content":"","reasoning_content":"use the tool","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"location\":\"Hangzhou\"}"}}]},
		{"role":"tool","content":"sunny","tool_call_id":"call_1","name":"get_weather"}]},
		"parameters":{"result_format":"message","incremental_output":true,
		"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}],"enable_search":true,
		"response_format":{"type":"json_schema","json_schema":{"name":"w","schema":{"type":"object"},"strict":true}},
		"enable_thinking":true,"thinking_budget":2048,"max_tokens":100}}`
	if !wire.JSONEqual(w.Body.Flat(), []byte(want)) {
		t.Errorf("body\n%s", w.Body.Flat())
	}
	// and it decodes back to the same settings
	r, err := c.DecodeRequest(w.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	if r.Thinking.On == nil || !*r.Thinking.On || *r.Thinking.Budget != 2048 || len(r.Tools) != 2 || r.System[0].Cache == nil ||
		r.Messages[1].Parts[0].Reasoning.Text != "use the tool" || r.Messages[2].Parts[0].ToolResult.CallID != "call_1" {
		t.Errorf("decoded %+v", r)
	}
}

// With a catalog model the mode and level are the model's words.
func TestThinkingWithModel(t *testing.T) {
	c := codecT(t)
	m := &catalog.Model{ID: "qwen-x", Thinking: &catalog.Thinking{Control: "dashscope_thinking",
		Modes:  []catalog.ThinkingMode{{Name: "thinking", Thinks: "yes"}, {Name: "non_thinking", Thinks: "no"}},
		Levels: []catalog.ThinkingLevel{{Name: "low"}, {Name: "deep", Value: "xhigh"}}}}
	req := &neutral.Request{Model: "qwen-x", Messages: []neutral.Message{{Role: neutral.RoleUser,
		Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}, Thinking: &neutral.Thinking{Mode: "non_thinking", Level: "deep"}}
	w, err := c.EncodeRequest(req, wire.EncodeOptions{Model: m})
	if err != nil {
		t.Fatal(err)
	}
	var b struct {
		Parameters map[string]any `json:"parameters"`
	}
	_ = json.Unmarshal(w.Body.Flat(), &b)
	if b.Parameters["enable_thinking"] != false || b.Parameters["reasoning_effort"] != "xhigh" {
		t.Errorf("parameters %v", b.Parameters)
	}
}

// A response converts to the OpenAI Chat Completions form and back.
func TestToChatCompletions(t *testing.T) {
	c := codecT(t)
	r, err := c.DecodeResponse(wire.JSONResponse(dialecttest.Read(t, "testdata/response_cached.json")))
	if err != nil {
		t.Fatal(err)
	}
	oc, err := wire.CodecOf[wire.Codec]("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	w, err := oc.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	back, err := oc.DecodeResponse(w)
	if err != nil {
		t.Fatal(err)
	}
	if back.Usage.CacheReadTokens != 2048 || back.Parts[0].Text != r.Parts[0].Text {
		t.Errorf("back %+v", back)
	}
}
