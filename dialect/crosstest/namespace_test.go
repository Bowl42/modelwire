package crosstest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// namespaceRequest is a request with a namespace tool (OpenAI Responses' namespace: a function and a
// custom tool under "crm"), a tool of its own, and a conversation whose call and result name the
// namespace.
func namespaceRequest() *neutral.Request {
	return &neutral.Request{Model: "gpt-5.5-2026-04-23",
		Tools: []neutral.Tool{
			{Name: "crm", Description: "CRM tools for customer lookup and order management.", Tools: []neutral.Tool{
				{Name: "get_customer", Description: "Look up a customer by id.", Parameters: raw(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)},
				{Name: "note", Description: "Add a note to an order.", Freeform: true},
			}},
			{Name: "get_weather", Parameters: raw(`{"type":"object","properties":{"city":{"type":"string"}}}`)},
		},
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Who is customer 7?"}}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall,
				ToolCall: &neutral.ToolCall{ID: "call_1", Name: "get_customer", Namespace: "crm", Arguments: raw(`{"id":"7"}`)}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult,
				ToolResult: &neutral.ToolResult{CallID: "call_1", Namespace: "crm", Content: []neutral.Part{{Type: neutral.PartText, Text: "Ada"}}}}}},
		}}
}

// The Responses API carries a namespace tool and the namespace its tools' calls and results name: a
// request rendered and read back is the request.
func TestNamespaceResponsesRequest(t *testing.T) {
	a := chatAPI(t, "openai.responses")
	r := namespaceRequest()
	c, err := a.Check(dialect.NewSnapshot(r))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Encodable() {
		t.Fatalf("issues %+v", c.Encoding)
	}
	hr, _, err := a.NewRequest(t.Context(), r, dialect.WithBaseURL("https://api.openai.com/v1"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(hr.Body)
	for _, s := range []string{`"type":"namespace"`, `"name":"crm"`, `"description":"CRM tools`, `"type":"custom"`, `"namespace":"crm"`} {
		if !bytes.Contains(body, []byte(s)) {
			t.Errorf("no %s in %s", s, body)
		}
	}
	in, err := a.Inbound(httptestRequest(t, "/v1/responses", body))
	if err != nil {
		t.Fatal(err)
	}
	got, err := in.Decode()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Tools) != 2 || len(got.Tools[0].Tools) != 2 || got.Tools[0].Name != "crm" || !got.Tools[0].Tools[1].Freeform {
		t.Fatalf("tools %+v", got.Tools)
	}
	if tc := got.Messages[1].Parts[0].ToolCall; tc == nil || tc.Namespace != "crm" {
		t.Errorf("call %+v", got.Messages[1].Parts[0])
	}
	if tr := got.Messages[2].Parts[0].ToolResult; tr == nil || tr.Namespace != "crm" {
		t.Errorf("result %+v", got.Messages[2].Parts[0])
	}
}

// What the Responses API has no place for in a namespace is reported: a namespace without a
// description, a built-in tool in one, the namespace of a custom tool's result.
func TestNamespaceResponsesCheck(t *testing.T) {
	r := namespaceRequest()
	r.Tools[0].Description = ""
	r.Tools[0].Tools = append(r.Tools[0].Tools, neutral.Tool{Builtin: "web_search"})
	r.Messages[1].Parts[0].ToolCall.Freeform, r.Messages[1].Parts[0].ToolCall.Name = true, "note"
	c, err := chatAPI(t, "openai.responses").Check(dialect.NewSnapshot(r))
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, is := range c.Encoding {
		codes = append(codes, is.Code+" "+is.Path)
	}
	for _, w := range []string{"namespace_description_required tools[0].description", "namespace_tool_unrepresentable tools[0].tools[2]",
		"tool_result_namespace_unrepresentable messages[2].parts[0].tool_result.namespace"} {
		if !slices.Contains(codes, w) {
			t.Errorf("no %s in %v", w, codes)
		}
	}
}

// A dialect without namespaces reports them: the namespace tools, with the action that flattens them
// into tools of their own, and the namespace a call or result names, which goes; applied, the request
// is rendered with the namespace's tools as its own.
func TestNamespaceOtherDialects(t *testing.T) {
	for _, d := range chats(t) {
		if d.name == "openai.responses" {
			continue
		}
		a := chatAPI(t, d.name)
		r := namespaceRequest()
		c, err := a.Check(dialect.NewSnapshot(r), dialect.WithModel(model(t, d.model, d.name)))
		if err != nil {
			t.Fatal(err)
		}
		var ns, calls int
		for _, is := range c.Encoding {
			switch is.Code {
			case dialect.LossNamespace:
				ns++
				if is.Path != "tools[0]" || len(is.Actions) != 2 || is.Actions[0].Key != "flatten_namespace" {
					t.Errorf("%s: %+v", d.name, is)
				}
			case dialect.LossToolCallNamespace:
				calls++
			}
		}
		if ns != 1 || calls != 2 {
			t.Errorf("%s: %d namespace issues, %d call issues: %+v", d.name, ns, calls, c.Encoding)
			continue
		}
		fixed, err := c.Apply(dialect.FirstActions(c.Encoding)...)
		if err != nil {
			t.Fatalf("%s: %v", d.name, err)
		}
		if len(fixed.Tools) == 0 {
			// a dialect that takes no tools: the tools removed, as its own check asks
		} else if len(fixed.Tools) != 3 || fixed.Tools[0].Name != "get_customer" || fixed.Tools[1].Name != "note" || fixed.Tools[2].Name != "get_weather" ||
			fixed.Messages[1].Parts[0].ToolCall.Namespace != "" || fixed.Messages[2].Parts[0].ToolResult.Namespace != "" {
			t.Errorf("%s: flattened %+v", d.name, fixed.Tools)
		}
		c2, err := a.Check(dialect.NewSnapshot(fixed), dialect.WithModel(model(t, d.model, d.name)))
		if err != nil {
			t.Fatal(err)
		}
		for _, is := range c2.Encoding {
			if is.Code == dialect.LossNamespace || is.Code == dialect.LossToolCallNamespace {
				t.Errorf("%s: after flattening: %+v", d.name, is)
			}
		}
	}
}

// An answer whose tool call names a namespace: the Responses API writes it, and reads it back; another
// dialect refuses to lose it unless allowed, in a body and in a stream.
func TestNamespaceResponses(t *testing.T) {
	resp := &neutral.Response{ID: "resp_1", Model: "gpt-5.5-2026-04-23", StopReason: neutral.StopToolCall,
		Usage: &neutral.Usage{InputTokens: 10, OutputTokens: 5, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens},
		Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "call_1", Name: "get_customer", Namespace: "crm", Arguments: raw(`{"id":"7"}`)}}}}
	ra := chatAPI(t, "openai.responses")
	unstated := dialect.WithResponseLoss("usage_unstated") // the usage's details, which the fixture states none of
	b, _, err := ra.EncodeResponse(http.Header{}, resp, unstated)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ra.DecodeResponse(http.Header{}, b)
	if err != nil || back.Parts[0].ToolCall == nil || back.Parts[0].ToolCall.Namespace != "crm" {
		t.Fatalf("%v %s", err, b)
	}
	var sb bytes.Buffer
	sw := ra.NewStreamWriter(&sb, describe(t, ra), unstated)
	for _, e := range streamOf(resp) {
		if err := sw.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	if got := accumulated(t, ra, sb.Bytes()); got.Parts[0].ToolCall == nil || got.Parts[0].ToolCall.Namespace != "crm" {
		t.Errorf("stream read back %+v\n%s", got.Parts, sb.Bytes())
	}

	aa := chatAPI(t, "anthropic.messages")
	var ie *dialect.IssueError
	if _, _, err := aa.EncodeResponse(http.Header{}, resp); !errors.As(err, &ie) || ie.Issues[0].Code != dialect.LossToolCallNamespace {
		t.Errorf("a namespace lost unasked: %v", err)
	}
	if _, losses, err := aa.EncodeResponse(http.Header{}, resp, dialect.WithResponseLoss(dialect.LossToolCallNamespace)); err != nil || len(losses) != 1 {
		t.Errorf("allowed: %v %v", losses, err)
	}
	sb.Reset()
	sw = aa.NewStreamWriter(&sb, describe(t, aa))
	var werr error
	for _, e := range streamOf(resp) {
		if werr = sw.Write(e); werr != nil {
			break
		}
	}
	if !errors.As(werr, &ie) || ie.Issues[0].Code != dialect.LossToolCallNamespace {
		t.Errorf("a stream's namespace lost unasked: %v", werr)
	}
	sb.Reset()
	sw = aa.NewStreamWriter(&sb, describe(t, aa), dialect.WithResponseLoss(dialect.LossToolCallNamespace))
	for _, e := range streamOf(resp) {
		if err := sw.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := sw.Close(); err != nil || len(sw.Losses()) != 1 || !strings.Contains(sb.String(), "get_customer") {
		t.Errorf("allowed stream: %v %v", err, sw.Losses())
	}
}

// describe is the descriptor of a streamed answer to a streamed request.
func describe(t *testing.T, a *dialect.Chat) dialect.StreamDescriptor {
	t.Helper()
	d, err := a.DescribeStream(&neutral.Request{Stream: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// httptestRequest is a POST of body to path, as a gateway receives it.
func httptestRequest(t *testing.T, path string, body []byte) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, "http://gateway"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	return r
}

// Flattening composes with a dialect's own issues of other tools, a namespace at a time; a namespace whose
// tool has the name of another tool is not flattened (only its namespace told them apart), and a token
// count's chat request is checked as a chat request is.
func TestNamespaceFlattenEdges(t *testing.T) {
	r := namespaceRequest()
	r.Tools = append(r.Tools, neutral.Tool{Name: "x", Raw: map[string]json.RawMessage{"zzz.other": raw(`{"type":"other"}`)}},
		neutral.Tool{Name: "ns2", Description: "more", Tools: []neutral.Tool{{Name: "lookup_order", Parameters: raw(`{"type":"object"}`)}}})
	for _, name := range []string{"anthropic.messages", "openai.chat_completions", "google.generate_content"} {
		a := chatAPI(t, name)
		c, err := a.Check(dialect.NewSnapshot(r))
		if err != nil {
			t.Fatal(err)
		}
		fixed, err := c.Apply(dialect.FirstActions(c.Encoding)...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var names []string
		for _, tl := range fixed.Tools {
			names = append(names, tl.Name)
		}
		if strings.Join(names, " ") != "get_customer note get_weather lookup_order" {
			t.Errorf("%s: tools %v", name, names)
		}
	}

	clash := namespaceRequest()
	clash.Tools = append(clash.Tools, neutral.Tool{Name: "billing", Description: "b", Tools: []neutral.Tool{{Name: "get_customer", Parameters: raw(`{"type":"object"}`)}}})
	c, err := chatAPI(t, "openai.chat_completions").Check(dialect.NewSnapshot(clash))
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range c.Encoding {
		if is.Code == dialect.LossNamespace && (len(is.Actions) != 1 || is.Actions[0].Key != "remove") {
			t.Errorf("a clashing namespace flattened: %+v", is)
		}
	}

	ct, err := dialect.Lookup[*dialect.TokenCounts]("anthropic.count_tokens")
	if err != nil {
		t.Fatal(err)
	}
	cc, err := ct.Check(dialect.NewSnapshot(&neutral.CountTokensRequest{Model: "claude-opus-4-8", Request: namespaceRequest()}))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, is := range cc.Encoding {
		got[is.Code+" "+is.Path] = true
	}
	if !got[dialect.LossNamespace+" request.tools[0]"] || !got[dialect.LossToolCallNamespace+" request.messages[1].parts[0].tool_call.namespace"] {
		t.Errorf("a count's namespaces: %v", got)
	}
}

// A stream whose tool call names its namespace only in the event that ends it (an item a Responses stream
// never announced) loses it once, not unsaid.
func TestNamespaceStreamEnd(t *testing.T) {
	resp := &neutral.Response{ID: "resp_1", Model: "m", StopReason: neutral.StopToolCall,
		Usage: &neutral.Usage{InputTokens: 10, OutputTokens: 5, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens},
		Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "call_1", Name: "get_customer", Namespace: "crm", Arguments: raw(`{"id":"7"}`)}}}}
	es := streamOf(resp)
	for i := range es {
		if es[i].Type == neutral.EventPartStart && es[i].Part != nil && es[i].Part.ToolCall != nil {
			p := *es[i].Part
			tc := *p.ToolCall
			tc.Namespace = ""
			p.ToolCall = &tc
			es[i].Part = &p
		}
	}
	a := chatAPI(t, "openai.chat_completions")
	var b bytes.Buffer
	sw := a.NewStreamWriter(&b, describe(t, a))
	var werr error
	for _, e := range es {
		if werr = sw.Write(e); werr != nil {
			break
		}
	}
	var ie *dialect.IssueError
	if !errors.As(werr, &ie) || ie.Issues[0].Code != dialect.LossToolCallNamespace {
		t.Errorf("a namespace at the part's end lost unasked: %v", werr)
	}
}

// A namespace's own settings beyond its name, description and tools have no place in the Responses API.
func TestNamespaceResponsesFields(t *testing.T) {
	r := namespaceRequest()
	r.Tools[0].Cache = &neutral.Cache{TTL: "5m"}
	r.Tools[0].Parameters = raw(`{"type":"object"}`)
	c, err := chatAPI(t, "openai.responses").Check(dialect.NewSnapshot(r))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, is := range c.Encoding {
		got[is.Path] = true
	}
	if !got["tools[0].cache"] || !got["tools[0].parameters"] {
		t.Errorf("issues %+v", c.Encoding)
	}
}

// A namespace's place is its own issue's: what a dialect or a model says of the namespace read as a tool
// (a model that takes no function tools) is said again of its tools once flattened; the flattening says
// what of the namespace it loses; a tool choice that names a namespace names no tool, on any dialect.
func TestNamespacePlace(t *testing.T) {
	r := namespaceRequest()
	r.Messages = r.Messages[:1]
	a := chatAPI(t, "google.generate_content")
	m := model(t, "gemini-2.5-flash-image", "google.generate_content")
	c, err := a.Check(dialect.NewSnapshot(r), dialect.WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range c.Issues() {
		if strings.HasPrefix(is.Path, "tools[0]") && is.Code != dialect.LossNamespace {
			t.Errorf("an issue of the namespace read as a tool: %+v", is)
		}
	}
	fixed, err := c.Apply(dialect.FirstActions(c.Encoding)...)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := a.Check(dialect.NewSnapshot(fixed), dialect.WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	unsupported := 0
	for _, is := range c2.Compatibility {
		if strings.HasPrefix(is.Path, "tools[") {
			unsupported++
		}
	}
	if unsupported == 0 {
		t.Errorf("the flattened tools unchecked: %+v", c2.Issues())
	}

	r = namespaceRequest()
	r.Tools[0].Cache = &neutral.Cache{TTL: "5m"}
	r.ToolChoice = &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: "crm"}
	for _, name := range []string{"anthropic.messages", "openai.chat_completions", "openai.responses"} {
		c, err := chatAPI(t, name).Check(dialect.NewSnapshot(r))
		if err != nil {
			t.Fatal(err)
		}
		choice, cache := false, name == "openai.responses"
		for _, is := range c.Encoding {
			choice = choice || is.Path == "tool_choice"
			cache = cache || is.Code == dialect.LossNamespace && strings.Contains(is.Message, "cache")
		}
		if !choice || !cache {
			t.Errorf("%s: tool choice %v, cache %v: %+v", name, choice, cache, c.Encoding)
		}
	}
}

// The flattening names what of the namespace it loses; removing a namespace removes a tool choice that
// names one of its tools.
func TestNamespaceLostAndChoice(t *testing.T) {
	r := namespaceRequest()
	s := true
	r.Tools[0].Strict = &s
	c, err := chatAPI(t, "openai.chat_completions").Check(dialect.NewSnapshot(r))
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range c.Encoding {
		if is.Code == dialect.LossNamespace && is.Path == "tools[0]" && (!strings.Contains(is.Message, "strict") || strings.Contains(is.Message, "cache")) {
			t.Errorf("message %q", is.Message)
		}
	}
	r = namespaceRequest()
	r.Tools = append(r.Tools, neutral.Tool{Name: "get_customer", Parameters: raw(`{"type":"object"}`)})
	r.ToolChoice = &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: "note"}
	c, err = chatAPI(t, "openai.chat_completions").Check(dialect.NewSnapshot(r))
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := c.Apply(dialect.FirstActions(c.Encoding)...)
	if err != nil {
		t.Fatal(err)
	}
	if fixed.ToolChoice != nil {
		t.Errorf("a tool choice of a removed namespace's tool kept: %+v", fixed.ToolChoice)
	}
}
