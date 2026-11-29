package responses

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	_ "github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// normalize expands the short forms: a string input is one user message, a message's type defaults to
// message, string content is one text part, and a string tool output is one input_text part.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if s, ok := x["input"].(string); ok {
			x["input"] = []any{map[string]any{"type": "message", "role": "user", "content": s}}
		}
		if role, ok := x["role"].(string); ok {
			if _, ok := x["type"]; !ok {
				x["type"] = "message"
			}
			if s, ok := x["content"].(string); ok {
				x["content"] = []any{map[string]any{"type": textType(role), "text": s}}
			}
		}
		if t, _ := x["type"].(string); t == "function_call_output" || t == "custom_tool_call_output" {
			if s, ok := x["output"].(string); ok {
				x["output"] = []any{map[string]any{"type": "input_text", "text": s}}
			}
		}
		for k, val := range x {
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

func codecOf(t *testing.T) wire.Codec {
	t.Helper()
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRequestRoundTrip(t *testing.T) {
	c := codecOf(t)
	w := &wire.Inbound{Path: "responses", Body: dialecttest.Read(t, "testdata/request.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)

	if len(r.System) != 2 || r.System[0].Text != "You are a careful assistant." || r.System[1].Text != "Answer in English." ||
		rawString(r.System[1].Extra.Of(Name)[roleKey]) != "developer" {
		t.Errorf("system %+v", r.System)
	}
	if th := r.Thinking; th == nil || th.Level != "high" || th.Mode != "pro" || th.Display != "auto" {
		t.Errorf("thinking %+v", r.Thinking)
	}
	if o := r.Output; o == nil || o.Type != "json_schema" || o.Name != "answer" || o.Strict == nil || !*o.Strict {
		t.Errorf("output %+v", r.Output)
	}
	if r.ServiceMode != "fast" || r.User != "u-123" || !r.Stream || r.Store == nil || *r.Store {
		t.Errorf("mode %q user %q stream %v store %v", r.ServiceMode, r.User, r.Stream, r.Store)
	}
	if r.ParallelToolCalls == nil || *r.ParallelToolCalls || r.ToolChoice == nil || r.ToolChoice.Mode != neutral.ToolAuto {
		t.Errorf("tool choice %+v parallel %v", r.ToolChoice, r.ParallelToolCalls)
	}
	x := r.Extra.Of(Name)
	for _, k := range []string{"reasoning.context", "text.verbosity", "text.format.description", "include", "service_tier", "prompt_cache_key"} {
		if x[k] == nil {
			t.Errorf("%s not kept: %v", k, x)
		}
	}
	builtins := map[string]bool{}
	for _, tl := range r.Tools {
		if tl.Builtin != "" {
			builtins[tl.Builtin] = true
		}
	}
	for _, b := range []string{"web_search", "file_search", "code_interpreter", "computer", "mcp"} {
		if !builtins[b] {
			t.Errorf("built-in %s not recognized: %+v", b, r.Tools)
		}
	}
	if r.Tools[0].Name != "get_weather" || !r.Tools[5].Freeform || r.Tools[5].Grammar[Name] == nil {
		t.Errorf("tools %+v", r.Tools)
	}

	roles := []neutral.Role{}
	for _, m := range r.Messages {
		roles = append(roles, m.Role)
	}
	want := []neutral.Role{"user", "assistant", "tool", "assistant", "tool", "assistant", "tool", "assistant", "system", "user"}
	if len(roles) != len(want) {
		t.Fatalf("roles %v", roles)
	}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("roles %v", roles)
		}
	}
	if rawString(r.Messages[8].Extra.Of(Name)["role"]) != "system" {
		t.Errorf("system role not kept: %+v", r.Messages[8])
	}
	user := r.Messages[0].Parts
	if user[0].Cache == nil || user[0].Cache.TTL != "12h" {
		t.Errorf("cache breakpoint %+v", user[0].Cache)
	}
	if user[1].Type != neutral.PartImage || string(user[1].Media.Data) != "\x89PNG\r\n\x1a\n" || user[1].Media.Detail != "high" {
		t.Errorf("inline image %+v", user[1].Media)
	}
	if user[3].Type != neutral.PartDocument || user[3].Media.MIMEType != "application/pdf" || user[3].Media.Filename != "report.pdf" {
		t.Errorf("pdf %+v", user[3])
	}
	if user[4].Type != neutral.PartFile || user[4].Media.FileID == "" {
		t.Errorf("file %+v", user[4])
	}
	asst := r.Messages[1].Parts
	if asst[0].Type != neutral.PartReasoning || !asst[0].Reasoning.Summary || asst[0].Reasoning.Encrypted != "gAAAAABor0A3vJ0q" || asst[0].Origin != Name {
		t.Errorf("reasoning %+v", asst[0])
	}
	if asst[1].Type != neutral.PartText || len(asst[1].Citations) != 1 || asst[1].Citations[0].URL != "https://example.com/n" {
		t.Errorf("cited text %+v", asst[1])
	}
	if tc := asst[2].ToolCall; tc == nil || tc.ID != "call_8Hc7mQ" || string(tc.Arguments) != `{"city":"Paris"}` {
		t.Errorf("function call %+v", asst[2])
	}
	if tr := r.Messages[2].Parts[0].ToolResult; tr == nil || tr.CallID != "call_8Hc7mQ" || tr.Content[0].Text != "18C, cloudy" {
		t.Errorf("function output %+v", r.Messages[2].Parts[0])
	}
	ws := r.Messages[3].Parts[0]
	if ws.Type != neutral.PartServerToolCall || ws.ServerToolCall.Name != "web_search" {
		t.Errorf("web search call %+v", ws)
	}
	if cc := r.Messages[3].Parts[1].ToolCall; cc == nil || cc.Name != "computer" || cc.ID != "call_cu1" {
		t.Errorf("computer call %+v", r.Messages[3].Parts[1])
	}
	if shot := r.Messages[4].Parts[0].ToolResult; shot == nil || shot.Content[0].Type != neutral.PartImage {
		t.Errorf("computer output %+v", r.Messages[4].Parts[0])
	}
	if cc := r.Messages[5].Parts[0].ToolCall; cc == nil || !cc.Freeform || cc.Input != "SELECT 1;" {
		t.Errorf("custom tool call %+v", r.Messages[5].Parts[0])
	}
	if tool := r.Messages[6].Parts; len(tool) != 2 || tool[1].Type != neutral.PartOpaque || tool[1].ID != "msg_older" {
		t.Errorf("item_reference should be opaque, after the tool output: %+v", tool)
	}
}

func TestShortForms(t *testing.T) {
	c := codecOf(t)
	for _, body := range []string{
		`{"model":"gpt-5.4","input":"Hello"}`,
		`{"model":"gpt-5.4","input":[{"role":"user","content":"Hi"},{"role":"assistant","content":"Hello"},{"role":"assistant","content":"Again"}]}`,
		`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Hi"}]}],"reasoning":{},"text":{"format":{"type":"json_object"}},"service_tier":"default","stream":false}`,
	} {
		r := dialecttest.RequestRoundTrip(t, c, &wire.Inbound{Body: []byte(body)}, normalize)
		if len(r.Messages) == 2 && (len(r.Messages[1].Parts) != 2 || r.Messages[1].Parts[0].Group == r.Messages[1].Parts[1].Group) {
			t.Errorf("two assistant items should keep apart: %+v", r.Messages[1])
		}
		if len(r.Messages) == 0 {
			t.Errorf("no messages from %s", body)
		}
	}
}

func TestResponseRoundTrip(t *testing.T) {
	c := codecOf(t)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response.json"), normalize)
	u := r.Usage
	if u.InputTokens != 5120 || u.CacheReadTokens != 3000 || u.CacheWriteTokens["12h"] != 1500 || u.CacheWriteTokens["30m"] != 300 {
		t.Errorf("usage %+v", u)
	}
	if u.OutputTokens != 812 || u.ReasoningTokens != 640 || u.ToolUses["web_search"] != 1 || u.ToolUses["file_search"] != 1 {
		t.Errorf("usage %+v", u)
	}
	if r.StopReason != neutral.StopToolCall || r.StopDetail != "completed" || r.ServiceMode != "fast" {
		t.Errorf("stop %s %s mode %s", r.StopReason, r.StopDetail, r.ServiceMode)
	}
	if len(r.Parts) != 6 || r.Parts[0].Reasoning.Text != "**Finding the news**\n\nI should search first.\n\n**Calling the weather tool**\n\nThen ask for the weather." {
		t.Fatalf("parts %+v", r.Parts)
	}
	if r.Parts[4].Type != neutral.PartRefusal || r.Parts[4].ID != r.Parts[3].ID {
		t.Errorf("refusal %+v", r.Parts[4])
	}
}

func TestStopReasons(t *testing.T) {
	c := codecOf(t)
	body := `{"id":"resp_1","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"model":"gpt-6-sol","output":[],"usage":null}`
	r := dialecttest.ResponseRoundTrip(t, c, []byte(body), normalize)
	if r.StopReason != neutral.StopMaxTokens || r.StopDetail != "max_output_tokens" {
		t.Errorf("stop %s %s", r.StopReason, r.StopDetail)
	}
	// a response of another API
	out, err := c.EncodeResponse(&neutral.Response{ID: "msg_1", Model: "claude-opus-5-5", Origin: "anthropic.messages",
		StopReason: neutral.StopContentFilter, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}},
		Usage: &neutral.Usage{InputTokens: 10, OutputTokens: 2, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, ToolUses: map[string]int{"web_search": 3}}}, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(out.Body, &got)
	if got["status"] != "incomplete" || got["incomplete_details"].(map[string]any)["reason"] != "content_filter" {
		t.Errorf("status %v %v", got["status"], got["incomplete_details"])
	}
	if got["tool_usage"].(map[string]any)["web_search"].(map[string]any)["num_requests"].(float64) != 3 {
		t.Errorf("tool usage %v", got["tool_usage"])
	}
	msg := got["output"].([]any)[0].(map[string]any)
	if msg["id"] == "" || msg["status"] != "completed" || msg["content"].([]any)[0].(map[string]any)["type"] != "output_text" {
		t.Errorf("message %v", msg)
	}
}

func TestStream(t *testing.T) {
	c := codecOf(t)
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream.sse"))
	if len(r.Parts) != 3 {
		t.Fatalf("parts %+v", r.Parts)
	}
	if r.Parts[0].Reasoning.Text != "**Checking the weather**\n\nThe user wants Berlin.\n\nI will call the tool." || r.Parts[0].Reasoning.Encrypted != "gAAAAABor1Cj" {
		t.Errorf("reasoning %+v", r.Parts[0].Reasoning)
	}
	if r.Parts[1].Text != "Checking Berlin now." || len(r.Parts[1].Citations) != 1 {
		t.Errorf("text %+v", r.Parts[1])
	}
	if string(r.Parts[2].ToolCall.Arguments) != `{"city": "Berlin"}` || r.Parts[2].ToolCall.ID != "call_Wb7x" {
		t.Errorf("call %+v", r.Parts[2].ToolCall)
	}
	if r.StopReason != neutral.StopToolCall || r.Usage.OutputTokens != 89 || r.Usage.InputTokens != 35 || r.Usage.ReasoningTokens != 42 {
		t.Errorf("stop %s usage %+v", r.StopReason, r.Usage)
	}
	if r.ID != "resp_68af50a1c3" || r.Model != "gpt-6-sol" {
		t.Errorf("id %s model %s", r.ID, r.Model)
	}
}

// TestStreamFromAnthropic encodes another API's stream and reads it back.
func TestStreamFromAnthropic(t *testing.T) {
	ac, err := wire.CodecOf[wire.Codec]("anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	es := dialecttest.Events(t, ac, bytes.NewReader(dialecttest.Read(t, "../../anthropic/testdata/stream.sse")))
	first := dialecttest.Accumulate(t, es)
	var buf bytes.Buffer
	enc := codecOf(t).NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	r := dialecttest.Accumulate(t, dialecttest.Events(t, codecOf(t), &buf))
	if len(r.Parts) != len(first.Parts) || r.StopReason != first.StopReason || r.Usage.OutputTokens != first.Usage.OutputTokens {
		t.Fatalf("got %+v\nwant %+v", r, first)
	}
	for i := range r.Parts {
		if r.Parts[i].Type != first.Parts[i].Type || r.Parts[i].Text != first.Parts[i].Text {
			t.Errorf("part %d: %+v, want %+v", i, r.Parts[i], first.Parts[i])
		}
	}
	if r.Parts[0].Reasoning.Text != first.Parts[0].Reasoning.Text || r.Parts[0].Signature != "" {
		t.Errorf("reasoning %+v", r.Parts[0])
	}
	if string(r.Parts[2].ToolCall.Arguments) != string(first.Parts[2].ToolCall.Arguments) {
		t.Errorf("arguments %s", r.Parts[2].ToolCall.Arguments)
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

// reported fails unless each want is in an issue's code, path or message.
func reported(t *testing.T, d *wire.Diagnosis, wants ...string) {
	t.Helper()
	joined := ""
	for _, is := range d.Issues {
		joined += is.Code + " " + is.String() + "\n"
	}
	for _, want := range wants {
		if !strings.Contains(joined, want) {
			t.Errorf("no issue about %s:\n%s", want, joined)
		}
	}
}

func TestEncodeWithCatalog(t *testing.T) {
	c := codecOf(t)
	temp := 0.2
	req := &neutral.Request{
		Model: "gpt-6-sol",
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{
				{Type: neutral.PartText, Text: "hi", Cache: &neutral.Cache{TTL: "1h"}},
				{Type: neutral.PartAudio, Media: &neutral.Media{MIMEType: "audio/wav", Data: []byte{1}}}}},
			// a call without an id, as Gemini sends them, after reasoning of another API
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{
				{Type: neutral.PartReasoning, Origin: "anthropic.messages", Signature: "sig", Reasoning: &neutral.Reasoning{Text: "hmm"}},
				{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "f", Arguments: json.RawMessage(`{"a":1}`)}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{Name: "f",
				Content: []neutral.Part{{Type: neutral.PartText, Text: "ok"}}}}}},
		},
		Tools: []neutral.Tool{{Builtin: "web_search"}, {Builtin: "computer"}, {Builtin: "text_editor"},
			{Name: "f", Parameters: json.RawMessage(`{"type":"object"}`)}},
		Thinking:    &neutral.Thinking{Level: "max", Mode: "pro", Display: "summarized"},
		Temperature: &temp,
		ServiceMode: "fast",
	}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: view(t, "gpt-6-sol")})
	if w.Path != "responses" || w.Method != "POST" {
		t.Errorf("wire %s %s", w.Method, w.Path)
	}
	var got map[string]any
	_ = json.Unmarshal(w.Body.Flat(), &got)
	if _, ok := got["temperature"]; ok {
		t.Error("temperature should be dropped: GPT-6 Sol takes none while it reasons")
	}
	tools := got["tools"].([]any)
	if len(tools) != 3 || tools[0].(map[string]any)["type"] != "web_search" || tools[1].(map[string]any)["type"] != "computer" {
		t.Errorf("tools %v", tools)
	}
	rs := got["reasoning"].(map[string]any)
	if rs["effort"] != "max" || rs["mode"] != "pro" || rs["summary"] != nil {
		t.Errorf("reasoning %v", rs)
	}
	if got["service_tier"] != "fast" {
		t.Errorf("service tier %v", got["service_tier"])
	}
	items := got["input"].([]any)
	if len(items) != 3 {
		t.Fatalf("foreign reasoning should be dropped: %v", items)
	}
	user := items[0].(map[string]any)["content"].([]any)
	if len(user) != 1 || user[0].(map[string]any)["prompt_cache_breakpoint"] == nil {
		t.Errorf("audio should be dropped, the breakpoint kept: %v", user)
	}
	call, out := items[1].(map[string]any), items[2].(map[string]any)
	if call["type"] != "function_call" || call["call_id"] == "" || out["call_id"] != call["call_id"] || out["output"] != "ok" {
		t.Errorf("tool ids not paired: %v %v", call, out)
	}
	if call["arguments"] != `{"a":1}` {
		t.Errorf("arguments %v", call["arguments"])
	}
	reported(t, d, "temperature", "part_audio", "text_editor", "thinking.display", "part_reasoning", "tool_call_id_required", "cache_ttl_unsupported")

}

// TestFromAnthropic decodes an Anthropic request and encodes it for the Responses API.
func TestFromAnthropic(t *testing.T) {
	ac, err := wire.CodecOf[wire.Codec]("anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	ar, err := ac.DecodeRequest(&wire.Inbound{Body: dialecttest.Read(t, "../../anthropic/testdata/request_tools.json")})
	if err != nil {
		t.Fatal(err)
	}
	ar.Model = "gpt-6-sol"
	w, d := dialecttest.Encode(t, codecOf(t), ar, wire.EncodeOptions{Model: view(t, "gpt-6-sol")})
	var got map[string]any
	if err := json.Unmarshal(w.Body.Flat(), &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"speed", "context_management", "stop_sequences", "thinking", "output_config", "max_tokens", "system"} {
		if _, ok := got[k]; ok {
			t.Errorf("Anthropic field %s leaked", k)
		}
	}
	if got["instructions"] != "You are a careful assistant." || got["max_output_tokens"].(float64) != 4096 {
		t.Errorf("instructions %v max %v", got["instructions"], got["max_output_tokens"])
	}
	if got["service_tier"] != "fast" || got["safety_identifier"] != "u-123" || got["parallel_tool_calls"] != false {
		t.Errorf("tier %v user %v parallel %v", got["service_tier"], got["safety_identifier"], got["parallel_tool_calls"])
	}
	// adaptive is not one of the model's modes, but the catalog does not say it rejects other words: it goes
	if rs := got["reasoning"].(map[string]any); rs["effort"] != "high" || rs["mode"] != "adaptive" {
		t.Errorf("reasoning %v", rs)
	}
	tools := got["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["type"] != "function" || tools[1].(map[string]any)["type"] != "web_search" {
		t.Errorf("tools %v", tools)
	}
	var types []string
	for _, it := range got["input"].([]any) {
		m := it.(map[string]any)
		types = append(types, m["type"].(string))
		if m["type"] == "reasoning" {
			t.Errorf("Anthropic thinking must not be sent: %v", m)
		}
	}
	want := "message message function_call function_call_output message message message"
	if strings.Join(types, " ") != want {
		t.Errorf("items %v", types)
	}
	items := got["input"].([]any)
	call, out := items[2].(map[string]any), items[3].(map[string]any)
	if call["call_id"] != "toolu_01A" || out["call_id"] != "toolu_01A" || out["output"] != "18C, cloudy" || call["arguments"] != `{"city": "Paris"}` {
		t.Errorf("call %v output %v", call, out)
	}
	first := items[0].(map[string]any)["content"].([]any)
	if len(first) != 3 || first[1].(map[string]any)["image_url"] != "data:image/png;base64,iVBORw0KGgo=" || first[2].(map[string]any)["file_url"] != "https://example.com/a.pdf" {
		t.Errorf("user content %v", first)
	}
	reported(t, d, "stop", "messages[4].parts[0]: a record of a built-in tool", "messages[4].parts[1]: a record of a built-in tool",
		"content block of anthropic.messages", "cannot run without them", "instructions take no cache breakpoint", "title")
}

func TestErrors(t *testing.T) {
	c := codecOf(t)
	e := c.DecodeError(wire.JSONError(503, []byte(`{"error":{"message":"The model is overloaded.","type":"service_unavailable_error","param":null,"code":"server_is_overloaded"}}`)))
	if e.Kind != neutral.ErrOverloaded || e.Message != "The model is overloaded." || e.Type != "service_unavailable_error" || e.Code != "server_is_overloaded" {
		t.Errorf("%+v", e)
	}
	status, body := dialecttest.Wire(c.EncodeError(e))
	if status != 503 || !bytes.Contains(body, []byte("service_unavailable_error")) {
		t.Errorf("%d %s", status, body)
	}
	e = c.DecodeError(wire.JSONError(404, []byte(`{"error":{"message":"The model 'x' does not exist","type":"invalid_request_error","param":"model","code":"model_not_found"}}`)))
	if e.Kind != neutral.ErrNotFound {
		t.Errorf("%+v", e)
	}
	// an error of another API
	status, body = dialecttest.Wire(c.EncodeError(&neutral.Error{Kind: neutral.ErrRateLimit, Message: "slow down", Type: "rate_limit_error", Origin: "anthropic.messages"}))
	if status != 429 || !bytes.Contains(body, []byte(`"type":"rate_limit_error"`)) {
		t.Errorf("%d %s", status, body)
	}
	// an error inside a stream
	es := dialecttest.Events(t, c, strings.NewReader("event: error\ndata: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\",\"message\":\"Too many\",\"param\":null,\"sequence_number\":3}\n\n"))
	if len(es) != 1 || es[0].Error == nil || es[0].Error.Kind != neutral.ErrRateLimit {
		t.Errorf("%+v", es)
	}
}

func TestStreamFreeform(t *testing.T) {
	c := codecOf(t)
	es := []neutral.Event{
		{Type: neutral.EventStart, Response: &neutral.Response{ID: "resp_1", Model: "gpt-6-sol"}},
		{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "call_1", Name: "run_sql", Freeform: true}}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "SELECT "}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "1;"}},
		{Type: neutral.EventPartEnd, Index: 0},
		{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: neutral.StopToolCall}},
	}
	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(buf.String(), "response.custom_tool_call_input.delta") {
		t.Errorf("no input deltas:\n%s", buf.String())
	}
	r := dialecttest.StreamRoundTrip(t, c, buf.Bytes())
	if tc := r.Parts[0].ToolCall; tc == nil || !tc.Freeform || tc.Input != "SELECT 1;" || r.StopReason != neutral.StopToolCall {
		t.Errorf("%+v", r.Parts[0].ToolCall)
	}
}

func TestForeignFiles(t *testing.T) {
	c := codecOf(t)
	file := func(origin string) neutral.Part {
		return neutral.Part{Type: neutral.PartDocument, Origin: origin, Media: &neutral.Media{FileID: "file_" + origin}}
	}
	req := &neutral.Request{Model: "gpt-6-sol", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "read these"}, file("anthropic.messages"), file("openai.chat_completions"), file(Name), file("")}}}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if bytes.Contains(w.Body.Flat(), []byte("file_anthropic")) {
		t.Errorf("an Anthropic file id was sent: %s", w.Body.Flat())
	}
	for _, id := range []string{"file_openai.chat_completions", "file_" + Name, `"file_"`} {
		if !bytes.Contains(w.Body.Flat(), []byte(id)) {
			t.Errorf("file id %s missing: %s", id, w.Body.Flat())
		}
	}
	if !dialecttest.Has(d, "messages[0].parts[1]", "foreign_file") {
		t.Errorf("issues %v", d.Issues)
	}
	// decoded file ids belong to this API
	r, err := c.DecodeRequest(&wire.Inbound{Body: []byte(`{"model":"gpt-6-sol","input":[{"role":"user","content":[{"type":"input_image","file_id":"file-1"}]}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if p := r.Messages[0].Parts[0]; p.Origin != Name {
		t.Errorf("origin %q", p.Origin)
	}
}

func TestThinkingDisplayFromCatalog(t *testing.T) {
	c := codecOf(t)
	m := view(t, "gpt-5.5-2026-04-23")
	th := *m.Thinking
	th.Display = []catalog.ThinkingDisplay{{Name: "auto", Shows: "summary"}, {Name: "concise", Shows: "summary"}, {Name: "detailed", Shows: "summary"}}
	m.Thinking = &th
	yes := true
	for _, tc := range []struct {
		display, want string
		shown         *bool
		warn          bool
	}{
		{"concise", "concise", nil, false},
		{"detailed", "detailed", nil, false},
		{"", "auto", &yes, false},     // shown without a word: the first display that shows reasoning
		{"summarized", "", nil, true}, // not one of the model's displays
	} {
		req := &neutral.Request{Model: "gpt-5.5", Thinking: &neutral.Thinking{Level: "low", Display: tc.display, Shown: tc.shown},
			Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}
		w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: m})
		var got struct {
			Reasoning map[string]any `json:"reasoning"`
		}
		_ = json.Unmarshal(w.Body.Flat(), &got)
		if s, _ := got.Reasoning["summary"].(string); s != tc.want {
			t.Errorf("%s: summary %q, want %q", tc.display, s, tc.want)
		}
		if _, has := got.Reasoning["summary"]; has != (tc.want != "") {
			t.Errorf("%s: reasoning %v", tc.display, got.Reasoning)
		}
		if tc.warn {
			reported(t, d, "thinking display "+tc.display)
		} else if len(d.Issues) > 0 {
			t.Errorf("%s: issue %v", tc.display, d.Issues[0])
		}
	}
}

func TestModeSelectFromCatalog(t *testing.T) {
	c := codecOf(t)
	m := &catalog.Model{ID: "m", Dialects: []string{Name}, Dialect: Name, Modes: []catalog.Mode{
		{Name: "completion_window_2h", Select: []catalog.ModeSelect{{Fields: map[string]any{"background": true, "background_options.completion_window": "2h"}}}},
		{Name: "batch", Select: []catalog.ModeSelect{{Endpoint: "v1/batches"}}},
	}}
	req := &neutral.Request{Model: "m", ServiceMode: "completion_window_2h",
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: m})
	if len(d.Issues) != 0 || len(d.Notes) != 1 || d.Notes[0].Code != "mode_sent_as" {
		t.Fatal(d.Issues, d.Notes)
	}
	var got map[string]any
	_ = json.Unmarshal(w.Body.Flat(), &got)
	if got["background"] != true || got["background_options"].(map[string]any)["completion_window"] != "2h" {
		t.Errorf("body %s", w.Body.Flat())
	}
	req.ServiceMode = "batch"
	w, d = dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: m})
	if !dialecttest.Has(d, "service_mode", "mode_unrepresentable") || bytes.Contains(w.Body.Flat(), []byte("service_tier")) {
		t.Errorf("%v %s", d.Issues, w.Body.Flat())
	}
}

// The check's issues carry the actions that make the request what the API takes; it changes nothing.
func TestCheck(t *testing.T) {
	c := codecOf(t)
	req := &neutral.Request{Model: "gpt-6-sol",
		Output: &neutral.OutputFormat{Type: "json_schema", Schema: json.RawMessage(`{"type":"object"}`)},
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartRefusal, Text: "no"}}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "c", Name: "f", Arguments: json.RawMessage(`{`)}}}},
		}}
	before, _ := wire.Clone(req)
	d := &wire.Diagnosis{}
	c.CheckRequest(req, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "output.name", "output_name_required") || !dialecttest.Has(d, "messages[0].parts[0]", "part_refusal") ||
		!dialecttest.Has(d, "messages[1].parts[0].tool_call.arguments", "tool_arguments_invalid") {
		t.Fatalf("issues %v", d.Issues)
	}
	for _, is := range d.Issues {
		switch is.Code {
		case "part_refusal":
			if a := is.Actions[0]; a.Key != "as_text" || a.Edits[0].Op != wire.OpSet || a.Edits[0].Path != "messages[0].parts[0].type" {
				t.Errorf("refusal action %+v", a)
			}
		case "tool_arguments_invalid":
			if is.Kind != wire.Invalid {
				t.Errorf("%+v", is)
			}
		}
	}
	if _, err := c.EncodeRequest(req, wire.EncodeOptions{}); err == nil {
		t.Error("arguments that are not JSON encoded")
	}
	req.Messages = req.Messages[:1]
	w, _ := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if !bytes.Contains(w.Body.Flat(), []byte(`"name":"output"`)) || !bytes.Contains(w.Body.Flat(), []byte(`"input":"no"`)) {
		t.Errorf("%s", w.Body.Flat())
	}
	req.Messages = before.Messages
	if !jsonEqual(req, before) {
		t.Error("the check or the encoding changed the request")
	}
	// a request with nothing to report allocates nothing to check
	plain := &neutral.Request{Model: "gpt-6-sol", System: []neutral.Part{{Type: neutral.PartText, Text: "be brief"}},
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hello"}}}}}
	if n := testing.AllocsPerRun(10, func() { c.CheckRequest(plain, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n > 1 && !raceEnabled {
		t.Errorf("%v allocations", n)
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// A response's parts the Response object has no place for are reported by code.
func TestResponseLoss(t *testing.T) {
	lost := &wire.Diagnosis{}
	_, err := codecOf(t).EncodeResponse(&neutral.Response{ID: "r", Model: "m", StopReason: neutral.StopEnd, Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "hi"},
		{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://example.com/a.png"}},
		{Type: neutral.PartReasoning, Origin: "anthropic.messages", Reasoning: &neutral.Reasoning{Encrypted: "x"}},
	}}, wire.ResponseOptions{Diag: lost})
	if err != nil {
		t.Fatal(err)
	}
	if !dialecttest.Has(lost, "parts[1]", "part_image") || !dialecttest.Has(lost, "parts[2]", "part_reasoning") {
		t.Errorf("lost %v", lost.Issues)
	}
	for _, is := range lost.Issues {
		if len(is.Actions) > 0 {
			t.Errorf("a loss with actions: %+v", is)
		}
	}
}

// A namespace tool (its function and custom tools, a function deferred to tool search) and the
// namespace its calls and a function's output name read and write back as they came
// (https://developers.openai.com/api/reference/resources/responses/methods/create, checked 2026-11-25).
func TestNamespaceRoundTrip(t *testing.T) {
	c := codecOf(t)
	w := &wire.Inbound{Path: "responses", Body: dialecttest.Read(t, "testdata/request_namespace.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)
	if len(r.Tools) != 2 || r.Tools[0].Name != "crm" || len(r.Tools[0].Tools) != 2 || !r.Tools[0].Tools[1].Freeform ||
		r.Tools[0].Tools[0].Extra.Of(Name)["defer_loading"] == nil {
		t.Fatalf("tools %+v", r.Tools)
	}
	var calls, results []string
	for _, m := range r.Messages {
		for _, p := range m.Parts {
			if p.ToolCall != nil {
				calls = append(calls, p.ToolCall.Namespace)
			}
			if p.ToolResult != nil {
				results = append(results, p.ToolResult.Namespace)
			}
		}
	}
	if len(calls) != 2 || calls[0] != "crm" || calls[1] != "crm" || len(results) != 2 || results[0] != "crm" || results[1] != "" {
		t.Errorf("calls %q results %q", calls, results)
	}
}
