package textgeneration

import (
	"strings"
	"testing"

	_ "github.com/Bowl42/modelwire/dialect/dashscope/multimodalgeneration"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

func text(s string) neutral.Part { return neutral.Part{Type: neutral.PartText, Text: s} }

func reasoning(s string) neutral.Part {
	return neutral.Part{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: s}}
}

// Reasoning in several parts goes joined in reasoning_content: one issue whose action joins the texts in
// the first part and removes the others; the encoding of the fixed request is the joined text.
func TestReasoningJoined(t *testing.T) {
	c := codecT(t)
	req := &neutral.Request{Model: "qwen-plus", Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{text("hi")}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{reasoning("a"), text("x"), reasoning("b"), reasoning("c")}},
		{Role: neutral.RoleUser, Parts: []neutral.Part{text("go on")}},
	}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "messages[1].parts[2]", "reasoning_joined") {
		t.Fatalf("issues %v", d.Issues)
	}
	a := d.Issues[0].Actions[0]
	if a.Impact != wire.ImpactChangesRepresentation || len(a.Edits) != 3 || a.Edits[0].Op != wire.OpSet || string(a.Edits[0].After) != `"abc"` {
		t.Errorf("action %+v", a)
	}
	if !strings.Contains(string(w.Body.Flat()), `"reasoning_content":"abc"`) {
		t.Errorf("body %s", w.Body.Flat())
	}
	if req.Messages[1].Parts[0].Reasoning.Text != "a" || len(req.Messages[1].Parts) != 4 {
		t.Errorf("the request was changed: %+v", req.Messages[1])
	}
}

// A tool's output of several texts goes as one string on the text API: the action joins them.
func TestToolOutputJoined(t *testing.T) {
	c := codecT(t)
	req := &neutral.Request{Model: "qwen-plus", Messages: []neutral.Message{
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "c1", Name: "f"}}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "c1", Name: "f", IsError: true,
			Content: []neutral.Part{text("one "), text("two")}}}}},
	}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if !dialecttest.Has(d, "messages[1].parts[0].tool_result.content", "tool_output_joined") ||
		!dialecttest.Has(d, "messages[1].parts[0].tool_result.is_error", "field_unrepresentable") || len(d.Issues) != 2 {
		t.Fatalf("issues %v", d.Issues)
	}
	if !strings.Contains(string(w.Body.Flat()), `"content":"one two"`) {
		t.Errorf("body %s", w.Body.Flat())
	}
}

// What the text API has no place for: an image part, a document outside a system message, a built-in
// tool other than web search, a freeform tool and its calls and results, a tool message's other parts
// (the action sends it as a user message), a role it does not know (invalid, refused by the encoder too).
func TestUnrepresentable(t *testing.T) {
	c := codecT(t)
	img := neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://x/a.png"}}
	doc := neutral.Part{Type: neutral.PartDocument, Media: &neutral.Media{FileID: "f1"}}
	req := &neutral.Request{Model: "qwen-plus",
		Tools: []neutral.Tool{{Builtin: "computer_use"}, {Name: "patch", Freeform: true}},
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{text("hi"), img, doc}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "p1", Name: "patch", Freeform: true}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "p1", Name: "patch",
				Content: []neutral.Part{text("ok")}}}, text("and")}},
		}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	for _, want := range []struct{ path, code string }{
		{"tools[0]", "builtin_tool_unrepresentable"}, {"tools[1]", "freeform_tool_unrepresentable"},
		{"messages[0].parts[1]", "part_image"}, {"messages[0].parts[2]", "part_document"},
		{"messages[1].parts[0]", "part_freeform_call"}, {"messages[2].parts[0]", "part_freeform_result"},
		{"messages[2].role", "role_unrepresentable"},
	} {
		if !dialecttest.Has(d, want.path, want.code) {
			t.Errorf("no %s at %s: %v", want.code, want.path, d.Issues)
		}
	}
	if len(d.Issues) != 7 {
		t.Errorf("issues %v", d.Issues)
	}
	want := `{"model":"qwen-plus","input":{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":""},
		{"role":"user","content":"and"}]},"parameters":{"result_format":"message"}}`
	if !wire.JSONEqual(w.Body.Flat(), []byte(want)) {
		t.Errorf("body %s", w.Body.Flat())
	}
	bad := &neutral.Request{Model: "qwen-plus", Messages: []neutral.Message{{Role: "narrator", Parts: []neutral.Part{text("x")}}}}
	d = &wire.Diagnosis{}
	c.CheckRequest(bad, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "messages[0].role", "role_unknown") || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := c.EncodeRequest(bad, wire.EncodeOptions{}); err == nil {
		t.Error("an unknown role encoded")
	}
}

// A cache breakpoint with another lifetime than DashScope's: the action removes the lifetime; 5 minutes is
// a note.
func TestCacheLifetime(t *testing.T) {
	c := codecT(t)
	p := text("long")
	p.Cache = &neutral.Cache{TTL: "1h"}
	q := text("more")
	q.Cache = &neutral.Cache{TTL: "5m"}
	req := &neutral.Request{Model: "qwen-plus", System: []neutral.Part{p, q}, Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{text("hi")}}}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "system[0].cache", "cache_ttl_unrepresentable") || len(d.Notes) != 1 || d.Notes[0].Path != "system[1].cache.ttl" {
		t.Fatalf("issues %v notes %v", d.Issues, d.Notes)
	}
	if strings.Count(string(w.Body.Flat()), `"cache_control":{"type":"ephemeral"}`) != 2 {
		t.Errorf("body %s", w.Body.Flat())
	}
}

// What an answer's message cannot carry is reported as lost, by code.
func TestResponseLoss(t *testing.T) {
	c := codecT(t)
	r := &neutral.Response{Parts: []neutral.Part{reasoning("a"), reasoning("b"), text("x"),
		{Type: neutral.PartRefusal, Text: "no"}}, StopReason: neutral.StopEnd}
	diag := &wire.Diagnosis{}
	if _, err := c.EncodeResponse(r, wire.ResponseOptions{Diag: diag}); err != nil {
		t.Fatal(err)
	}
	if !dialecttest.Has(diag, "parts[0].reasoning.text", "reasoning_joined") || !dialecttest.Has(diag, "parts[1]", "reasoning_joined") || !dialecttest.Has(diag, "parts[3]", "part_refusal") || len(diag.Issues) != 3 {
		t.Errorf("lost %v", diag.Issues)
	}
	for _, is := range diag.Issues {
		if len(is.Actions) > 0 {
			t.Errorf("a loss with actions: %+v", is)
		}
	}
}

// A check of a request it finds nothing in allocates nothing.
func TestCheckAllocates(t *testing.T) {
	c := codecT(t)
	img := neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://x/a.png"}}
	req := &neutral.Request{Model: "qwen-plus", System: []neutral.Part{text("be brief")}, Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{text("hi")}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{reasoning("r"), text("x"), {Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "c1", Name: "f"}}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "c1", Name: "f", Content: []neutral.Part{text("ok")}}}}},
	}, Tools: []neutral.Tool{{Name: "f"}, {Builtin: "web_search"}}}
	mm, err := wire.CodecOf[wire.Codec]("dashscope.multimodal_generation")
	if err != nil {
		t.Fatal(err)
	}
	mreq := &neutral.Request{Model: "qwen-vl", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{text("what"), img}}}}
	for _, x := range []struct {
		c wire.Codec
		r *neutral.Request
	}{{c, req}, {mm, mreq}} {
		d := &wire.Diagnosis{}
		if n := testing.AllocsPerRun(50, func() { d.Issues, d.Notes = d.Issues[:0], d.Notes[:0]; x.c.CheckRequest(x.r, wire.EncodeOptions{}, d) }); n != 0 || len(d.Issues) != 0 {
			t.Errorf("%s: %v allocations, issues %v", x.c.Name(), n, d.Issues)
		}
	}
}
