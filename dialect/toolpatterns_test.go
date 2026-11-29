package dialect_test

import (
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// The Messages API holds tool call ids to ^[a-zA-Z0-9_-]+$ and tool names to ^[a-zA-Z0-9_-]{1,128}$: ids
// another API made (with dots, colons) are conformed by one action, every reference alike; a name is
// reported with no action.
func TestToolPatterns(t *testing.T) {
	call := func(id string) neutral.Part {
		return neutral.Part{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: id, Name: "f", Arguments: []byte(`{}`)}}
	}
	result := func(id string) neutral.Part {
		return neutral.Part{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: id, Name: "f"}}
	}
	max := 100
	r := &neutral.Request{Model: "m", MaxOutputTokens: &max, Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("functions.f:0"), call("functions_f_0"), call("a.b")}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{result("functions.f:0"), result("functions_f_0"), result("a.b")}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("functions.f:0")}},
	}, Tools: []neutral.Tool{{Name: "f", Parameters: []byte(`{"type":"object"}`)}, {Name: "ns.tool", Parameters: []byte(`{"type":"object"}`)}}}
	for _, name := range []string{"anthropic.messages", "bedrock.anthropic_messages"} {
		api := lookupChat(t, name)
		c, err := api.Check(dialect.NewSnapshot(r))
		if err != nil {
			t.Fatal(err)
		}
		var conform dialect.Action
		named := false
		for _, is := range c.Issues() {
			switch is.Code {
			case "tool_call_id_invalid":
				if is.Path != "messages[1].parts[0].tool_call.id" || len(is.Actions) != 1 {
					t.Errorf("%s: %+v", name, is)
				}
				conform = is.Actions[0]
			case "tool_name_invalid":
				named = is.Path == "tools[1].name" && len(is.Actions) == 0
			}
		}
		if !named || conform.ID == "" {
			t.Fatalf("%s: %+v", name, c.Issues())
		}
		out, err := c.Apply(conform)
		if err != nil {
			t.Fatal(err)
		}
		calls, results := out.Messages[1].Parts, out.Messages[2].Parts
		// the valid id keeps its own; the one that would clash with it is numbered
		want := []string{"functions_f_0_1", "functions_f_0", "a_b"}
		for i, id := range want {
			if calls[i].ToolCall.ID != id || results[i].ToolResult.CallID != id {
				t.Errorf("%s: %d: %s %s, want %s", name, i, calls[i].ToolCall.ID, results[i].ToolResult.CallID, id)
			}
		}
		if out.Messages[3].Parts[0].ToolCall.ID != "functions_f_0_1" {
			t.Errorf("%s: the same id the same everywhere: %s", name, out.Messages[3].Parts[0].ToolCall.ID)
		}
	}
}

// Making ids and conforming them share the ids given: a result without an id paired with a call whose id
// is conformed takes the conformed id in either action, which hold alone and together; a made id and a
// conformed one never clash; a freeform call (removed by another issue) is left as it is, and the
// conforming survives FirstActions.
func TestToolIDsMadeAndConformed(t *testing.T) {
	api := lookupChat(t, "anthropic.messages")
	max := 100
	check := func(ms ...neutral.Message) *dialect.Checked[neutral.Request] {
		t.Helper()
		r := &neutral.Request{Model: "m", MaxOutputTokens: &max, Messages: append([]neutral.Message{
			{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}, ms...),
			Tools: []neutral.Tool{{Name: "f", Parameters: []byte(`{"type":"object"}`)}}}
		c, err := api.Check(dialect.NewSnapshot(r))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	action := func(c *dialect.Checked[neutral.Request], code string) dialect.Action {
		for _, is := range c.Issues() {
			if is.Code == code && len(is.Actions) > 0 {
				return is.Actions[0]
			}
		}
		return dialect.Action{}
	}
	call := func(id string) neutral.Part {
		return neutral.Part{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: id, Name: "f", Arguments: []byte(`{}`)}}
	}
	result := func(id string) neutral.Part {
		return neutral.Part{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{CallID: id, Name: "f"}}
	}

	c := check(neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("fc.1")}},
		neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{result("")}})
	pair, fix := action(c, "tool_call_id_required"), action(c, "tool_call_id_invalid")
	if pair.ID == "" || fix.ID == "" {
		t.Fatalf("%+v", c.Issues())
	}
	for _, as := range [][]dialect.Action{{pair}, {fix}, {pair, fix}} {
		out, err := c.Apply(as...)
		if err != nil {
			t.Fatal(err)
		}
		if id, res := out.Messages[1].Parts[0].ToolCall.ID, out.Messages[2].Parts[0].ToolResult.CallID; id != "fc_1" || res != "fc_1" {
			t.Errorf("%d actions: call %s result %s", len(as), id, res)
		}
	}

	c = check(neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{call(""), call("call:1:0")}})
	out, err := c.Apply(action(c, "tool_call_id_required"), action(c, "tool_call_id_invalid"))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := out.Messages[1].Parts[0].ToolCall.ID, out.Messages[1].Parts[1].ToolCall.ID; a == b || a != "call_1_0" {
		t.Errorf("made %s, conformed %s", a, b)
	}

	free := call("free.1")
	free.ToolCall.Freeform = true
	c = check(neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{free, call("x.y")}},
		neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{result("free.1"), result("x.y")}})
	fix = action(c, "tool_call_id_invalid")
	if len(fix.Edits) != 2 {
		t.Fatalf("freeform ids conformed: %+v", fix)
	}
	kept := false
	for _, a := range dialect.FirstActions(c.Issues()) {
		kept = kept || a.ID == fix.ID
	}
	if !kept {
		t.Error("FirstActions dropped the conforming")
	}
	// a freeform call without an id gets none: its removal leaves the other calls' ids to make
	free = call("")
	free.ToolCall.Freeform = true
	c = check(neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{free, call(""), call("a.b")}},
		neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{result("")}})
	out, err = c.Apply(dialect.FirstActions(c.Issues())...)
	if err != nil {
		t.Fatal(err)
	}
	if ps := out.Messages[1].Parts; len(ps) != 2 || ps[0].ToolCall.ID != "call_1_1" || ps[1].ToolCall.ID != "a_b" ||
		out.Messages[2].Parts[0].ToolResult.CallID != "call_1_1" {
		t.Errorf("first actions: %+v", out.Messages)
	}
	// a clean conversation has no issue
	if c := check(neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("ok_1")}},
		neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{result("ok_1")}}); action(c, "tool_call_id_invalid").ID != "" {
		t.Error("a valid id was reported")
	}
}
