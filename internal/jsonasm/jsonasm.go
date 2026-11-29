// Package jsonasm assembles one JSON value from pieces of JSON text that arrive over time and are valid
// only until the next one (the events of a stream), without decoding them: members are set, merged and
// appended to as the pieces say, strings are concatenated as escaped text, and the value is written in
// one pass at the end.
//
// Everything kept is copied once into one growing arena; a value that comes again unchanged (a chunk's
// id, model and created) is compared, not copied. The tree's nodes and text segments live in two slices
// that grow with the value, not with the number of pieces: text appended to the string it was last
// appended to extends that string's last segment.
package jsonasm

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/internal/jsonscan"
)

// Node is a value of the tree: an object, an array, a string assembled from text, or a value as written.
type Node int32

// Root is the tree's root, an object.
const Root Node = 0

// none marks the end of a list of children or segments.
const none = -1

type kind uint8

const (
	kindRaw    kind = iota // a value as written (val)
	kindObject             // members, in the order they came
	kindArray              // elements, in the order they came (numbered ones by number)
	kindText               // a string: its segments of escaped text
	kindJSON               // JSON text carried in strings: the segments unescaped; val while none came
	kindBase64             // a string of base64 text: its segments joined (padding in a segment re-encoded)
)

type span struct{ start, end int }

type node struct {
	key         span  // a member's key as written (escapes as they came); an element's key it is found by
	val         span  // kindRaw: the value; kindJSON: the value it held, written while no text came
	first, last int32 // object, array: children; text kinds: segments
	next        int32 // the next sibling
	parent      int32
	num         int64 // a numbered element's number
	kind        kind
	numbered    bool
	fallback    bool // kindJSON: val is written while no text came
}

type seg struct {
	span
	next int32
}

// Tree is a JSON object being assembled. The zero value is not usable: call New.
type Tree struct {
	arena []byte
	nodes []node
	segs  []seg
	hot   Node // the element Elem found last
}

// New starts an empty object.
func New() *Tree {
	t := &Tree{arena: make([]byte, 0, 4096), nodes: make([]node, 0, 32)}
	t.nodes = append(t.nodes, node{kind: kindObject, first: none, last: none, next: none, parent: none})
	return t
}

// copy keeps b in the arena.
func (t *Tree) copy(b []byte) span {
	s := len(t.arena)
	t.arena = append(t.arena, b...)
	return span{s, len(t.arena)}
}

func (t *Tree) bytes(s span) []byte { return t.arena[s.start:s.end] }

// add appends a child to a parent (an object's member with its key, or an array's element).
func (t *Tree) add(parent Node, k kind, key span) Node {
	n := Node(len(t.nodes))
	t.nodes = append(t.nodes, node{key: key, kind: k, first: none, last: none, next: none, parent: int32(parent)})
	p := &t.nodes[parent]
	if p.last == none {
		p.first = int32(n)
	} else {
		t.nodes[p.last].next = int32(n)
	}
	p.last = int32(n)
	return n
}

// Member is an object's member by its key (as written, escapes as they came): the member whose key names
// the same, whatever escapes either spelling uses ("content" and "\u0063ontent" are one member, written
// with the spelling that came first); false where it has none.
func (t *Tree) Member(parent Node, key []byte) (Node, bool) {
	for c := t.nodes[parent].first; c != none; c = t.nodes[c].next {
		if jsonscan.SameText(t.bytes(t.nodes[c].key), key) {
			return Node(c), true
		}
	}
	return 0, false
}

// sameValue reports whether two values as written are the same key of an element: strings by their
// text decoded (jsonscan.SameText), anything else as written.
func sameValue(a, b []byte) bool {
	if len(a) >= 2 && len(b) >= 2 && a[0] == '"' && b[0] == '"' && a[len(a)-1] == '"' && b[len(b)-1] == '"' {
		return jsonscan.SameText(a[1:len(a)-1], b[1:len(b)-1])
	}
	return bytes.Equal(a, b)
}

func (t *Tree) member(parent Node, key []byte, k kind) (Node, bool) {
	if n, ok := t.Member(parent, key); ok {
		return n, true
	}
	return t.add(parent, k, t.copy(key)), false
}

// setRaw makes n the value v, as written.
func (t *Tree) setRaw(n Node, v []byte) {
	x := &t.nodes[n]
	x.kind, x.first, x.last, x.fallback = kindRaw, none, none, false
	x.val = t.copy(v)
}

// Set sets an object's member to v, as written, where v says more than the member has: a member not
// there yet takes v whatever it is; one there is not replaced by null, nor by an empty string unless it is
// null, nor by the same bytes (not copied again).
func (t *Tree) Set(parent Node, key, v []byte) {
	n, ok := t.member(parent, key, kindRaw)
	if !ok {
		t.setRaw(n, v)
		return
	}
	x := t.nodes[n]
	switch {
	case jsonscan.IsNull(v):
		return
	case len(v) == 2 && v[0] == '"' && !(x.kind == kindRaw && jsonscan.IsNull(t.bytes(x.val))):
		return
	case x.kind == kindRaw && bytes.Equal(t.bytes(x.val), v):
		return
	}
	t.setRaw(n, v)
}

// Put sets an object's member to v, as written, whatever it was.
func (t *Tree) Put(parent Node, key, v []byte) {
	n, ok := t.member(parent, key, kindRaw)
	if ok && t.nodes[n].kind == kindRaw && bytes.Equal(t.bytes(t.nodes[n].val), v) {
		return
	}
	t.setRaw(n, v)
}

// Object is an object's member that is an object, made where it is not one yet: an object written as a
// value becomes its members (as written), anything else an empty object.
func (t *Tree) Object(parent Node, key []byte) (Node, error) {
	n, ok := t.member(parent, key, kindObject)
	if !ok {
		return n, nil
	}
	return n, t.expand(n, kindObject)
}

// Array is an object's member that is an array, made where it is not one yet: an array written as a
// value becomes its elements (as written), anything else an empty array.
func (t *Tree) Array(parent Node, key []byte) (Node, error) {
	n, ok := t.member(parent, key, kindArray)
	if !ok {
		return n, nil
	}
	return n, t.expand(n, kindArray)
}

// expand makes a node an object or an array, keeping the members or elements of the value it held.
func (t *Tree) expand(n Node, k kind) error {
	x := &t.nodes[n]
	if x.kind == k {
		return nil
	}
	v := x.val
	was := x.kind
	x.kind, x.first, x.last, x.fallback = k, none, none, false
	if was != kindRaw {
		return nil
	}
	b := t.bytes(v)
	i := jsonscan.SkipSpace(b, 0)
	if i >= len(b) || (k == kindObject) != (b[i] == '{') || (k == kindArray) != (b[i] == '[') {
		return nil // null, or a value of another kind: replaced
	}
	if k == kindArray {
		_, err := jsonscan.Elements(b, 0, func(s, e int) bool {
			c := t.add(n, kindRaw, span{})
			t.nodes[c].val = span{v.start + s, v.start + e}
			return true
		})
		return err
	}
	_, err := jsonscan.Each(b, 0, func(m jsonscan.Member) bool {
		ks := v.start + (cap(b) - cap(m.Key))
		c := t.add(n, kindRaw, span{ks, ks + len(m.Key)})
		t.nodes[c].val = span{v.start + m.Start, v.start + m.End}
		return true
	})
	return err
}

// Elem is an array's element numbered num (an index the stream names it by), made where it has none: an
// empty object, placed after the elements of lower numbers.
func (t *Tree) Elem(arr Node, num int64) (Node, bool) {
	if h := t.hot; h != Root && t.nodes[h].parent == int32(arr) && t.nodes[h].numbered && t.nodes[h].num == num {
		return h, true
	}
	prev, last := int32(none), t.nodes[arr].last
	for c := t.nodes[arr].first; c != none; c = t.nodes[c].next {
		x := &t.nodes[c]
		if x.numbered && x.num == num {
			t.hot = Node(c)
			return Node(c), true
		}
		if !x.numbered || x.num < num {
			prev = c
		}
	}
	n := t.add(arr, kindObject, span{})
	t.nodes[n].numbered, t.nodes[n].num = true, num
	if prev != last {
		t.moveAfter(arr, n, prev)
	}
	t.hot = n
	return n, false
}

// moveAfter moves the last child n of arr to follow prev (none: to be first).
func (t *Tree) moveAfter(arr, n Node, prev int32) {
	p := &t.nodes[arr]
	// unlink n, the last child
	before := p.first
	for t.nodes[before].next != int32(n) {
		before = t.nodes[before].next
	}
	t.nodes[before].next, p.last = none, before
	if prev == none {
		t.nodes[n].next, p.first = p.first, int32(n)
		return
	}
	t.nodes[n].next, t.nodes[prev].next = t.nodes[prev].next, int32(n)
}

// ElemKey is an array's element found by a key (an id the stream names it by, as written), made where it
// has none: an empty object, last.
func (t *Tree) ElemKey(arr Node, key []byte) (Node, bool) {
	for c := t.nodes[arr].first; c != none; c = t.nodes[c].next {
		if x := t.nodes[c]; !x.numbered && x.key.end > x.key.start && sameValue(t.bytes(x.key), key) {
			return Node(c), true
		}
	}
	return t.add(arr, kindObject, t.copy(key)), false
}

// Move moves an object's member, by its key, to the end of another object's members (a value a later
// piece shows to belong deeper: a text that turns out to be cited); nothing where from has none.
func (t *Tree) Move(from Node, key []byte, to Node) {
	n, ok := t.Member(from, key)
	if !ok {
		return
	}
	p := &t.nodes[from]
	if p.first == int32(n) {
		p.first = t.nodes[n].next
	} else {
		c := p.first
		for t.nodes[c].next != int32(n) {
			c = t.nodes[c].next
		}
		t.nodes[c].next = t.nodes[n].next
		if p.last == int32(n) {
			p.last = c
		}
	}
	if p.first == none {
		p.last = none
	}
	x := &t.nodes[n]
	x.next, x.parent = none, int32(to)
	q := &t.nodes[to]
	if q.last == none {
		q.first = int32(n)
	} else {
		t.nodes[q.last].next = int32(n)
	}
	q.last = int32(n)
	if t.hot == n {
		t.hot = Root
	}
}

// NewElem adds an empty object to an array, found by no key.
func (t *Tree) NewElem(arr Node) Node { return t.add(arr, kindObject, span{}) }

// Append adds a value, as written, to an array.
func (t *Tree) Append(arr Node, v []byte) {
	n := t.add(arr, kindRaw, span{})
	t.nodes[n].val = t.copy(v)
}

// AppendText appends the text of the JSON string v (escaped, as written) to an object's member, a string
// made of the texts appended to it. A member that held a string as a value starts with its text; one that
// held null (or nothing) with none. A v that is not a string is Set.
func (t *Tree) AppendText(parent Node, key, v []byte) { t.appendText(parent, key, v, kindText) }

// AppendJSON appends the text of the JSON string v to an object's member written as the JSON text the
// strings carry, unescaped (a tool call's input streamed as pieces of JSON text); a member written as a
// value is written so while no text comes.
func (t *Tree) AppendJSON(parent Node, key, v []byte) { t.appendText(parent, key, v, kindJSON) }

// AppendBase64 appends the text of the JSON string v, base64, to an object's member, a string of the
// bytes the pieces encode.
func (t *Tree) AppendBase64(parent Node, key, v []byte) { t.appendText(parent, key, v, kindBase64) }

func (t *Tree) appendText(parent Node, key, v []byte, k kind) {
	if len(v) == 0 {
		return
	}
	if len(v) < 2 || v[0] != '"' {
		if k != kindJSON {
			t.Set(parent, key, v)
		}
		return
	}
	n, ok := t.member(parent, key, k)
	if x := &t.nodes[n]; ok && x.kind != k {
		was, val := x.kind, x.val
		x.kind, x.first, x.last = k, none, none
		switch {
		case k == kindJSON:
			x.fallback = was == kindRaw
		case was == kindRaw && len(t.bytes(val)) >= 2 && t.arena[val.start] == '"':
			t.segment(n, span{val.start + 1, val.end - 1}) // the string it held starts the text
		}
	}
	if len(v) > 2 {
		in := v[1 : len(v)-1]
		start := len(t.arena)
		t.arena = append(t.arena, in...)
		t.segment(n, span{start, len(t.arena)})
	}
}

// segment adds a span of text to a text node, extending its last segment where the span follows it (but
// for base64, whose pieces may each be padded).
func (t *Tree) segment(n Node, s span) {
	if s.end <= s.start {
		return
	}
	x := &t.nodes[n]
	if x.last != none && t.segs[x.last].end == s.start && x.kind != kindBase64 {
		t.segs[x.last].end = s.end
		return
	}
	i := int32(len(t.segs))
	t.segs = append(t.segs, seg{span: s, next: none})
	if x.last == none {
		x.first = i
	} else {
		t.segs[x.last].next = i
	}
	x.last = i
}

// Size is an estimate of the bytes the value writes, for sizing the buffer it is written to.
func (t *Tree) Size() int { return len(t.arena) + 8*len(t.nodes) + 16 }

// ErrJSONText is wrapped by the error AppendTo returns for JSON text carried in strings (AppendJSON) that
// is not one JSON value.
var ErrJSONText = errors.New("jsonasm: the text is not one JSON value")

// AppendTo appends the value, written, to dst.
func (t *Tree) AppendTo(dst []byte) ([]byte, error) { return t.write(dst, Root) }

func (t *Tree) write(dst []byte, n Node) ([]byte, error) {
	x := &t.nodes[n]
	var err error
	switch x.kind {
	case kindRaw:
		return append(dst, t.bytes(x.val)...), nil
	case kindObject, kindArray:
		open, end := byte('{'), byte('}')
		if x.kind == kindArray {
			open, end = '[', ']'
		}
		dst = append(dst, open)
		for c := x.first; c != none; c = t.nodes[c].next {
			if c != x.first {
				dst = append(dst, ',')
			}
			if x.kind == kindObject {
				dst = append(append(append(dst, '"'), t.bytes(t.nodes[c].key)...), '"', ':')
			}
			if dst, err = t.write(dst, Node(c)); err != nil {
				return nil, err
			}
		}
		return append(dst, end), nil
	case kindText:
		dst = append(dst, '"')
		for s := x.first; s != none; s = t.segs[s].next {
			dst = append(dst, t.bytes(t.segs[s].span)...)
		}
		return append(dst, '"'), nil
	case kindJSON:
		if x.first == none {
			if x.fallback {
				return append(dst, t.bytes(x.val)...), nil
			}
			return append(dst, '{', '}'), nil // a tool input of no text: the empty input
		}
		at := len(dst)
		for s := x.first; s != none; s = t.segs[s].next {
			dst = append(dst, t.bytes(t.segs[s].span)...)
		}
		out := unescape(dst[at:])
		dst = dst[:at+len(out)]
		if !json.Valid(dst[at:]) {
			return nil, ErrJSONText
		}
		return dst, nil
	case kindBase64:
		return t.writeBase64(dst, x)
	}
	return dst, nil
}

// writeBase64 writes the pieces of base64 text joined: as they are where every piece but the last is
// whole (a multiple of four, not padded), else the bytes they encode, encoded again as one.
func (t *Tree) writeBase64(dst []byte, x *node) ([]byte, error) {
	dst = append(dst, '"')
	joinable := true
	for s := x.first; s != none; s = t.segs[s].next {
		b := t.bytes(t.segs[s].span)
		if bytes.IndexByte(b, '\\') >= 0 || t.segs[s].next != none && (len(b)%4 != 0 || b[len(b)-1] == '=') {
			joinable = false
			break
		}
	}
	if joinable {
		for s := x.first; s != none; s = t.segs[s].next {
			dst = append(dst, t.bytes(t.segs[s].span)...)
		}
		return append(dst, '"'), nil
	}
	var raw []byte
	for s := x.first; s != none; s = t.segs[s].next {
		piece := unescape(append([]byte(nil), t.bytes(t.segs[s].span)...))
		b, err := base64.StdEncoding.AppendDecode(nil, piece)
		if err != nil {
			return nil, err
		}
		raw = append(raw, b...)
	}
	return append(base64.StdEncoding.AppendEncode(dst, raw), '"'), nil
}

// unescape undoes the escapes of JSON string text in place (an escape is never shorter than what it
// stands for) and returns the text; a lone surrogate becomes U+FFFD, as encoding/json makes it.
func unescape(b []byte) []byte {
	r := bytes.IndexByte(b, '\\')
	if r < 0 {
		return b
	}
	w := r
	for r < len(b) {
		c := b[r]
		if c != '\\' {
			b[w] = c
			r, w = r+1, w+1
			continue
		}
		if r+1 >= len(b) {
			break
		}
		switch e := b[r+1]; e {
		case 'b':
			b[w] = '\b'
		case 'f':
			b[w] = '\f'
		case 'n':
			b[w] = '\n'
		case 'r':
			b[w] = '\r'
		case 't':
			b[w] = '\t'
		case 'u':
			ru, ok := hex4(b, r+2)
			r += 6
			if !ok {
				ru = utf8.RuneError
			} else if utf16.IsSurrogate(ru) {
				lo, ok2 := rune(0), false
				if r+1 < len(b) && b[r] == '\\' && b[r+1] == 'u' {
					lo, ok2 = hex4(b, r+2)
				}
				if dec := utf16.DecodeRune(ru, lo); ok2 && dec != utf8.RuneError {
					ru = dec
					r += 6
				} else {
					ru = utf8.RuneError
				}
			}
			w += utf8.EncodeRune(b[w:], ru)
			continue
		default: // '"', '\\', '/'
			b[w] = e
		}
		r, w = r+2, w+1
	}
	return b[:w]
}

func hex4(b []byte, i int) (rune, bool) {
	if i+4 > len(b) {
		return 0, false
	}
	var r rune
	for _, c := range b[i : i+4] {
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return r, true
}
