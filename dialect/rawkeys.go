package dialect

import (
	"bytes"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
)

// usageQuoted is the key Facts.UsageKey looks for, with its quotes.
var usageQuoted = []byte(`"usage"`)

// rawKeys reads Facts.Escaped and Facts.UsageKey of an event's data as it came. It is not inlined into
// EventScanner.observe, whose frame is under the dialect's scan.
//
//go:noinline
func rawKeys(d []byte) (escaped, usageKey bool) {
	if bytes.IndexByte(d, '\\') >= 0 {
		return true, false
	}
	return false, usageKeyIn(d)
}

// usageKeyIn reports whether d has "usage" followed by white space or none and a colon: a member's key
// where d has no escapes.
func usageKeyIn(d []byte) bool {
	for i := 0; ; {
		k := bytes.Index(d[i:], usageQuoted)
		if k < 0 {
			return false
		}
		if j := jsonscan.SkipSpace(d, i+k+len(usageQuoted)); j < len(d) && d[j] == ':' {
			return true
		}
		i += k + 1
	}
}

// keysOf reads, of an event remembered with its holes (raw as it came, its facts f), what decides
// Facts.Escaped and UsageKey for an event of its shape: whether its bytes outside the holes have a
// backslash, and whether they hold a usage key. The holes are values (text, noise, numbers), each
// followed by what follows a value, never a colon: a usage key's bytes are outside them, the same in
// every event of the shape.
func keysOf(d []byte, holes []hole, f *wire.Scan) (known, escaped, usage bool) {
	if !f.KeysKnown {
		return false, false, false
	}
	if !f.Escaped {
		return true, false, f.UsageKey
	}
	prev := 0
	for _, h := range holes {
		if bytes.IndexByte(d[prev:h.start], '\\') >= 0 {
			return true, true, false
		}
		prev = int(h.end)
	}
	if bytes.IndexByte(d[prev:], '\\') >= 0 {
		return true, true, false
	}
	return true, false, usageKeyIn(d)
}

// keys reads Facts.KeysKnown, Escaped and UsageKey of an event of the shape matched last (d, its data as
// it came): the shape's, and whether its string holes have a backslash.
func (sh *shape) keys(d []byte) (known, escaped, usage bool) {
	c := &sh.facts
	if !c.keysKnown {
		return false, false, false
	}
	escaped = c.escaped
	for i := 0; i < sh.n && !escaped; i++ {
		if sh.holes[i].kind != holeNumber {
			g := sh.got[i]
			escaped = bytes.IndexByte(d[g.Start:g.End], '\\') >= 0
		}
	}
	return true, escaped, !escaped && c.usageKey
}
