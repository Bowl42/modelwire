package dialect_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// inserter is a codec whose check offers three actions, each inserting a message before the first.
type inserter struct{ repeater }

func (inserter) CheckRequest(r *neutral.Request, _ wire.EncodeOptions, d *wire.Diagnosis) {
	for _, text := range []string{"one", "two", "three"} {
		raw, _ := json.Marshal(neutral.Message{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: text}}})
		d.Add(wire.Issue{Code: "insert_" + text, Kind: wire.Required, Scope: wire.ScopeDialect, Path: "messages[0]",
			Actions: []wire.Action{{Key: "insert", Impact: wire.ImpactChangesRepresentation, Edits: []wire.Edit{{Path: "messages[0]", Op: wire.OpInsert, After: raw}}}}})
	}
}

// Elements several actions insert at one place go in the order of the report, whatever order the actions
// are given in.
func TestApplyInsertOrder(t *testing.T) {
	a := apis.Unregistered[neutral.Request, neutral.Response, neutral.Event](inserter{})
	r := &neutral.Request{Model: "m", Messages: hello()}
	c, err := a.Check(dialect.NewSnapshot(r))
	if err != nil {
		t.Fatal(err)
	}
	acts := []dialect.Action{c.Encoding[0].Actions[0], c.Encoding[1].Actions[0], c.Encoding[2].Actions[0]}
	var want []string
	for _, perm := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		out, err := c.Apply(acts[perm[0]], acts[perm[1]], acts[perm[2]])
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range out.Messages {
			got = append(got, m.Parts[0].Text)
		}
		if want == nil {
			want = []string{"one", "two", "three", "Hello"}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%v: %v", perm, got)
		}
	}
}
