package chat

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

func png(b string) *neutral.Media { return &neutral.Media{MIMEType: "image/png", Data: []byte(b)} }

func text(s string) neutral.Part { return neutral.Part{Type: neutral.PartText, Text: s} }

func image(b string) neutral.Part { return neutral.Part{Type: neutral.PartImage, Media: png(b)} }

func result(id, name string, content ...neutral.Part) neutral.Message {
	return neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult,
		ToolResult: &neutral.ToolResult{CallID: id, Name: name, Content: content}}}}
}

func call(id, name string) neutral.Part {
	return neutral.Part{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(`{}`)}}
}

// screenshots is a conversation of two turns of parallel screenshot calls whose results hold images.
func screenshots() *neutral.Request {
	return &neutral.Request{Model: "m", Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{text("Compare the pages.")}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("a", "screenshot"), call("b", "screenshot")}},
		result("a", "screenshot", text("Page A loaded."), text("Screenshot of A:"), image("A")),
		result("b", "screenshot", image("B"), text("done")),
		{Role: neutral.RoleUser, Parts: []neutral.Part{text("And now?")}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("c", "screenshot")}},
		result("c", "screenshot", text("C"), image("C1"), text("second"), image("C2")),
	}}
}

func TestToolResultMediaMove(t *testing.T) {
	c := codec{}
	req := screenshots()
	orig, _ := wire.Clone(req)
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(req, wire.EncodeOptions{}, d)
	var turns []wire.Issue
	for _, is := range d.Issues {
		if is.Code == "tool_result_media" {
			turns = append(turns, is)
		} else if strings.Contains(is.Path, "tool_result") {
			t.Errorf("another issue in a tool result: %s %s", is.Path, is.Code)
		}
	}
	if len(turns) != 2 || turns[0].Path != "messages[2].parts[0].tool_result.content[2]" || turns[1].Path != "messages[6].parts[0].tool_result.content[1]" {
		t.Fatalf("issues %v", turns)
	}
	for _, is := range turns {
		if is.Kind != wire.Unrepresentable || is.Scope != wire.ScopeDialect || len(is.Actions) != 2 ||
			is.Actions[0].Key != "move_to_user" || is.Actions[0].Impact != wire.ImpactChangesRepresentation || is.Actions[1].Key != "remove" {
			t.Errorf("issue %+v", is)
		}
	}
	a, b := turns[0].Actions[0], turns[1].Actions[0]
	ab, err := wire.ApplyEdits(req, append(append([]wire.Edit(nil), a.Edits...), b.Edits...))
	if err != nil {
		t.Fatal(err)
	}
	ba, err := wire.ApplyEdits(req, append(append([]wire.Edit(nil), b.Edits...), a.Edits...))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ab, ba) {
		t.Error("the order of the actions changes the request")
	}
	if !reflect.DeepEqual(req, orig) {
		t.Error("the request checked changed")
	}
	ms := ab.Messages
	if len(ms) != 9 {
		t.Fatalf("%d messages", len(ms))
	}
	// the first turn: both results, then one user message with each image and its caption
	if got := ms[2].Parts[0].ToolResult.Content; got != nil {
		t.Errorf("result a %+v", got)
	}
	if got := ms[3].Parts[0].ToolResult.Content; len(got) != 1 || got[0].Text != "done" {
		t.Errorf("result b %+v", got)
	}
	want := []string{"From tool result 1 of this turn:", "Page A loaded.", "Screenshot of A:", "image:A", "From tool result 2 of this turn:", "image:B"}
	if got := summary(ms[4]); ms[4].Role != neutral.RoleUser || !reflect.DeepEqual(got, want) {
		t.Errorf("moved %v", got)
	}
	if summary(ms[5])[0] != "And now?" {
		t.Errorf("message 5 %v", summary(ms[5]))
	}
	// the second turn, appended: the result keeps nothing
	if got := ms[7].Parts[0].ToolResult.Content; got != nil {
		t.Errorf("result c %+v", got)
	}
	want = []string{"From tool result 1 of this turn:", "C", "image:C1", "second", "image:C2"}
	if got := summary(ms[8]); !reflect.DeepEqual(got, want) {
		t.Errorf("moved %v", got)
	}

	// the remove alternative of one turn with the move of the other, in either order
	rm := turns[0].Actions[1]
	x, err := wire.ApplyEdits(req, append(append([]wire.Edit(nil), rm.Edits...), b.Edits...))
	if err != nil {
		t.Fatal(err)
	}
	y, _ := wire.ApplyEdits(req, append(append([]wire.Edit(nil), b.Edits...), rm.Edits...))
	if !reflect.DeepEqual(x, y) || len(x.Messages) != 8 || len(x.Messages[2].Parts[0].ToolResult.Content) != 2 || x.Messages[6].Parts[0].ToolResult.Content != nil || x.Messages[7].Role != neutral.RoleUser {
		t.Errorf("remove + move %+v", x.Messages)
	}

	w, _ := dialecttest.Encode(t, c, req, wire.EncodeOptions{})
	var body struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(w.Body.Flat(), &body); err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range body.Messages {
		roles = append(roles, m.Role)
	}
	if strings.Join(roles, ",") != "user,assistant,tool,tool,user,user,assistant,tool,user" {
		t.Errorf("roles %v", roles)
	}
	if string(body.Messages[2].Content) != `""` || string(body.Messages[3].Content) != `"done"` || string(body.Messages[7].Content) != `""` || !bytes.Contains(body.Messages[4].Content, []byte(`"image_url"`)) ||
		!bytes.Contains(body.Messages[4].Content, []byte(`Screenshot of A:`)) {
		t.Errorf("body %s", w.Body.Flat())
	}
	if !reflect.DeepEqual(req, orig) {
		t.Error("the request changed")
	}
	// the encoder moves nothing itself
	if _, err := c.EncodeRequest(req, wire.EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(req, orig) {
		t.Error("encoding changed the request")
	}
}

// summary is a message's parts as words: their text, or image:<data>.
func summary(m neutral.Message) []string {
	var out []string
	for _, p := range m.Parts {
		if p.Type == neutral.PartImage {
			out = append(out, "image:"+string(p.Media.Data))
		} else {
			out = append(out, p.Text)
		}
	}
	return out
}

// Giving calls ids and moving their results' media are actions of one check that go together, in any
// order: the moved media name their result by its place, never by the id the other action gives.
func TestToolResultMediaWithToolIDs(t *testing.T) {
	req := &neutral.Request{Model: "m", Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Look."}}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "screenshot", Arguments: json.RawMessage(`{}`)}}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{
			Content: []neutral.Part{{Type: neutral.PartText, Text: "The page:"}, {Type: neutral.PartImage, Media: &neutral.Media{URL: "https://example.com/a.png"}}}}}}},
	}}
	d := &wire.Diagnosis{Check: true}
	codecT(t).CheckRequest(req, wire.EncodeOptions{}, d)
	var pair, move wire.Action
	for _, is := range d.Issues {
		switch is.Code {
		case "tool_call_id_required":
			pair = is.Actions[0]
		case "tool_result_media":
			move = is.Actions[0]
		}
	}
	if pair.Key == "" || move.Key == "" {
		t.Fatalf("issues %v", d.Issues)
	}
	x, err := wire.ApplyEdits(req, wire.EditsOf([]wire.Action{pair, move}))
	if err != nil {
		t.Fatal(err)
	}
	y, err := wire.ApplyEdits(req, wire.EditsOf([]wire.Action{move, pair}))
	if err != nil || !reflect.DeepEqual(x, y) {
		t.Fatalf("order: %v", err)
	}
	id := x.Messages[1].Parts[0].ToolCall.ID
	moved := x.Messages[3]
	if id == "" || x.Messages[2].Parts[0].ToolResult.CallID != id || moved.Parts[0].Text != "From tool result 1 of this turn:" {
		t.Errorf("fixed: %+v", x.Messages)
	}
	for _, p := range moved.Parts {
		if strings.Contains(p.Text, id) {
			t.Errorf("the moved media name the call's id: %q", p.Text)
		}
	}
}
