package generatecontent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

func screenshotResult(id string, content ...neutral.Part) neutral.Message {
	return neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult,
		ToolResult: &neutral.ToolResult{CallID: id, Name: "screenshot", Content: content}}}}
}

// screenshots is a turn of two parallel screenshot calls whose results hold images, then a question.
func screenshots(model string) *neutral.Request {
	txt := func(s string) neutral.Part { return neutral.Part{Type: neutral.PartText, Text: s} }
	img := func(b string) neutral.Part {
		return neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte(b)}}
	}
	call := func(id string) neutral.Part {
		return neutral.Part{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: id, Name: "screenshot", Arguments: json.RawMessage(`{}`)}}
	}
	return &neutral.Request{Model: model, Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{txt("Compare the pages.")}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{call("a"), call("b")}},
		screenshotResult("a", txt("Screenshot of A:"), img("A")),
		screenshotResult("b", img("B1"), txt(`{"ok":true}`), img("B2")),
		{Role: neutral.RoleUser, Parts: []neutral.Part{txt("Which is better?")}},
	}}
}

// contents decodes a body's contents as role: part kinds (text:<text>, image, fr:<name>[+parts]).
func contents(t *testing.T, body []byte) []string {
	t.Helper()
	var b struct {
		Contents []struct {
			Role  string `json:"role"`
			Parts []struct {
				Text             *string `json:"text"`
				InlineData       any     `json:"inlineData"`
				FunctionResponse *struct {
					ID    string `json:"id"`
					Parts []any  `json:"parts"`
				} `json:"functionResponse"`
			} `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range b.Contents {
		var ps []string
		for _, p := range c.Parts {
			switch {
			case p.Text != nil:
				ps = append(ps, "text:"+*p.Text)
			case p.InlineData != nil:
				ps = append(ps, "image")
			case p.FunctionResponse != nil:
				s := "fr:" + p.FunctionResponse.ID
				if n := len(p.FunctionResponse.Parts); n > 0 {
					s += "+" + strings.Repeat("i", n)
				}
				ps = append(ps, s)
			default:
				ps = append(ps, "other")
			}
		}
		out = append(out, c.Role+": "+strings.Join(ps, ", "))
	}
	return out
}

func TestToolResultMediaLegacy(t *testing.T) {
	c := codec{}
	req := screenshots("gemini-2.5-flash")
	orig, _ := wire.Clone(req)
	opt := wire.EncodeOptions{Model: view(t, "gemini-2.5-flash")}
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(req, opt, d)
	var is wire.Issue
	n := 0
	for _, x := range d.Issues {
		if x.Code == "tool_result_media" {
			is, n = x, n+1
		}
	}
	if n != 1 || is.Kind != wire.Undecided || is.Scope != wire.ScopeModel || is.Path != "messages[2].parts[0].tool_result.content[1]" ||
		is.Source.Fact != "tools.result_images" || len(is.Actions) != 2 || is.Actions[0].Key != "move_to_user" || is.Actions[1].Key != "remove" {
		t.Fatalf("issue %+v (%d)", is, n)
	}
	if !reflect.DeepEqual(req, orig) {
		t.Error("the request checked changed")
	}
	// the encoder writes what it is given: media in the function responses
	w, err := c.EncodeRequest(req, opt)
	if err != nil {
		t.Fatal(err)
	}
	if got := contents(t, w.Body.Flat()); got[2] != "user: fr:a+i, fr:b+ii" || got[3] != "user: text:Which is better?" {
		t.Errorf("as given %q", got)
	}
	// the move: both function responses, then the images with their captions in a content of their own,
	// then the question
	w, _ = dialecttest.Encode(t, c, req, opt)
	want := []string{
		"user: text:Compare the pages.",
		"model: other, other",
		"user: fr:a, fr:b",
		"user: text:From tool result 1 of this turn:, text:Screenshot of A:, image, text:From tool result 2 of this turn:, image, text:{\"ok\":true}, image",
		"user: text:Which is better?",
	}
	if got := contents(t, w.Body.Flat()); !reflect.DeepEqual(got, want) {
		t.Errorf("moved\n%q\nwant\n%q", got, want)
	}
	if !reflect.DeepEqual(req, orig) {
		t.Error("the request changed")
	}
}

func TestToolResultMediaNative(t *testing.T) {
	c := codec{}
	req := screenshots("gemini-3.6-flash")
	opt := wire.EncodeOptions{Model: view(t, "gemini-3.6-flash")}
	w, d := dialecttest.Encode(t, c, req, opt)
	if dialecttest.Has(d, "messages", "tool_result_media") {
		t.Errorf("issues %s", issueText(d))
	}
	if got := contents(t, w.Body.Flat()); got[2] != "user: fr:a+i, fr:b+ii" || got[3] != "user: text:Which is better?" {
		t.Errorf("native %q", got)
	}
}

func TestToolResultMediaUnsupported(t *testing.T) {
	c := codec{}
	m := *view(t, "gemini-3.6-flash")
	tools := *m.Tools
	no := false
	tools.ResultImages = &no
	m.Tools = &tools
	req := screenshots("gemini-3.6-flash")
	// two turns: the second's result holds an audio clip the model's facts leave as taken
	req.Messages = append(req.Messages,
		neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "c", Name: "screenshot", Arguments: json.RawMessage(`{}`)}}}},
		screenshotResult("c", neutral.Part{Type: neutral.PartText, Text: "C"}, neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: []byte("C")}},
			neutral.Part{Type: neutral.PartAudio, Media: &neutral.Media{MIMEType: "audio/wav", Data: []byte("W")}}))
	orig, _ := wire.Clone(req)
	opt := wire.EncodeOptions{Model: &m}
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(req, opt, d)
	var turns []wire.Issue
	for _, x := range d.Issues {
		if x.Code == "tool_result_media" {
			turns = append(turns, x)
		}
	}
	if len(turns) != 2 || turns[0].Kind != wire.Unsupported || turns[0].Source.Fact != "tools.result_images" ||
		turns[1].Path != "messages[6].parts[0].tool_result.content[1]" {
		t.Fatalf("issues %+v", turns)
	}
	// the audio clip stays: the model takes media other than images
	moved := turns[1].Actions[0]
	var msg neutral.Message
	if err := json.Unmarshal(moved.Edits[len(moved.Edits)-1].After, &msg); err != nil || len(msg.Parts) != 3 || msg.Parts[2].Type != neutral.PartImage {
		t.Errorf("moved %+v %v", msg, err)
	}
	// the turns' actions in either order make one request
	a, b := turns[0].Actions[0].Edits, turns[1].Actions[0].Edits
	ab, err := wire.ApplyEdits(req, append(append([]wire.Edit(nil), a...), b...))
	if err != nil {
		t.Fatal(err)
	}
	ba, err := wire.ApplyEdits(req, append(append([]wire.Edit(nil), b...), a...))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ab, ba) || len(ab.Messages) != 9 || ab.Messages[4].Role != neutral.RoleUser || ab.Messages[8].Role != neutral.RoleUser {
		t.Errorf("applied %+v", ab.Messages)
	}
	if got := ab.Messages[7].Parts[0].ToolResult.Content; len(got) != 1 || got[0].Type != neutral.PartAudio {
		t.Errorf("result c %+v", got)
	}
	// the same action twice is made once
	twice, err := wire.ApplyEdits(req, append(append([]wire.Edit(nil), a...), a...))
	if err != nil || len(twice.Messages) != 8 {
		t.Errorf("twice %v %d", err, len(twice.Messages))
	}
	if !reflect.DeepEqual(req, orig) {
		t.Error("the request changed")
	}
}

// Naming tool results after their calls and moving their media are actions of one check that go
// together, in any order: the moved media name their result by its place, never by a name or an id
// another action sets.
func TestToolResultMediaWithToolIDs(t *testing.T) {
	c := codec{}
	img := func(u string) neutral.Part {
		return neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{URL: u, MIMEType: "image/png"}}
	}
	req := &neutral.Request{Model: "gemini-2.5-flash", Messages: []neutral.Message{
		{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "Look."}}},
		{Role: neutral.RoleAssistant, Parts: []neutral.Part{{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{Name: "screenshot", Arguments: json.RawMessage(`{}`)}}}},
		{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{
			Content: []neutral.Part{{Type: neutral.PartText, Text: "The page:"}, img("https://example.com/a.png")}}}}},
	}}
	opt := wire.EncodeOptions{Model: view(t, "gemini-2.5-flash")}
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(req, opt, d)
	var pair, move wire.Action
	for _, is := range d.Issues {
		switch {
		case is.Code == "tool_result_name_required":
			pair = is.Actions[0]
		case is.Code == "tool_result_media":
			move = is.Actions[0]
		}
	}
	if pair.Key == "" || move.Key == "" {
		t.Fatalf("issues %s", issueText(d))
	}
	x, err := wire.ApplyEdits(req, wire.EditsOf([]wire.Action{pair, move}))
	if err != nil {
		t.Fatal(err)
	}
	y, err := wire.ApplyEdits(req, wire.EditsOf([]wire.Action{move, pair}))
	if err != nil || !reflect.DeepEqual(x, y) {
		t.Fatalf("order: %v", err)
	}
	moved := x.Messages[3]
	if x.Messages[2].Parts[0].ToolResult.Name != "screenshot" || moved.Role != neutral.RoleUser ||
		moved.Parts[0].Text != "From tool result 1 of this turn:" || moved.Parts[1].Text != "The page:" || moved.Parts[2].Type != neutral.PartImage {
		t.Errorf("fixed: %+v", x.Messages)
	}
	for _, p := range moved.Parts {
		if strings.Contains(p.Text, "screenshot") {
			t.Errorf("the moved media name the call: %q", p.Text)
		}
	}
	if w, err := c.EncodeRequest(x, opt); err != nil || len(contents(t, w.Body.Flat())) != 4 {
		t.Errorf("encoded: %v", err)
	}
}
