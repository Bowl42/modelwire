// Package jsonscan finds values in JSON text without decoding it: it skips over values byte by byte,
// allocating nothing, so that a codec can read one member of a large body (a model id before megabytes of
// base64) or splice a new value in place of an old one.
//
// The scanner expects valid JSON; on invalid input it reports an error rather than guessing.
package jsonscan

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/bits"
	"sync/atomic"
)

// ErrSyntax is returned for text that is not JSON where a value was expected.
var ErrSyntax = errors.New("jsonscan: invalid JSON")

// structural marks the bytes Skip stops at inside an object or array.
var structural = [256]bool{'"': true, '{': true, '[': true, '}': true, ']': true}

func space(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// SkipSpace returns the index of the first byte at or after i that is not white space.
func SkipSpace(b []byte, i int) int {
	for i < len(b) && space(b[i]) {
		i++
	}
	return i
}

// OneValue reports whether b is one JSON value, by JSON's grammar, and nothing after it but white space:
// not two run together ({...}{...}), nor a value a scan that reads only the members it needs would end
// elsewhere than its grammar does (a scalar followed by a quote, {"x":0"}{"}, which Skip, counting
// brackets, takes for one). Its strings are skipped by a byte search (their escapes are not checked: a
// quote ends a string for every reader alike); its numbers and literals are read whole. No recursion:
// nesting is kept in a stack of its own, on this frame up to 64 levels deep.
func OneValue(b []byte) bool {
	var fixed [64]byte
	stack := fixed[:0] // '{' or '[' per open container
	i := SkipSpace(b, 0)
	for {
		// a value at b[i]
		if i >= len(b) {
			return false
		}
		switch c := b[i]; {
		case c == '{' || c == '[':
			stack = append(stack, c)
			i = SkipSpace(b, i+1)
			if i < len(b) && (c == '{' && b[i] == '}' || c == '[' && b[i] == ']') {
				stack = stack[:len(stack)-1]
				i++
				break
			}
			if c == '{' {
				if i = memberKey(b, i); i < 0 {
					return false
				}
			}
			continue
		case c == '"':
			if i = shortString(b, i); i < 0 {
				return false
			}
		case c == '-' || c >= '0' && c <= '9':
			if i = number(b, i); i < 0 {
				return false
			}
		case c == 't' && bytes.HasPrefix(b[i:], []byte("true")), c == 'n' && bytes.HasPrefix(b[i:], []byte("null")):
			i += 4
		case c == 'f' && bytes.HasPrefix(b[i:], []byte("false")):
			i += 5
		default:
			return false
		}
		// after a value: its container goes on, or closes
		for {
			i = SkipSpace(b, i)
			if len(stack) == 0 {
				return i == len(b)
			}
			if i >= len(b) {
				return false
			}
			top := stack[len(stack)-1]
			if b[i] == ',' {
				i = SkipSpace(b, i+1)
				if top == '{' {
					if i = memberKey(b, i); i < 0 {
						return false
					}
				}
				break
			}
			if top == '{' && b[i] == '}' || top == '[' && b[i] == ']' {
				stack = stack[:len(stack)-1]
				i++
				continue
			}
			return false
		}
	}
}

// memberKey reads a member's key and colon at b[i], returning where its value starts; -1 where there is
// none.
func memberKey(b []byte, i int) int {
	if i >= len(b) || b[i] != '"' {
		return -1
	}
	j := shortString(b, i)
	if j < 0 {
		return -1
	}
	j = SkipSpace(b, j)
	if j >= len(b) || b[j] != ':' {
		return -1
	}
	return SkipSpace(b, j+1)
}

// shortString skips the string at b[i] (its opening quote), returning where it ends; -1 where it does
// not (skipString).
func shortString(b []byte, i int) int {
	k, err := skipString(b, i)
	if err != nil {
		return -1
	}
	return k
}

const (
	quotes      = 0x2222222222222222 // '"' in every byte
	backslashes = 0x5c5c5c5c5c5c5c5c // a backslash in every byte
	lows        = 0x0101010101010101
	highs       = 0x8080808080808080
)

// zeroByte has the high bit set of the lowest zero byte of x (and maybe of bytes above it): nonzero where x
// has a zero byte.
func zeroByte(x uint64) uint64 { return (x - lows) &^ x & highs }

// number reads a JSON number at b[i] by its grammar, returning where it ends; -1 where it is none.
func number(b []byte, i int) int {
	if i < len(b) && b[i] == '-' {
		i++
	}
	switch {
	case i < len(b) && b[i] == '0':
		i++
	case i < len(b) && b[i] >= '1' && b[i] <= '9':
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	default:
		return -1
	}
	if i < len(b) && b[i] == '.' {
		i++
		j := i
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
		if i == j {
			return -1
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		j := i
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
		if i == j {
			return -1
		}
	}
	return i
}

// Skip returns the index just past the value that starts at b[i] (after white space).
func Skip(b []byte, i int) (int, error) {
	i = SkipSpace(b, i)
	if i >= len(b) {
		return 0, ErrSyntax
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for i < len(b) {
			if !structural[b[i]] {
				i++
				continue
			}
			switch b[i] {
			case '"':
				j, err := skipString(b, i)
				if err != nil {
					return 0, err
				}
				i = j
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, nil
				}
			}
			i++
		}
		return 0, ErrSyntax
	default:
		j := i
		for j < len(b) {
			c := b[j]
			if c == ',' || c == '}' || c == ']' || space(c) {
				break
			}
			j++
		}
		if j == i {
			return 0, ErrSyntax
		}
		return j, nil
	}
}

// skipString returns the index just past the string that starts at b[i]: the next quote not escaped
// (preceded by an even number of backslashes), found with a vectorized byte search.
func skipString(b []byte, i int) (int, error) {
	// its first 16 bytes are read eight at a time for a quote or a backslash, which a key or a short
	// value ends within sooner than a byte search is set up; a longer string is left to the search, which
	// overtakes the word loop well before 64 bytes. An escape skips the byte after it (a quote is escaped
	// where an odd run of backslashes is before it, as the search below reads it)
	j := i + 1
	for limit := j + 16; j < limit; {
		if j+8 > len(b) {
			for ; j < len(b); j++ {
				switch b[j] {
				case '"':
					return j + 1, nil
				case '\\':
					j++
				}
			}
			return 0, ErrSyntax
		}
		x := binary.LittleEndian.Uint64(b[j:])
		m := zeroByte(x^quotes) | zeroByte(x^backslashes)
		if m == 0 {
			j += 8
			continue
		}
		j += bits.TrailingZeros64(m) / 8
		if b[j] == '"' {
			return j + 1, nil
		}
		j += 2 // an escape and the byte it escapes
	}
	// a longer string's rest: the next quote not escaped
	for j <= len(b) {
		k := bytes.IndexByte(b[j:], '"')
		if k < 0 {
			return 0, ErrSyntax
		}
		q := j + k
		n := 0
		for p := q - 1; p > i && b[p] == '\\'; p-- {
			n++
		}
		if n%2 == 0 {
			return q + 1, nil
		}
		j = q + 1
	}
	return 0, ErrSyntax
}

// Member is one member of an object: its key as written (with quotes and escapes) and its value's span.
type Member struct {
	Key        []byte // the key's text between the quotes, escapes as written
	Start, End int    // the value is b[Start:End]
	// From and To span the whole member in the object: from its key to its value's end.
	From, To int
}

// Name is the member's key unescaped; a key without escapes comes from the cache of names (Intern).
func (m Member) Name() string {
	for _, c := range m.Key {
		if c == '\\' {
			if s, ok := String(append(append([]byte{'"'}, m.Key...), '"')); ok {
				return s
			}
			break
		}
	}
	return Intern(m.Key)
}

// Is reports whether the member's key is name, without allocating for a key without escapes.
func (m Member) Is(name string) bool {
	if len(m.Key) == len(name) && string(m.Key) == name {
		return true
	}
	for _, c := range m.Key {
		if c == '\\' {
			return m.Name() == name
		}
	}
	return false
}

// Each calls f for each member of the object that starts at b[i] (after white space), in order, until f
// returns false. It returns the index just past the object, or just past the member f stopped at (the
// rest is not scanned).
func Each(b []byte, i int, f func(m Member) bool) (int, error) {
	i = SkipSpace(b, i)
	if i >= len(b) || b[i] != '{' {
		return 0, ErrSyntax
	}
	i = SkipSpace(b, i+1)
	if i < len(b) && b[i] == '}' {
		return i + 1, nil
	}
	for i < len(b) {
		if b[i] != '"' {
			return 0, ErrSyntax
		}
		from := i
		kend, err := skipString(b, i)
		if err != nil {
			return 0, err
		}
		key := b[i+1 : kend-1]
		i = SkipSpace(b, kend)
		if i >= len(b) || b[i] != ':' {
			return 0, ErrSyntax
		}
		start := SkipSpace(b, i+1)
		end, err := Skip(b, start)
		if err != nil {
			return 0, err
		}
		if !f(Member{Key: key, Start: start, End: end, From: from, To: end}) {
			return end, nil
		}
		i = SkipSpace(b, end)
		if i >= len(b) {
			return 0, ErrSyntax
		}
		if b[i] == '}' {
			return i + 1, nil
		}
		if b[i] != ',' {
			return 0, ErrSyntax
		}
		i = SkipSpace(b, i+1)
	}
	return 0, ErrSyntax
}

// Find returns the value of a member of the object b, or ok false: of a name given twice, the last (as a
// decoder reads it).
func Find(b []byte, name string) (value []byte, ok bool) {
	var v []byte
	_, err := Each(b, 0, func(m Member) bool {
		if m.Is(name) {
			v, ok = b[m.Start:m.End], true
		}
		return true
	})
	if err != nil && !ok {
		return nil, false
	}
	return v, ok
}

// Find2 is Find of two names in one pass over the object: each result is the one Find gives for its
// name (the last member of the name, read before any syntax error).
func Find2(b []byte, a, c string) (va []byte, oka bool, vc []byte, okc bool) {
	_, _ = Each(b, 0, func(m Member) bool {
		switch {
		case m.Is(a):
			va, oka = b[m.Start:m.End], true
		case m.Is(c):
			vc, okc = b[m.Start:m.End], true
		}
		return true
	})
	return va, oka, vc, okc
}

// Path returns the value at a path of member names, or ok false.
func Path(b []byte, names ...string) ([]byte, bool) {
	for _, n := range names {
		v, ok := Find(b, n)
		if !ok {
			return nil, false
		}
		b = v
	}
	return b, true
}

// Elements calls f for each element of the array that starts at b[i], with its span, until f returns
// false (the rest is then not scanned).
func Elements(b []byte, i int, f func(start, end int) bool) (int, error) {
	i = SkipSpace(b, i)
	if i >= len(b) || b[i] != '[' {
		return 0, ErrSyntax
	}
	i = SkipSpace(b, i+1)
	if i < len(b) && b[i] == ']' {
		return i + 1, nil
	}
	for i < len(b) {
		end, err := Skip(b, i)
		if err != nil {
			return 0, err
		}
		if !f(i, end) {
			return end, nil
		}
		i = SkipSpace(b, end)
		if i >= len(b) {
			return 0, ErrSyntax
		}
		if b[i] == ']' {
			return i + 1, nil
		}
		if b[i] != ',' {
			return 0, ErrSyntax
		}
		i = SkipSpace(b, i+1)
	}
	return 0, ErrSyntax
}

// String returns the value of a JSON string without its quotes, unescaped (allocating only when it has
// escapes); ok is false when v is not a string.
func String(v []byte) (string, bool) {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return "", false
	}
	in := v[1 : len(v)-1]
	for _, c := range in {
		if c == '\\' {
			var s string
			if json.Unmarshal(v, &s) != nil {
				return "", false
			}
			return s, true
		}
	}
	return string(in), true
}

// IsNull reports whether v is the literal null (or empty).
func IsNull(v []byte) bool { return len(v) == 0 || string(v) == "null" }

// Members iterates over the members of an object without a callback: start it with Open, then call Next
// until it reports false; Err tells why it stopped.
type Members struct {
	b    []byte
	i    int
	pos  int
	err  error
	done bool
}

// Open starts iterating over the object that starts at b[i] (after white space).
func Open(b []byte) Members {
	i := SkipSpace(b, 0)
	if i >= len(b) || b[i] != '{' {
		return Members{err: ErrSyntax, done: true}
	}
	i = SkipSpace(b, i+1)
	if i < len(b) && b[i] == '}' {
		return Members{done: true}
	}
	return Members{b: b, i: i}
}

// Next returns the next member.
func (it *Members) Next() (Member, bool) {
	if it.done {
		return Member{}, false
	}
	b, i := it.b, it.i
	fail := func() (Member, bool) {
		it.err, it.done = ErrSyntax, true
		return Member{}, false
	}
	if i >= len(b) || b[i] != '"' {
		return fail()
	}
	kend, err := skipString(b, i)
	if err != nil {
		return fail()
	}
	m := Member{Key: b[i+1 : kend-1], From: i}
	i = SkipSpace(b, kend)
	if i >= len(b) || b[i] != ':' {
		return fail()
	}
	m.Start = SkipSpace(b, i+1)
	if m.End, err = Skip(b, m.Start); err != nil {
		return fail()
	}
	m.To = m.End
	it.pos = m.End
	i = SkipSpace(b, m.End)
	switch {
	case i >= len(b):
		return fail()
	case b[i] == '}':
		it.done = true
	case b[i] == ',':
		it.i = SkipSpace(b, i+1)
	default:
		return fail()
	}
	return m, true
}

// Err is the syntax error iterating stopped at, if any.
func (it *Members) Err() error { return it.err }

// Pos is where the text after the member Next returned last begins: the white space and comma before the
// next member, or the closing brace.
func (it *Members) Pos() int { return it.pos }

// Plain reports whether the member's key has no escapes, so that string(Key) is its name.
func (m Member) Plain() bool { return bytes.IndexByte(m.Key, '\\') < 0 }

// Cursor walks an object or an array in one pass: it stops at each member's value (or element) and lets
// the caller either skip it or descend into it and say where it ended, so that nested values are read
// once rather than skipped and then read again.
type Cursor struct {
	b      []byte
	i      int // where the next member or element starts, or the closing bracket
	object bool
	err    error
	done   bool
	at     int // the value the cursor stopped at
	open   bool
}

// Enter starts a cursor on the object or array at b[i].
func Enter(b []byte, i int) *Cursor {
	c := &Cursor{}
	c.Reset(b, i)
	return c
}

// Reset starts the cursor on the object or array at b[i], reusing it.
func (c *Cursor) Reset(b []byte, i int) {
	*c = Cursor{b: b}
	i = SkipSpace(b, i)
	if i >= len(b) || b[i] != '{' && b[i] != '[' {
		c.err, c.done = ErrSyntax, true
		return
	}
	c.object = b[i] == '{'
	i = SkipSpace(b, i+1)
	if i < len(b) && (b[i] == '}' || b[i] == ']') {
		c.done, c.i = true, i+1
		return
	}
	c.i = i
}

// Next moves to the next member (its key; nil for an array element) and returns where its value starts,
// an index of the input (b[start] is its first byte). The value must then be passed with Skip or Past
// before the next call.
func (c *Cursor) Next() (key []byte, start int, ok bool) {
	if c.done || c.err != nil {
		return nil, 0, false
	}
	if c.open {
		c.Skip()
		if c.done || c.err != nil {
			return nil, 0, false
		}
	}
	b, i := c.b, c.i
	if c.object {
		if i >= len(b) || b[i] != '"' {
			c.err, c.done = ErrSyntax, true
			return nil, 0, false
		}
		kend, err := skipString(b, i)
		if err != nil {
			c.err, c.done = err, true
			return nil, 0, false
		}
		key = b[i+1 : kend-1]
		if bytes.IndexByte(key, '\\') >= 0 {
			key = unescapedKey(b[i:kend]) // a key is a key whatever escapes it is written with
		}
		i = SkipSpace(b, kend)
		if i >= len(b) || b[i] != ':' {
			c.err, c.done = ErrSyntax, true
			return nil, 0, false
		}
		i = SkipSpace(b, i+1)
	}
	if i >= len(b) { // the input ends where a value is due
		c.err, c.done = ErrSyntax, true
		return nil, 0, false
	}
	c.at, c.open = i, true
	return key, i, true
}

// Skip passes over the value the cursor stopped at and returns where it ends. A value that is not JSON
// (Err tells why; the cursor stops) ends where it starts: the value it returns spans nothing, and slicing
// the input from the value's start to it is safe.
func (c *Cursor) Skip() int {
	end, err := Skip(c.b, c.at)
	if err != nil {
		c.err, c.done = err, true
		return c.at
	}
	c.Past(end)
	return end
}

// Past tells the cursor the value it stopped at ends at end.
func (c *Cursor) Past(end int) {
	c.open = false
	b := c.b
	i := SkipSpace(b, end)
	switch {
	case i >= len(b):
		c.err, c.done = ErrSyntax, true
	case b[i] == ',':
		c.i = SkipSpace(b, i+1)
	case b[i] == '}' || b[i] == ']':
		c.done, c.i = true, i+1
	default:
		c.err, c.done = ErrSyntax, true
	}
}

// End is where the object or array ends, once Next has reported false; Err why it stopped, if not at the
// end.
func (c *Cursor) End() int   { return c.i }
func (c *Cursor) Err() error { return c.err }

// Is reports whether a key is name: a key from a Cursor, which unescapes the keys written with escapes
// (but those whose text needs them).
func Is(key []byte, name string) bool { return string(key) == name }

// unescapedKey is a key written with escapes (q, with its quotes) unescaped: a copy, the one allocation a
// cursor makes, for keys no API writes so but that read as the same key. A key whose text needs escapes
// (a quote, a backslash, a control byte) is kept as written: what takes a Cursor's key may write it back
// between quotes, and such a key names no member a dialect reads.
//
//go:noinline
func unescapedKey(q []byte) []byte {
	s, ok := String(q)
	if !ok {
		return q[1 : len(q)-1]
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\\' || s[i] < 0x20 {
			return q[1 : len(q)-1]
		}
	}
	return []byte(s)
}

// names caches the strings of member names read, so that reading a name seen before allocates nothing:
// a fixed table of slots by a hash of the name, each holding the last name that fell there. A name that
// meets another in its slot is allocated again and takes the slot; the table never grows.
var names [4096]atomic.Pointer[string]

// Intern returns b as a string, from the cache of names when it is there.
func Intern(b []byte) string {
	if len(b) > 64 {
		return string(b) // not a member name worth keeping
	}
	h := uint32(2166136261)
	for _, c := range b {
		h = (h ^ uint32(c)) * 16777619
	}
	slot := &names[h&(uint32(len(names))-1)]
	if p := slot.Load(); p != nil && *p == string(b) {
		return *p
	}
	s := string(b)
	slot.Store(&s)
	return s
}

// Count reads the value of a count member of a usage object: a JSON integer of 0 or more that fits an
// int is a count the object states; null (or no value) states none; any other value (a string, a
// fraction, a negative number, one past an int, an object) is no count, and ok is false.
func Count(v []byte) (n int, stated, ok bool) {
	if IsNull(v) {
		return 0, false, true
	}
	n, ok = Int(v)
	ok = ok && n >= 0
	return n, ok, ok
}

// Int reads an integer written as JSON writes one (an optional minus sign and digits, no leading zero),
// that fits an int; ok is false for anything else.
func Int(v []byte) (int, bool) {
	neg := len(v) > 0 && v[0] == '-'
	d := v
	if neg {
		d = v[1:]
	}
	if len(d) == 0 || len(d) > 1 && d[0] == '0' || len(d) > 18 {
		return 0, false
	}
	n := 0
	for _, c := range d {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	if neg {
		n = -n
	}
	return n, true
}
