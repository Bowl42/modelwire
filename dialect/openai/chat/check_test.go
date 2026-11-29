package chat

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

func TestCheckActions(t *testing.T) {
	c := codec{}
	req := &neutral.Request{Model: "m",
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{
				{Type: neutral.PartText, Text: "Read these."},
				{Type: neutral.PartFile, Media: &neutral.Media{MIMEType: "application/pdf", Data: []byte("%PDF"), Title: "T"}},
				{Type: neutral.PartImage}}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartRefusal, Text: "No."}}},
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartRefusal, Text: "Fine."}}},
		},
		Output: &neutral.OutputFormat{Type: "json_schema", Schema: json.RawMessage(`{"type":"object"}`)},
	}
	d := &wire.Diagnosis{}
	c.CheckRequest(req, wire.EncodeOptions{}, d)
	byCode := map[string]wire.Issue{}
	for _, is := range d.Issues {
		byCode[is.Code] = is
	}
	if is := byCode["part_file"]; is.Path != "messages[0].parts[1]" || is.Actions[0].Edits[0].Path != "messages[0].parts[1].type" || is.Actions[0].Edits[0].Op != wire.OpSet {
		t.Errorf("part_file %+v", is)
	}
	if !dialecttest.Has(d, "messages[0].parts[1].media.title", "media_field_unrepresentable") {
		t.Errorf("title: %v", d.Issues)
	}
	if is := byCode["media_missing"]; is.Kind != wire.Invalid || is.Path != "messages[0].parts[2]" {
		t.Errorf("media_missing %+v", is)
	}
	if is := byCode["output_name_required"]; is.Kind != wire.Required || is.Scope != wire.ScopeDialect || string(is.Actions[0].Edits[0].After) != `"response"` {
		t.Errorf("output name %+v", is)
	}
	if is := byCode["part_refusal"]; is.Path != "messages[2].parts[0]" || string(is.Actions[0].Edits[0].After) != `"text"` {
		t.Errorf("refusal %+v", is)
	}
	if dialecttest.Has(d, "messages[1]", "") {
		t.Errorf("an assistant refusal has a field: %v", d.Issues)
	}
	// the encoder refuses media it cannot read
	if _, err := c.EncodeRequest(req, wire.EncodeOptions{}); err == nil {
		t.Error("an image without media was encoded")
	}
	w, _ := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	if !bytes.Contains(w.Body.Flat(), []byte(`"name":"response"`)) || !bytes.Contains(w.Body.Flat(), []byte(`"file_data":"data:application/pdf;base64,`)) ||
		!bytes.Contains(w.Body.Flat(), []byte(`"content":"Fine."`)) {
		t.Errorf("body %s", w.Body.Flat())
	}
	if req.Messages[0].Parts[1].Type != neutral.PartFile || req.Output.Name != "" {
		t.Error("the request changed")
	}
}

// joined reasoning: one issue whose action gives the first part the text of all
func TestCheckJoinedReasoning(t *testing.T) {
	req := &neutral.Request{Model: "m", Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{
			{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: "One. "}},
			{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: "Two. ", Summary: true}},
			{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: "Three."}},
			{Type: neutral.PartText, Text: "Hello."}}}}}
	opt := wire.EncodeOptions{Model: replayModel(t, "reasoning_content")}
	w, d := dialecttest.Encode(t, codec{}, req, opt)
	if !dialecttest.Has(d, "messages[1].parts[1]", "reasoning_joined") || !bytes.Contains(w.Body.Flat(), []byte(`"reasoning_content":"One. Two. Three."`)) {
		t.Errorf("%s %v", w.Body.Flat(), d.Issues)
	}
	old, err := codec{}.EncodeRequest(req, opt)
	if err != nil || !wire.JSONEqual(old.Body.Flat(), w.Body.Flat()) {
		t.Errorf("the fixed request renders otherwise: %s", old.Body.Flat())
	}
}

// a request the check finds nothing in allocates nothing
func TestCheckAllocs(t *testing.T) {
	temp := 0.5
	req := &neutral.Request{Model: "m", Temperature: &temp,
		System: []neutral.Part{{Type: neutral.PartText, Text: "Be brief."}},
		Messages: []neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"},
				{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://example.com/a.png"}}}},
			{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "c", Name: "f", Arguments: json.RawMessage(`{}`)}}}},
			{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: "c",
				Content: []neutral.Part{{Type: neutral.PartText, Text: "ok"}}}}}}},
		Tools: []neutral.Tool{{Name: "f"}}}
	d := &wire.Diagnosis{}
	if raceEnabled {
		t.Skip("the race detector changes allocation counts")
	}
	if n := testing.AllocsPerRun(10, func() { codec{}.CheckRequest(req, wire.EncodeOptions{}, d) }); n > 0 || len(d.Issues) > 0 {
		t.Errorf("%v allocations, issues %v", n, d.Issues)
	}
}

// A message without content has no place on the wire: an issue whose action removes it, never a silent skip.
func TestCheckEmptyMessage(t *testing.T) {
	r := &neutral.Request{Model: "m", Messages: []neutral.Message{{Role: neutral.RoleSystem},
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}}
	_, d := dialecttest.Encode(t, codecT(t), r, wire.EncodeOptions{})
	if !dialecttest.Has(d, "messages[0]", "message_empty") {
		t.Errorf("issues %v", d.Issues)
	}
}
