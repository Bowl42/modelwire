package patch_test

import (
	"testing"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/patch"
)

// BindModel binds a patch to a model in the caller's room, as WithModel does, allocating nothing.
func TestBindModel(t *testing.T) {
	p := patch.New()
	var b patch.Bound
	q := p.BindModel(&b, "upstream-id")
	w := p.WithModel("upstream-id")
	body := []byte(`{"model":"m","messages":[]}`)
	got, err := q.Request(chat.Completions, "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	want, err := w.Request(chat.Completions, "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := got.AppendTo(nil)
	w2, _ := want.AppendTo(nil)
	if string(g) != string(w2) || string(g) != `{"model":"upstream-id","messages":[]}` {
		t.Fatalf("%s, want %s", g, w2)
	}
	if n := testing.AllocsPerRun(100, func() { p.BindModel(&b, "upstream-id") }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}

// A patch bound in a room is bound again in the same room as the patch it was made from.
func TestBindModelAgain(t *testing.T) {
	p := patch.New(patch.Set(patch.Request, "x_tag", []byte(`"t"`)))
	var b patch.Bound
	q := p.BindModel(&b, "m1")
	q = q.BindModel(&b, "m2")
	s, err := q.Request(chat.Completions, "application/json", []byte(`{"model":"m","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := s.AppendTo(nil); string(g) != `{"model":"m2","messages":[],"x_tag":"t"}` {
		t.Fatalf("%s", g)
	}
}
