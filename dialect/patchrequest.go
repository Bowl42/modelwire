package dialect

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patchcore"
	"github.com/Bowl42/modelwire/patch"
)

// reqSrc is a request body as the request patcher reads it: in memory (b), or through a window over
// src (w), offsets int64 alike.
type reqSrc struct {
	b    []byte
	w    *jsonscan.Window
	src  io.ReaderAt
	size int64
}

func (s *reqSrc) byteAt(p int64) (byte, error) {
	if s.w != nil {
		return s.w.Byte(p)
	}
	if p < 0 || p >= int64(len(s.b)) {
		return 0, jsonscan.ErrSyntax
	}
	return s.b[p], nil
}

// value is the bytes of src[from:to]: the body's own in memory, a copy read through the window.
func (s *reqSrc) value(from, to int64) ([]byte, error) {
	if s.w != nil {
		return s.w.Append(nil, from, to)
	}
	return s.b[from:to], nil
}

// mayHold reports whether src[from:to] may hold sub: in memory it is searched; through a window every
// span may.
func (s *reqSrc) mayHold(from, to int64, sub string) bool {
	return s.w != nil || bytes.Contains(s.b[from:to], []byte(sub))
}

// reqMember is a member of an object of the body: its name (unescaped), where it starts (its key's
// quote), and its value's span.
type reqMember struct {
	key              []byte
	from, start, end int64
}

func (m *reqMember) is(name string) bool { return string(m.key) == name }

// reqMembers iterates over an object's members, in memory or through the window.
type reqMembers struct {
	win  bool
	mem  jsonscan.Members
	base int64
	at   jsonscan.MembersAt
}

func (s *reqSrc) members(p int64) reqMembers {
	if s.w != nil {
		return reqMembers{win: true, at: s.w.Members(p)}
	}
	return reqMembers{mem: jsonscan.Open(s.b[p:]), base: p}
}

func (it *reqMembers) next() (reqMember, bool) {
	if it.win {
		m, ok := it.at.Next()
		if !ok {
			return reqMember{}, false
		}
		k := m.Key
		if bytes.IndexByte(k, '\\') >= 0 {
			k = []byte(m.Name())
		}
		return reqMember{key: k, from: m.From, start: m.Start, end: m.End}, true
	}
	m, ok := it.mem.Next()
	if !ok {
		return reqMember{}, false
	}
	k := m.Key
	if !m.Plain() {
		k = []byte(m.Name())
	}
	b := it.base
	return reqMember{key: k, from: int64(m.From) + b, start: int64(m.Start) + b, end: int64(m.End) + b}, true
}

// close is the offset of the closing brace of the object that starts at start, once every member is read
// without an error; last is where the last member's value ends (-1: the object has none).
func (it *reqMembers) close(s *reqSrc, start, last int64) int64 {
	if it.win {
		return it.at.End() - 1
	}
	if last < 0 {
		last = start + 1
	}
	return int64(jsonscan.SkipSpace(s.b, int(last)))
}

func (it *reqMembers) err() error {
	if it.win {
		return it.at.Err()
	}
	return it.mem.Err()
}

// reqElements iterates over an array's elements, in memory or through the window.
type reqElements struct {
	win  bool
	at   jsonscan.ElementsAt
	b    []byte
	i    int
	done bool
	e    error
}

func (s *reqSrc) elements(p int64) reqElements {
	if s.w != nil {
		return reqElements{win: true, at: s.w.Elements(p)}
	}
	it := reqElements{b: s.b}
	i := jsonscan.SkipSpace(s.b, int(p))
	if i >= len(s.b) || s.b[i] != '[' {
		it.done, it.e = true, jsonscan.ErrSyntax
		return it
	}
	i = jsonscan.SkipSpace(s.b, i+1)
	if i < len(s.b) && s.b[i] == ']' {
		it.done = true
	}
	it.i = i
	return it
}

func (it *reqElements) next() (start, end int64, ok bool) {
	if it.win {
		return it.at.Next()
	}
	if it.done {
		return 0, 0, false
	}
	b := it.b
	s := it.i
	e, err := jsonscan.Skip(b, s)
	if err != nil {
		it.done, it.e = true, err
		return 0, 0, false
	}
	i := jsonscan.SkipSpace(b, e)
	switch {
	case i < len(b) && b[i] == ',':
		it.i = jsonscan.SkipSpace(b, i+1)
	case i < len(b) && b[i] == ']':
		it.done = true
	default:
		it.done, it.e = true, jsonscan.ErrSyntax
		return 0, 0, false
	}
	return int64(s), int64(e), true
}

func (it *reqElements) err() error {
	if it.win {
		return it.at.Err()
	}
	return it.e
}

// splicer builds the patched body: the body's own spans between the bytes the patch writes, spliced in
// the order of the body. A slot is a place bytes are written at once what goes there is known (an
// object's first members, after its members are read).
type splicer struct {
	b    []byte      // the body in memory, or
	src  io.ReaderAt // read through src, size bytes
	size int64
	segs []ibody.Segment
	last int64 // src[:last] is in segs
}

func newSplicer(s reqSrc, segs []ibody.Segment) splicer {
	if s.w != nil {
		return splicer{src: s.src, size: s.size, segs: segs}
	}
	return splicer{b: s.b, size: int64(len(s.b)), segs: segs}
}

func (sp *splicer) own(from, to int64) ibody.Segment {
	if sp.src != nil {
		return ibody.At(sp.src, from, to-from)
	}
	return ibody.Raw(sp.b[from:to])
}

func (sp *splicer) splice(start, end int64, with ...[]byte) {
	sp.segs = append(sp.segs, sp.own(sp.last, start))
	for _, w := range with {
		sp.segs = append(sp.segs, ibody.Raw(w))
	}
	sp.last = end
}

// slot reserves a place at p for bytes written later (fill); it returns the slot's index.
func (sp *splicer) slot(p int64) int {
	sp.splice(p, p)
	sp.segs = append(sp.segs, ibody.Raw(nil))
	return len(sp.segs) - 1
}

func (sp *splicer) fill(i int, b []byte) { sp.segs[i] = ibody.Raw(b) }

func (sp *splicer) body() ibody.Body {
	return ibody.New(append(sp.segs, sp.own(sp.last, sp.size))...)
}

// pathSeg is a place in the body: a member's name, or an element's index (name "").
type pathSeg struct {
	name  string
	index int
}

// reqWalk applies a patch's request edits to a body, in one pass over it. It lives on the stack of
// patchRequestJSON; what outlives it (the segments and the bytes it adds) is in the result's allocation.
//
// It holds no pointer into itself or into another stack variable, so that it stays on the stack: the
// escape analysis takes a pointer stored in what a callee may leak for one that escapes.
type reqWalk struct {
	src     reqSrc
	sp      splicer
	p       *patchcore.Compiled
	model   []byte
	dialect string
	path    []pathSeg
	// changes are recorded only where asked (recording): Spliced.Changes walks the body again for them
	changes   []patch.Change
	recording bool
	seenModel bool
	// reads is what Require and Capture read of the body's top level, where reading (a patch with either)
	reads   topReads
	reading bool
	// addFree is what is left of the result's room for the members the walk adds (splicedAlloc.adds)
	addFree []byte
}

// topReads is what Require and Capture read of a body's top level: the members captured (allocated at
// the first), and a bit for each required member the body has, by place in Compiled.Requires, seen
// counting them.
type topReads struct {
	captured *capturedAlloc
	required uint64
	seen     int
}

// splicedAlloc is a patched request in one allocation of at most 512 bytes (a size class whose objects
// need no header, much cheaper to allocate than the next): the Spliced returned, what its Changes walks
// again, and room for its segments and the members it adds (addRoom bytes in all), which spill to
// allocations of their own past it.
type splicedAlloc struct {
	out  patch.Spliced
	redo patchcore.Redo
	segs [8]ibody.Segment
	adds [addRoom]byte
}

const addRoom = 64

// capturedAlloc is the members a patch captured, in an allocation of their own: a patch without captures
// (most) is no larger for them.
type capturedAlloc struct {
	list []patchcore.Captured
	room [2]patchcore.Captured
}

// buffer is room for size bytes the walk adds: in the walk's own allocation while it lasts.
func (w *reqWalk) buffer(size int) []byte {
	if size <= len(w.addFree) {
		b := w.addFree[:0:size]
		w.addFree = w.addFree[size:]
		return b
	}
	return make([]byte, 0, size)
}

// marks are a bit for each of a node's edits or children: in a word for up to 64 (always, in practice),
// a list beyond.
type marks struct {
	bits uint64
	more []bool
}

func newMarks(n int) marks {
	if n > 64 {
		return marks{more: make([]bool, n)}
	}
	return marks{}
}

func (m *marks) get(i int) bool {
	if m.more != nil {
		return m.more[i]
	}
	return m.bits&(1<<i) != 0
}

func (m *marks) set(i int) {
	if m.more != nil {
		m.more[i] = true
		return
	}
	m.bits |= 1 << i
}

// maxRecorded is the length of the largest value a Change records (Before, After).
const maxRecorded = 256

func (w *reqWalk) record(op string, last string, index int, before, after []byte) {
	if !w.recording {
		return
	}
	if len(before) > maxRecorded {
		before = nil
	}
	if len(after) > maxRecorded {
		after = nil
	}
	w.add(op, last, index, before, after)
}

func (w *reqWalk) add(op string, last string, index int, before, after []byte) {
	w.changes = append(w.changes, patch.Change{Op: op, Path: w.pathTo(last, index), Before: before, After: after})
}

// pathTo is the path walked to and then to last (a member's name) or index (an element's), as a Change
// names it.
func (w *reqWalk) pathTo(last string, index int) string {
	if len(w.path) == 0 && index < 0 {
		return last // a member of the body's top: its name is the path
	}
	var b strings.Builder
	write := func(s pathSeg) {
		if s.name == "" {
			b.WriteByte('[')
			b.WriteString(strconv.Itoa(s.index))
			b.WriteByte(']')
			return
		}
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(s.name)
	}
	for _, s := range w.path {
		write(s)
	}
	if last != "" || index >= 0 {
		write(pathSeg{name: last, index: index})
	}
	return b.String()
}

// placeOr is the path walked to (place), or top at the body's top level.
func (w *reqWalk) placeOr(top string) string {
	if len(w.path) == 0 {
		return top
	}
	return w.place()
}

// place is the path walked to, as a Change names it.
func (w *reqWalk) place() string { return w.pathTo("", -1) }

// small is src[from:to] where it is a value a Change records; nil where it is longer, or where the walk
// records none.
func (w *reqWalk) small(from, to int64) ([]byte, error) {
	if !w.recording || to-from > maxRecorded {
		return nil, nil
	}
	return w.src.value(from, to)
}

// patchRequestJSON applies the patch's model, its request edits and EchoReasoning to the JSON object
// body read from s, which starts at start. The walk is on the stack; the result is one allocation (two
// with captures), and records no changes: its Changes walks the body again (redoChanges).
func patchRequestJSON(dialect string, s reqSrc, p *patchcore.Compiled, start int64) (*patch.Spliced, error) {
	a := &splicedAlloc{}
	var w reqWalk
	captured, err := w.walk(dialect, s, p, start, a)
	if err != nil {
		return nil, err
	}
	a.redo = patchcore.Redo{Dialect: dialect, Patch: p, Body: s.b, Src: s.src, Size: s.size, Start: start}
	patchcore.Spliced(&a.out, w.sp.body(), &a.redo, captured)
	return &a.out, nil
}

// walk walks the body into a (its segments and added bytes), giving what the patch captured.
func (w *reqWalk) walk(dialect string, s reqSrc, p *patchcore.Compiled, start int64, a *splicedAlloc) (*[]patchcore.Captured, error) {
	w.reading = p != nil && (len(p.Requires) > 0 || len(p.Captures) > 0)
	w.src, w.p, w.model, w.dialect = s, p, p.QuotedModel(), dialect
	w.sp = newSplicer(s, a.segs[:0])
	w.addFree = a.adds[:]
	var n *patchcore.ReqNode
	if p != nil {
		n = p.Request
	}
	if err := w.object(start, n, true, false); err != nil {
		return nil, err
	}
	if !w.reading {
		return nil, nil
	}
	r := &w.reads
	if r.seen != len(p.Requires) {
		for i, name := range p.Requires {
			if r.required&(1<<i) == 0 {
				return nil, fmt.Errorf("%s: the body names no %s", dialect, name)
			}
		}
	}
	if r.captured == nil {
		return nil, nil
	}
	return &r.captured.list, nil
}

// redoChanges walks the body of r again, recording the changes the patch makes to it (Spliced.Changes).
func redoChanges(r *patchcore.Redo) any {
	s := reqSrc{b: r.Body, src: r.Src, size: r.Size}
	if r.Src != nil {
		s.w = jsonscan.NewWindow(r.Src, r.Size)
		defer s.w.Release()
	}
	w := reqWalk{recording: true}
	if _, err := w.walk(r.Dialect, s, r.Patch, r.Start, new(splicedAlloc)); err != nil {
		return []patch.Change(nil) // the body is the one patched: a source read through src that now fails
	}
	if len(w.changes) == 0 {
		return []patch.Change(nil)
	}
	return append([]patch.Change(nil), w.changes...)
}

func init() { patchcore.Changes = redoChanges }

// top reads, of a member of the body's top level, what Require and Capture ask: whether it is required,
// and its value where it is captured; a captured member named twice is an error.
func (w *reqWalk) top(m *reqMember) error {
	r := &w.reads
	for i, name := range w.p.Requires {
		if !m.is(name) {
			continue
		}
		if r.required&(1<<i) != 0 {
			return fmt.Errorf("%s: the body names %s twice", w.dialect, name)
		}
		r.required |= 1 << i
		r.seen++
	}
	for _, name := range w.p.Captures {
		if !m.is(name) {
			continue
		}
		if r.captured == nil {
			r.captured = &capturedAlloc{}
			r.captured.list = r.captured.room[:0]
		}
		for _, c := range r.captured.list {
			if c.Name == name {
				return fmt.Errorf("%s: the body names %s twice", w.dialect, name)
			}
		}
		v, err := w.src.value(m.start, m.end)
		if err != nil {
			return err
		}
		r.captured.list = append(r.captured.list, patchcore.Captured{Name: name, Value: v})
	}
	return nil
}

// echo is what an assistant message of the history needs for EchoReasoning, gathered as its members are
// read.
type echo struct {
	assistant, has bool
	details, text  [2]int64
}

// object applies a node's edits to the object that starts at start and descends to its members' nodes;
// root: the body itself (its model, its messages' reasoning); msg: an element of the body's messages,
// read for EchoReasoning too.
func (w *reqWalk) object(start int64, n *patchcore.ReqNode, root, msg bool) error {
	firsts := hasFirst(n)
	slot := -1
	if firsts || msg && n != nil {
		slot = w.sp.slot(start + 1)
	}
	var seen, seenChild marks // the node's edits whose member is present, its children's
	if n != nil {
		seen, seenChild = newMarks(len(n.Edits)), newMarks(len(n.Children))
	}
	children := 0
	if n != nil {
		children = len(n.Children)
	}
	var ec echo
	kept := 0
	prevEnd, delFrom, lastEnd := int64(-1), int64(-1), int64(-1)
	it := w.src.members(start)
	for {
		m, ok := it.next()
		if !ok {
			break
		}
		lastEnd = m.end
		if root && m.is("model") {
			if w.seenModel {
				return fmt.Errorf("%s: the body names model twice", w.dialect)
			}
			w.seenModel = true
		}
		if root && w.reading {
			if err := w.top(&m); err != nil {
				return err
			}
		}
		if msg {
			if err := w.readEcho(&ec, &m); err != nil {
				return err
			}
		}
		for i := range children {
			if n.Children[i].Name == string(m.key) && n.Children[i].Name != "*" {
				if seenChild.get(i) {
					// the patch edits below it: which of the two a reader takes is not the patch's to say
					return fmt.Errorf("%s: %s: the object names %s twice", w.dialect, w.placeOr("the body"), m.key)
				}
				seenChild.set(i)
			}
		}
		if n.Deletes(m.key) {
			before, err := w.small(m.start, m.end)
			if err != nil {
				return err
			}
			w.record("delete", string(m.key), -1, before, nil)
			switch {
			case kept > 0:
				w.sp.splice(prevEnd, m.end)
			case delFrom < 0:
				delFrom = m.from
			}
			prevEnd = m.end
			continue
		}
		if delFrom >= 0 {
			w.sp.splice(delFrom, m.from)
			delFrom = -1
		}
		if err := w.member(n, &m, root, &seen); err != nil {
			return err
		}
		kept++
		prevEnd = m.end
	}
	if err := it.err(); err != nil {
		if root {
			return fmt.Errorf("%s: the request body is not a JSON object: %w", w.dialect, err)
		}
		return fmt.Errorf("%s: %s: %w", w.dialect, w.place(), err)
	}
	if delFrom >= 0 {
		w.sp.splice(delFrom, prevEnd)
	}
	// what is added: the sets and adds of members absent, and the objects their absent members' nodes
	// make, comma-separated, those that go first apart from those that go last; each list built in one
	// buffer, sized before it is written
	var first, last []byte
	nFirst, nLast := 0, 0
	if n != nil {
		sizeFirst, sizeLast := 1, 0 // the comma after the first ones
		for i, e := range n.Edits {
			if !seen.get(i) && (e.Op == patchcore.ReqSet || e.Op == patchcore.ReqAdd) {
				if size := len(e.Quoted) + len(e.Value) + 2; e.First {
					sizeFirst += size
				} else {
					sizeLast += size
				}
			}
		}
		for i, ch := range n.Children {
			if !seenChild.get(i) && n.Makes(ch) {
				if size := len(ch.Name) + len(ch.Create) + 4; ch.CreatesFirst() { // Quote may make it longer
					sizeFirst += size
				} else {
					sizeLast += size
				}
			}
		}
		add := func(toFirst bool, quoted []byte, name string, value []byte) {
			list, count, size := &last, &nLast, sizeLast
			if toFirst {
				list, count, size = &first, &nFirst, sizeFirst
			}
			if *list == nil {
				*list = w.buffer(size)
			}
			if *count > 0 || !toFirst && kept > 0 { // a first member's comma, where nothing is kept, is its own
				*list = append(*list, ',')
			}
			if quoted != nil {
				*list = append(*list, quoted...)
			} else {
				*list = patchcore.Quote(*list, name)
			}
			*list = append(append(*list, ':'), value...)
			*count++
		}
		for i, e := range n.Edits {
			if seen.get(i) || e.Op != patchcore.ReqSet && e.Op != patchcore.ReqAdd {
				continue
			}
			w.record("add", e.Name, -1, nil, e.Value)
			add(e.First, e.Quoted, "", e.Value)
		}
		for i, ch := range n.Children {
			if seenChild.get(i) || !n.Makes(ch) {
				continue
			}
			w.record("add", ch.Name, -1, nil, ch.Create)
			add(ch.CreatesFirst(), nil, ch.Name, ch.Create)
		}
	}
	if nLast > 0 {
		close := it.close(&w.src, start, lastEnd)
		w.sp.splice(close, close, last)
	}
	var echoed []byte
	if msg && ec.assistant && !ec.has && w.p.Echoes() {
		var err error
		if echoed, err = w.echoed(&ec); err != nil {
			return err
		}
	}
	if nFirst > 0 || echoed != nil {
		b := first
		if echoed != nil {
			if nFirst > 0 {
				b = append(b, ',')
			}
			b = append(b, echoed...)
		}
		if kept > 0 || nLast > 0 {
			b = append(b, ',')
		}
		if slot >= 0 {
			w.sp.fill(slot, b)
		} else {
			// an object with no node, read for EchoReasoning only: nothing was spliced inside it
			w.sp.splice(start+1, start+1, b)
		}
	}
	return nil
}

// member applies a node's edits to a member that is not deleted, and descends into its value.
func (w *reqWalk) member(n *patchcore.ReqNode, m *reqMember, root bool, seen *marks) error {
	if to := n.Renamed(m.key); to != nil {
		w.record("rename", string(m.key), -1, patchcore.Quote(nil, string(m.key)), to)
		w.sp.splice(m.from, m.from+int64(quotedLen(&w.src, m)), to)
	}
	if n != nil {
		for i := range n.Edits {
			if e := &n.Edits[i]; e.Name == string(m.key) && (e.Op == patchcore.ReqSet || e.Op == patchcore.ReqAdd || e.Op == patchcore.ReqReplace) {
				if seen.get(i) {
					// which of the two a reader takes is not the patch's to say: one edited may be one ignored
					return fmt.Errorf("%s: %s: the object names %s twice", w.dialect, w.placeOr("the body"), e.Name)
				}
				seen.set(i)
			}
		}
	}
	if e := n.Set(m.key); e != nil && e.Op != patchcore.ReqAdd {
		var before []byte
		same := m.end-m.start == int64(len(e.Value)) // a value of another length is another value, unread
		if same || m.end-m.start <= maxRecorded {
			var err error
			if before, err = w.src.value(m.start, m.end); err != nil {
				return err
			}
			same = same && bytes.Equal(before, e.Value)
		}
		if !same {
			op := "set"
			if e.Op == patchcore.ReqReplace {
				op = "replace"
			}
			if len(before) > maxRecorded {
				before = nil
			}
			w.record(op, string(m.key), -1, before, e.Value)
			w.sp.splice(m.start, m.end, e.Value)
		}
		return nil // the member's own edit holds over the edits below it
	}
	if root && w.model != nil && m.is("model") {
		if m.end-m.start > maxRecorded {
			w.record("model", "model", -1, nil, w.model)
			w.sp.splice(m.start, m.end, w.model)
			return nil
		}
		v, err := w.src.value(m.start, m.end)
		if err != nil {
			return err
		}
		if !bytes.Equal(v, w.model) {
			w.record("model", "model", -1, v, w.model)
			w.sp.splice(m.start, m.end, w.model)
		}
		return nil
	}
	child := n.MemberChild(string(m.key))
	echoes := root && w.p.Echoes() && m.is("messages") && w.src.mayHold(m.start, m.end, "reasoning")
	dels := n.DeletesValues(m.key)
	if child == nil && !echoes && !dels {
		return nil
	}
	c, err := w.src.byteAt(m.start)
	if err != nil {
		return err
	}
	w.path = append(w.path, pathSeg{name: string(m.key)})
	defer func() { w.path = w.path[:len(w.path)-1] }()
	objectEdits := child != nil && (len(child.Edits) > 0 || hasMemberChild(child))
	switch {
	case c == '[' && (dels || echoes || child.Child("*") != nil):
		if objectEdits {
			// the edits of the member's object, where it holds an array: not made
			before, err := w.small(m.start, m.end)
			if err != nil {
				return err
			}
			w.record("skipped", "", -1, before, nil)
		}
		return w.array(m.start, n, m.key, child.Child("*"), echoes)
	case c == '{' && objectEdits:
		return w.object(m.start, child, false, false)
	case child != nil || dels:
		// a place the patch edits below is no object (or array) here: not touched
		before, err := w.small(m.start, m.end)
		if err != nil {
			return err
		}
		w.record("skipped", "", -1, before, nil)
	}
	return nil
}

// array walks the array member of parent (name) spanning from start: its elements DeleteValue deletes
// are deleted; the others take the edits of each element's node (star) and, msgs, EchoReasoning.
func (w *reqWalk) array(start int64, parent *patchcore.ReqNode, name []byte, star *patchcore.ReqNode, msgs bool) error {
	it := w.src.elements(start)
	dels := parent.DeletesValues(name)
	kept := 0
	prevEnd, delFrom := int64(-1), int64(-1)
	for i := 0; ; i++ {
		es, ee, ok := it.next()
		if !ok {
			break
		}
		if dels {
			v, err := w.src.value(es, ee)
			if err != nil {
				return err
			}
			if parent.DeletesElement(name, v) {
				before := v
				if len(before) > maxRecorded {
					before = nil
				}
				w.record("delete_value", "", i, before, nil)
				switch {
				case kept > 0:
					w.sp.splice(prevEnd, ee)
				case delFrom < 0:
					delFrom = es
				}
				prevEnd = ee
				continue
			}
		}
		if delFrom >= 0 {
			w.sp.splice(delFrom, es)
			delFrom = -1
		}
		if star != nil || msgs {
			c, err := w.src.byteAt(es)
			if err != nil {
				return err
			}
			w.path = append(w.path, pathSeg{index: i})
			switch {
			case c == '{':
				err = w.object(es, star, false, msgs)
			case star != nil && c == '[' && star.Child("*") != nil:
				err = w.array(es, nil, nil, star.Child("*"), false)
			case star != nil:
				var before []byte
				if before, err = w.small(es, ee); err == nil {
					w.record("skipped", "", -1, before, nil)
				}
			}
			w.path = w.path[:len(w.path)-1]
			if err != nil {
				return err
			}
		}
		kept++
		prevEnd = ee
	}
	if err := it.err(); err != nil {
		return fmt.Errorf("%s: %s: %w", w.dialect, name, err)
	}
	if delFrom >= 0 {
		w.sp.splice(delFrom, prevEnd)
	}
	return nil
}

// readEcho notes what a member of a message tells EchoReasoning.
func (w *reqWalk) readEcho(ec *echo, m *reqMember) error {
	switch {
	case m.is("role"):
		ec.assistant = false
		if m.end-m.start == int64(len(assistantRole)) {
			v, err := w.src.value(m.start, m.end)
			if err != nil {
				return err
			}
			ec.assistant = bytes.Equal(v, assistantRole)
		}
	case m.is("reasoning_content"):
		ec.has = true
	case m.is("reasoning_details"):
		ec.details = [2]int64{m.start, m.end}
	case m.is("reasoning") && m.end-m.start > 1:
		c, err := w.src.byteAt(m.start)
		if err != nil {
			return err
		}
		if c == '"' {
			ec.text = [2]int64{m.start, m.end}
		}
	}
	return nil
}

// echoed is the reasoning_content member EchoReasoning writes first in an assistant message, nil where
// the message has no reasoning text.
func (w *reqWalk) echoed(ec *echo) ([]byte, error) {
	var s string
	if ec.details[1] > ec.details[0] {
		b, err := w.src.value(ec.details[0], ec.details[1])
		if err != nil {
			return nil, err
		}
		s = detailsText(b)
	}
	if s == "" && ec.text[1] > ec.text[0] {
		b, err := w.src.value(ec.text[0], ec.text[1])
		if err != nil {
			return nil, err
		}
		s, _ = jsonscan.String(b)
	}
	if s == "" {
		return nil, nil
	}
	q := patchcore.Quote(nil, s)
	w.record("echo_reasoning", "reasoning_content", -1, nil, q)
	return member(reasoningContentKey[:len(reasoningContentKey)-1], q), nil
}

// member is "name":value, name quoted.
func member(quoted, value []byte) []byte {
	b := make([]byte, 0, len(quoted)+1+len(value))
	return append(append(append(b, quoted...), ':'), value...)
}

// quotedLen is the length of a member's key as written, its quotes included.
func quotedLen(s *reqSrc, m *reqMember) int {
	// the key ends at the colon before the value: the key's closing quote is the last quote before it
	if s.w == nil {
		i := bytes.LastIndexByte(s.b[m.from:m.start], '"')
		return i + 1
	}
	b, _ := s.w.Append(nil, m.from, m.start)
	return bytes.LastIndexByte(b, '"') + 1
}

func hasFirst(n *patchcore.ReqNode) bool {
	if n == nil {
		return false
	}
	for _, e := range n.Edits {
		if e.First && (e.Op == patchcore.ReqSet || e.Op == patchcore.ReqAdd) {
			return true
		}
	}
	for _, ch := range n.Children {
		if n.Makes(ch) && ch.CreatesFirst() {
			return true
		}
	}
	return false
}

// hasMemberChild reports whether a node has a member's node below it (not only an array's elements').
func hasMemberChild(n *patchcore.ReqNode) bool {
	for _, ch := range n.Children {
		if ch.Name != "*" {
			return true
		}
	}
	return false
}
