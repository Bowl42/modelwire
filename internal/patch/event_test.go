package patch

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	pub "github.com/Bowl42/modelwire/patch"
)

// Edits of kind event apply to an event's top-level object whatever its shape: one walked by its type,
// whether its type has a shape the patch does not otherwise touch or none; not to what it holds, and not
// to a body.
func TestEventEdits(t *testing.T) {
	typed := &Shape{Types: map[string]*Shape{
		"a": Obj("", []string{"type", "x"}, map[string]*Shape{"inner": Obj(KindResponse, []string{"y"}, nil)}),
	}}
	spec := &Spec{Body: typed, Event: func(wire.RawEvent) *Shape { return typed }}
	p := pub.New(pub.Delete(pub.Event, "provider"))
	for in, want := range map[string]string{
		`{"type":"a","provider":"Up","x":1,"inner":{"provider":"Up","y":2}}`: `{"type":"a","x":1,"inner":{"provider":"Up","y":2}}`,
		`{"provider":"Up","type":"b","z":{"provider":"Up"}}`:                 `{"type":"b","z":{"provider":"Up"}}`,
		`{"type":"b"}`:        "",
		`[{"provider":"Up"}]`: "",
	} {
		got, err := spec.PatchEvent(nil, wire.RawEvent{Data: []byte(in)}, p, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if string(got.Data) != want {
			t.Errorf("%s: %s, want %s", in, got.Data, want)
		}
	}
	body := `{"type":"a","provider":"Up"}`
	if got, err := spec.PatchBody(nil, []byte(body), p, nil); err != nil || string(got) != body {
		t.Errorf("body: %s, %v", got, err)
	}
}
