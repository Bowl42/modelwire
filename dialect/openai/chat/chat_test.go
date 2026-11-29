package chat

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// normalize expands the dialect's short forms: string content is one text part, a string stop is a
// list of one, null is absent, an empty annotations list is none, and a breakpoint's mode defaults to
// explicit.
func normalize(v any) any {
	if top, ok := v.(map[string]any); ok {
		if s, ok := top["stop"].(string); ok {
			top["stop"] = []any{s}
		}
	}
	return norm(v)
}

func norm(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if val == nil {
				delete(x, k)
				continue
			}
			if s, ok := val.(string); ok && k == "content" {
				if _, isMsg := x["role"]; isMsg {
					x[k] = []any{map[string]any{"type": "text", "text": s}}
					continue
				}
			}
			if l, ok := val.([]any); ok && k == "annotations" && len(l) == 0 {
				delete(x, k)
				continue
			}
			if bp, ok := val.(map[string]any); ok && k == "prompt_cache_breakpoint" {
				if _, ok := bp["mode"]; !ok {
					bp["mode"] = "explicit"
				}
			}
			x[k] = norm(val)
		}
		return x
	case []any:
		for i := range x {
			x[i] = norm(x[i])
		}
	}
	return v
}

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
	w := &wire.Inbound{Path: Path, Body: dialecttest.Read(t, "testdata/request_tools.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)
	out, _ := c.EncodeRequest(r, wire.EncodeOptions{})
	body(t, out.Inbound()) // no codec key on the wire

	if len(r.System) != 3 || r.System[2].Cache == nil || r.System[2].Cache.TTL != "30m" {
		t.Errorf("system %+v", r.System)
	}
	roles := []neutral.Role{}
	for _, m := range r.Messages {
		roles = append(roles, m.Role)
	}
	want := []neutral.Role{"user", "assistant", "tool", "tool", "assistant", "system", "user", "assistant", "user", "assistant", "tool", "user"}
	if len(roles) != len(want) {
		t.Fatalf("roles %v", roles)
	}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("roles %v", roles)
		}
	}
	user := r.Messages[0].Parts
	if user[1].Type != neutral.PartImage || user[1].Media.MIMEType != "image/png" || len(user[1].Media.Data) == 0 || user[1].Media.Detail != "high" {
		t.Errorf("inline image %+v", user[1].Media)
	}
	if user[2].Media.URL != "https://example.com/cat.jpg" || user[3].Type != neutral.PartAudio || user[3].Media.MIMEType != "audio/wav" {
		t.Errorf("image url / audio %+v %+v", user[2].Media, user[3].Media)
	}
	if user[4].Type != neutral.PartDocument || user[4].Media.FileID == "" || user[5].Media.MIMEType != "application/pdf" || user[5].Cache == nil {
		t.Errorf("files %+v %+v", user[4].Media, user[5])
	}
	calls := r.Messages[1].Parts
	if len(calls) != 2 || string(calls[0].ToolCall.Arguments) != `{"city": "Paris"}` {
		t.Errorf("tool calls %+v", calls)
	}
	if res := r.Messages[2].Parts[0].ToolResult; res.CallID != "call_abc123" || res.Content[0].Text != "18C, cloudy" {
		t.Errorf("tool result %+v", res)
	}
	if m := r.Messages[5]; m.Parts[0].Text != "From now on, answer briefly." || string(m.Extra.Of(Name)["role"]) != `"developer"` {
		t.Errorf("a developer message inside the conversation: %+v", m)
	}
	if p := r.Messages[7].Parts[0]; p.Type != neutral.PartRefusal || p.Text != "I can't help with that." {
		t.Errorf("refusal %+v", p)
	}
	if p := r.Messages[9].Parts[1]; p.Type != neutral.PartToolCall || !p.ToolCall.Freeform || p.ToolCall.Input != "print(1)" {
		t.Errorf("custom tool call: %+v", p)
	}
	if r.Thinking == nil || r.Thinking.Level != "high" || r.ServiceMode != "fast" || r.User != "user-7f3a" || !r.Stream {
		t.Errorf("thinking %+v mode %q user %q", r.Thinking, r.ServiceMode, r.User)
	}
	if *r.MaxOutputTokens != 4096 || len(r.Stop) != 1 || *r.Seed != 42 || *r.Store != true || r.Metadata["project"] != "demo" {
		t.Errorf("fields %+v", r)
	}
	if r.Output == nil || r.Output.Type != "json_schema" || r.Output.Name != "summary" || r.Output.Strict == nil {
		t.Errorf("output %+v", r.Output)
	}
	if r.ToolChoice == nil || r.ToolChoice.Mode != neutral.ToolNamed || r.ToolChoice.Name != "get_weather" || *r.ParallelToolCalls {
		t.Errorf("tool choice %+v", r.ToolChoice)
	}
	if len(r.Tools) != 4 || r.Tools[0].Strict == nil || !r.Tools[2].Freeform || r.Tools[2].Grammar[Name] == nil || r.Tools[3].Builtin != "web_search" {
		t.Errorf("tools %+v", r.Tools)
	}
	for _, k := range []string{"logprobs", "top_logprobs", "prediction", "prompt_cache_options", "user", "verbosity", "service_tier"} {
		if r.Extra.Of(Name)[k] == nil {
			t.Errorf("%s not kept", k)
		}
	}
}

func TestLegacyMaxTokens(t *testing.T) {
	c := codecT(t)
	body := []byte(`{"model":"gpt-4o","messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"Hi"},` +
		`{"role":"assistant","content":null,"function_call":{"name":"now","arguments":"{}"}},{"role":"function","name":"now","content":"12:00"},` +
		`{"role":"system","name":"ops","content":"Answer in French."}],` +
		`"functions":[{"name":"now"}],"max_tokens":100,"stop":["a","b"],"service_tier":"auto"}`)
	r := dialecttest.RequestRoundTrip(t, c, &wire.Inbound{Path: Path, Body: body}, normalize)
	if m := r.Messages[2]; m.Role != neutral.RoleTool || m.Parts[0].ToolResult.Name != "now" {
		t.Errorf("function message %+v", m)
	}
	if m := r.Messages[3]; m.Role != neutral.RoleSystem || m.Parts[0].Text != "Answer in French." {
		t.Errorf("system message %+v", m)
	}
	if r.MaxOutputTokens == nil || *r.MaxOutputTokens != 100 || r.ServiceMode != "" {
		t.Errorf("max %v mode %q", r.MaxOutputTokens, r.ServiceMode)
	}
	// a changed value is written in the current field
	n := 200
	r.MaxOutputTokens = &n
	w, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(w.Body.Flat(), []byte(`"max_completion_tokens":200`)) || bytes.Contains(w.Body.Flat(), []byte(`"max_tokens"`)) {
		t.Errorf("body %s", w.Body.Flat())
	}
}

func TestResponseRoundTrip(t *testing.T) {
	c := codecT(t)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response.json"), normalize)
	u := r.Usage
	if u.InputTokens != 12000 || u.CacheReadTokens != 4000 || u.CacheWriteTokens[""] != 7000 || u.OutputTokens != 640 ||
		u.ReasoningTokens != 512 || u.InputByModality["image"] != 765 {
		t.Errorf("usage %+v", u)
	}
	if r.StopReason != neutral.StopToolCall || r.StopDetail != "tool_calls" || r.ServiceMode != "fast" {
		t.Errorf("stop %s mode %s", r.StopReason, r.ServiceMode)
	}
	if len(r.Parts) != 2 || len(r.Parts[0].Citations) != 1 || r.Parts[0].Citations[0].URL != "https://example.com/paris" ||
		r.Parts[1].ToolCall.Name != "get_time" {
		t.Errorf("parts %+v", r.Parts)
	}

	r = dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response_choices.json"), normalize)
	if b, _ := c.EncodeResponse(r, wire.ResponseOptions{}); bytes.Contains(b.Body, []byte(`"@`)) {
		t.Errorf("a codec key leaked onto the wire: %s", b.Body)
	}
	// the message's audio is an audio part: its bytes, id, transcript and expiry
	if len(r.Parts) != 2 || r.Parts[0].Type != neutral.PartRefusal || r.StopReason != neutral.StopEnd || r.ServiceMode != "" {
		t.Errorf("parts %+v stop %s", r.Parts, r.StopReason)
	}
	if a := r.Parts[1]; a.Type != neutral.PartAudio || a.ID == "" || a.Origin != Name || a.Media == nil || a.Audio == nil || a.Audio.ExpiresAt == 0 {
		t.Errorf("audio part %+v", a)
	}
	if mark(r.Extra, "@choices") == nil {
		t.Errorf("other choices not kept: %v", r.Extra)
	}
}

func TestStream(t *testing.T) {
	c := codecT(t)
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream.sse"))
	if len(r.Parts) != 3 {
		t.Fatalf("parts %+v", r.Parts)
	}
	if r.Parts[0].Text != "Checking both cities." {
		t.Errorf("text %q", r.Parts[0].Text)
	}
	if string(r.Parts[1].ToolCall.Arguments) != `{"city": "Paris"}` || r.Parts[1].ToolCall.ID != "call_DdmO9pD3xa9XTPNJ32zg2hcA" {
		t.Errorf("call %+v", r.Parts[1].ToolCall)
	}
	if string(r.Parts[2].ToolCall.Arguments) != `{"city": "Berlin"}` {
		t.Errorf("args %s", r.Parts[2].ToolCall.Arguments)
	}
	if r.StopReason != neutral.StopToolCall || r.Usage == nil || r.Usage.OutputTokens != 117 || r.Usage.ReasoningTokens != 64 ||
		r.ServiceMode != "fast" || r.ID != "chatcmpl-123" {
		t.Errorf("stop %s usage %+v mode %s", r.StopReason, r.Usage, r.ServiceMode)
	}

	// the encoder ends the stream with [DONE] and writes the usage chunk before it
	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range dialecttest.Events(t, c, bytes.NewReader(dialecttest.Read(t, "testdata/stream.sse"))) {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	_ = enc.Close()
	out := buf.String()
	if !strings.HasSuffix(out, "data: [DONE]\n\n") || !strings.Contains(out, `"choices":[],`) || !strings.Contains(out, `"service_tier":"priority"`) {
		t.Errorf("stream %s", out)
	}
}

// a stream from another dialect: parts that arrive complete, reasoning that has no place here
func TestStreamFromAnthropic(t *testing.T) {
	a, err := wire.CodecOf[wire.Codec](anthropic.Name)
	if err != nil {
		t.Fatal(err)
	}
	c := codecT(t)
	events := dialecttest.Events(t, a, bytes.NewReader(dialecttest.Read(t, "../../anthropic/testdata/stream.sse")))
	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range events {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	_ = enc.Close()
	r := dialecttest.Accumulate(t, dialecttest.Events(t, c, &buf))
	if len(r.Parts) != 2 || r.Parts[0].Text != "Checking now." || string(r.Parts[1].ToolCall.Arguments) != `{"city": "Berlin"}` {
		t.Errorf("parts %+v", r.Parts)
	}
	if r.StopReason != neutral.StopToolCall || r.Usage.InputTokens != 35 {
		t.Errorf("stop %s usage %+v", r.StopReason, r.Usage)
	}
}

// a file id is valid only on the publisher whose API issued it
func TestForeignFile(t *testing.T) {
	c := codecT(t)
	r, err := c.DecodeRequest(&wire.Inbound{Body: dialecttest.Read(t, "testdata/request_tools.json")})
	if err != nil {
		t.Fatal(err)
	}
	if p := r.Messages[0].Parts[4]; p.Origin != Name || p.Media.FileID == "" {
		t.Fatalf("file part %+v", p)
	}
	file := func(origin string) *neutral.Request {
		return &neutral.Request{Model: "gpt-5.5", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{
			{Type: neutral.PartText, Text: "Read this."},
			{Type: neutral.PartDocument, Origin: origin, Media: &neutral.Media{FileID: "file-1", MIMEType: "application/pdf"}}}}}}
	}
	for origin, keep := range map[string]bool{anthropic.Name: false, "openai.responses": true, Name: true, "": true} {
		w, diag := dialecttest.Encode(t, c, file(origin), wire.EncodeOptions{})
		if got := bytes.Contains(w.Body.Flat(), []byte(`"file-1"`)); got != keep {
			t.Errorf("origin %q: kept %v, want %v: %s", origin, got, keep, w.Body.Flat())
		}
		if !keep && !dialecttest.Has(diag, "messages[0].parts[1]", "foreign_file") {
			t.Errorf("origin %q: no warning: %v", origin, diag)
		}
	}
}

// a freeform (custom) tool call streams as free text and comes back whole
func TestStreamFreeform(t *testing.T) {
	c := codecT(t)
	events := []neutral.Event{
		{Type: neutral.EventStart, Response: &neutral.Response{ID: "chatcmpl-9", Model: "gpt-5.5"}},
		{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartToolCall,
			ToolCall: &neutral.ToolCall{ID: "call_1", Name: "code_exec", Freeform: true}}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "print("}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "1)"}},
		{Type: neutral.EventPartEnd, Index: 0},
		{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: neutral.StopToolCall}},
	}
	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range events {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	_ = enc.Close()
	r := dialecttest.Accumulate(t, dialecttest.Events(t, c, &buf))
	if len(r.Parts) != 1 || !r.Parts[0].ToolCall.Freeform || r.Parts[0].ToolCall.Input != "print(1)" {
		t.Errorf("parts %+v\n%s", r.Parts, buf.String())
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

func body(t *testing.T, w *wire.Inbound) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(w.Body, &got); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(w.Body, []byte(`"@`)) {
		t.Errorf("a codec key leaked onto the wire: %s", w.Body)
	}
	return got
}

// joined lists a check's issues and notes, with their codes, for message asserts.
func joined(d *wire.Diagnosis) string {
	s := ""
	for _, is := range d.Issues {
		s += is.String() + " (" + is.Code + ")\n"
	}
	for _, n := range d.Notes {
		s += n.Path + ": " + n.Message + " (" + n.Code + ")\n"
	}
	return s
}

func TestEncodeWithCatalog(t *testing.T) {
	c := codecT(t)
	temp := 0.2
	req := &neutral.Request{
		Model:  "gpt-5.5",
		System: []neutral.Part{{Type: neutral.PartText, Text: "Be brief.", Cache: &neutral.Cache{TTL: "1h"}}},
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"},
				{Type: neutral.PartVideo, Media: &neutral.Media{MIMEType: "video/mp4", Data: []byte{1}}}}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{
				{Type: neutral.PartReasoning, Origin: "openai.responses", Reasoning: &neutral.Reasoning{Encrypted: "x"}},
				{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "f", Arguments: json.RawMessage(`{"a":1}`)}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{Name: "f",
				Content: []neutral.Part{{Type: neutral.PartText, Text: "ok"}}}}}},
		},
		Tools:       []neutral.Tool{{Builtin: "web_search"}, {Name: "f", Parameters: json.RawMessage(`{"type":"object"}`)}},
		Thinking:    &neutral.Thinking{Level: "xhigh"},
		Temperature: &temp,
		ServiceMode: "flex",
	}
	w, diag := dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: view(t, "gpt-5.5")})
	got := body(t, w.Inbound())
	if got["reasoning_effort"] != "xhigh" || got["service_tier"] != "flex" || got["temperature"] != 0.2 {
		t.Errorf("body %s", w.Body.Flat())
	}
	if _, ok := got["web_search_options"]; ok {
		t.Error("gpt-5.5 has no built-in tools on Chat Completions")
	}
	msgs := got["messages"].([]any)
	if sys := msgs[0].(map[string]any); sys["role"] != "developer" || sys["content"] != "Be brief." {
		t.Errorf("system %v (gpt-5.5 takes no breakpoints here: the cache mark goes)", sys)
	}
	if u := msgs[1].(map[string]any); u["content"] != "hi" {
		t.Errorf("video should be dropped: %v", u)
	}
	call := msgs[2].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	res := msgs[3].(map[string]any)
	if call["id"] == "" || res["tool_call_id"] != call["id"] || res["role"] != "tool" {
		t.Errorf("tool ids not paired: %v %v", call, res)
	}
	for _, want := range []string{"tools[0]", "video", "cache"} {
		if !strings.Contains(joined(diag), want) {
			t.Errorf("no warning about %s:\n%s", want, joined(diag))
		}
	}

	// gpt-6-sol: function tools, temperature and logprobs are unavailable while it reasons
	req = &neutral.Request{
		Model:       "gpt-6-sol",
		Messages:    []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi", Cache: &neutral.Cache{TTL: "1h"}}}}},
		Tools:       []neutral.Tool{{Name: "f"}},
		ToolChoice:  &neutral.ToolChoice{Mode: neutral.ToolRequired},
		Temperature: &temp,
		Thinking:    &neutral.Thinking{Level: "max", Budget: new(int)},
		Extra:       neutral.Extra{Name: {"logprobs": json.RawMessage("true"), "verbosity": json.RawMessage(`"low"`)}},
	}
	w, diag = dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: view(t, "gpt-6-sol")})
	got = body(t, w.Inbound())
	for _, k := range []string{"temperature", "tools", "tool_choice", "logprobs"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s should be dropped: %s", k, w.Body.Flat())
		}
	}
	if got["verbosity"] != "low" || got["reasoning_effort"] != "max" {
		t.Errorf("body %s", w.Body.Flat())
	}
	bp := got["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["prompt_cache_breakpoint"]
	if bp == nil || bp.(map[string]any)["ttl"] != nil {
		t.Errorf("breakpoint should stay, without the 1h lifetime: %v", bp)
	}
	for _, want := range []string{"temperature", "function tools", "logprobs", "1h", "budget"} {
		if !strings.Contains(joined(diag), want) {
			t.Errorf("no warning about %s:\n%s", want, joined(diag))
		}
	}
	// with level none it takes function tools and temperature
	req.Thinking = &neutral.Thinking{Level: "none"}
	w, _ = dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: view(t, "gpt-6-sol")})
	if got = body(t, w.Inbound()); got["tools"] == nil || got["temperature"] == nil || got["tool_choice"] != "required" {
		t.Errorf("body %s", w.Body.Flat())
	}
	// gpt-6-astra takes no function tools on Chat Completions at all, and no level none
	req.Thinking = &neutral.Thinking{Level: "none"}
	req.Temperature = nil
	req.Extra = nil
	_, diag = dialecttest.Fix(t, c, req, wire.EncodeOptions{Model: view(t, "gpt-6-astra")})
	if s := joined(diag); !strings.Contains(s, "function tools") || !strings.Contains(s, "thinking level none") {
		t.Errorf("warnings:\n%s", s)
	}
}

// a request read by the Anthropic codec, written for Chat Completions
func TestFromAnthropic(t *testing.T) {
	a, err := wire.CodecOf[wire.Codec](anthropic.Name)
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.DecodeRequest(&wire.Inbound{Body: dialecttest.Read(t, "../../anthropic/testdata/request_tools.json")})
	if err != nil {
		t.Fatal(err)
	}
	c := codecT(t)
	w, diag := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
	got := body(t, w.Inbound())
	if got["reasoning_effort"] != "high" || got["max_completion_tokens"] != 4096.0 || got["service_tier"] != "fast" ||
		got["parallel_tool_calls"] != false || got["tool_choice"] != "auto" {
		t.Errorf("body %s", w.Body.Flat())
	}
	for _, k := range []string{"speed", "context_management", "thinking", "output_config", "stop_sequences", "metadata"} {
		if _, ok := got[k]; ok {
			t.Errorf("anthropic field %s leaked: %s", k, w.Body.Flat())
		}
	}
	if _, ok := got["web_search_options"]; !ok {
		t.Errorf("web search should become web_search_options: %s", w.Body.Flat())
	}
	tools := got["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["function"].(map[string]any)["name"] != "get_weather" {
		t.Errorf("tools %v", tools)
	}
	msgs := got["messages"].([]any)
	roles := []string{}
	for _, m := range msgs {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "developer,user,assistant,tool,user,assistant,user" {
		t.Errorf("roles %v", roles)
	}
	asst := msgs[2].(map[string]any)
	if asst["content"] != "Let me check the weather." {
		t.Errorf("reasoning should be dropped: %v", asst)
	}
	if args := asst["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"]; args != `{"city": "Paris"}` {
		t.Errorf("arguments %v", args)
	}
	if tm := msgs[3].(map[string]any); tm["tool_call_id"] != "toolu_01A" || tm["content"] != "18C, cloudy" {
		t.Errorf("tool message %v", tm)
	}
	if u := msgs[1].(map[string]any)["content"].([]any); len(u) != 2 {
		t.Errorf("the PDF by URL should be dropped: %v", u)
	}
	s := joined(diag)
	// without a model the thinking settings go through the dialect's own control: only the effort is sent
	if got["reasoning_effort"] == nil || got["thinking_display"] != nil || got["enable_thinking"] != nil {
		t.Errorf("thinking fields: %s", w.Body.Flat())
	}
	for _, want := range []string{"tools[2]", "thinking.mode", "thinking.display", "built-in tool", "content block", "file URLs"} {
		if !strings.Contains(s, want) {
			t.Errorf("no warning about %s:\n%s", want, s)
		}
	}
	// and the other way: a Chat Completions request written for the Messages API
	cr, err := c.DecodeRequest(&wire.Inbound{Body: dialecttest.Read(t, "testdata/request_tools.json")})
	if err != nil {
		t.Fatal(err)
	}
	cr.MaxOutputTokens = new(int)
	*cr.MaxOutputTokens = 1024 // the Messages API requires it
	dialecttest.Encode(t, a, cr, wire.EncodeOptions{})
}

func TestErrors(t *testing.T) {
	c := codecT(t)
	e := c.DecodeError(wire.JSONError(503, []byte(`{"error":{"message":"The model is overloaded.","type":"service_unavailable_error","param":null,"code":"server_is_overloaded"}}`)))
	if e.Kind != neutral.ErrOverloaded || e.Message != "The model is overloaded." || e.Type != "service_unavailable_error" || e.Code != "server_is_overloaded" {
		t.Errorf("%+v", e)
	}
	status, b := dialecttest.Wire(c.EncodeError(e))
	if status != 503 || !bytes.Contains(b, []byte(`"type":"service_unavailable_error"`)) || !bytes.Contains(b, []byte(`"code":"server_is_overloaded"`)) {
		t.Errorf("%d %s", status, b)
	}
	// the API answers a bad key with invalid_request_error and 401
	e = c.DecodeError(wire.JSONError(401, []byte(`{"error":{"message":"Incorrect API key provided.","type":"invalid_request_error","param":null,"code":"invalid_api_key"}}`)))
	if e.Kind != neutral.ErrAuthentication {
		t.Errorf("%+v", e)
	}
	// an error of another dialect
	status, b = dialecttest.Wire(c.EncodeError(&neutral.Error{Kind: neutral.ErrRateLimit, Message: "slow down", Type: "rate_limit_error", Origin: anthropic.Name, Status: 429}))
	if status != 429 || !bytes.Contains(b, []byte(`"type":"rate_limit_error"`)) {
		t.Errorf("%d %s", status, b)
	}
	if _, err := c.DecodeResponse(wire.JSONResponse([]byte(`{"error":{"message":"x","type":"invalid_request_error"}}`))); err == nil {
		t.Error("an error body is not a response")
	}
}

// A compatible API's built-in tool entry decodes to the neutral tool the registry's tool types name, and
// encodes back as it came.
func TestBuiltinToolTypesFromRegistry(t *testing.T) {
	c := codec{}
	body := `{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"retrieval","retrieval":{"knowledge_id":"k"}},{"type":"web_search","web_search":{"enable":true}},{"type":"no_such_tool"}]}`
	r, err := c.DecodeRequest(&wire.Inbound{Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 3 || r.Tools[0].Builtin != "knowledge_retrieval" || r.Tools[1].Builtin != "web_search" || r.Tools[2].Raw == nil {
		t.Fatalf("tools %+v", r.Tools)
	}
	w, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || !wire.JSONEqual(w.Body.Flat(), []byte(body)) {
		t.Errorf("%s %v", w.Body.Flat(), err)
	}
}
