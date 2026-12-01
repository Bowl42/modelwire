package dialect_test

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/patch"
)

// A request's changes are made again when asked, the same from a body in memory and one read through an
// io.ReaderAt, and the same each time; a nil patch leaves the body as it is.
func TestPatchRequestChangesAgain(t *testing.T) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	body := []byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	p := patch.New(patch.Model("n"), patch.Set(patch.Request, "stream", []byte("true")),
		patch.SetIfAbsent(patch.Request, "stream_options", []byte(`{"include_usage":true}`)).First())
	mem, err := p.Request(a, "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	at, err := p.RequestAt(a, "application/json", bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"model model", "set stream", "add stream_options"}
	for _, sp := range []*patch.Spliced{mem, at, mem} {
		ch := sp.Changes()
		if len(ch) != len(want) {
			t.Fatalf("%+v", ch)
		}
		for i, c := range ch {
			if c.Op+" "+c.Path != want[i] {
				t.Errorf("change %d: %s %s, want %s", i, c.Op, c.Path, want[i])
			}
		}
	}
	sp, err := a.PatchRequest("application/json", body, nil)
	if err != nil || sp.Len() != int64(len(body)) || len(sp.Changes()) != 0 {
		t.Errorf("a nil patch: %v %d %+v", err, sp.Len(), sp.Changes())
	}
}
