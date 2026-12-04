// Package patch describes changes to a dialect's bodies and stream events that are applied without
// decoding them: the bytes are scanned along the shapes the dialect's codec knows and only what changes
// is spliced in. A value a patch does not change keeps its bytes; an object it changes keeps its members'
// order and the bytes of the members it does not change.
//
// A Patch is compiled once by New and applied many times, concurrently if need be:
//
//	p := patch.New(patch.Model("claude-opus-5-5"), patch.Standard(),
//		patch.Delete(patch.Usage, "cost"))
//	out, err := p.Body(anthropic.Messages, dst, body)       // a response body
//	raw := anthropic.Messages.ReadRaw(resp, dialect.WithPatch(p)) // a stream
//
// A patch whose changes are the same for every request but the model (a route's, an upstream's) is
// compiled once and bound to each request's model by WithModel, in one small allocation:
//
//	route := patch.New(patch.ID(openrouter.IDs{Prefix: "chatcmpl-"}), openrouter.Unstamp())
//	p := route.WithModel(served) // per request
package patch

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/patchcore"
)

// Kind names a kind of object a patch edits.
type Kind string

const (
	// Response is the response object: the body, or in a stream the object each event carries the
	// response's own members in (an Anthropic message, a Chat Completions chunk, a Responses response, a
	// Gemini GenerateContentResponse).
	Response Kind = "response"
	// Usage is the usage object.
	Usage Kind = "usage"
	// Choice is a Chat Completions choice; Message the message or delta it carries.
	Choice  Kind = "choice"
	Message Kind = "message"
	// Event is the top-level object of a stream event, whatever it carries: an Anthropic message_start
	// (which wraps the message) or content_block_delta, a Responses response.created (which wraps the
	// response) or response.output_text.delta, a Chat Completions chunk. An event that is an object of
	// another kind too (a Chat Completions chunk is the Response) takes the edits of both: those of its
	// own kind first, then Event's. A body is not an event.
	Event Kind = "event"
	// Request is the top-level object of a request body (Patch.Request).
	Request Kind = "request"
)

// Member is a member to add to an object (dialect.RawStream.AddUsage): its name and its JSON value.
type Member struct {
	Name  string
	Value []byte
}

// Mapper maps the ids a response gives itself, its messages, items and tool calls. Map appends the id
// to use for id (the id's text, unquoted) to dst and returns it; appending id itself keeps it.
type Mapper interface {
	Map(dst []byte, id []byte) []byte
}

// Option is one change a patch makes: a value made by Model, ID, Set, ... (making one allocates
// nothing but what it holds: Join's list, a value given).
type Option struct {
	op     optionKind
	kind   Kind
	name   string // the member, or Model's id
	to     string // Rename's new name
	value  []byte // Set's value
	absent bool   // SetIfAbsent: only where the member is absent
	mapper Mapper
	join   []Option
	path   []string // In: the place below the object of the kind
	first  bool     // First: an added member goes first
}

type optionKind uint8

const (
	optNone optionKind = iota
	optModel
	optID
	optStandard
	optSet
	optRename
	optDelete
	optMirror
	optEcho
	optJoin
	optReplace
	optDeleteValue
	optRequire
	optCapture
)

// Model replaces the model id a body or event names, wherever it names it (in a request body: the
// top-level model member). Patch.WithModel binds a model to a patch compiled once.
func Model(id string) Option { return Option{op: optModel, name: id} }

// ID maps every id a response gives itself, its messages, items and tool calls.
func ID(m Mapper) Option { return Option{op: optID, mapper: m} }

// Standard removes, from the objects the codec reads (the response, its choices, messages, deltas, items
// and usage), every member the codec does not read and the dialect's API reference does not define.
// Content (text, tool arguments and inputs, blocks and items the codec keeps whole) is never touched.
func Standard() Option { return Option{op: optStandard} }

// Set sets a member of every object of a kind to a JSON value, adding it where absent.
func Set(k Kind, member string, value []byte) Option {
	return Option{op: optSet, kind: k, name: member, value: value}
}

// SetIfAbsent adds a member to every object of a kind that lacks it, with a JSON value; an object that
// has it (whatever its value, null too) keeps it as it came, the patch's other edits applied inside it
// (Standard keeps it too, as a member the dialect knows). Of a Set and a SetIfAbsent of one member of
// one kind, the later given holds; of an object's own kind and Event, Event's (as for two Sets). A Delete
// of the member as well deletes it, and the SetIfAbsent then adds it.
func SetIfAbsent(k Kind, member string, value []byte) Option {
	return Option{op: optSet, kind: k, name: member, value: value, absent: true}
}

// Rename renames a member of every object of a kind, where present.
func Rename(k Kind, member, to string) Option {
	return Option{op: optRename, kind: k, name: member, to: to}
}

// Delete deletes a member of every object of a kind.
func Delete(k Kind, member string) Option { return Option{op: optDelete, kind: k, name: member} }

// Replace sets a member of every object of a kind to a JSON value where the object has it (whatever its
// value, null too), and adds it nowhere. Of a Set, a SetIfAbsent and a Replace of one member at one
// place, the later given holds. Request bodies only (Kind Request).
func Replace(k Kind, member string, value []byte) Option {
	return Option{op: optReplace, kind: k, name: member, value: value}
}

// DeleteValue deletes, from the array a member of every object of a kind holds, each element equal to a
// JSON value: a string equal to a string given, compared unescaped (as a decoder reads them); any other
// value equal byte for byte to the value given, its surrounding white space aside. A member that holds no
// array is not touched (a Change of Op skipped says so). Several values of one member add up. Request
// bodies only (Kind Request).
func DeleteValue(k Kind, member string, value []byte) Option {
	return Option{op: optDeleteValue, kind: k, name: member, value: value}
}

// In is the option applied at a place below each object of its kind rather than to the object itself:
// path names the members to descend through, "*" each element of an array (e.g. In("messages", "*",
// "content", "*", "cache_control") is each cache_control of each block of each message). Set and
// SetIfAbsent make the objects of a path that are absent (not at a "*": no element is made); a value on
// the path that is not an object (null, a string) where a member is named, or not an array where "*" is,
// is not touched, and a Change of Op skipped says so. An edit of a member itself (a Set, a Replace, a
// Delete) holds over the edits below it. Of an option already In a path, the new path is above it; of a
// Join, each of its options. Request bodies only (Kind Request).
func (o Option) In(path ...string) Option {
	if o.op == optJoin {
		join := make([]Option, len(o.join))
		for i := range o.join {
			join[i] = o.join[i].In(path...)
		}
		o.join = join
		return o
	}
	o.path = append(append([]string(nil), path...), o.path...)
	return o
}

// First is the option with the member it adds, where absent, put first in its object (right after its
// opening brace), not last; so too an object a path makes for it (In). A member present stays where it
// is. Of a Join, each of its options. Request bodies only (Kind Request).
func (o Option) First() Option {
	if o.op == optJoin {
		join := make([]Option, len(o.join))
		for i := range o.join {
			join[i] = o.join[i].First()
		}
		o.join = join
		return o
	}
	o.first = true
	return o
}

// MirrorReasoning writes a Chat Completions message's or delta's reasoning in each of the members
// OpenAI-compatible APIs carry it in, where the upstream wrote it in only one: the text of
// reasoning_content or reasoning (or of the one reasoning.text block of reasoning_details) is added as
// the others that are absent (reasoning_details as one reasoning.text block), so that a client reading
// any of them gets it. The mirrored text is the upstream's bytes; nothing else changes.
func MirrorReasoning() Option { return Option{op: optMirror} }

// EchoReasoning, in a Chat Completions request body (patch.Patch.Request), writes the reasoning an
// assistant message of the history carries in reasoning_details (the text of its reasoning.text blocks,
// in order) or in reasoning as reasoning_content too, where the message has no reasoning_content (not
// even null): for an upstream that reads a message's reasoning only from that member, while clients send
// it back in the member they were given. It only adds: the other members stay as they came, and a
// message without reasoning text, or with reasoning_content, is not touched.
func EchoReasoning() Option { return Option{op: optEcho} }

// Require has a request body's patch (Patch.Request) refuse a body whose top level has no member of the
// name: a model the patch is to write, say (Model writes it where the body has one, and adds none). A
// member named twice is refused as one edited twice is.
func Require(member string) Option { return Option{op: optRequire, kind: Request, name: member} }

// Capture has a request body's patch give back the value of a member of the body's top level as it came
// (Spliced.Captured), read in the same pass as the patch's edits: what a caller would otherwise scan the
// body for. A member named twice is refused: which of the two a reader takes is not the patch's to say.
func Capture(member string) Option { return Option{op: optCapture, kind: Request, name: member} }

// Join is the options given, as one (a value made once serves every patch: openrouter.Unstamp).
func Join(opts ...Option) Option {
	n := 0
	for i := range opts {
		n += max(len(opts[i].join), 1)
	}
	flat := make([]Option, 0, n) // the options of the joins given in their place: a join holds no join
	for i := range opts {
		if opts[i].op == optJoin {
			flat = append(flat, opts[i].join...)
		} else {
			flat = append(flat, opts[i])
		}
	}
	return Option{op: optJoin, join: flat}
}

// Patch is a compiled set of changes; the zero value and nil change nothing. It is safe for concurrent
// use, and never changes once made.
type Patch struct {
	c patchcore.Compiled
}

// patchAlloc is a patch with room for its model id as a JSON string, so that a patch and its quoted
// model are one allocation for ids of up to quotedRoom bytes (the patch returned points inside it).
type patchAlloc struct {
	p Patch
	q [quotedRoom]byte
}

const quotedRoom = 64

// newPatch is a patch to compile, with its room for the model.
func newPatch() (*Patch, []byte) {
	a := new(patchAlloc)
	return &a.p, a.q[:0]
}

func init() {
	patchcore.Spliced = func(dst any, b body.Body, changes any, captured *[]patchcore.Captured) any {
		// dst is room for the result in what patched the body, or nil; changes and captured are pointers
		// into it too, or nil, so that none of them is an allocation of its own
		s, _ := dst.(*Spliced)
		if s == nil {
			s = new(Spliced)
		}
		*s = Spliced{b: b, captured: captured}
		switch c := changes.(type) {
		case *[]Change:
			s.changes = *c
		case *patchcore.Redo:
			s.redo = c
		}
		return s
	}
	patchcore.Of = func(p any) *patchcore.Compiled {
		x, _ := p.(*Patch)
		return x.compiled()
	}
}

// compiled is the patch's changes; nil for a nil patch.
func (p *Patch) compiled() *patchcore.Compiled {
	if p == nil {
		return nil
	}
	return &p.c
}

// New compiles a patch: the edits of every kind of object are worked out once, in a few allocations
// (the patch, and the lists of its edits). A patch made once and bound to each request's model by
// WithModel shares them.
func New(opts ...Option) *Patch {
	p, room := newPatch()
	var counted [6]kindCount // room for every kind
	kinds := counted[:0]
	// the kinds edited, in the order first given, and how many edits of each sort each has: the lists of
	// edits are made once, each kind's a part of them
	for i := range opts {
		if o := &opts[i]; o.op == optJoin {
			for j := range o.join {
				kinds = countEdit(kinds, &o.join[j])
			}
		} else {
			kinds = countEdit(kinds, o)
		}
	}
	b := builder{c: &p.c}
	if len(kinds) > 0 {
		var sets, renames, dels, quoted int
		for _, k := range kinds {
			sets, renames, dels, quoted = sets+k.sets, renames+k.renames, dels+k.dels, quoted+k.quoted
		}
		var (
			setList    []patchcore.Member
			renameList []patchcore.Rename
			delList    []string
		)
		if sets > 0 {
			setList = make([]patchcore.Member, sets)
		}
		if renames > 0 {
			renameList = make([]patchcore.Rename, renames)
		}
		if dels > 0 {
			delList = make([]string, dels)
		}
		if quoted > 0 {
			b.quoted = make([]byte, 0, quoted)
		}
		b.c.Kinds = make([]patchcore.KindEdits, len(kinds))
		for i, k := range kinds {
			b.c.Kinds[i] = patchcore.KindEdits{Kind: string(k.kind), Edits: patchcore.NewEdits(
				setList[:k.sets:k.sets], renameList[:k.renames:k.renames], delList[:k.dels:k.dels])}
			setList, renameList, delList = setList[k.sets:], renameList[k.renames:], delList[k.dels:]
		}
	}
	for i := range opts {
		if o := &opts[i]; o.op == optJoin {
			for j := range o.join {
				b.apply(&o.join[j])
			}
		} else {
			b.apply(o)
		}
	}
	if p.c.ModelName != "" {
		p.c.Quoted = patchcore.Quote(room, p.c.ModelName)
	}
	p.c.FinishRequest()
	return p
}

// builder compiles options into a patch.
type builder struct {
	c      *patchcore.Compiled
	quoted []byte // the quoted names, one buffer
}

// kindCount is how many edits of each sort a kind has.
type kindCount struct {
	kind                        Kind
	sets, renames, dels, quoted int
}

// countEdit counts an option's edits (an option that is not a join) in their kind's counts.
func countEdit(kinds []kindCount, o *Option) []kindCount {
	switch o.op {
	case optSet, optRename, optDelete:
	default:
		return kinds
	}
	if o.kind == Request {
		return kinds // a request body's edits are compiled by place (patchcore.ReqNode)
	}
	i := 0
	for i < len(kinds) && kinds[i].kind != o.kind {
		i++
	}
	if i == len(kinds) {
		kinds = append(kinds, kindCount{kind: o.kind})
	}
	k := &kinds[i]
	switch { // as Edits.Add sorts them
	case o.value != nil:
		k.sets++
		k.quoted += len(o.name) + 2
	case o.to != "":
		k.renames++
		k.quoted += len(o.to) + 2
	default:
		k.dels++
	}
	return kinds
}

// apply applies an option that is not a join.
func (b *builder) apply(o *Option) {
	c := b.c
	switch o.op {
	case optModel, optID, optStandard, optMirror, optEcho, optRequire, optCapture:
		if o.path != nil || o.first {
			c.Error = errors.New("patch: In and First apply to member edits (Set, SetIfAbsent, Replace, Rename, Delete, DeleteValue)")
		}
	}
	switch o.op {
	case optModel:
		c.ModelName = o.name
	case optID:
		c.Mapper = o.mapper
	case optStandard:
		c.Standard = true
	case optMirror:
		c.Mirror = true
	case optEcho:
		c.Echo = true
	case optRequire:
		if slices.Contains(c.Requires, o.name) {
			return // given twice, required once
		}
		if len(c.Requires) == 64 {
			c.Error = errors.New("patch: more than 64 members required")
			return
		}
		c.Requires = append(c.Requires, o.name)
	case optCapture:
		if !slices.Contains(c.Captures, o.name) {
			c.Captures = append(c.Captures, o.name)
		}
	case optSet, optRename, optDelete, optReplace, optDeleteValue:
		if (o.op == optReplace || o.op == optDeleteValue) && o.value == nil {
			c.Error = errors.New("patch: Replace and DeleteValue take a value: " + string(o.kind) + "." + o.name)
			return
		}
		if o.first && (o.value == nil || o.op == optReplace || o.op == optDeleteValue) {
			c.Error = errors.New("patch: First applies to Set and SetIfAbsent: " + string(o.kind) + "." + o.name)
			return
		}
		if o.value != nil && !json.Valid(o.value) {
			c.Error = errors.New("patch: the value of " + string(o.kind) + "." + o.name + " is not JSON")
		}
		if o.kind == Request {
			b.request(o)
			return
		}
		if o.op == optReplace || o.op == optDeleteValue || o.path != nil || o.first {
			c.Error = errors.New("patch: Replace, DeleteValue, In and First apply to request bodies only (Kind Request): " +
				string(o.kind) + "." + o.name)
			return
		}
		var quoted []byte
		switch {
		case o.value != nil:
			quoted = b.quote(o.name)
		case o.to != "":
			quoted = b.quote(o.to)
		}
		c.Edits(string(o.kind)).Add(o.name, o.value, o.absent, o.to, quoted)
	}
}

// request compiles an edit of a request body (Kind Request), at its place.
func (b *builder) request(o *Option) {
	c := b.c
	for _, s := range o.path {
		if s == "" {
			c.Error = errors.New("patch: an empty member name in the path of request." + o.name)
			return
		}
	}
	if o.name == "" || o.name == "*" {
		c.Error = errors.New("patch: an edit of request names no member (" + o.name + ")")
		return
	}
	e := patchcore.ReqEdit{Name: o.name, Value: o.value, First: o.first}
	switch {
	case o.op == optReplace:
		e.Op = patchcore.ReqReplace
	case o.op == optDeleteValue:
		e.Op = patchcore.ReqDeleteValue
	case o.value != nil && o.absent:
		e.Op = patchcore.ReqAdd
	case o.value != nil:
		e.Op = patchcore.ReqSet
	case o.to != "":
		e.Op = patchcore.ReqRename
	default:
		e.Op = patchcore.ReqDelete
	}
	switch e.Op {
	case patchcore.ReqSet, patchcore.ReqAdd, patchcore.ReqReplace:
		e.Quoted = patchcore.Quote(nil, o.name)
	case patchcore.ReqRename:
		e.Quoted = patchcore.Quote(nil, o.to)
	}
	c.AddRequestEdit(o.path, e)
}

// quote is s as a JSON string, in the patch's buffer of quoted names (one that outgrows it, holding
// escapes, goes to a new buffer: the names quoted before keep theirs).
func (b *builder) quote(s string) []byte {
	at := len(b.quoted)
	b.quoted = patchcore.Quote(b.quoted, s)
	return b.quoted[at:len(b.quoted):len(b.quoted)]
}

// WithModel is the patch with the model it writes replaced by id (as Model(id) would make it), its other
// changes shared with p's, not compiled again: a patch compiled once (per route, per upstream) and bound
// to each request's model costs one small allocation (two for an id over 62 bytes). id empty: a patch
// that keeps the model. A nil p: a patch that only replaces the model.
func (p *Patch) WithModel(id string) *Patch {
	q, room := newPatch()
	return p.bind(q, room, id)
}

// Bound is room for a patch bound to a model (BindModel), in a value of the caller's.
type Bound struct{ a patchAlloc }

// BindModel is WithModel made in b, a caller's room for it (one per request, kept with the request's
// other state), which then allocates nothing for an id of up to 62 bytes: the patch returned is b's, valid
// until b is bound again, which is not to be done while a request is patched or read with it.
func (p *Patch) BindModel(b *Bound, id string) *Patch {
	return p.bind(&b.a.p, b.a.q[:0], id)
}

// bind makes q the patch p with the model it writes replaced by id, room the room for id quoted.
func (p *Patch) bind(q *Patch, room []byte, id string) *Patch {
	var c patchcore.Compiled
	if p != nil {
		c = p.c // before q is written: p may be q (a patch bound again in its own room)
	}
	*q = Patch{c: c}
	q.c.ModelName, q.c.Quoted = id, nil
	if id != "" {
		q.c.Quoted = patchcore.Quote(room, id)
	}
	return q
}

// Err is the error New found in the options (a Set value that is not JSON); applying such a patch fails
// with it.
func (p *Patch) Err() error { return p.compiled().Err() }

// Bodies is a dialect whose bodies a patch applies to: a dialect API (dialect.API) whose codec patches.
type Bodies interface {
	PatchBody(dst, body []byte, p *Patch) ([]byte, error)
	PatchRequest(contentType string, body []byte, p *Patch) (*Spliced, error)
	PatchRequestAt(contentType string, src io.ReaderAt, size int64, p *Patch) (*Spliced, error)
}

// Body applies the patch to a whole response body of the dialect d; the result may be built in dst
// (from dst[:0]), a buffer the caller reuses. An unchanged body comes back as body itself.
func (p *Patch) Body(d Bodies, dst, body []byte) ([]byte, error) {
	if p.compiled().Empty() {
		return body, nil
	}
	return d.PatchBody(dst, body, p)
}

// Request applies the patch to a request body of the dialect d, for forwarding a caller's request in
// its own dialect; contentType is the body's Content-Type as the caller sent it.
//
// A JSON body (any Content-Type but multipart/form-data): the model (Model) changes the top-level
// object, and the edits of kind Request the top-level object or the places below it they are In; a body
// that is not a JSON object is an error. What changed is the result's Changes.
//
// A multipart/form-data body (an upload: OpenAI audio transcriptions, image edits): the model field's
// value takes the patch's model, and nothing else changes, byte for byte (the boundary, every header,
// every other part). The body is validated as the dialect's decoder reads it (internal limits, the
// close delimiter); a body naming model twice is refused. Edits of kind Request are an error on a
// multipart body: its fields are not JSON members.
//
// The result is spliced, not copied: it reads the body's own bytes where the patch changes nothing, so
// the body must not change while it is read.
func (p *Patch) Request(d Bodies, contentType string, body []byte) (*Spliced, error) {
	if p.compiled().RequestEmpty() {
		return NewSpliced(body), nil
	}
	return d.PatchRequest(contentType, body, p)
}

// RequestAt applies the patch to a request body of the dialect d read through src, its size bytes from
// offset 0 (a body the caller keeps on disk: dialect.WithBodyAt, Inbound.BodyAt), as Request applies it to
// one in memory. The body is not read whole: its top level is scanned once through a 64 KB window, and
// the result reads src's own bytes, from src, wherever the patch changes nothing, so what it holds is the
// bytes the patch writes. src must stay readable and unchanged while the result is read; its ReadAt may
// be called concurrently (each Reader of the result reads it). A multipart/form-data body is an error
// wrapping errors.ErrUnsupported.
func (p *Patch) RequestAt(d Bodies, contentType string, src io.ReaderAt, size int64) (*Spliced, error) {
	if p.compiled().RequestEmpty() {
		return &Spliced{b: body.New(body.At(src, 0, size))}, nil
	}
	return d.PatchRequestAt(contentType, src, size, p)
}

// Spliced is a body made of segments, most of them another body's bytes: a request patched without
// copying it. It is immutable; each Reader reads it from its start, any number at once, so it serves as
// an *http.Request's GetBody too. It aliases the body it was patched from, which must not change while
// it is read.
type Spliced struct {
	b        body.Body
	changes  []Change
	redo     *patchcore.Redo // a JSON request's: Changes patches it again, recording
	captured *[]patchcore.Captured
}

// Changes are the changes the patch made to the body, an object's in the order of its members, then
// what is added to it (first or last alike); none where it changed nothing. A JSON request's are not kept
// by Request and RequestAt (patching is cheaper so): each call patches the body again to list them (a
// RequestAt source is read again), so call it once and keep what it gives, while the body is unchanged
// (as it must be while the result is read); none where the source then fails to read.
func (s *Spliced) Changes() []Change {
	if s.redo != nil {
		return patchcore.Changes(s.redo).([]Change)
	}
	return s.changes[:len(s.changes):len(s.changes)]
}

// Captured is the value, as it came (before the patch), of a member of the body's top level the patch
// captures (Capture), and whether the body has it. A body read in memory (Request) gives a part of its
// own bytes; one read through an io.ReaderAt (RequestAt), a copy.
func (s *Spliced) Captured(name string) ([]byte, bool) {
	if s.captured == nil {
		return nil, false
	}
	for _, c := range *s.captured {
		if c.Name == name {
			return c.Value, true
		}
	}
	return nil, false
}

// Change is a change a patch made to a request body.
type Change struct {
	// Op is what was done: set (a member's value set), add (a member added; Set or SetIfAbsent where
	// absent, and the objects a path made), replace (Replace), rename, delete, delete_value (an element
	// of an array, DeleteValue), model (the model member, Model), echo_reasoning (EchoReasoning's
	// reasoning_content) or skipped (a place an edit below it names that is not an object or array, left
	// as it is).
	Op string
	// Path is the place, from the body's top: members by name, elements by index
	// (extra_body.google.thinking_config, messages[3].content[0].cache_control.ttl); a rename's is the old
	// name's.
	Path string
	// Before and After are the JSON values before and after (a rename's: the names, quoted), each where
	// it is at most 256 bytes; nil where there is none or it is longer.
	Before, After []byte
}

// NewSpliced is the body of the segments, in order; they are not copied.
func NewSpliced(segs ...[]byte) *Spliced {
	ss := make([]body.Segment, len(segs))
	for i, b := range segs {
		ss[i] = body.Raw(b)
	}
	return &Spliced{b: body.New(ss...)}
}

// Len is the body's length.
func (s *Spliced) Len() int64 { return s.b.Len() }

// AppendTo appends the body to dst, in one copy; it fails only where a body read from an io.ReaderAt
// (Patch.RequestAt) fails to read.
func (s *Spliced) AppendTo(dst []byte) ([]byte, error) { return s.b.AppendTo(dst) }

// Reader reads the body from its start; it writes itself to an io.Writer (io.WriterTo) without a copy
// buffer for the bytes it holds (the spans of a RequestAt source go through a pooled 32 KB buffer). A read
// of a RequestAt source that fails is the Reader's error.
func (s *Spliced) Reader() io.Reader { return s.b.Reader() }

// SetBody makes the body r's: Body, GetBody (a new reader for each call) and ContentLength.
func (s *Spliced) SetBody(r *http.Request) { s.b.SetBody(r) }
