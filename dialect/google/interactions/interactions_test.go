package interactions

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

// normalize expands the short forms: an input that is a string, one content block or a list of blocks is
// one user_input step, and a user_input step's string content is one text block.
func normalize(v any) any {
	if m, ok := v.(map[string]any); ok {
		if in, ok := m["input"]; ok {
			m["input"] = normalizeInput(in)
		}
	}
	return walk(v)
}

func normalizeInput(in any) any {
	userInput := func(content any) any {
		return []any{map[string]any{"type": "user_input", "content": content}}
	}
	switch x := in.(type) {
	case string:
		return userInput([]any{map[string]any{"type": "text", "text": x}})
	case map[string]any:
		return userInput([]any{x})
	case []any:
		for _, it := range x {
			t, _ := it.(map[string]any)["type"].(string)
			if _, ok := contentTypes[t]; !ok {
				return x
			}
		}
		return userInput(x)
	}
	return in
}

func walk(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if x["type"] == "user_input" {
			if s, ok := x["content"].(string); ok {
				x["content"] = []any{map[string]any{"type": "text", "text": s}}
			}
		}
		for k, val := range x {
			x[k] = walk(val)
		}
	case []any:
		for i := range x {
			x[i] = walk(x[i])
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
	w := &wire.Inbound{Path: Path, Body: dialecttest.Read(t, "testdata/request_steps.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)

	if r.Thinking == nil || r.Thinking.Level != "xhigh" || r.Thinking.Display != "auto" {
		t.Errorf("thinking %+v", r.Thinking)
	}
	if r.Output == nil || r.Output.Type != "json_schema" || r.ToolChoice == nil || r.ToolChoice.Mode != neutral.ToolNamed || r.ToolChoice.Name != "get_weather" {
		t.Errorf("output %+v tool choice %+v", r.Output, r.ToolChoice)
	}
	if r.ServiceMode != "flex" || !r.Stream || r.Store == nil || !*r.Store || r.PreviousResponseID == "" {
		t.Errorf("mode %q stream %v store %v previous %q", r.ServiceMode, r.Stream, r.Store, r.PreviousResponseID)
	}
	if *r.MaxOutputTokens != 262144 || *r.Seed != 42 || *r.TopK != 40 || len(r.System) != 1 {
		t.Errorf("generation config not read: %+v", r)
	}
	if len(r.Tools) != 8 || r.Tools[2].Builtin != "web_search" || r.Tools[5].Builtin != "computer" || r.Tools[7].Raw == nil {
		t.Errorf("tools %+v", r.Tools)
	}
	var roles []neutral.Role
	for _, m := range r.Messages {
		roles = append(roles, m.Role)
	}
	want := []neutral.Role{"user", "assistant", "tool", "assistant", "user", "user"}
	if len(roles) != len(want) {
		t.Fatalf("roles %v", roles)
	}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("roles %v", roles)
		}
	}
	if fc := r.Messages[1].Parts[3]; fc.Signature != "FcSigQBCgIYAhIM" || fc.Origin != Name || fc.Extra != nil {
		t.Errorf("a function call's signature belongs in Signature: %+v", fc)
	}
	if f := r.Messages[0].Parts[3]; f.Media.FileID != "https://generativelanguage.googleapis.com/v1beta/files/abc123" || f.Origin != Name || f.Media.URL != "" {
		t.Errorf("a Files API uri is a file id of this API: %+v", f.Media)
	}
	first := r.Messages[1].Parts[0]
	if first.Type != neutral.PartReasoning || first.Signature != "EpoGCpcGAXLI2nx" || first.Origin != Name || !first.Reasoning.Summary {
		t.Errorf("thought %+v", first)
	}
	later := r.Messages[3].Parts
	if later[1].ServerToolCall == nil || later[1].ServerToolCall.Name != "web_search" || later[1].Signature == "" {
		t.Errorf("search call %+v", later[1])
	}
	if later[3].ServerToolCall == nil || later[3].ServerToolCall.Name != "code_interpreter" {
		t.Errorf("code call %+v", later[3])
	}
	if later[5].Citations == nil || later[5].Citations[0].Type != "url" {
		t.Errorf("citations %+v", later[5])
	}
	if later[6].Group == "" || later[6].Group == later[5].Group || later[6].Extra.Of(Name)[stepKey] == nil {
		t.Errorf("adjacent model_output steps should keep their own groups and fields: %+v %+v", later[5], later[6])
	}
	if later[0].Group == later[1].Group {
		t.Errorf("each step has its own group: %+v", later[:2])
	}
	if later[9].Type != neutral.PartOpaque {
		t.Errorf("an unknown step should be opaque: %+v", later[9])
	}
	if r.Messages[5].Parts[1].Type != neutral.PartOpaque || r.Messages[4].Extra.Of(Name)["user_id"] == nil {
		t.Errorf("unknown content or step fields not kept: %+v", r.Messages[4:])
	}
	if res := r.Messages[2].Parts[1].ToolResult; res.Content[0].Text != `{"time":"14:05"}` {
		t.Errorf("object result %+v", res)
	}
	ex := r.Extra.Of(Name)
	for _, k := range []string{"background", "continuation_token", "safety_settings", "labels", "generation_config"} {
		if ex[k] == nil {
			t.Errorf("unmodeled field %s not kept: %v", k, ex)
		}
	}
}

func TestRequestShortForms(t *testing.T) {
	c := codecOf(t)
	w := &wire.Inbound{Path: Path, Body: dialecttest.Read(t, "testdata/request_simple.json")}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)
	if len(r.Messages) != 1 || len(r.Messages[0].Parts) != 2 || r.Messages[0].Parts[1].Media.URL == "" {
		t.Errorf("messages %+v", r.Messages)
	}
	// a response_format list is the output modalities, the text format Output, the image format kept
	if r.Output == nil || r.Output.Type != "text" || strings.Join(r.OutputModalities, ",") != "text,image" ||
		r.Extra.Of(Name)["response_format"] == nil || r.Extra.Of(Name)[listMarker] != nil {
		t.Errorf("response_format list: %+v %v %v", r.Output, r.OutputModalities, r.Extra)
	}
	if r.ToolChoice != nil {
		t.Errorf("tool_choice validated should be kept whole: %v", r.Extra)
	}
	// a string input stays a string
	w = &wire.Inbound{Body: []byte(`{"model":"gemini-3.8-flash","input":"Hello, how are you?"}`)}
	dialecttest.RequestRoundTrip(t, c, w, nil)
	p, err := c.Peek(w)
	if err != nil || p.Model != "gemini-3.8-flash" || p.Stream {
		t.Errorf("peek %+v %v", p, err)
	}
}

func TestResponseRoundTrip(t *testing.T) {
	c := codecOf(t)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response.json"), nil)
	u := r.Usage
	if u.InputTokens != 178 || u.ToolInputTokens != 40 || u.OutputTokens != 161 || u.ReasoningTokens != 141 || u.CacheReadTokens != 0 {
		t.Errorf("usage %+v", u)
	}
	if u.InputByModality["text"] != 160 || u.InputByModality["image"] != 18 || u.ToolUses["google_search_queries"] != 2 {
		t.Errorf("usage breakdown %+v", u)
	}
	if r.StopReason != neutral.StopToolCall || r.StopDetail != "requires_action" || r.ServiceMode != "priority" {
		t.Errorf("stop %s/%s mode %s", r.StopReason, r.StopDetail, r.ServiceMode)
	}
	if len(r.Parts) != 7 {
		t.Fatalf("parts %d", len(r.Parts))
	}
	if r.Parts[0].Reasoning.Text != "The user is asking for the winner of Euro 2024. I need to search for the result of the final." {
		t.Errorf("summary %q", r.Parts[0].Reasoning.Text)
	}
	if r.Parts[2].ServerToolResult == nil || r.Parts[2].ServerToolResult.Type != "google_search_result" || r.Parts[2].ServerToolResult.Name != "web_search" {
		t.Errorf("search result %+v", r.Parts[2])
	}
	if fc := r.Parts[6]; fc.Signature != "FcSigResp" || fc.Origin != Name {
		t.Errorf("function call signature %+v", fc)
	}
	if len(r.Parts[3].Citations) != 2 || r.Parts[4].Type != neutral.PartImage || string(r.Parts[6].ToolCall.Arguments) != `{"location": "Madrid, Spain"}` {
		t.Errorf("parts %+v", r.Parts[3:])
	}

	// a changed usage is written from the neutral counts, not from what was kept
	u.InputByModality = map[string]int{"text": 200}
	u.ToolUses = map[string]int{"google_maps_queries": 1}
	out, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Usage struct {
			ByModality []modalityTokens `json:"input_tokens_by_modality"`
			Grounding  []struct {
				Type  string `json:"type"`
				Count int    `json:"count"`
			} `json:"grounding_tool_count"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(out.Body, &got)
	if len(got.Usage.ByModality) != 1 || got.Usage.ByModality[0].Tokens != 160 || got.Usage.Grounding[0].Type != "google_maps" {
		t.Errorf("usage rewritten as %+v", got.Usage)
	}
}

func TestStream(t *testing.T) {
	c := codecOf(t)
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream.sse"))
	if len(r.Parts) != 9 {
		t.Fatalf("parts %+v", r.Parts)
	}
	if r.Parts[5].Type != neutral.PartOpaque || string(r.Parts[5].Raw) != `{"type":"hologram","data":"abc"}` || r.Parts[5].Group != r.Parts[3].Group {
		t.Errorf("an unknown content block should stay in its step: %+v", r.Parts[5])
	}
	if r.Parts[8].Signature != "FcSigStream" || r.Parts[8].Origin != Name {
		t.Errorf("a function call's streamed signature: %+v", r.Parts[8])
	}
	p := append(append([]neutral.Part{}, r.Parts[:5]...), r.Parts[6:]...)
	if p[0].Reasoning.Text != "**Evaluating the request**\n\nThe user wants the weather near Mount Elbrus." || p[0].Signature != "EpoGCpcGAXLI2nx" || !p[0].Reasoning.Summary {
		t.Errorf("reasoning %+v", p[0])
	}
	if p[1].ServerToolCall.Name != "web_search" || string(p[1].ServerToolCall.Input) != `{"queries":["largest mountain in Europe"]}` || p[1].Signature != "EqQBCgIYAhIM" {
		t.Errorf("search call %+v", p[1])
	}
	if p[2].ServerToolResult == nil || p[2].ServerToolResult.CallID != "mkutnkgn" || p[2].Signature != "EqQBCgIYAhIN" {
		t.Errorf("search result %+v", p[2])
	}
	if p[3].Text != "Mount Elbrus is the highest mountain in Europe." || len(p[3].Citations) != 1 || p[3].Origin != Name {
		t.Errorf("text %+v", p[3])
	}
	if p[4].Type != neutral.PartImage || p[5].Text != " Checking the weather." {
		t.Errorf("image and text %+v %+v", p[4], p[5])
	}
	if string(p[6].ToolCall.Arguments) != `{"location":"Mount Elbrus, Russia"}` || string(p[7].ToolCall.Arguments) != `{}` {
		t.Errorf("args %s %s", p[6].ToolCall.Arguments, p[7].ToolCall.Arguments)
	}
	if r.StopReason != neutral.StopToolCall || r.Usage.InputTokens != 178 || r.Usage.OutputTokens != 161 || r.Usage.CacheReadTokens != 30 {
		t.Errorf("stop %s usage %+v", r.StopReason, r.Usage)
	}
	if r.ID != "v1_Stream01" || r.Model != "gemini-4-hydrogen" {
		t.Errorf("id %q model %q", r.ID, r.Model)
	}
}

// A stream of another dialect encodes as this one: foreign signatures are dropped, text and calls kept.
func TestStreamFromAnthropic(t *testing.T) {
	a, err := wire.CodecOf[wire.Codec]("anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	es := dialecttest.Events(t, a, bytes.NewReader(dialecttest.Read(t, "../../anthropic/testdata/stream.sse")))
	var buf bytes.Buffer
	enc := codecOf(t).NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "EqQBCgIYAhIM") {
		t.Error("an Anthropic signature was sent as a thought signature")
	}
	r := dialecttest.Accumulate(t, dialecttest.Events(t, codecOf(t), &buf))
	if len(r.Parts) != 3 || r.Parts[1].Text != "Checking now." || string(r.Parts[2].ToolCall.Arguments) != `{"city": "Berlin"}` {
		t.Errorf("parts %+v", r.Parts)
	}
	if r.StopReason != neutral.StopToolCall || r.StopDetail != "requires_action" {
		t.Errorf("stop %s %s", r.StopReason, r.StopDetail)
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
	c := codecOf(t)
	temp := 0.2
	req := &neutral.Request{
		Model: "gemini-3.6-flash",
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"},
				{Type: neutral.PartDocument, Origin: "openai.responses", Media: &neutral.Media{FileID: "file-abc"}},
				{Type: neutral.PartImage, Origin: "google.generate_content", Media: &neutral.Media{FileID: "https://generativelanguage.googleapis.com/v1beta/files/img1", MIMEType: "image/png"}},
				{Type: neutral.PartImage, Media: &neutral.Media{FileID: "https://generativelanguage.googleapis.com/v1beta/files/img2"}}}},
			// a call without an id, and its result
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{
				{Type: neutral.PartReasoning, Origin: "openai.responses", Reasoning: &neutral.Reasoning{Encrypted: "x"}},
				{Type: neutral.PartToolCall, Signature: "anthropic-sig", Origin: "anthropic.messages",
					ToolCall: &neutral.ToolCall{Name: "f", Arguments: json.RawMessage(`{"a":1}`)}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{Name: "f",
				Content: []neutral.Part{{Type: neutral.PartText, Text: "ok"}}}}}},
			{Role: neutral.RoleSystem, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Be brief."}}},
		},
		Tools: []neutral.Tool{{Builtin: "web_search"}, {Builtin: "computer"}, {Builtin: "web_fetch"},
			{Name: "f", Parameters: json.RawMessage(`{"type":"object"}`)}, {Name: "patch", Freeform: true}},
		Thinking:    &neutral.Thinking{Level: "minimal", Display: "auto"},
		Temperature: &temp,
		ServiceMode: "batch",
	}
	before, _ := json.Marshal(req)
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: view(t, "gemini-3.6-flash")})
	if after, _ := json.Marshal(req); !bytes.Equal(before, after) {
		t.Error("check or encode changed the request")
	}
	var got struct {
		Input []map[string]any `json:"input"`
		Tools []map[string]any `json:"tools"`
		GC    map[string]any   `json:"generation_config"`
		Tier  *string          `json:"service_tier"`
	}
	if err := json.Unmarshal(w.Body.Flat(), &got); err != nil {
		t.Fatalf("%v\n%s", err, w.Body.Flat())
	}
	if len(got.Tools) != 3 || got.Tools[0]["type"] != "google_search" || got.Tools[1]["type"] != "computer_use" || got.Tools[2]["type"] != "function" {
		t.Errorf("tools %v", got.Tools)
	}
	// gemini-3.6-flash ignores temperature (catalog constraint), so the encoder drops it
	if got.GC["thinking_level"] != "minimal" || got.GC["thinking_summaries"] != "auto" || got.GC["temperature"] != nil {
		t.Errorf("generation_config %v", got.GC)
	}
	if got.Tier != nil {
		t.Errorf("batch is not a service tier here: %v", *got.Tier)
	}
	if len(got.Input) != 3 || got.Input[1]["type"] != "function_call" || got.Input[2]["type"] != "function_result" {
		t.Fatalf("input %v", got.Input)
	}
	if c := got.Input[0]["content"].([]any); len(c) != 3 || c[1].(map[string]any)["uri"] != "https://generativelanguage.googleapis.com/v1beta/files/img1" {
		t.Errorf("files: %v", c)
	}
	if got.Input[1]["signature"] != nil {
		t.Errorf("a foreign signature was sent: %v", got.Input[1])
	}
	if id := got.Input[1]["id"]; id == nil || got.Input[2]["call_id"] != id || got.Input[2]["name"] != "f" {
		t.Errorf("tool ids not paired: %v %v", got.Input[1], got.Input[2])
	}
	for _, want := range []struct{ path, code string }{{"tools[2]", ""}, {"service_mode", "mode_unrepresentable"}, {"tools[4]", "freeform_tool_unrepresentable"},
		{"messages[3]", "mid_system_unrepresentable"}, {"messages[0].parts[1]", "foreign_file"}, {"messages[1].parts[1].tool_call.id", "tool_call_id_required"}} {
		if !dialecttest.Has(d, want.path, want.code) {
			t.Errorf("no issue %s at %s: %v", want.code, want.path, d.Issues)
		}
	}
	// the encoder pairs no ids itself
	if w, err := c.EncodeRequest(req, wire.EncodeOptions{}); err != nil || bytes.Contains(w.Body.Flat(), []byte("call_1_1")) {
		t.Errorf("ids made up: %v %s", err, w.Body.Flat())
	}
	// a level the model does not list goes as it is while the catalog does not say other words are
	// rejected; where it does, an issue removes the level
	req.Thinking.Level = "xhigh"
	w, d = dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: view(t, "gemini-3.6-flash")})
	if !bytes.Contains(w.Body.Flat(), []byte(`"thinking_level":"xhigh"`)) || dialecttest.Has(d, "thinking.level", "") {
		t.Errorf("xhigh not sent: %s\n%s", w.Body.Flat(), issueText(d))
	}
	closed := view(t, "gemini-3.6-flash")
	th := *closed.Thinking
	th.Unlisted = &catalog.Unlisted{Gets: "rejected"}
	closed.Thinking = &th
	w, d = dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: closed})
	if bytes.Contains(w.Body.Flat(), []byte("xhigh")) || !dialecttest.Has(d, "thinking.level", "") {
		t.Errorf("xhigh kept: %s\n%s", w.Body.Flat(), issueText(d))
	}
	// hydrogen has xhigh
	w, _ = dialecttest.Encode(t, c, req, wire.EncodeOptions{Model: view(t, "gemini-4-hydrogen")})
	if !bytes.Contains(w.Body.Flat(), []byte(`"thinking_level":"xhigh"`)) {
		t.Errorf("xhigh not sent: %s", w.Body.Flat())
	}
}

func TestCrossDialectFromAnthropic(t *testing.T) {
	a, err := wire.CodecOf[wire.Codec]("anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.DecodeRequest(&wire.Inbound{Body: dialecttest.Read(t, "../../anthropic/testdata/request_tools.json")})
	if err != nil {
		t.Fatal(err)
	}
	r.Model = "gemini-4-hydrogen"
	w, d := dialecttest.Encode(t, codecOf(t), r, wire.EncodeOptions{Model: view(t, "gemini-4-hydrogen")})
	var got struct {
		System string           `json:"system_instruction"`
		Input  []map[string]any `json:"input"`
		Tools  []map[string]any `json:"tools"`
		GC     map[string]any   `json:"generation_config"`
	}
	if err := json.Unmarshal(w.Body.Flat(), &got); err != nil {
		t.Fatalf("%v\n%s", err, w.Body.Flat())
	}
	var types []string
	for _, s := range got.Input {
		types = append(types, s["type"].(string))
	}
	want := "user_input model_output function_call function_result user_input model_output user_input"
	if strings.Join(types, " ") != want {
		t.Errorf("steps %v\n%s", types, w.Body.Flat())
	}
	if bytes.Contains(w.Body.Flat(), []byte(`"thought"`)) || bytes.Contains(w.Body.Flat(), []byte("EqQBCkYIARgCIkA")) {
		t.Error("Anthropic thinking must not be sent")
	}
	res := got.Input[3]
	if res["call_id"] != "toolu_01A" || res["name"] != "get_weather" {
		t.Errorf("function result %v", res)
	}
	if len(got.Tools) != 2 || got.Tools[1]["type"] != "google_search" || got.Tools[1]["max_uses"] != nil {
		t.Errorf("tools %v", got.Tools)
	}
	if got.GC["thinking_level"] != "high" || got.GC["max_output_tokens"] != float64(4096) || got.System != "You are a careful assistant." {
		t.Errorf("generation_config %v system %q", got.GC, got.System)
	}
	joined := issueText(d)
	for _, want := range []string{"thinking.mode", "thinking.display", "tools[2]", "messages[4].parts[0]: a record of a built-in tool", "messages[4].parts[1]: a record of a built-in tool",
		"content block", "parallel_tool_calls", "service_mode", "cache", "user"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no issue about %s:\n%s", want, joined)
		}
	}
}

func TestErrors(t *testing.T) {
	c := codecOf(t)
	e := c.DecodeError(wire.JSONError(429, []byte(`{"error":{"code":"quota_exceeded","message":"Daily quota exceeded."}}`)))
	if e.Kind != neutral.ErrRateLimit || e.Code != "quota_exceeded" || e.Message != "Daily quota exceeded." {
		t.Errorf("%+v", e)
	}
	status, body := dialecttest.Wire(c.EncodeError(e))
	if status != 429 || !bytes.Contains(body, []byte(`"code":"quota_exceeded"`)) {
		t.Errorf("%d %s", status, body)
	}
	// the older Google body, with a numeric code
	e = c.DecodeError(wire.JSONError(503, []byte(`{"error":{"code":503,"message":"The model is overloaded.","status":"UNAVAILABLE"}}`)))
	if e.Kind != neutral.ErrOverloaded || e.Message != "The model is overloaded." {
		t.Errorf("%+v", e)
	}
	// an error of another dialect takes this dialect's code and status
	status, body = dialecttest.Wire(c.EncodeError(&neutral.Error{Kind: neutral.ErrOverloaded, Type: "overloaded_error", Status: 529, Message: "busy", Origin: "anthropic.messages"}))
	if status != 503 || !bytes.Contains(body, []byte(`"code":"service_unavailable"`)) {
		t.Errorf("%d %s", status, body)
	}
	if e := c.DecodeError(wire.JSONError(502, []byte("bad gateway"))); e.Kind != neutral.ErrServer {
		t.Errorf("%+v", e)
	}
	// an error inside a stream
	es := dialecttest.Events(t, c, strings.NewReader("event: error\ndata: {\"error\":{\"message\":\"Deadline expired before operation could complete.\",\"code\":\"gateway_timeout\"},\"event_type\":\"error\"}\n\n"))
	if len(es) != 1 || es[0].Error == nil || es[0].Error.Kind != neutral.ErrTimeout {
		t.Errorf("%+v", es)
	}
}

// A thought summary may hold images: a stream keeps every summary block, in order, so the thought can be
// resent as it came.
func TestStreamThoughtSummaryImage(t *testing.T) {
	stream := `event: interaction.created
data: {"interaction":{"id":"v1_img","status":"in_progress","object":"interaction","model":"gemini-3.1-flash-image"},"event_type":"interaction.created"}

event: step.start
data: {"index":0,"step":{"type":"thought","summary":[{"type":"text","text":"Sketching the layout. "}]},"event_type":"step.start"}

event: step.delta
data: {"index":0,"delta":{"type":"thought_summary","content":{"type":"image","data":"iVBORw0KGgo=","mime_type":"image/png"}},"event_type":"step.delta"}

event: step.delta
data: {"index":0,"delta":{"type":"thought_summary","content":{"type":"text","text":"Refining the colors."}},"event_type":"step.delta"}

event: step.delta
data: {"index":0,"delta":{"type":"thought_signature","signature":"ImgSig"},"event_type":"step.delta"}

event: step.stop
data: {"index":0,"event_type":"step.stop"}

event: interaction.completed
data: {"interaction":{"id":"v1_img","status":"completed","usage":{"total_input_tokens":5,"total_output_tokens":9}},"event_type":"interaction.completed"}

event: done
data: [DONE]

`
	c := codecOf(t)
	r := dialecttest.StreamRoundTrip(t, c, []byte(stream))
	p := r.Parts[0]
	want := `[{"type":"text","text":"Sketching the layout. "},{"type":"image","data":"iVBORw0KGgo=","mime_type":"image/png"},{"type":"text","text":"Refining the colors."}]`
	if p.Reasoning.Text != "Sketching the layout. Refining the colors." || p.Signature != "ImgSig" ||
		!wire.JSONEqual(p.Extra.Of(Name)["summary"], []byte(want)) {
		t.Fatalf("thought %+v %s", p, p.Extra.Of(Name)["summary"])
	}
	// the non-streaming response says the same, and resends the summary as it came
	out, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Steps []struct {
			Summary json.RawMessage `json:"summary"`
		} `json:"steps"`
	}
	_ = json.Unmarshal(out.Body, &got)
	if !wire.JSONEqual(got.Steps[0].Summary, []byte(want)) {
		t.Errorf("summary resent as %s", got.Steps[0].Summary)
	}
}

func TestCheckActions(t *testing.T) {
	c := codecOf(t)
	req := &neutral.Request{Model: "gemini-3.6-flash",
		System: []neutral.Part{{Type: neutral.PartText, Text: "a"}, {Type: neutral.PartImage, Media: &neutral.Media{URL: "https://x/i.png"}},
			{Type: neutral.PartText, Text: "b"}},
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"},
			{Type: neutral.PartFile, Media: &neutral.Media{URL: "https://x/f.bin"}}, {Type: neutral.PartDocument}}}},
		Extra: neutral.Extra{Name: {"generation_config": json.RawMessage(`[1]`)}},
	}
	d := &wire.Diagnosis{}
	c.CheckRequest(req, wire.EncodeOptions{}, d)
	for _, want := range []struct{ path, code string }{{"system[1]", "system_part_unrepresentable"}, {"system[2]", "text_joined"},
		{"messages[0].parts[1]", "part_file"}, {"messages[0].parts[2]", "media_missing"}, {"extra[google.interactions][generation_config]", "extra_invalid"}} {
		if !dialecttest.Has(d, want.path, want.code) {
			t.Errorf("no issue %s at %s: %v", want.code, want.path, d.Issues)
		}
	}
	delete(req.Extra[Name], "generation_config")
	w, _ := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if !bytes.Contains(w.Body.Flat(), []byte(`"system_instruction":"a\n\nb"`)) || !bytes.Contains(w.Body.Flat(), []byte(`{"type":"document","uri":"https://x/f.bin"}`)) {
		t.Errorf("%s", w.Body.Flat())
	}
}

func TestResponseLoss(t *testing.T) {
	d := &wire.Diagnosis{}
	_, err := codec{}.EncodeResponse(&neutral.Response{ID: "x", StopReason: neutral.StopEnd, Parts: []neutral.Part{
		{Type: neutral.PartRefusal, Text: "no"}, {Type: neutral.PartReasoning, Origin: "anthropic.messages", Reasoning: &neutral.Reasoning{Text: "t"}}}},
		wire.ResponseOptions{Diag: d})
	if err != nil {
		t.Fatal(err)
	}
	if !dialecttest.Has(d, "parts[0]", "part_refusal") || !dialecttest.Has(d, "parts[1]", "part_reasoning") {
		t.Errorf("losses %v", d.Issues)
	}
}
