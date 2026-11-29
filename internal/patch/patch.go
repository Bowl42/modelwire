// Package patch applies a patch.Patch to a dialect's responses without decoding them: each codec
// describes, as Shapes, where its response bodies and stream events name the model, ids and usage, and
// which members it reads; the package scans the JSON along those shapes (internal/jsonscan) and splices
// in only what the patch changes. A value it does not change keeps its bytes and is not copied; an
// object it changes keeps its members' order and the bytes of the members it does not change.
package patch

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patchcore"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

// Role is what a value is to a patch.
type Role int

const (
	Plain Role = iota
	Model      // a string naming the model
	ID         // a string id the response gives itself, a message, an item or a tool call
	Usage      // the usage object
)

// Shape is the form of a JSON value as a patch needs it.
type Shape struct {
	Role Role
	// Kind is the kind of object, for the patch's edits; a Usage shape is of kind usage.
	Kind pub.Kind
	// Members are the members of an object the codec reads, each with its shape (nil: a leaf, kept as it
	// is). An object with no Members and no Types is not walked.
	Members map[string]*Shape
	// Open keeps the members not in Members under Patch.Standard: the codec keeps them whole.
	Open bool
	// Items is the shape of an array's elements.
	Items *Shape
	// Types gives the shape of an object by the value of its member TypeKey ("type" when empty); an
	// object of another type is not walked.
	Types   map[string]*Shape
	TypeKey string
	// Mirror marks a Chat Completions message or delta, whose reasoning Patch.MirrorReasoning mirrors.
	Mirror bool

	done atomic.Bool // sum is made (makeSummaries)
	sum  summary
}

// summary is what a shape's value holds anywhere inside it, so that a walk skips what a patch cannot
// change.
type summary struct {
	model, id, usage, strict, mirror bool
	kinds                            map[pub.Kind]bool
	// children are the shapes of the members that have one, names their names, and needles their names
	// with the quote that closes them, for a byte search before a walk
	children []*Shape
	names    []string
	needles  [][]byte
	// modelName is the name of the member that names the model ("" when none does)
	modelName string
}

// summary is what the shape's value holds anywhere inside it, made once (the check inlined, so that a
// walk asking for it pays a load).
func (sh *Shape) summary() *summary {
	if sh.done.Load() {
		return &sh.sum
	}
	makeSummaries(sh)
	return &sh.sum
}

// summaries serializes the making of shapes' summaries.
var summaries sync.Mutex

// makeSummaries makes the summaries of a shape and of every shape inside it that has none yet, children
// first, iterating over a list rather than recursing: a summary first asked for deep in a scan takes no
// stack of its own beyond this frame's.
func makeSummaries(root *Shape) {
	summaries.Lock()
	defer summaries.Unlock()
	type entry struct {
		sh       *Shape
		expanded bool // its children pushed
	}
	stack := []entry{{sh: root}}
	for len(stack) > 0 {
		e := &stack[len(stack)-1]
		sh := e.sh
		if sh.done.Load() {
			stack = stack[:len(stack)-1]
			continue
		}
		if !e.expanded {
			e.expanded = true
			for _, c := range sh.Members {
				if c != nil && !c.done.Load() {
					stack = append(stack, entry{sh: c})
				}
			}
			for _, c := range sh.Types {
				if c != nil && !c.done.Load() {
					stack = append(stack, entry{sh: c})
				}
			}
			if c := sh.Items; c != nil && !c.done.Load() {
				stack = append(stack, entry{sh: c})
			}
			continue
		}
		stack = stack[:len(stack)-1]
		sh.makeSummary()
	}
}

// makeSummary makes a shape's summary from its children's, which are made.
func (sh *Shape) makeSummary() {
	s := &sh.sum
	s.kinds = map[pub.Kind]bool{}
	add := func(c *Shape) {
		if c == nil {
			return
		}
		x := &c.sum
		s.model, s.id, s.usage, s.strict = s.model || x.model, s.id || x.id, s.usage || x.usage, s.strict || x.strict
		s.mirror = s.mirror || x.mirror
		for k := range x.kinds {
			s.kinds[k] = true
		}
	}
	switch sh.Role {
	case Model:
		s.model = true
	case ID:
		s.id = true
	case Usage:
		s.usage = true
		s.kinds[pub.Usage] = true
	}
	if sh.Kind != "" {
		s.kinds[sh.Kind] = true
	}
	s.strict = s.strict || sh.Members != nil && !sh.Open
	s.mirror = s.mirror || sh.Mirror
	for n, c := range sh.Members {
		add(c)
		if c != nil && c.Role == Model {
			s.modelName = n
		}
		if c != nil {
			s.children = append(s.children, c)
			s.names = append(s.names, n)
			s.needles = append(s.needles, []byte(n+`"`))
		}
	}
	for _, c := range sh.Types {
		add(c)
	}
	add(sh.Items)
	sh.done.Store(true)
}

// touches reports whether a patch can change anything in a value of the shape.
func (w *walker) touches(sh *Shape) bool { return touches(w.p, w.add, sh) }

func touches(p *patchcore.Compiled, add []pub.Member, sh *Shape) bool {
	if sh == nil {
		return false
	}
	s := sh.summary()
	if p.ModelID() != "" && s.model || p.IDs() != nil && s.id || len(add) > 0 && s.usage || p.Strips() && s.strict ||
		p.Mirrors() && s.mirror {
		return true
	}
	for _, k := range p.EditedKinds() {
		if s.kinds[pub.Kind(k.Kind)] {
			return true
		}
	}
	return false
}

// Leaf is a value kept as it is.
var Leaf *Shape

// opaque is an object whose members are not walked.
var opaque = &Shape{}

// Obj is an object of a kind reading the members named, each a leaf unless given in shapes.
func Obj(kind pub.Kind, names []string, shapes map[string]*Shape) *Shape {
	m := map[string]*Shape{}
	for _, n := range names {
		m[n] = Leaf
	}
	for n, s := range shapes {
		m[n] = s
	}
	return &Shape{Kind: kind, Members: m}
}

// List is an array of values of one shape.
func List(of *Shape) *Shape { return &Shape{Items: of} }

// Spec is a dialect's shapes.
type Spec struct {
	// Body is the shape of a whole response body.
	Body *Shape
	// Event is the shape of a stream event's data; nil: the event is not touched.
	Event func(ev wire.RawEvent) *Shape
	// UsageAt is the top-level member of a body that holds its usage, which DecodeUsage reads (a null
	// one is none); "" where the usage is not one member (BodyUsage).
	UsageAt     string
	DecodeUsage func(raw []byte) (*neutral.Usage, error)
	// BodyUsage reads the usage of a body whose counts are not one member (a model's own body format);
	// nil: the body reports none, or UsageAt says where.
	BodyUsage func(body []byte) (*neutral.Usage, error)
	// Reasoning are the places a body carries reasoning (any of them marks it); none: the dialect's
	// bodies carry none.
	Reasoning []Mark
	// Identity is what makes a body the dialect's: top-level members every answer of it carries, as its
	// API reference documents them (Anthropic's "type": "message", a Chat Completions body's choices).
	// ScanBody refuses a body that is not a JSON object, or that misses one of them, with an error
	// wrapping wire.ErrNotDialectBody; it reads them in the one pass it reads the usage and the model in.
	// Empty: any JSON object is the dialect's.
	Identity []Ident
	// BodyStop reads why a body's answer stopped, as the dialect's decoder reads it, and where the
	// dialect's own word for it is (wire.BodyScan.Stop, StopAt); nil: the dialect's answers state none.
	BodyStop func(body []byte) (neutral.StopReason, wire.Span)
}

// Ident is one top-level member a body of a dialect carries: one of Names (alternatives: a body carries
// at least one of them) with a value other than null and, where Values is set, one of Values (raw JSON:
// "\"message\"").
type Ident struct {
	Names  []string
	Values []string
}

// Is is the Ident of one member with one of the values given (raw JSON); none: any value but null.
func Is(name string, values ...string) Ident { return Ident{Names: []string{name}, Values: values} }

// AnyOf is the Ident of one member of several: the body carries at least one of them, not null.
func AnyOf(names ...string) Ident { return Ident{Names: names} }

// meets reports whether a member meets the ident.
func (id *Ident) meets(m jsonscan.Member, v []byte) bool {
	if !slices.ContainsFunc(id.Names, m.Is) || jsonscan.IsNull(v) {
		return false
	}
	return len(id.Values) == 0 || slices.Contains(id.Values, string(v))
}

// String says what the ident asks for, for an error.
func (id *Ident) String() string {
	var b strings.Builder
	for i, n := range id.Names {
		if i > 0 {
			b.WriteString(" or ")
		}
		b.WriteString(strconv.Quote(n))
	}
	if len(id.Values) > 0 {
		b.WriteString(": ")
		b.WriteString(strings.Join(id.Values, " or "))
	}
	return b.String()
}

// Mark is a place in a body that marks reasoning: an object reached by Path (member names, "[]" for every
// element of an array) one of whose Members is one of Values (raw JSON: "\"thinking\"", "true"), or
// begins with Prefix (raw JSON: "\"<reasoning>"), or, with neither, is there with a value other than
// null, "", [], {} and false.
type Mark struct {
	Path    []string
	Members []string
	Values  []string
	Prefix  string
}

// BodyReasoning reports whether a body carries reasoning, by a narrow scan of the places Reasoning names
// (wire.BodyPatcher.BodyReasoning).
func (s *Spec) BodyReasoning(body []byte) (bool, error) {
	for i := range s.Reasoning {
		ok, err := s.Reasoning[i].in(body, jsonscan.SkipSpace(body, 0), 0)
		if ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// in reports whether the value at d[at] holds the mark from path step k on.
func (m *Mark) in(d []byte, at, k int) (bool, error) {
	if at >= len(d) {
		return false, nil
	}
	var c jsonscan.Cursor
	switch {
	case k == len(m.Path):
		if d[at] != '{' {
			return false, nil
		}
		c.Reset(d, at)
		for {
			key, vs, ok := c.Next()
			if !ok {
				return false, c.Err()
			}
			end := c.Skip()
			if slices.ContainsFunc(m.Members, func(n string) bool { return jsonscan.Is(key, n) }) && m.marks(d[vs:end]) {
				return true, nil
			}
		}
	case m.Path[k] == "[]":
		if d[at] != '[' {
			return false, nil
		}
		c.Reset(d, at)
		for {
			_, vs, ok := c.Next()
			if !ok {
				return false, c.Err()
			}
			if found, err := m.in(d, vs, k+1); found || err != nil {
				return found, err
			}
			c.Skip()
		}
	default:
		if d[at] != '{' {
			return false, nil
		}
		c.Reset(d, at)
		for {
			key, vs, ok := c.Next()
			if !ok {
				return false, c.Err()
			}
			if jsonscan.Is(key, m.Path[k]) {
				return m.in(d, vs, k+1)
			}
			c.Skip()
		}
	}
}

func (m *Mark) marks(v []byte) bool {
	v = bytes.TrimSpace(v)
	if m.Prefix != "" {
		return bytes.HasPrefix(v, []byte(m.Prefix))
	}
	if len(m.Values) == 0 {
		return Filled(v) && string(v) != "false"
	}
	return slices.Contains(m.Values, string(v))
}

// PatchBody applies a patch to a response body, adding the members add to its usage object; the result
// is built in dst (from dst[:0]) where the body changes, else it is body.
func (s *Spec) PatchBody(dst, body []byte, pp *pub.Patch, add []pub.Member) ([]byte, error) {
	p := patchcore.Of(pp)
	if err := p.Err(); err != nil {
		return nil, err
	}
	if !touches(p, add, s.Body) {
		return body, nil
	}
	w := getWalker(p, add)
	defer putWalker(w)
	if err := w.top(body, s.Body, nil); err != nil {
		return nil, err
	}
	if len(w.ops) == 0 {
		return body, nil
	}
	return w.emit(dst[:0], body, nil), nil
}

// ScanBody reads a response body's usage (or why it cannot be read, BodyScan.UsageErr) and the model it
// names (the top-level member the Body shape marks Model), and checks that it is the dialect's
// (Identity), in one pass over its top-level members (wire.BodyPatcher.ScanBody). A member named twice
// is read as a decoder reads it: the last one holds (a null too).
func (s *Spec) ScanBody(body []byte) (wire.BodyScan, error) {
	if i := jsonscan.SkipSpace(body, 0); i >= len(body) || body[i] != '{' {
		return wire.BodyScan{}, fmt.Errorf("%w: not a JSON object", wire.ErrNotDialectBody)
	}
	if !jsonscan.OneValue(body) {
		// two values run together, or one cut short: the scan stops once it has what it reads, and
		// would take the head of such a body (its usage least of all) for the answer
		return wire.BodyScan{}, fmt.Errorf("%w: not one JSON value", wire.ErrNotDialectBody)
	}
	names := 0
	for j := range s.Identity {
		names += len(s.Identity[j].Names)
	}
	if names > 64 {
		return wire.BodyScan{}, fmt.Errorf("patch: more than 64 identifying member names")
	}
	model := s.Body.modelMember()
	var out wire.BodyScan
	var usage []byte
	// met: the idents' names, all in order, whose last occurrence meets their ident
	var met uint64
	it := jsonscan.Open(body)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		switch {
		case s.UsageAt != "" && m.Is(s.UsageAt):
			usage = body[m.Start:m.End]
		case model != "" && m.Is(model):
			out.Model = wire.StringSpan(body, m.Start, m.End) // none where the last is no string
		}
		k := 0
		for j := range s.Identity {
			id := &s.Identity[j]
			for _, n := range id.Names {
				if m.Is(n) {
					if id.meets(m, body[m.Start:m.End]) {
						met |= 1 << k
					} else {
						met &^= 1 << k
					}
				}
				k++
			}
		}
	}
	missing, k := -1, 0
	for j := range s.Identity {
		n := len(s.Identity[j].Names)
		if met>>k&(1<<n-1) == 0 {
			missing = j
			break
		}
		k += n
	}
	if err := it.Err(); err != nil {
		return wire.BodyScan{}, fmt.Errorf("%w: %w", wire.ErrNotDialectBody, err)
	}
	if missing >= 0 {
		return wire.BodyScan{}, fmt.Errorf("%w: no top-level %s", wire.ErrNotDialectBody, s.Identity[missing].String())
	}
	// a usage that cannot be read is the body's UsageErr, never its error: the body is forwarded whole
	switch {
	case usage != nil && !jsonscan.IsNull(bytes.TrimSpace(usage)):
		u, err := s.DecodeUsage(usage)
		usage = usage[:len(usage):len(usage)] // the body's own bytes
		switch {
		case err != nil:
			out.UsageErr, out.UnreadUsage = err, usage
		case u != nil:
			u.Raw, out.Usage = usage, u
		}
	case s.BodyUsage != nil:
		u, err := s.BodyUsage(body)
		if err != nil {
			out.UsageErr = err
		} else {
			out.Usage = u
		}
	}
	if s.BodyStop != nil {
		out.Stop, out.StopAt = s.BodyStop(body)
	}
	return out, nil
}

// ReportsModel reports whether the dialect's answers name the model they are made by: its body shape has
// a member that does (wire.BodyPatcher.ReportsModel).
func (s *Spec) ReportsModel() bool { return s.Body.modelMember() != "" }

// modelMember is the name of the member of an object shape that names the model; "" when none does.
func (sh *Shape) modelMember() string {
	if sh == nil {
		return ""
	}
	return sh.summary().modelName
}

// PatchEvent applies a patch to a stream event's data (wire.Patcher.PatchEvent): the event is walked
// once, the changes collected as splices, and the patched data appended to dst in one copy.
func (s *Spec) PatchEvent(dst []byte, ev wire.RawEvent, pp *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	p := patchcore.Of(pp)
	if err := p.Err(); err != nil {
		return wire.Patched{}, err
	}
	sh := s.shape(ev)
	// the edits of the event's own top-level object, whatever the shape holds
	top := p.Edits(string(pub.Event))
	if sh == nil && !top.None() && !ev.Comment {
		// an object of no shape the dialect names (an event it does not document, an event cut short):
		// its top-level object's edits hold for it all the same
		if i := jsonscan.SkipSpace(ev.Data, 0); i < len(ev.Data) && ev.Data[i] == '{' {
			sh = unknownEvent
		}
	}
	if sh == nil || !touches(p, add, sh) && top.None() {
		return wire.Patched{}, nil
	}
	w := getWalker(p, add)
	err := w.top(ev.Data, sh, top)
	var out wire.Patched
	if err == nil {
		out.TextDependent = w.textDependent
		if len(w.ops) > 0 {
			out.Data = w.emit(dst, ev.Data, spans)
		}
	}
	putWalker(w)
	return out, err
}

// unknownEvent is the shape of an event the dialect names none for: nothing below its top level.
var unknownEvent = &Shape{}

func (s *Spec) shape(ev wire.RawEvent) *Shape {
	if ev.Comment || s.Event == nil {
		return nil
	}
	i := jsonscan.SkipSpace(ev.Data, 0)
	if i >= len(ev.Data) || ev.Data[i] != '{' && ev.Data[i] != '[' {
		return nil // an end marker ([DONE])
	}
	return s.Event(ev)
}

// An op is one splice of a walk: d[start:end] is replaced, as kind says.
type op struct {
	start, end int
	kind       opKind
	b          []byte // opBytes: the replacement
	// opInsert: the members to insert before the closing brace at start: the edits' sets and the members
	// to add not seen in the object (seen, by index: the sets', then add's), after a comma when comma
	ed    *patchcore.Edits
	usage bool
	seen  uint64
	comma bool
	// opMirror: the reasoning text to write as the members the object lacks (missing), after a comma
	// when comma
	text    []byte
	missing uint8
}

type opKind uint8

const (
	opBytes  opKind = iota // replaced by b
	opDelete               // removed
	opID                   // a string id, replaced by its mapping
	opInsert               // members inserted
	opMirror               // reasoning members inserted
)

// The reasoning members of a Chat Completions message.
const (
	hasReasoningContent = 1 << iota
	hasReasoning
	hasDetails
	allReasoning = hasReasoningContent | hasReasoning | hasDetails
)

// walker walks one JSON value along a shape, collecting the splices a patch makes in order of position;
// emit then copies the value once with them. Walkers are pooled with their splice lists, so that a walk
// allocates nothing.
type walker struct {
	p             *patchcore.Compiled
	add           []pub.Member
	ops           []op
	textDependent bool
	// levels are the states of the objects being walked, depth of them in use (walker.object)
	levels []*level
	depth  int
	// joined holds the edits of an object of two kinds (an event's top-level object of another kind)
	joined patchcore.Edits
}

var walkers = sync.Pool{New: func() any { return &walker{ops: make([]op, 0, 16)} }}

func getWalker(p *patchcore.Compiled, add []pub.Member) *walker {
	w := walkers.Get().(*walker)
	w.p, w.add, w.ops, w.textDependent = p, add, w.ops[:0], false
	return w
}

func putWalker(w *walker) {
	if cap(w.ops) > 256 {
		return // an outlier's list is not kept
	}
	clear(w.ops)
	w.joined.Reset()
	w.depth = 0
	w.p, w.add, w.ops = nil, nil, w.ops[:0]
	walkers.Put(w)
}

// top walks the outermost value: an object the walk may leave once nothing more in it can change. event
// are the edits of a stream event's own top-level object (kind event; nil for a body), which apply to
// the outermost object whatever its shape.
func (w *walker) top(d []byte, sh *Shape, event *patchcore.Edits) error {
	if sh == nil {
		return nil
	}
	i := jsonscan.SkipSpace(d, 0)
	if !event.None() && i < len(d) && d[i] == '{' {
		_, err := w.object(d, i, sh, true, event)
		return err
	}
	if !w.touches(sh) {
		return nil
	}
	_, err := w.walk(d, i, sh, true)
	return err
}

// emit appends d with the walk's splices to out; spans of d are moved to where their bytes are in what
// is appended, and a span a splice changes is set to {-1, -1}.
func (w *walker) emit(out, d []byte, spans []wire.Span) []byte {
	base := len(out)
	last := 0
	var placed uint64
	for i := range w.ops {
		o := &w.ops[i]
		placed |= moveSpans(spans, last, o.start, len(out)-base-last)
		out = append(out, d[last:o.start]...)
		switch o.kind {
		case opBytes:
			out = append(out, o.b...)
		case opID:
			out = w.mapID(out, d[o.start:o.end])
		case opInsert:
			out = w.insert(out, o)
		case opMirror:
			out = mirror(out, o)
		}
		last = o.end
	}
	placed |= moveSpans(spans, last, len(d), len(out)-base-last)
	for i := range spans {
		if placed&(1<<i) == 0 {
			spans[i] = wire.Span{Start: -1, End: -1}
		}
	}
	return append(out, d[last:]...)
}

// moveSpans moves the spans that lie within d[from:to] by delta, reporting which (by index; spans past
// the 64th are not moved).
func moveSpans(spans []wire.Span, from, to, delta int) uint64 {
	var placed uint64
	for i := range min(len(spans), 64) {
		if spans[i].Start >= from && spans[i].End <= to && placed&(1<<i) == 0 {
			spans[i].Start += delta
			spans[i].End += delta
			placed |= 1 << i
		}
	}
	return placed
}

// mapID appends the mapping of a JSON string id, quoted.
func (w *walker) mapID(out, v []byte) []byte {
	id := v[1 : len(v)-1]
	if bytes.IndexByte(id, '\\') >= 0 {
		s, ok := jsonscan.String(v)
		if !ok {
			return append(out, v...)
		}
		id = []byte(s)
	}
	out = append(out, '"')
	at := len(out)
	out = w.p.IDs().Map(out, id)
	if needsEscape(out[at:]) {
		s := string(out[at:])
		out = patchcore.Quote(out[:at-1], s)
		return out
	}
	return append(out, '"')
}

// needsEscape reports whether b holds a byte JSON escapes in a string.
func needsEscape(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c == '"' || c == '\\' {
			return true
		}
	}
	return false
}

// insert appends the members an insert op adds.
func (w *walker) insert(out []byte, o *op) []byte {
	comma := o.comma
	sets := o.ed.Sets()
	for i, x := range sets {
		if o.seen&(1<<i) != 0 {
			continue
		}
		v := x.Value
		if o.usage {
			if j := addIndex(w.add, x.Name); j >= 0 {
				v = w.add[j].Value
			}
		}
		out = member(out, comma, x.Name, v)
		comma = true
	}
	if o.usage {
		for j, x := range w.add {
			if o.seen&(1<<(len(sets)+j)) != 0 || o.ed.SetIndex([]byte(x.Name)) >= 0 {
				continue
			}
			out = member(out, comma, x.Name, x.Value)
			comma = true
		}
	}
	return out
}

// member appends a member, after a comma when comma.
func member(out []byte, comma bool, name string, v []byte) []byte {
	if comma {
		out = append(out, ',')
	}
	out = append(patchcore.Quote(out, name), ':')
	return append(out, v...)
}

func addIndex(add []pub.Member, name string) int {
	for j := range add {
		if add[j].Name == name {
			return j
		}
	}
	return -1
}

// mirror appends the reasoning members a mirror op adds.
func mirror(out []byte, o *op) []byte {
	comma := o.comma
	for _, m := range [...]struct {
		bit  uint8
		name string
	}{{hasReasoningContent, `"reasoning_content":`}, {hasReasoning, `"reasoning":`}, {hasDetails, `"reasoning_details":`}} {
		if o.missing&m.bit == 0 {
			continue
		}
		if comma {
			out = append(out, ',')
		}
		comma = true
		out = append(out, m.name...)
		if m.bit == hasDetails {
			out = append(append(append(out, `[{"type":"reasoning.text","text":`...), o.text...), "}]"...)
		} else {
			out = append(out, o.text...)
		}
	}
	return out
}

// walk walks the value at d[i] along a shape and returns where it ends; with top set, the end is not
// needed: the walk may stop once nothing more in the value can change, returning -1 (and nothing after
// the value changes either).
func (w *walker) walk(d []byte, i int, sh *Shape, top bool) (int, error) {
	if sh == nil || !w.touches(sh) {
		if top {
			return -1, nil
		}
		return jsonscan.Skip(d, i)
	}
	if i >= len(d) {
		return 0, jsonscan.ErrSyntax
	}
	switch c := d[i]; {
	case c == '{' && sh.Role != Model && sh.Role != ID:
		return w.object(d, i, sh, top, nil)
	case c == '[' && sh.Role != Model && sh.Role != ID:
		return w.array(d, i, sh)
	}
	return w.leaf(d, i, sh)
}

// intoObject reports whether walk would walk the value at d[i] as an object (object): the members of
// an object and the items of a list call object for such a value themselves, so that a level of the
// walk holds one frame on the stack, not two.
func (w *walker) intoObject(d []byte, i int, sh *Shape) bool {
	return sh != nil && i < len(d) && d[i] == '{' && sh.Role != Model && sh.Role != ID && w.touches(sh)
}

// leaf walks a value the walk does not go into: a model or an id it may replace, else skipped.
//
//go:noinline
func (w *walker) leaf(d []byte, i int, sh *Shape) (int, error) {
	end, err := jsonscan.Skip(d, i)
	if err != nil || d[i] != '"' {
		return end, err
	}
	switch sh.Role {
	case Model:
		if q := w.p.QuotedModel(); q != nil && !bytes.Equal(d[i:end], q) {
			w.replace(i, end, q)
		}
	case ID:
		if w.p.IDs() != nil {
			w.mapIDAt(i, end)
		}
	}
	return end, nil
}

func (w *walker) array(d []byte, i int, sh *Shape) (int, error) {
	if sh.Items == nil {
		return jsonscan.Skip(d, i)
	}
	i = jsonscan.SkipSpace(d, i+1)
	if i < len(d) && d[i] == ']' {
		return i + 1, nil
	}
	for i < len(d) {
		var end int
		var err error
		if w.intoObject(d, i, sh.Items) {
			end, err = w.object(d, i, sh.Items, false, nil) // as walk would, without its frame
		} else {
			end, err = w.walk(d, i, sh.Items, false)
		}
		if err != nil {
			return 0, err
		}
		i = jsonscan.SkipSpace(d, end)
		switch {
		case i >= len(d):
		case d[i] == ']':
			return i + 1, nil
		case d[i] == ',':
			i = jsonscan.SkipSpace(d, i+1)
			continue
		}
		break
	}
	return 0, jsonscan.ErrSyntax
}

// object walks the object at d[i] along a shape; event, when not nil, are edits it takes beside those of
// its kind (an event's top-level object: walker.top).
//
// The walk recurses into the members it walks: each level holds on the stack no more than this frame and
// walk's, its state in the walker (level), its work between the members it walks done in functions of
// their own (level.next, level.walked), so that a deep value needs little stack.
func (w *walker) object(d []byte, i int, sh *Shape, top bool, event *patchcore.Edits) (int, error) {
	l := w.push()
	if l.open(w, d, i, sh, top, event) {
		for l.next(w, d) {
			var ve int
			var err error
			if w.intoObject(d, l.vs, l.child) {
				ve, err = w.object(d, l.vs, l.child, l.last, nil) // as walk would, without its frame
			} else {
				ve, err = w.walk(d, l.vs, l.child, l.last)
			}
			if err != nil || ve < 0 {
				l.stopped(ve, err)
				break
			}
			l.walked(w, d, ve)
		}
	}
	return w.pop()
}

// level is the state of an object's walk (walker.object), kept in the walker.
type level struct {
	sh                    *Shape
	ed                    *patchcore.Edits
	usage, strip, mirrors bool
	adds                  int
	// pending counts the members left to walk where the walk stops once it has seen them (else -1);
	// np is how many touched names
	pending, np int
	touched     [4]string
	seen        uint64
	kept        int
	prevEnd     int // the end of the member before
	delFrom     int // the start of the members deleted before any is kept
	m           mirroring
	// the member being walked: its name, and its value's start, shape and whether it is the last to walk
	key   []byte
	vs    int
	child *Shape
	last  bool
	// i is where the walk is; closeAt the object's closing brace once seen; end and err the walk's
	// result once next returns false
	i, closeAt int
	end        int
	err        error
}

// push takes the next level of the walk.
func (w *walker) push() *level {
	if w.depth == len(w.levels) {
		w.levels = append(w.levels, new(level))
	}
	l := w.levels[w.depth]
	w.depth++
	return l
}

// pop gives the level back, holding nothing of the value walked, and returns its walk's result.
func (w *walker) pop() (int, error) {
	w.depth--
	l := w.levels[w.depth]
	end, err := l.end, l.err
	*l = level{}
	return end, err
}

// stopped ends the walk at a member whose walk failed (err) or stopped (ve -1: nothing after changes).
//
//go:noinline
func (l *level) stopped(ve int, err error) {
	if err != nil {
		l.end, l.err = 0, memberErr(l.key, err)
		return
	}
	l.end = ve
}

// open starts the walk of an object at d[i]: false, with its end and error, where there is nothing to
// walk in it (its end; -1 where a top-level walk may stop).
//
//go:noinline
func (l *level) open(w *walker, d []byte, i int, sh *Shape, top bool, event *patchcore.Edits) bool {
	if sh.Types != nil {
		if sh, l.end, l.err = w.typed(d, i, sh, event); sh == nil || l.err != nil {
			return false
		}
	}
	l.sh, l.usage = sh, sh.Role == Usage
	kind := sh.Kind
	if l.usage {
		kind = pub.Usage
	}
	l.ed = w.p.Edits(string(kind))
	if event != nil {
		l.ed = w.joined.Join(l.ed, event)
	}
	if l.usage {
		l.adds = len(w.add)
	}
	if sh.Members == nil && l.ed.None() && l.adds == 0 {
		l.end, l.err = jsonscan.Skip(d, i)
		return false
	}
	if len(l.ed.Sets())+l.adds > 64 {
		l.err = errTooManySets
		return false
	}
	l.strip = w.p.Strips() && !sh.Open && sh.Members != nil
	l.mirrors = sh.Mirror && w.p.Mirrors()
	// with nothing to strip, edit or mirror here, the walk can stop once every member the patch may change
	// has been seen: the rest of the object is not even scanned
	l.pending = -1
	if top && !l.strip && !l.mirrors && l.ed.None() && l.adds == 0 {
		if l.pending = w.toWalk(d[i:], sh, &l.touched); l.pending == 0 {
			l.end = -1
			return false
		}
	}
	l.np = l.pending
	l.prevEnd, l.delFrom, l.closeAt = -1, -1, -1
	l.i = jsonscan.SkipSpace(d, i+1)
	if l.i < len(d) && d[l.i] == '}' {
		l.closeAt = l.i
	}
	return true
}

// next goes on with the object's members, editing those it can without walking their values: true,
// with the member to walk (key, vs, child, last), at one whose value is to be walked; false at the end
// of the walk (end, err).
//
//go:noinline
func (l *level) next(w *walker, d []byte) bool {
	if l.err != nil {
		return false // the member walked last was not followed by another or the end (walked)
	}
	for l.closeAt < 0 {
		if l.pending == 0 {
			l.end = -1
			return false
		}
		i := l.i
		if i >= len(d) || d[i] != '"' {
			return l.fail(jsonscan.ErrSyntax)
		}
		from := i
		kend, err := jsonscan.Skip(d, i)
		if err != nil {
			return l.fail(err)
		}
		key := d[i+1 : kend-1]
		if bytes.IndexByte(key, '\\') >= 0 {
			if name, ok := jsonscan.String(d[i:kend]); ok {
				key = []byte(name)
			}
		}
		i = jsonscan.SkipSpace(d, kend)
		if i >= len(d) || d[i] != ':' {
			return l.fail(jsonscan.ErrSyntax)
		}
		vs := jsonscan.SkipSpace(d, i+1)
		var ve int
		if l.np >= 0 && !isAny(key, l.touched[:l.np]) {
			// a member the patch cannot change, at a level it does not edit: passed by
			if ve, err = jsonscan.Skip(d, vs); err != nil {
				return l.fail(err)
			}
			l.kept++
			if !l.after(d, ve) {
				return false
			}
			continue
		}
		child, known := l.sh.Members[string(key)]
		si := l.ed.SetIndex(key)
		// present, a member set only where absent is kept as it came, as a member the codec knows
		absent := si >= 0 && l.ed.Sets()[si].IfAbsent
		if l.strip && !known && !absent || l.ed.Deletes(key) {
			if ve, err = jsonscan.Skip(d, vs); err != nil {
				return l.fail(err)
			}
			switch {
			case l.kept > 0:
				w.remove(l.prevEnd, ve)
			case l.delFrom < 0:
				l.delFrom = from
			}
			if !l.after(d, ve) {
				return false
			}
			continue
		}
		if l.delFrom >= 0 {
			w.remove(l.delFrom, from)
			l.delFrom = -1
		}
		if to := l.ed.Renamed(key); to != nil {
			w.replace(from, kend, to)
		}
		ai := -1
		if l.usage {
			ai = addIndex(w.add, string(key))
		}
		if absent && ai < 0 {
			l.seen |= 1 << si // present: it keeps its value, walked as any other member
		} else if si >= 0 || ai >= 0 {
			if ve, err = jsonscan.Skip(d, vs); err != nil {
				return l.fail(err)
			}
			v := []byte(nil)
			if si >= 0 {
				l.seen |= 1 << si
				v = l.ed.Sets()[si].Value
			}
			if ai >= 0 {
				l.seen |= 1 << (len(l.ed.Sets()) + ai)
				v = w.add[ai].Value
			}
			w.replace(vs, ve, v)
			if l.mirrors {
				l.m.see(key, d[vs:ve])
			}
			l.kept++
			if !l.after(d, ve) {
				return false
			}
			continue
		}
		// a value to walk; the last member left to walk may stop early too: nothing after it changes
		l.last = false
		if l.pending > 0 && child != nil && w.touches(child) {
			l.pending--
			l.last = l.pending == 0
		}
		l.key, l.vs, l.child = key, vs, child
		return true
	}
	l.close(w)
	return false
}

// walked goes on after a member whose value was walked, to ve.
//
//go:noinline
func (l *level) walked(w *walker, d []byte, ve int) {
	if l.mirrors {
		l.m.see(l.key, d[l.vs:ve])
	}
	l.kept++
	l.after(d, ve)
}

// after goes on past a member's value, ending at ve: to the next member, or the closing brace; false,
// with the error, where neither follows.
func (l *level) after(d []byte, ve int) bool {
	l.prevEnd = ve
	i := jsonscan.SkipSpace(d, ve)
	switch {
	case i >= len(d):
		return l.fail(jsonscan.ErrSyntax)
	case d[i] == '}':
		l.closeAt = i
	case d[i] == ',':
		l.i = jsonscan.SkipSpace(d, i+1)
	default:
		return l.fail(jsonscan.ErrSyntax)
	}
	return true
}

// fail ends the walk with an error; false.
func (l *level) fail(err error) bool {
	l.end, l.err = 0, err
	return false
}

// close makes the edits that go before the object's closing brace, and ends the walk past it.
func (l *level) close(w *walker) {
	if l.delFrom >= 0 { // every member was deleted
		w.remove(l.delFrom, l.prevEnd)
	}
	if want := uint64(1)<<(len(l.ed.Sets())+l.adds) - 1; l.seen != want {
		w.insertAt(l.closeAt, l.ed, l.usage, l.seen, l.kept > 0)
	}
	if l.mirrors && l.m.has != 0 {
		w.mirrorAt(l.closeAt, &l.m, l.kept > 0)
	}
	l.end = l.closeAt + 1
}

// The edits a walk collects, each made in a function of its own: an op built in a recursive walk's frame
// would take its room in every level of the walk.

// replace replaces d[start:end] with b.
//
//go:noinline
func (w *walker) replace(start, end int, b []byte) {
	w.ops = append(w.ops, op{start: start, end: end, kind: opBytes, b: b})
}

// mapIDAt maps the string id at d[start:end].
//
//go:noinline
func (w *walker) mapIDAt(start, end int) {
	w.ops = append(w.ops, op{start: start, end: end, kind: opID})
}

// remove removes d[start:end].
//
//go:noinline
func (w *walker) remove(start, end int) {
	w.ops = append(w.ops, op{start: start, end: end, kind: opDelete})
}

// insertAt inserts, before the closing brace at at, the edits' sets and the members to add not seen.
//
//go:noinline
func (w *walker) insertAt(at int, ed *patchcore.Edits, usage bool, seen uint64, comma bool) {
	w.ops = append(w.ops, op{start: at, end: at, kind: opInsert, ed: ed, usage: usage, seen: seen, comma: comma})
}

// mirroring is what an object's walk saw of its reasoning members, for the mirror: which are there, and
// the text to mirror.
type mirroring struct {
	has       uint8
	text      []byte
	details   int    // reasoning.text blocks in reasoning_details
	detailTx  []byte // the last one's text
	ambiguous bool
}

// see notes a member of the object.
//
//go:noinline
func (m *mirroring) see(key, v []byte) {
	switch string(key) {
	case "reasoning_content", "reasoning":
		bit := uint8(hasReasoningContent)
		if string(key) == "reasoning" {
			bit = hasReasoning
		}
		m.has |= bit
		if len(v) > 2 && v[0] == '"' {
			if m.text != nil && !bytes.Equal(m.text, v) {
				m.ambiguous = true
			}
			m.text = v
		}
	case "reasoning_details":
		m.has |= hasDetails
		m.details, m.detailTx = detailText(v)
	}
}

// mirrorAt inserts, before the closing brace at at, the reasoning members the object lacks.
//
//go:noinline
func (w *walker) mirrorAt(at int, m *mirroring, comma bool) {
	// a mirror depends on the text: an event it changes, or could change, is not of a shape to repeat
	w.textDependent = true
	text := m.text
	if text == nil && m.details == 1 {
		text = m.detailTx
	}
	if missing := allReasoning &^ m.has; text != nil && !m.ambiguous && missing != 0 {
		w.ops = append(w.ops, op{start: at, end: at, kind: opMirror, text: text, missing: missing, comma: comma})
	}
}

// memberErr is the error of a member's walk.
//
//go:noinline
func memberErr(key []byte, err error) error { return fmt.Errorf("%s: %w", key, err) }

// errTooManySets is the error of an object a patch would set more than 64 members in.
var errTooManySets = errors.New("patch: more than 64 members to set in one object")

// escapedName is what a member name written with escapes has in it: a shape names no member with a quote,
// a backslash or a slash in its name, so every escape in one is a \u.
var escapedName = []byte(`\u`)

// toWalk lists, in touched, the members of an object (d, from its opening brace) the patch may change,
// where the walk can stop once it has seen them: their number; 0 where none is in it (nothing to walk);
// -1 where they are too many to list (walked member by member).
//
//go:noinline
func (w *walker) toWalk(d []byte, sh *Shape, touched *[4]string) int {
	pending := 0
	sum := sh.summary()
	found := false
	for k, c := range sum.children {
		if w.touches(c) {
			if pending < len(touched) {
				touched[pending] = sum.names[k]
			}
			pending++
			// a member named in the value has its name and a quote in it, unless the name is written
			// with escapes: a byte search tells whether there is anything to walk to
			found = found || bytes.Contains(d, sum.needles[k])
		}
	}
	switch {
	case !found && (pending == 0 || !bytes.Contains(d, escapedName)):
		return 0
	case pending > len(touched):
		return -1
	}
	return pending
}

// typed is the shape of an object of a shape by type: of the type it names, opaque where it is of a
// type not walked but edited as an event; nil, with the object's end, where it is not walked.
//
//go:noinline
func (w *walker) typed(d []byte, i int, sh *Shape, event *patchcore.Edits) (*Shape, int, error) {
	end, err := jsonscan.Skip(d, i)
	if err != nil {
		return nil, 0, err
	}
	key := sh.TypeKey
	if key == "" {
		key = "type"
	}
	t, _ := jsonscan.Find(d[i:end], key)
	sh = sh.Types[string(Word(t))]
	switch {
	case !event.None() && sh == nil:
		return opaque, end, nil // an object of a type not walked, edited as an event
	case event.None() && (sh == nil || !w.touches(sh)):
		return nil, end, nil
	}
	return sh, end, nil
}

// isAny reports whether key is one of names.
func isAny(key []byte, names []string) bool {
	for _, n := range names {
		if string(key) == n {
			return true
		}
	}
	return false
}

// detailText reads a reasoning_details list: the number of its reasoning.text blocks and the text of the
// last, a JSON string.
func detailText(v []byte) (n int, text []byte) {
	if len(v) == 0 || v[0] != '[' {
		return 0, nil
	}
	_, _ = jsonscan.Elements(v, 0, func(s, e int) bool {
		el := v[s:e]
		if t, ok := jsonscan.Find(el, "type"); ok && string(Word(t)) == "reasoning.text" {
			n++
			if x, ok := jsonscan.Find(el, "text"); ok && len(x) > 2 && x[0] == '"' {
				text = x
			} else {
				text = nil
			}
		}
		return true
	})
	return n, text
}

// Has reports whether the object v has a value other than null at a path of member names: a cheap scan
// for Patcher.ScanEvent.
func Has(v []byte, path ...string) bool {
	u, ok := jsonscan.Path(v, path...)
	return ok && !jsonscan.IsNull(bytes.TrimSpace(u))
}

// Str is the string at a path of member names, "" when there is none.
func Str(v []byte, path ...string) string {
	u, ok := jsonscan.Path(v, path...)
	if !ok {
		return ""
	}
	s, _ := jsonscan.String(bytes.TrimSpace(u))
	return s
}

// The public patch types, for codecs that import this package as patch.
type (
	Patch  = pub.Patch
	Member = pub.Member
)

// The kinds of objects edits name.
const (
	KindResponse = pub.Response
	KindUsage    = pub.Usage
	KindChoice   = pub.Choice
	KindMessage  = pub.Message
)

// specs holds the specs Cached built, by key.
var specs sync.Map

// Cached returns the spec built for key, building it on first use: codecs whose spec depends on their
// value (a dialect name and its members) build it once, not on every body or event.
func Cached(key string, build func() *Spec) *Spec {
	if s, ok := specs.Load(key); ok {
		return s.(*Spec)
	}
	s, _ := specs.LoadOrStore(key, build())
	return s.(*Spec)
}
