package wire

import (
	"encoding/json"

	"testing"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

func call(id, name string) neutral.Part {
	return neutral.Part{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: id, Name: name}}
}

func result(id, name string) neutral.Part {
	return neutral.Part{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: id, Name: name}}
}

// pair makes the action of ToolIDs' issue.
func pair(t *testing.T, r *neutral.Request) *neutral.Request {
	t.Helper()
	d := &Diagnosis{}
	ToolIDs(r, d, ToolIDRules{Names: true})
	if len(d.Issues) != 1 {
		t.Fatalf("issues %+v", d.Issues)
	}
	out, err := ApplyEdits(r, d.Issues[0].Actions[0].Edits)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPairToolIDsNoCollision(t *testing.T) {
	r := &neutral.Request{Messages: []neutral.Message{
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("call_1_0", "a")}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("", "b")}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{result("call_1_0", ""), result("", "b")}},
	}}
	r = pair(t, r)
	b := r.Messages[1].Parts[0].ToolCall.ID
	if b == "call_1_0" || b == "" {
		t.Fatalf("generated id %q collides", b)
	}
	res := r.Messages[2].Parts
	if res[0].ToolResult.Name != "a" || res[1].ToolResult.CallID != b {
		t.Fatalf("results paired wrong: %+v %+v", res[0].ToolResult, res[1].ToolResult)
	}
}

func TestPairToolIDsOrphanResult(t *testing.T) {
	r := &neutral.Request{Messages: []neutral.Message{
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("", "a")}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{result("call_0_0", "")}},
	}}
	r = pair(t, r)
	if r.Messages[0].Parts[0].ToolCall.ID == "call_0_0" || r.Messages[1].Parts[0].ToolResult.Name != "" {
		t.Fatal("an orphan result was paired with a generated id")
	}
}

func TestForeignFile(t *testing.T) {
	p := neutral.Part{Type: neutral.PartImage, Origin: "openai.responses", Media: &neutral.Media{FileID: "file_1"}}
	if !ForeignFile(p, "anthropic.messages") || ForeignFile(p, "openai.chat_completions") {
		t.Fatal("file ids are scoped to the publisher")
	}
	p.Origin = ""
	if ForeignFile(p, "anthropic.messages") {
		t.Fatal("a caller's file id is the caller's business")
	}
}

func TestPrivateKeysNeverMerged(t *testing.T) {
	var b wirejson.Builder
	b.Merge(map[string]json.RawMessage{"@x": json.RawMessage("1"), "$y": json.RawMessage("2"), "z": json.RawMessage("3")})
	if string(b.Bytes()) != `{"z":3}` {
		t.Fatalf("%s", b.Bytes())
	}
}
