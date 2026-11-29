package wire

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

func applyFixture() *neutral.Request {
	temp := 0.5
	return &neutral.Request{Model: "m", Temperature: &temp,
		Tools: []neutral.Tool{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}},
		Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: "x"},
			{Type: neutral.PartImage, Media: &neutral.Media{URL: "u", Detail: "high"}}}}},
		Extra: neutral.Extra{"b.x": {"k": json.RawMessage(`1`), "j": json.RawMessage(`2`)}}}
}

func set(path string, v any) Edit {
	raw, _ := json.Marshal(v)
	return Edit{Path: path, Op: OpSet, After: raw}
}

func remove(path string) Edit { return Edit{Path: path, Op: OpRemove} }

func TestApplyEdits(t *testing.T) {
	r := applyFixture()
	before, _ := json.Marshal(r)
	edits := []Edit{remove("tools[2]"), set("tools[3].name", "e"), remove("temperature"), remove("messages[0].parts[1].media.detail"),
		remove("extra[b.x][k]"), set("thinking.level", "high")}
	out, err := ApplyEdits(r, edits)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range out.Tools {
		names = append(names, tl.Name)
	}
	if strings.Join(names, " ") != "a b e" || out.Temperature != nil || out.Messages[0].Parts[1].Media.Detail != "" ||
		out.Extra["b.x"]["k"] != nil || out.Extra["b.x"]["j"] == nil || out.Thinking == nil || out.Thinking.Level != "high" {
		t.Errorf("applied: %+v", out)
	}
	if after, _ := json.Marshal(r); string(after) != string(before) {
		t.Errorf("the request changed:\n%s\n%s", before, after)
	}
	if r.Messages[0].Parts[1].Media == out.Messages[0].Parts[1].Media || &r.Messages[0].Parts[0] == &out.Messages[0].Parts[0] {
		t.Error("what an edit passes through is copied")
	}
	// order does not matter: every path is the request's as given
	rev := append([]Edit(nil), edits...)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	out2, err := ApplyEdits(r, rev)
	if err != nil || !reflect.DeepEqual(out, out2) {
		t.Errorf("reversed: %v\n%+v\n%+v", err, out, out2)
	}
}

func TestApplyEditsConflicts(t *testing.T) {
	r := applyFixture()
	for name, edits := range map[string][]Edit{
		"two values":            {set("temperature", 0.1), set("temperature", 0.2)},
		"set and remove":        {set("temperature", 0.1), remove("temperature")},
		"inside a removal":      {remove("tools[1]"), set("tools[1].name", "z")},
		"removal of the holder": {set("messages[0].parts[1].media.detail", "low"), remove("messages[0].parts[1]")},
		"no such element":       {remove("tools[9]")},
		"no such member":        {remove("nothing")},
		"inside nothing":        {remove("thinking.level")},
	} {
		if _, err := ApplyEdits(r, edits); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// the same edit twice is made once
	out, err := ApplyEdits(r, []Edit{remove("tools[0]"), remove("tools[0]"), set("temperature", 0.1), set("temperature", 0.1)})
	if err != nil || len(out.Tools) != 3 || *out.Temperature != 0.1 {
		t.Errorf("duplicates: %v %+v", err, out)
	}
	// a list left empty is no list, a map left empty no map
	out, err = ApplyEdits(r, []Edit{remove("tools[0]"), remove("tools[1]"), remove("tools[2]"), remove("tools[3]"), remove("extra[b.x]")})
	if err != nil || out.Tools != nil || out.Extra != nil {
		t.Errorf("emptied: %v %+v %+v", err, out.Tools, out.Extra)
	}
}

func TestFirstChoice(t *testing.T) {
	part := Issue{Code: "a", Path: "messages[0].parts[1]", Actions: []Action{Remove(ImpactRemovesInput, "messages[0].parts[1]")}}
	detail := Issue{Code: "b", Path: "messages[0].parts[1].media.detail", Actions: []Action{Remove(ImpactRemovesMetadata, "messages[0].parts[1].media.detail")}}
	none := Issue{Code: "c", Path: "model"}
	for _, order := range [][]Issue{{part, detail, none}, {detail, part, none}} {
		got := FirstChoice(order)
		if len(got) != 1 || got[0].Edits[0].Path != "messages[0].parts[1]" {
			t.Errorf("%v: %+v", order, got)
		}
	}
}

// An insert goes before the element its path names in the request as checked, whatever else is removed
// or inserted: positions are the original's.
func TestApplyInsert(t *testing.T) {
	r := applyFixture()
	msg := func(text string) Edit {
		raw, _ := json.Marshal(neutral.Message{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: text}}})
		return Edit{Path: "messages[1]", Op: OpInsert, After: raw}
	}
	appendTool := Edit{Path: "tools[4]", Op: OpInsert, After: json.RawMessage(`{"name":"z"}`)}
	edits := []Edit{msg("a"), msg("b"), remove("tools[0]"), appendTool, set("tools[1].name", "B")}
	out, err := ApplyEdits(r, edits)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range out.Tools {
		names = append(names, tl.Name)
	}
	if len(out.Messages) != 3 || out.Messages[1].Parts[0].Text != "a" || out.Messages[2].Parts[0].Text != "b" || strings.Join(names, " ") != "B c d z" {
		t.Errorf("inserted: %d messages, tools %v", len(out.Messages), names)
	}
	if len(r.Messages) != 1 || len(r.Tools) != 4 {
		t.Error("the request changed")
	}
	if _, err := ApplyEdits(r, []Edit{remove("messages[0].parts"), {Path: "messages[0].parts[0]", Op: OpInsert, After: json.RawMessage(`{"type":"text"}`)}}); err == nil {
		t.Error("an insert into what is removed")
	}
	if _, err := ApplyEdits(r, []Edit{{Path: "tools[9]", Op: OpInsert, After: json.RawMessage(`{}`)}}); err == nil {
		t.Error("an insert past the end")
	}
}

// Two values for one path conflict unless they are the same value exactly: numbers compare as the
// decimals they write, not through float64.
func TestApplyExactNumbers(t *testing.T) {
	r := applyFixture()
	big := func(n string) Edit { return Edit{Path: "seed", Op: OpSet, After: json.RawMessage(n)} }
	if _, err := ApplyEdits(r, []Edit{big("9007199254740992"), big("9007199254740993")}); err == nil {
		t.Error("9007199254740992 and 9007199254740993 taken for one value")
	}
	temp := func(n string) Edit { return Edit{Path: "temperature", Op: OpSet, After: json.RawMessage(n)} }
	if _, err := ApplyEdits(r, []Edit{temp("1.50"), temp("1.5")}); err != nil {
		t.Errorf("1.50 and 1.5: %v", err)
	}
	if _, err := ApplyEdits(r, []Edit{{Path: "metadata", Op: OpSet, After: json.RawMessage(`{"a":"1","b":"2"}`)},
		{Path: "metadata", Op: OpSet, After: json.RawMessage(`{"b":"2","a":"1"}`)}}); err != nil {
		t.Errorf("members in another order: %v", err)
	}
}
