package bedrock

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// What Converse has no place for is an issue on its path; the first action makes the request what the
// body can carry (a refusal as text, a system message as the user's), and the request checked never
// changes.
func TestConverseCheck(t *testing.T) {
	c := codec(t, ConverseName)
	seed := int64(3)
	req := &neutral.Request{Model: "m", Seed: &seed, User: "u", Messages: []neutral.Message{
		{Role: neutral.RoleSystem, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Be brief."}}},
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"},
			{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", URL: "https://example.com/a.png"}},
			{Type: neutral.PartDocument, Media: &neutral.Media{MIMEType: "application/pdf", Data: []byte("%PDF"), Filename: "a.pdf"}}}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartRefusal, Text: "no"},
			{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "f", Arguments: json.RawMessage(`{}`)}}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{Name: "f",
			Content: []neutral.Part{{Type: neutral.PartText, Text: "ok", Cache: &neutral.Cache{}}}}}}},
	}, ToolChoice: &neutral.ToolChoice{Mode: neutral.ToolNone}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	want := map[string]string{
		"seed": "field_unrepresentable", "user": "field_unrepresentable", "tool_choice": "tool_choice_unrepresentable",
		"messages[0]": "system_message_unrepresentable", "messages[1].parts[1]": "media_source_unrepresentable",
		"messages[2].parts[0]": "part_refusal", "messages[2].parts[1].tool_call.id": "tool_call_id_required",
		"messages[3].parts[0].tool_result.content[0].cache": "cache_unrepresentable",
		"messages[1].parts[2].media.filename":               "media_field_unrepresentable",
	}
	if len(d.Issues) != len(want) {
		t.Errorf("issues %v", d.Issues)
	}
	for p, code := range want {
		if !dialecttest.Has(d, p, code) {
			t.Errorf("no %s at %s: %v", code, p, d.Issues)
		}
	}
	// the document is named by its file name, which the action makes its title: nothing of it is left out
	for _, x := range []string{`{"role":"user","content":[{"text":"Be brief."}]}`, `{"text":"no"}`, `"name":"a.pdf"`, `"toolUseId":"call_2_1"`} {
		if !bytes.Contains(w.Body.Flat(), []byte(x)) {
			t.Errorf("no %s in %s", x, w.Body.Flat())
		}
	}
	if bytes.Contains(w.Body.Flat(), []byte("toolChoice")) || bytes.Contains(w.Body.Flat(), []byte("example.com")) {
		t.Errorf("body %s", w.Body.Flat())
	}
	if req.Messages[0].Role != neutral.RoleSystem || req.Messages[2].Parts[0].Type != neutral.PartRefusal || req.Messages[2].Parts[1].ToolCall.ID != "" {
		t.Error("the request changed")
	}
	// media without a source is invalid: its action removes it; the encoder refuses it
	bad := &neutral.Request{Model: "m", Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartImage}}}}}
	d = &wire.Diagnosis{}
	c.CheckRequest(bad, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "media_missing" || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := c.EncodeRequest(bad, wire.EncodeOptions{}); err == nil {
		t.Error("an image without media encoded")
	}
}

// A check that finds nothing allocates nothing.
func TestConverseCheckAllocs(t *testing.T) {
	c := codec(t, ConverseName)
	max := 100
	req := &neutral.Request{Model: "m", MaxOutputTokens: &max, Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"},
			{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte("x")}}}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "a", Name: "f"}}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "a",
			Content: []neutral.Part{{Type: neutral.PartText, Text: "ok"}}}}}},
	}}
	d := &wire.Diagnosis{}
	if n := testing.AllocsPerRun(10, func() { c.CheckRequest(req, wire.EncodeOptions{}, d) }); n != 0 || len(d.Issues) != 0 {
		t.Errorf("%v allocations, issues %v", n, d.Issues)
	}
}

// Anthropic Messages bodies on Bedrock: the Messages API's rules, and Bedrock's own: the model id stands
// for where inference runs, and this dialect's Extra holds anthropic_version and anthropic_beta only.
func TestInvokeCheck(t *testing.T) {
	c := codec(t, AnthropicMessagesName)
	max := 100
	req := &neutral.Request{Model: "m", MaxOutputTokens: &max, Messages: hi(), InferenceGeo: "us",
		Extra: neutral.Extra{AnthropicMessagesName: {"anthropic_version": json.RawMessage(`"v"`), "other": json.RawMessage(`1`)}}}
	w, d := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "inference_geo", "field_unrepresentable") ||
		!dialecttest.Has(d, "extra[bedrock.anthropic_messages][other]", "field_unrepresentable") ||
		bytes.Contains(w.Body.Flat(), []byte("inference_geo")) || !bytes.HasPrefix(w.Body.Flat(), []byte(`{"anthropic_version":"v",`)) {
		t.Errorf("%s %v", w.Body.Flat(), d.Issues)
	}
	// max_tokens is the Messages API's requirement: its check says so
	req.MaxOutputTokens = nil
	d = &wire.Diagnosis{}
	c.CheckRequest(req, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "max_output_tokens", "max_tokens_required") {
		t.Errorf("issues %v", d.Issues)
	}
}

// What a Converse response has no block for is a loss, by code.
func TestConverseResponseLoss(t *testing.T) {
	c := codec(t, ConverseName)
	resp := &neutral.Response{Parts: []neutral.Part{{Type: neutral.PartRefusal, Text: "no"},
		{Type: neutral.PartReasoning, Origin: "anthropic.messages", Signature: "s", Reasoning: &neutral.Reasoning{Text: "t"}}},
		StopReason: neutral.StopEnd}
	d := &wire.Diagnosis{}
	if _, err := c.EncodeResponse(resp, wire.ResponseOptions{Diag: d}); err != nil {
		t.Fatal(err)
	}
	if !dialecttest.Has(d, "parts[0]", "part_refusal") || !dialecttest.Has(d, "parts[1]", "part_reasoning") || !dialecttest.Has(d, "parts[1].signature", "signature") {
		t.Errorf("losses %v", d.Issues)
	}
	for _, is := range d.Issues {
		if len(is.Actions) > 0 {
			t.Errorf("a loss with actions: %v", is)
		}
	}
}
