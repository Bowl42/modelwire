package wire

import "testing"

func TestRevisionPath(t *testing.T) {
	for _, c := range []struct {
		off int
		seg string
	}{{0, ""}, {12, ""}, {3, "seg_0"}, {7, "1"}} {
		p := RevisionPath(c.off, c.seg)
		off, seg, ok := RevisedAt(p)
		if !ok || off != c.off || seg != c.seg {
			t.Errorf("%q: %d %q %v", p, off, seg, ok)
		}
	}
	for _, p := range []string{"text", "segments[s1]", "text[-1:]", "text[2:],x", "text[a:]"} {
		if _, _, ok := RevisedAt(p); ok {
			t.Errorf("%q read as a revision path", p)
		}
	}
}

func TestAllowed(t *testing.T) {
	o := ResponseOptions{AllowLoss: []string{"a", "c"}}
	if !o.Allowed("a") || !o.Allowed("c") || o.Allowed("b") {
		t.Error("AllowLoss")
	}
	if !(ResponseOptions{ListLoss: true}).Allowed("b") {
		t.Error("ListLoss")
	}
}
