package generatecontent

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	_ "github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// normalize expands the dialect's short forms: snake_case field names are their camelCase names, a
// content without a role is the user's, the keys of a Tool object may be split into one Tool each
// with all function declarations in the first, thinkingLevel is case-blind, zero counts may be left
// out of usageMetadata, and modality counts are a set.
func normalize(v any) any {
	v = camelKeys(v)
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	if cs, ok := m["contents"].([]any); ok {
		for _, c := range cs {
			if cm, ok := c.(map[string]any); ok && cm["role"] == nil {
				cm["role"] = "user"
			}
		}
	}
	if ts, ok := m["tools"].([]any); ok {
		m["tools"] = canonTools(ts)
	}
	if gc, ok := m["generationConfig"].(map[string]any); ok {
		if tc, ok := gc["thinkingConfig"].(map[string]any); ok {
			if l, ok := tc["thinkingLevel"].(string); ok {
				tc["thinkingLevel"] = strings.ToLower(l)
			}
		}
	}
	if u, ok := m["usageMetadata"].(map[string]any); ok {
		for k, x := range u {
			if n, ok := x.(json.Number); ok && n.String() == "0" {
				delete(u, k)
			}
			if l, ok := x.([]any); ok {
				sort.Slice(l, func(i, j int) bool {
					return l[i].(map[string]any)["modality"].(string) < l[j].(map[string]any)["modality"].(string)
				})
			}
		}
	}
	return m
}

func camelKeys(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			out[camel(k)] = camelKeys(val)
		}
		return out
	case []any:
		for i := range x {
			x[i] = camelKeys(x[i])
		}
	}
	return v
}

func canonTools(ts []any) []any {
	var out []any
	var decls []any
	at := -1
	for _, t := range ts {
		tm, _ := t.(map[string]any)
		keys := make([]string, 0, len(tm))
		for k := range tm {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if k == "functionDeclarations" {
				if at < 0 {
					at = len(out)
					out = append(out, nil)
				}
				ds, _ := tm[k].([]any)
				decls = append(decls, ds...)
				continue
			}
			out = append(out, map[string]any{k: tm[k]})
		}
	}
	if at >= 0 {
		out[at] = map[string]any{"functionDeclarations": decls}
	}
	return out
}

func codec_(t *testing.T) wire.Codec {
	t.Helper()
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRequestRoundTrip(t *testing.T) {
	c := codec_(t)
	w := &wire.Inbound{Path: "v1beta/models/gemini-3.6-flash:streamGenerateContent?alt=sse",
		Body: dialecttest.Read(t, "testdata/request.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)

	if r.Model != "gemini-3.6-flash" || !r.Stream {
		t.Errorf("model %q stream %v", r.Model, r.Stream)
	}
	if len(r.System) != 1 || r.System[0].Text != "You are a careful travel assistant." {
		t.Errorf("system %+v", r.System)
	}
	if r.Thinking == nil || r.Thinking.Level != "high" || r.Thinking.Shown == nil || !*r.Thinking.Shown {
		t.Errorf("thinking %+v", r.Thinking)
	}
	if r.ServiceMode != "flex" || r.User != "user-123" || r.Metadata["team"] != "travel" || r.Store == nil || *r.Store {
		t.Errorf("mode %q user %q metadata %v store %v", r.ServiceMode, r.User, r.Metadata, r.Store)
	}
	if r.Output == nil || r.Output.Type != "json_schema" || r.Seed == nil || *r.Seed != 42 || *r.TopK != 40 {
		t.Errorf("output %+v seed %v", r.Output, r.Seed)
	}
	if r.ToolChoice == nil || r.ToolChoice.Mode != neutral.ToolNamed || r.ToolChoice.Name != "get_weather" {
		t.Errorf("tool choice %+v", r.ToolChoice)
	}
	// get_weather, get_image, googleSearch, codeExecution, fileSearch, googleSearchRetrieval (unknown)
	if len(r.Tools) != 6 || r.Tools[2].Builtin != "web_search" || r.Tools[3].Builtin != "code_interpreter" ||
		r.Tools[4].Builtin != "file_search" || r.Tools[5].Raw == nil {
		t.Fatalf("tools %+v", r.Tools)
	}
	if string(r.Tools[1].Parameters) == "" {
		t.Error("the OpenAPI parameters should be the neutral parameters")
	}
	roles := []neutral.Role{}
	for _, m := range r.Messages {
		roles = append(roles, m.Role)
	}
	want := []neutral.Role{"user", "assistant", "tool", "assistant", "user"}
	if strings.Join(rolesStr(roles), ",") != strings.Join(rolesStr(want), ",") {
		t.Fatalf("roles %v", roles)
	}
	user := r.Messages[0].Parts
	if user[1].Type != neutral.PartImage || len(user[1].Media.Data) == 0 {
		t.Errorf("snake_case inline data %+v", user[1])
	}
	if user[2].Type != neutral.PartVideo || user[2].Media.Detail != "high" || user[2].Extra.Of(Name)["videoMetadata"] == nil {
		t.Errorf("video %+v", user[2])
	}
	if user[3].Type != neutral.PartDocument || user[3].Media.URL != "gs://bucket/report.pdf" || user[3].Media.Filename != "report.pdf" {
		t.Errorf("pdf %+v", user[3].Media)
	}
	model := r.Messages[1].Parts
	if model[0].Type != neutral.PartReasoning || model[0].Signature != "CtEBAdHtim9a" || model[0].Origin != Name {
		t.Errorf("thought %+v", model[0])
	}
	if model[1].ToolCall.ID != "f1a2" || model[1].Signature == "" || model[2].Signature != "" {
		t.Errorf("calls %+v %+v", model[1], model[2])
	}
	res := r.Messages[2].Parts
	if res[0].ToolResult.CallID != "f1a2" || res[0].ToolResult.Name != "get_weather" ||
		!strings.Contains(res[0].ToolResult.Content[0].Text, `"temperature"`) {
		t.Errorf("result %+v", res[0].ToolResult)
	}
	if c := res[1].ToolResult.Content; len(c) != 2 || c[1].Type != neutral.PartImage || c[1].Media.Filename != "eiffel.png" {
		t.Errorf("multimodal result %+v", c)
	}
	code := r.Messages[3].Parts
	if code[0].Type != neutral.PartServerToolCall || code[0].ServerToolCall.Name != "code_interpreter" ||
		code[1].Type != neutral.PartServerToolResult || code[1].ServerToolResult.IsError {
		t.Errorf("code execution %+v %+v", code[0], code[1])
	}
	ex := r.Extra.Of(Name)
	for _, k := range []string{"safetySettings", "cachedContent", "continuationToken", "generationConfig", "toolConfig"} {
		if ex[k] == nil {
			t.Errorf("%s not kept: %v", k, ex)
		}
	}
}

func rolesStr(rs []neutral.Role) []string {
	var out []string
	for _, r := range rs {
		out = append(out, string(r))
	}
	return out
}

func TestRequestBudgetRoundTrip(t *testing.T) {
	c := codec_(t)
	w := &wire.Inbound{Path: "/v1beta/models/gemini-2.5-flash:generateContent",
		Body: dialecttest.Read(t, "testdata/request_budget.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)
	if r.Stream || r.Model != "gemini-2.5-flash" {
		t.Errorf("model %q stream %v", r.Model, r.Stream)
	}
	if r.Thinking == nil || r.Thinking.Mode != "" || *r.Thinking.Budget != 1024 || r.Thinking.Shown == nil || *r.Thinking.Shown {
		t.Errorf("thinking %+v", r.Thinking)
	}
	if r.Output == nil || r.Output.Type != "json_schema" || !strings.Contains(string(r.Output.Schema), "ARRAY") {
		t.Errorf("output %+v", r.Output)
	}
	if r.ToolChoice != nil || r.Extra.Of(Name)["toolConfig"] == nil {
		t.Errorf("VALIDATED mode should be kept as it is: %+v", r.ToolChoice)
	}
	if len(r.Tools) != 3 || r.Tools[0].Builtin != "code_interpreter" || r.Tools[1].Name != "lookup" || r.Tools[2].Builtin != "url_context" {
		t.Errorf("tools %+v", r.Tools)
	}
}

func TestPeekAndPath(t *testing.T) {
	c := codec_(t)
	for path, want := range map[string]wire.Peek{
		"v1beta/models/gemini-3.6-flash:generateContent":                                         {Model: "gemini-3.6-flash"},
		"/v1beta/models/gemini-3.6-flash:streamGenerateContent?alt=sse&key=x":                    {Model: "gemini-3.6-flash", Stream: true},
		"https://generativelanguage.googleapis.com/v1beta/models/gemini-4-argon:generateContent": {Model: "gemini-4-argon"},
		"v1beta/tunedModels/my-model:streamGenerateContent?alt=sse":                              {Model: "tunedModels/my-model", Stream: true},
	} {
		got, err := c.Peek(&wire.Inbound{Path: path, Body: []byte(`{"contents":[]}`)})
		if err != nil || got != want {
			t.Errorf("%s: %+v %v", path, got, err)
		}
	}
	if p := path("gemini-3.6-flash", true); p != "v1beta/models/gemini-3.6-flash:streamGenerateContent?alt=sse" {
		t.Error(p)
	}
	if p := path("tunedModels/my-model", false); p != "v1beta/tunedModels/my-model:generateContent" {
		t.Error(p)
	}
}

func TestResponseRoundTrip(t *testing.T) {
	c := codec_(t)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response.json"), normalize)
	u := r.Usage
	if u.InputTokens != 1550 || u.ToolInputTokens != 350 || u.CacheReadTokens != 800 || u.OutputTokens != 274 || u.ReasoningTokens != 210 ||
		u.InputByModality["text"] != 1250 || u.InputByModality["image"] != 300 || u.CacheReadByModality["text"] != 800 {
		t.Errorf("usage %+v", u)
	}
	if u.ToolUses["google_search_queries"] != 2 || u.ToolUses["google_search_grounded_prompts"] != 1 {
		t.Errorf("tool uses %v", u.ToolUses)
	}
	if r.ServiceMode != "priority" || r.ID != "mF8gaPLGHNmL1MkP3vKF4Q0" || r.Model != "gemini-3.6-flash" {
		t.Errorf("mode %q id %q model %q", r.ServiceMode, r.ID, r.Model)
	}
	if r.StopReason != neutral.StopEnd || r.StopDetail != "STOP" {
		t.Errorf("stop %s %s", r.StopReason, r.StopDetail)
	}
	if len(r.Parts) != 4 || r.Parts[0].Type != neutral.PartReasoning || r.Parts[1].Type != neutral.PartServerToolCall ||
		r.Parts[2].Type != neutral.PartServerToolResult || r.Parts[3].Signature != "Ct4BAdHtim8x" {
		t.Fatalf("parts %+v", r.Parts)
	}
	cs := r.Parts[3].Citations
	if len(cs) != 4 || cs[0].URL == "" || cs[0].CitedText == "" || *cs[1].Start != 86 || cs[3].URL != "https://example.com/euro" {
		t.Errorf("citations %+v", cs)
	}
}

func TestResponseFromAnotherDialect(t *testing.T) {
	c := codec_(t)
	resp := &neutral.Response{ID: "msg_1", Model: "claude-opus-5-5", Origin: "anthropic.messages",
		StopReason: neutral.StopToolCall, StopDetail: "tool_use",
		Parts: []neutral.Part{
			{Type: neutral.PartReasoning, Origin: "anthropic.messages", Signature: "sig", Reasoning: &neutral.Reasoning{Text: "thinking"}},
			{Type: neutral.PartText, Text: "Checking."},
			{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "toolu_1", Name: "f", Arguments: json.RawMessage(`{"a":1}`)}},
		},
		Usage: &neutral.Usage{InputTokens: 100, CacheReadTokens: 40, OutputTokens: 30, ReasoningTokens: 10,
			Reported: neutral.UsageInputTokens | neutral.UsageCacheReadTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens}}
	b, err := c.EncodeResponse(resp, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Candidates []struct {
			Content struct {
				Parts []map[string]any `json:"parts"`
				Role  string           `json:"role"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		Usage map[string]int `json:"usageMetadata"`
	}
	if err := json.Unmarshal(b.Body, &got); err != nil {
		t.Fatal(err)
	}
	cand := got.Candidates[0]
	if cand.FinishReason != "STOP" || cand.Content.Role != "model" || len(cand.Content.Parts) != 3 {
		t.Fatalf("%s", b.Body)
	}
	if cand.Content.Parts[0]["thought"] != true || cand.Content.Parts[0]["thoughtSignature"] != nil {
		t.Errorf("foreign reasoning shows as a thought without its signature: %v", cand.Content.Parts[0])
	}
	if got.Usage["promptTokenCount"] != 100 || got.Usage["candidatesTokenCount"] != 20 || got.Usage["thoughtsTokenCount"] != 10 ||
		got.Usage["cachedContentTokenCount"] != 40 || got.Usage["totalTokenCount"] != 130 {
		t.Errorf("usage %v", got.Usage)
	}
	back, err := c.DecodeResponse(b)
	if err != nil || back.StopReason != neutral.StopToolCall {
		t.Errorf("decoded back: %+v %v", back, err)
	}
}

func TestStream(t *testing.T) {
	c := codec_(t)
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream.sse"))
	if len(r.Parts) != 4 {
		t.Fatalf("parts %+v", r.Parts)
	}
	if r.Parts[0].Type != neutral.PartReasoning ||
		r.Parts[0].Reasoning.Text != "**Planning the lookup**\n\nThe user asks for weather in two cities. I will call the tool for each." {
		t.Errorf("reasoning %+v", r.Parts[0].Reasoning)
	}
	if r.Parts[1].Text != "Let me check both cities." || r.Parts[1].Signature != "EqQBCqEBAdHtim9" {
		t.Errorf("text %+v", r.Parts[1])
	}
	if tc := r.Parts[2].ToolCall; tc.ID != "7xq2p9ab" || string(tc.Arguments) != `{"city": "Paris"}` || r.Parts[2].Signature != "CiIBAdHtim8kX" {
		t.Errorf("first call %+v %q", tc, r.Parts[2].Signature)
	}
	if tc := r.Parts[3].ToolCall; tc.ID != "k3m8z1cd" || r.Parts[3].Signature != "" {
		t.Errorf("second call %+v", r.Parts[3])
	}
	if r.StopReason != neutral.StopToolCall || r.StopDetail != "STOP" || r.Usage.OutputTokens != 156 ||
		r.Usage.ReasoningTokens != 115 || r.Usage.InputTokens != 87 || r.ID != "x2Uh7aBcD" {
		t.Errorf("stop %s usage %+v id %s", r.StopReason, r.Usage, r.ID)
	}
}

func TestStreamFromAnotherDialect(t *testing.T) {
	// the Anthropic stream fixture, re-encoded as generateContent chunks
	a, err := wire.CodecOf[wire.Codec]("anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	es := dialecttest.Events(t, a, bytes.NewReader(dialecttest.Read(t, "../../anthropic/testdata/stream.sse")))
	var buf bytes.Buffer
	enc := codec_(t).NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	r := dialecttest.Accumulate(t, dialecttest.Events(t, codec_(t), &buf))
	if len(r.Parts) != 3 || r.Parts[0].Type != neutral.PartReasoning || r.Parts[0].Signature != "" ||
		r.Parts[1].Text != "Checking now." || !wire.JSONEqual(r.Parts[2].ToolCall.Arguments, []byte(`{"city": "Berlin"}`)) {
		t.Errorf("parts %+v %s\n%s", r.Parts[0].Reasoning, r.Parts[2].ToolCall.Arguments, buf.Bytes())
	}
	if r.StopReason != neutral.StopToolCall || r.Usage.OutputTokens != 89 {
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

// issueText lists a diagnosis's issues and notes, a line each.
func issueText(d *wire.Diagnosis) string {
	var b strings.Builder
	for _, is := range d.Issues {
		b.WriteString(is.String() + " (" + is.Code + ")\n")
	}
	for _, n := range d.Notes {
		b.WriteString(n.Path + ": " + n.Message + "\n")
	}
	return b.String()
}

func TestEncodeWithCatalog(t *testing.T) {
	c := codec_(t)
	req := &neutral.Request{
		Model: "gemini-3.6-flash",
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}},
			// a call without an id or signature, as another model made it, and its result without a name
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{
				{Type: neutral.PartReasoning, Origin: "openai.responses", Reasoning: &neutral.Reasoning{Encrypted: "x"}},
				{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "call_1", Name: "f", Arguments: json.RawMessage(`{"a":1}`)}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "call_1",
				Content: []neutral.Part{{Type: neutral.PartText, Text: "ok"}}}}}},
		},
		Tools: []neutral.Tool{{Builtin: "web_search"}, {Builtin: "computer"}, {Builtin: "web_fetch"},
			{Name: "f", Parameters: json.RawMessage(`{"type":"object"}`)}},
		Thinking:    &neutral.Thinking{Level: "minimal", Display: "auto"},
		ServiceMode: "priority",
		Stream:      true,
		Extra:       neutral.Extra{Name: {"generationConfig": json.RawMessage(`{"candidateCount":2}`)}},
	}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: view(t, "gemini-3.6-flash")})
	if w.Path != "v1beta/models/gemini-3.6-flash:streamGenerateContent?alt=sse" {
		t.Errorf("path %s", w.Path)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Flat(), &got); err != nil {
		t.Fatal(err)
	}
	tools := got["tools"].([]any)
	if len(tools) != 3 || tools[0].(map[string]any)["googleSearch"] == nil || tools[1].(map[string]any)["computerUse"] == nil ||
		tools[2].(map[string]any)["functionDeclarations"] == nil {
		t.Errorf("tools %v", tools)
	}
	gc := got["generationConfig"].(map[string]any)
	tc := gc["thinkingConfig"].(map[string]any)
	if tc["thinkingLevel"] != "minimal" || tc["includeThoughts"] != true {
		t.Errorf("thinking %v", tc)
	}
	if _, ok := gc["candidateCount"]; ok {
		t.Error("candidateCount should be dropped: the model does not take it")
	}
	if got["serviceTier"] != "priority" {
		t.Errorf("service tier %v", got["serviceTier"])
	}
	contents := got["contents"].([]any)
	call := contents[1].(map[string]any)["parts"].([]any)
	if len(call) != 1 || call[0].(map[string]any)["thoughtSignature"] != skipSignature {
		t.Errorf("foreign call should carry the skipping signature, foreign reasoning dropped: %v", call)
	}
	fr := contents[2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)
	if fr["name"] != "f" || fr["id"] != "call_1" || fr["response"].(map[string]any)["result"] != "ok" {
		t.Errorf("function response %v", fr)
	}
	for _, want := range []struct{ path, code string }{{"tools[2]", ""}, {"extra[google.generate_content][generationConfig]", "field_unsupported"},
		{"messages[1].parts[0]", "foreign_encrypted_reasoning"}} {
		if !dialecttest.Has(d, want.path, want.code) {
			t.Errorf("no issue %s at %s: %v", want.code, want.path, d.Issues)
		}
	}

	// Gemini 2.5 takes a budget, not a level
	req2 := &neutral.Request{Model: "gemini-2.5-flash",
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}},
		Thinking: &neutral.Thinking{Mode: "dynamic", Level: "high"},
		Tools:    []neutral.Tool{{Builtin: "code_interpreter"}, {Builtin: "computer"}}}
	w, d = dialecttest.Encode(t, c, req2, wire.EncodeOptions{Model: view(t, "gemini-2.5-flash")})
	got = nil
	_ = json.Unmarshal(w.Body.Flat(), &got)
	tc = got["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)
	if tc["thinkingBudget"] != float64(-1) || tc["thinkingLevel"] != nil {
		t.Errorf("thinking %v", tc)
	}
	if tools := got["tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["codeExecution"] == nil {
		t.Errorf("tools %v", tools)
	}
	for _, want := range []string{"thinking.level", "tools[1]"} {
		if !dialecttest.Has(d, want, "") {
			t.Errorf("no issue at %s: %v", want, d.Issues)
		}
	}
	// a budget outside the model's range is reported
	b := 50000
	req2.Thinking = &neutral.Thinking{Budget: &b}
	_, d = dialecttest.Fix(t, c, req2, wire.EncodeOptions{Model: view(t, "gemini-2.5-flash")})
	if !dialecttest.Has(d, "thinking.budget", "") {
		t.Errorf("no budget issue: %v", d.Issues)
	}
}

func TestFromAnthropic(t *testing.T) {
	a, err := wire.CodecOf[wire.Codec]("anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.DecodeRequest(&wire.Inbound{Path: "v1/messages",
		Body: dialecttest.Read(t, "../../anthropic/testdata/request_tools.json")})
	if err != nil {
		t.Fatal(err)
	}
	r.Model = "gemini-3.6-flash"
	c := codec_(t)
	w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{Model: view(t, "gemini-3.6-flash")})
	var got map[string]any
	if err := json.Unmarshal(w.Body.Flat(), &got); err != nil {
		t.Fatalf("%v\n%s", err, w.Body.Flat())
	}
	if got["systemInstruction"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"] != "You are a careful assistant." {
		t.Errorf("system %v", got["systemInstruction"])
	}
	contents := got["contents"].([]any)
	roles := []string{}
	for _, c := range contents {
		roles = append(roles, c.(map[string]any)["role"].(string))
	}
	// the tool results, and the user message after them, each a content
	if strings.Join(roles, ",") != "user,model,user,user,model,user" {
		t.Fatalf("roles %v\n%s", roles, w.Body.Flat())
	}
	first := contents[0].(map[string]any)["parts"].([]any)
	if first[1].(map[string]any)["inlineData"].(map[string]any)["mimeType"] != "image/png" ||
		first[2].(map[string]any)["fileData"].(map[string]any)["fileUri"] != "https://example.com/a.pdf" {
		t.Errorf("media %v", first)
	}
	model := contents[1].(map[string]any)["parts"].([]any)
	if len(model) != 2 {
		t.Fatalf("Anthropic thinking should be dropped: %v", model)
	}
	call := model[1].(map[string]any)
	if call["functionCall"].(map[string]any)["id"] != "toolu_01A" || call["thoughtSignature"] != skipSignature {
		t.Errorf("call %v", call)
	}
	results := contents[2].(map[string]any)["parts"].([]any)
	fr := results[0].(map[string]any)["functionResponse"].(map[string]any)
	if fr["name"] != "get_weather" || fr["response"].(map[string]any)["result"] != "18C, cloudy" || len(results) != 1 ||
		contents[3].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"] != "Thanks. Also search the news." {
		t.Errorf("results %v, then %v", results, contents[3])
	}
	news := contents[4].(map[string]any)["parts"].([]any)
	if len(news) != 1 || news[0].(map[string]any)["text"] != "Here is the news." {
		t.Errorf("server tool parts and the container upload should be dropped: %v", news)
	}
	tools := got["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["functionDeclarations"] == nil || tools[1].(map[string]any)["googleSearch"] == nil {
		t.Errorf("tools %v", tools)
	}
	gc := got["generationConfig"].(map[string]any)
	if gc["thinkingConfig"].(map[string]any)["thinkingLevel"] != "high" || gc["stopSequences"].([]any)[0] != "END" {
		t.Errorf("generation config %v", gc)
	}
	if got["labels"].(map[string]any)["safety_identifier"] != "u-123" {
		t.Errorf("labels %v", got["labels"])
	}
	if got["toolConfig"].(map[string]any)["functionCallingConfig"].(map[string]any)["mode"] != "AUTO" {
		t.Errorf("tool config %v", got["toolConfig"])
	}
	for _, k := range []string{"speed", "context_management", "service_tier", "serviceTier", "max_tokens"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s should not be sent", k)
		}
	}
	joined := issueText(d)
	for _, want := range []string{"service_mode", "thinking.display", "thinking.mode", "cache", "parallel",
		"record of a built-in tool", "content block of anthropic.messages", "settings of built-in tool web_search", "only for another API"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no issue about %s:\n%s", want, joined)
		}
	}
	// and the result decodes again
	if _, err := c.DecodeRequest(w.Inbound()); err != nil {
		t.Errorf("decode the encoded request: %v", err)
	}
}

func TestErrors(t *testing.T) {
	c := codec_(t)
	body := []byte(`{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED",
		"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED"}]}}`)
	e := c.DecodeError(wire.JSONError(429, body))
	if e.Kind != neutral.ErrRateLimit || e.Type != "RESOURCE_EXHAUSTED" || e.Code != "RATE_LIMIT_EXCEEDED" || !strings.HasPrefix(e.Message, "Resource has been") {
		t.Errorf("%+v", e)
	}
	status, out := dialecttest.Wire(c.EncodeError(e))
	if status != 429 || !bytes.Contains(out, []byte(`"status":"RESOURCE_EXHAUSTED"`)) || !bytes.Contains(out, []byte(`"code":429`)) ||
		!bytes.Contains(out, []byte(`"reason":"RATE_LIMIT_EXCEEDED"`)) {
		t.Errorf("%d %s", status, out)
	}
	if e := c.DecodeError(wire.JSONError(402, []byte(`{"error":{"code":402,"message":"Your Prepay credit balance is depleted.","status":"RESOURCE_EXHAUSTED"}}`))); e.Kind == neutral.ErrRateLimit {
		t.Errorf("a depleted balance is not a rate limit: %+v", e)
	}
	if e := c.DecodeError(wire.JSONError(503, []byte(`[{"error":{"code":503,"message":"The model is overloaded.","status":"UNAVAILABLE"}}]`))); e.Kind != neutral.ErrOverloaded {
		t.Errorf("%+v", e)
	}
	// an error of another API gets this API's status name and code
	status, out = dialecttest.Wire(c.EncodeError(&neutral.Error{Kind: neutral.ErrOverloaded, Message: "Overloaded", Type: "overloaded_error", Status: 529, Origin: "anthropic.messages"}))
	if status != 503 || !bytes.Contains(out, []byte(`"UNAVAILABLE"`)) {
		t.Errorf("%d %s", status, out)
	}
	// an error inside the stream
	es := dialecttest.Events(t, c, strings.NewReader("data: {\"error\":{\"code\":500,\"message\":\"Internal error\",\"status\":\"INTERNAL\"}}\n\n"))
	if len(es) != 1 || es[0].Type != neutral.EventError || es[0].Error.Kind != neutral.ErrServer {
		t.Errorf("%+v", es)
	}
}

func TestStreamKeepsCandidateFields(t *testing.T) {
	c := codec_(t)
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream_grounding.sse"))
	if len(r.Parts) != 1 || r.Parts[0].Text != "Spain won Euro 2024, beating England 2-1." {
		t.Fatalf("parts %+v", r.Parts)
	}
	var cands []map[string]json.RawMessage
	if err := json.Unmarshal(r.Extra.Of(Name)["candidates"], &cands); err != nil || len(cands) != 1 {
		t.Fatalf("candidate fields not kept: %v %v", r.Extra, err)
	}
	for _, k := range []string{"groundingMetadata", "safetyRatings", "citationMetadata", "finishMessage"} {
		if cands[0][k] == nil {
			t.Errorf("%s lost in accumulation", k)
		}
	}
	var gm struct {
		Chunks   []json.RawMessage `json:"groundingChunks"`
		Supports []json.RawMessage `json:"groundingSupports"`
	}
	_ = json.Unmarshal(cands[0]["groundingMetadata"], &gm)
	if len(gm.Chunks) != 2 || len(gm.Supports) != 2 {
		t.Errorf("grounding over the stream should be merged: %d chunks, %d supports", len(gm.Chunks), len(gm.Supports))
	}
	u := r.Usage
	if u.ToolInputTokens != 140 || u.InputTokens != 152 || u.ToolUses["google_search_queries"] != 2 {
		t.Errorf("usage %+v", u)
	}
	// the accumulated response encodes as a whole response with the candidate's fields
	body, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	back, err := c.DecodeResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Parts) != 1 || len(back.Parts[0].Citations) != 3 || back.Usage.ToolInputTokens != 140 {
		t.Errorf("re-decoded %+v usage %+v\n%s", back.Parts, back.Usage, body.Body)
	}
}

func TestDroppedForms(t *testing.T) {
	c := codec_(t)
	req := &neutral.Request{Model: "gemini-3.6-flash",
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "edit the file"}}},
			{Role: neutral.RoleSystem, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Be terse."}}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall,
				ToolCall: &neutral.ToolCall{ID: "ct_1", Name: "patch", Freeform: true, Input: "*** Begin Patch"}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "ct_1",
				Content: []neutral.Part{{Type: neutral.PartText, Text: "done"}}}}}},
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "thanks"}}},
		},
		Tools: []neutral.Tool{{Name: "patch", Freeform: true}}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	var got map[string]any
	_ = json.Unmarshal(w.Body.Flat(), &got)
	if _, ok := got["tools"]; ok {
		t.Errorf("freeform tool sent: %s", w.Body.Flat())
	}
	if bytes.Contains(w.Body.Flat(), []byte("Be terse")) || bytes.Contains(w.Body.Flat(), []byte("ct_1")) {
		t.Errorf("mid-conversation system message or freeform call sent: %s", w.Body.Flat())
	}
	for _, want := range []struct{ path, code string }{{"messages[1]", "mid_system_unrepresentable"}, {"messages[2].parts[0]", "part_freeform_call"},
		{"messages[3].parts[0]", "part_freeform_result"}, {"tools[0]", "freeform_tool_unrepresentable"}} {
		if !dialecttest.Has(d, want.path, want.code) {
			t.Errorf("no issue %s at %s: %v", want.code, want.path, d.Issues)
		}
	}
}

func TestFileReferences(t *testing.T) {
	c := codec_(t)
	w := &wire.Inbound{Path: "v1beta/models/gemini-3.6-flash:generateContent",
		Body: dialecttest.Read(t, "testdata/request.json")}
	r, err := c.DecodeRequest(w)
	if err != nil {
		t.Fatal(err)
	}
	video, pdf := r.Messages[0].Parts[2], r.Messages[0].Parts[3]
	if video.Media.FileID != "https://generativelanguage.googleapis.com/v1beta/files/abc123" || video.Media.URL != "" || video.Origin != Name {
		t.Errorf("a Files API uri is a file id of this API: %+v %+v", video, video.Media)
	}
	if pdf.Media.URL != "gs://bucket/report.pdf" || pdf.Media.FileID != "" {
		t.Errorf("a storage URI is a URL: %+v", pdf.Media)
	}
	// another publisher's encoder drops the Gemini file, keeps the rest (as an image: Anthropic reads no video)
	a, _ := wire.CodecOf[wire.Codec]("anthropic.messages")
	one := 1024
	r.Messages[0].Parts = r.Messages[0].Parts[:3]
	r.Messages[0].Parts[2].Type = neutral.PartImage
	aw, d := dialecttest.Encode(t, a, &neutral.Request{Model: "claude-opus-5-5", MaxOutputTokens: &one,
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: r.Messages[0].Parts}}}, wire.EncodeOptions{})
	if bytes.Contains(aw.Body.Flat(), []byte("files/abc123")) || !dialecttest.Has(d, "messages[0].parts[2]", "foreign_file") {
		t.Errorf("Gemini file sent to Anthropic: %s %v", aw.Body.Flat(), d.Issues)
	}

	// this encoder drops another API's file ids, and sends the caller's own
	req := &neutral.Request{Model: "gemini-3.6-flash", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{
		{Type: neutral.PartDocument, Origin: "anthropic.messages", Media: &neutral.Media{MIMEType: "application/pdf", FileID: "file_011"}},
		{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", FileID: "https://generativelanguage.googleapis.com/v1beta/files/mine"}},
		{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", URL: "https://example.com/cat.png"}},
	}}}}
	gw, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if bytes.Contains(gw.Body.Flat(), []byte("file_011")) || !bytes.Contains(gw.Body.Flat(), []byte("files/mine")) ||
		!bytes.Contains(gw.Body.Flat(), []byte("example.com/cat.png")) || !dialecttest.Has(d, "messages[0].parts[0]", "foreign_file") {
		t.Errorf("%s %v", gw.Body.Flat(), d.Issues)
	}
}

func TestResultWithoutName(t *testing.T) {
	c := codec_(t)
	req := &neutral.Request{Model: "gemini-3.6-flash", Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "nowhere",
			Content: []neutral.Part{{Type: neutral.PartText, Text: "ok"}}}}}},
	}}
	if _, err := c.EncodeRequest(req, wire.EncodeOptions{}); err == nil || !strings.Contains(err.Error(), "name") {
		t.Errorf("a function response without a name must not be sent: %v", err)
	}
	d := &wire.Diagnosis{}
	c.CheckRequest(req, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "messages[1].parts[0].tool_result.name", "tool_result_name_missing") {
		t.Errorf("no issue: %v", d.Issues)
	}
	// the name, when the result has it, is enough
	req.Messages[1].Parts[0].ToolResult.Name = "f"
	if _, err := c.EncodeRequest(req, wire.EncodeOptions{}); err != nil {
		t.Error(err)
	}
}

func TestCheckActions(t *testing.T) {
	c := codec_(t)
	req := &neutral.Request{Model: "gemini-3.6-flash", Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartRefusal, Text: "no"},
			{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "f", Arguments: json.RawMessage(`{}`)}}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{
			Content: []neutral.Part{{Type: neutral.PartText, Text: "a"}, {Type: neutral.PartText, Text: "b"}}}}}},
	}}
	before, _ := json.Marshal(req)
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if after, _ := json.Marshal(req); !bytes.Equal(before, after) {
		t.Error("check or encode changed the request")
	}
	for _, want := range []struct{ path, code string }{{"messages[1].parts[0]", "part_refusal"},
		{"messages[2].parts[0].tool_result.name", "tool_result_name_required"}, {"messages[2].parts[0].tool_result.content[1]", "text_joined"}} {
		if !dialecttest.Has(d, want.path, want.code) {
			t.Errorf("no issue %s at %s: %v", want.code, want.path, d.Issues)
		}
	}
	for _, s := range []string{`"text":"no"`, `"name":"f","response":{"result":"a\nb"}`} {
		if !bytes.Contains(w.Body.Flat(), []byte(s)) {
			t.Errorf("no %s in %s", s, w.Body.Flat())
		}
	}
	// the encoder renders as it is: it fills in no name
	if _, err := c.EncodeRequest(req, wire.EncodeOptions{}); err == nil {
		t.Error("a result without a name encoded")
	}
}

func TestResponseLoss(t *testing.T) {
	d := &wire.Diagnosis{}
	_, err := codec{}.EncodeResponse(&neutral.Response{StopReason: neutral.StopEnd, Parts: []neutral.Part{
		{Type: neutral.PartRefusal, Text: "no"}, {Type: neutral.PartReasoning, Origin: "anthropic.messages", Reasoning: &neutral.Reasoning{Encrypted: "x"}}}},
		wire.ResponseOptions{Diag: d})
	if err != nil {
		t.Fatal(err)
	}
	if !dialecttest.Has(d, "parts[0]", "part_refusal") || !dialecttest.Has(d, "parts[1]", "part_reasoning") {
		t.Errorf("losses %v", d.Issues)
	}
	for _, is := range d.Issues {
		if len(is.Actions) > 0 {
			t.Errorf("a loss with actions: %v", is)
		}
	}
}
