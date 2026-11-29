package wire

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// discard is a stream encoder that writes nothing.
type discard struct{}

func (discard) Write(neutral.Event) error { return nil }
func (discard) Close() error              { return nil }

// lossyEncode loses every Extra field of a namespace other than "own", by name: a dialect whose losses
// depend on the fields' names and namespaces.
func lossyEncode(r *neutral.Response, opt ResponseOptions) (*Response, error) {
	for i, p := range r.Parts {
		lostExtra(fmt.Sprintf("parts[%d]", i), p.Extra, opt, func(d string) bool { return d == "own" })
	}
	return JSONResponse([]byte(`{}`)), nil
}

func streamOne(t *testing.T, key string, x neutral.Extra) error {
	t.Helper()
	enc := ReportLost(key, discard{}, ResponseOptions{Diag: &Diagnosis{}}, lossyEncode)
	for _, e := range []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{}},
		{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartText, Extra: x}}} {
		if err := enc.Write(e); err != nil {
			return err
		}
	}
	return nil
}

// Two parts whose Extra spell the same letters in other structures ({"a": {"xb": 1}} and {"a": {}, "b":
// {}}) have other signatures: whichever fills the cache first, the other is decided by its own losses.
func TestLossSigFraming(t *testing.T) {
	a := neutral.Extra{"a": {"xb": json.RawMessage(`1`)}}
	b := neutral.Extra{"a": {}, "b": {}}
	for i, order := range [][2]neutral.Extra{{b, a}, {a, b}} {
		key := LossKey("test.framing", fmt.Sprint(i)) // a fresh cache per order
		for _, x := range order {
			err := streamOne(t, key, x)
			loses := len(x["a"]) > 0
			if loses != (err != nil) {
				t.Errorf("order %d, extra %v: %v", i, x, err)
			}
		}
	}
	if LossKey("a\x00b") == LossKey("a", "b") || LossKey("ab", "") == LossKey("a", "b") {
		t.Error("keys of other values meet")
	}
}

// The loss signature is an injective encoding of what it holds: two parts drawn from a small alphabet
// meant to make naive encodings meet (empty names, separators inside names, names that run into each
// other) have one signature only when they hold the same.
func TestLossSigInjective(t *testing.T) {
	words := []string{"", "a", "b", "x", "xb", "ab", "\x00", "a\x00", "@m", "@", "1", "{"}
	rng := rand.New(rand.NewSource(7))
	pick := func() string { return words[rng.Intn(len(words))] }
	part := func() seenPart {
		p := seenPart{open: true, typ: neutral.PartType(pick()), origin: pick(), text: rng.Intn(2) == 0}
		if rng.Intn(2) == 0 {
			p.signature = pick()
		}
		if rng.Intn(3) == 0 {
			p.cache = &neutral.Cache{TTL: pick()}
		}
		if rng.Intn(3) == 0 {
			p.call = &neutral.ToolCall{Name: pick(), ID: pick()}
		}
		for n := rng.Intn(3); n > 0; n-- {
			p.citations = append(p.citations, neutral.Citation{Type: pick(), URL: pick()})
		}
		if n := rng.Intn(3); n > 0 {
			p.extra = neutral.Extra{}
			for ; n > 0; n-- {
				fs := map[string]json.RawMessage{}
				for m := rng.Intn(3); m > 0; m-- {
					fs[pick()] = json.RawMessage(pick())
				}
				p.extra[pick()] = fs
			}
		}
		return p
	}
	// what a signature stands for, written plainly
	held := func(p seenPart) string {
		var b strings.Builder
		fmt.Fprintf(&b, "%q %q %v %v %v", p.typ, p.origin, p.text, p.signature != "", p.cache != nil)
		if p.cache != nil {
			fmt.Fprintf(&b, " %q", p.cache.TTL)
		}
		if p.call != nil {
			fmt.Fprintf(&b, " call %q %v", p.call.Name, p.call.ID != "")
		}
		for _, c := range p.citations {
			fmt.Fprintf(&b, " cite %q %v", c.Type, c.URL != "")
		}
		ds := SortedKeys(p.extra)
		fmt.Fprintf(&b, " extra %d", len(ds))
		for _, d := range ds {
			ks := SortedKeys(p.extra[d])
			fmt.Fprintf(&b, " [%q", d)
			for _, k := range ks {
				fmt.Fprintf(&b, " %q", k)
				if isMarker(k) {
					fmt.Fprintf(&b, "=%q", p.extra[d][k])
				}
			}
			b.WriteString("]")
		}
		return b.String()
	}
	l := &lossReporter{}
	seen := map[string]string{}
	for i := 0; i < 200000; i++ {
		p := part()
		sig := string(l.lossSig(nil, p))
		h := held(p)
		if other, ok := seen[sig]; ok && other != h {
			t.Fatalf("one signature for\n%s\nand\n%s", other, h)
		}
		seen[sig] = h
	}
	if len(seen) < 1000 {
		t.Errorf("only %d signatures drawn", len(seen))
	}
}
