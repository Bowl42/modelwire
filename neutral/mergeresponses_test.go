package neutral

import (
	"encoding/json"
	"testing"
)

// Pieces join in order; every other field takes the last value that is not empty; a piece given twice is
// kept twice; nil pieces are skipped.
func TestMergeResponses(t *testing.T) {
	text := func(s string) Part { return Part{Type: PartText, Text: s} }
	u1, u2 := &Usage{OutputTokens: 1}, &Usage{OutputTokens: 2}
	a := &Response{ID: "m", Model: "x", Parts: []Part{text("a")}, Usage: u1, Origin: "anthropic.messages"}
	b := &Response{ID: "m", Parts: []Part{text("b")}, StopReason: StopToolCall, Usage: u2, StopDetail: "tool_use"}
	c := &Response{ID: "m", Parts: []Part{text("b")}}
	c.Extra.Set("anthropic.messages", "container", json.RawMessage(`{"id":"c"}`))
	got := MergeResponses(a, nil, b, c)
	if len(got.Parts) != 3 || got.Parts[2].Text != "b" || got.Model != "x" || got.StopReason != StopToolCall ||
		got.StopDetail != "tool_use" || got.Usage != u2 || got.Origin != "anthropic.messages" || got.Extra.Of("anthropic.messages") == nil {
		t.Errorf("%+v", got)
	}
	if len(a.Parts) != 1 {
		t.Error("a piece changed")
	}
	if MergeResponses(nil, nil) != nil {
		t.Error("nil pieces")
	}
	if r := MergeResponses(&Response{ID: "m"}); r.Parts == nil {
		t.Error("parts nil")
	}
}
