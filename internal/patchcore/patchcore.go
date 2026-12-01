// Package patchcore is a compiled patch as the code that applies it reads it: package patch compiles
// one (patch.New) and keeps it out of its users' sight; Of gives it to this module's patching code.
package patchcore

import (
	"io"

	"unicode/utf8"

	"github.com/Bowl42/modelwire/internal/body"
)

// Of returns the compiled form of a *patch.Patch; nil for a nil patch. Package patch sets it.
var Of func(p any) *Compiled

// Spliced returns a *patch.Spliced of a body, the changes made to it and the members captured from it
// (Compiled.Captures), so that patching code builds its segments once; it is dst (a *patch.Spliced)
// where that is not nil, room for it in the patching code's own allocation. changes is a *[]patch.Change,
// a *Redo (the changes made again when asked, by Changes), or nil. Package patch sets it.
var Spliced func(dst any, b body.Body, changes any, captured *[]Captured) any

// Redo is what a JSON request was patched from, for its changes to be made again (Changes): the
// dialect's name, the patch, and the body, in memory (Body) or read through Src, Size bytes, its object
// starting at Start.
type Redo struct {
	Dialect string
	Patch   *Compiled
	Body    []byte
	Src     io.ReaderAt
	Size    int64
	Start   int64
}

// Changes patches the body of r again, recording what it changes (a []patch.Change). Package dialect sets
// it.
var Changes func(r *Redo) any

// Captured is a member of a request body's top level, as it came (patch.Capture).
type Captured struct {
	Name  string
	Value []byte
}

// Mapper maps ids (patch.Mapper).
type Mapper interface {
	Map(dst []byte, id []byte) []byte
}

// Member is a member a patch sets: its name, its JSON value, and its name as a JSON string.
type Member struct {
	Name   string
	Value  []byte
	Quoted []byte
	// IfAbsent: the member is set only where the object lacks it (patch.SetIfAbsent); one present keeps
	// its value.
	IfAbsent bool
}

// Compiled is a patch's changes, worked out once. Its methods take a nil Compiled for a patch that
// changes nothing. It is never changed once made: patches that differ only in their model share its
// edits (patch.Patch.WithModel).
type Compiled struct {
	ModelName string
	Quoted    []byte // ModelName as a JSON string
	Mapper    Mapper
	Standard  bool
	Mirror    bool
	Echo      bool
	// Kinds are the edits by kind of object, a kind once each, in the order first given; a request
	// body's are Request's
	Kinds []KindEdits
	// Request is the edits of a request body (patch.Request), by place; nil when none.
	Request *ReqNode
	// Requires and Captures are the members a request body's top level must have (patch.Require) and
	// those whose values a patch gives back as they came (patch.Capture).
	Requires, Captures []string
	Error              error
}

// RequestEmpty reports whether the patch does nothing to a request body: it changes nothing, and
// requires and captures no member.
func (c *Compiled) RequestEmpty() bool {
	return c.Empty() && (c == nil || len(c.Requires) == 0 && len(c.Captures) == 0)
}

// KindEdits are the edits of one kind of object (a patch.Kind).
type KindEdits struct {
	Kind  string
	Edits Edits
}

// Err is the error compiling found (a Set value that is not JSON).
func (c *Compiled) Err() error {
	if c == nil {
		return nil
	}
	return c.Error
}

// Empty reports whether the patch changes nothing.
func (c *Compiled) Empty() bool {
	return c == nil || c.ModelName == "" && c.Mapper == nil && !c.Standard && !c.Mirror && !c.Echo && len(c.Kinds) == 0 && c.Request == nil
}

// ModelID is the model id the patch writes; empty when it keeps the model.
func (c *Compiled) ModelID() string {
	if c == nil {
		return ""
	}
	return c.ModelName
}

// QuotedModel is ModelID as a JSON string; nil when the patch keeps the model.
func (c *Compiled) QuotedModel() []byte {
	if c == nil {
		return nil
	}
	return c.Quoted
}

// IDs is the patch's id mapper; nil when it keeps ids.
func (c *Compiled) IDs() Mapper {
	if c == nil {
		return nil
	}
	return c.Mapper
}

// Strips reports whether the patch removes members the dialect does not define (patch.Standard).
func (c *Compiled) Strips() bool { return c != nil && c.Standard }

// Mirrors reports whether the patch mirrors reasoning (patch.MirrorReasoning).
func (c *Compiled) Mirrors() bool { return c != nil && c.Mirror }

// Echoes reports whether the patch echoes a request history's reasoning (patch.EchoReasoning).
func (c *Compiled) Echoes() bool { return c != nil && c.Echo }

// Edits returns the edits of objects of a kind (a patch.Kind); nil when there are none.
func (c *Compiled) Edits(kind string) *Edits {
	if c == nil {
		return nil
	}
	for i := range c.Kinds {
		if c.Kinds[i].Kind == kind {
			return &c.Kinds[i].Edits
		}
	}
	return nil
}

// EditedKinds are the kinds of objects the patch has edits for, with their edits.
func (c *Compiled) EditedKinds() []KindEdits {
	if c == nil {
		return nil
	}
	return c.Kinds
}

// Edits are the edits of one kind of object, compiled: codecs read them as they rewrite an object. A
// kind has few edits, looked up by a scan of short lists.
type Edits struct {
	set    []Member
	rename []Rename
	del    []string
}

// Rename is a member renamed: its name, and the new name as a JSON string.
type Rename struct {
	Name string
	To   []byte
}

// NewEdits makes the edits of a kind in the lists given, which Add appends to (made with the room the
// edits need, so that compiling a patch allocates them once).
func NewEdits(set []Member, rename []Rename, del []string) Edits {
	return Edits{set: set[:0], rename: rename[:0], del: del[:0]}
}

// Add adds an edit of a member: set to value (non-nil; quoted is the member's name as a JSON string;
// ifAbsent: only where the object lacks it), renamed to rename (non-empty; quoted the new name as a JSON
// string), else deleted. A later edit of a member set replaces the earlier.
func (e *Edits) Add(member string, value []byte, ifAbsent bool, rename string, quoted []byte) {
	switch {
	case value != nil:
		e.addSet(Member{Name: member, Value: value, Quoted: quoted, IfAbsent: ifAbsent})
	case rename != "":
		e.addRename(Rename{Name: member, To: quoted})
	default:
		e.addDelete(member)
	}
}

func (e *Edits) addSet(m Member) {
	for i := range e.set {
		if e.set[i].Name == m.Name {
			e.set[i].Value, e.set[i].IfAbsent = m.Value, m.IfAbsent
			return
		}
	}
	e.set = append(e.set, m)
}

func (e *Edits) addRename(r Rename) {
	for i := range e.rename {
		if e.rename[i].Name == r.Name {
			e.rename[i].To = r.To
			return
		}
	}
	e.rename = append(e.rename, r)
}

func (e *Edits) addDelete(member string) {
	for _, d := range e.del {
		if d == member {
			return
		}
	}
	e.del = append(e.del, member)
}

// Join is the edits of an object of two kinds: a's, then b's, added as Add adds them (b's set or rename
// of a member a sets or renames too replaces a's). Where one has none it is the other; else the edits
// are made in e's lists, reused from a Join before (e holds them until the next Join or Reset).
func (e *Edits) Join(a, b *Edits) *Edits {
	switch {
	case b.None():
		return a
	case a.None():
		return b
	}
	e.set, e.rename, e.del = e.set[:0], e.rename[:0], e.del[:0]
	for _, x := range [2]*Edits{a, b} {
		for _, m := range x.set {
			e.addSet(m)
		}
		for _, r := range x.rename {
			e.addRename(r)
		}
		for _, d := range x.del {
			e.addDelete(d)
		}
	}
	return e
}

// Reset empties e's lists, keeping their room, and lets go of what they held.
func (e *Edits) Reset() {
	clear(e.set)
	clear(e.rename)
	clear(e.del)
	e.set, e.rename, e.del = e.set[:0], e.rename[:0], e.del[:0]
}

// Sets are the members to set, in the order they were given.
func (e *Edits) Sets() []Member {
	if e == nil {
		return nil
	}
	return e.set
}

// SetIndex is the index in Sets of the member named name (its key as written, without escapes), -1
// when it is not set.
func (e *Edits) SetIndex(name []byte) int {
	if e == nil {
		return -1
	}
	for i := range e.set {
		if e.set[i].Name == string(name) {
			return i
		}
	}
	return -1
}

// Value is the value a member is set to, nil when it is not set.
func (e *Edits) Value(name []byte) []byte {
	if i := e.SetIndex(name); i >= 0 {
		return e.set[i].Value
	}
	return nil
}

// Renamed is the new name of a member, quoted; nil when it keeps its name.
func (e *Edits) Renamed(name []byte) []byte {
	if e == nil {
		return nil
	}
	for i := range e.rename {
		if e.rename[i].Name == string(name) {
			return e.rename[i].To
		}
	}
	return nil
}

// Deletes reports whether a member is deleted.
func (e *Edits) Deletes(name []byte) bool {
	if e == nil {
		return false
	}
	for _, d := range e.del {
		if d == string(name) {
			return true
		}
	}
	return false
}

// None reports whether there is nothing to do.
func (e *Edits) None() bool {
	return e == nil || len(e.set) == 0 && len(e.rename) == 0 && len(e.del) == 0
}

// Quote appends s to dst as a JSON string, escaped as encoding/json escapes it without HTML escaping.
func Quote(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' && c < utf8.RuneSelf {
			i++
			continue
		}
		if c < utf8.RuneSelf {
			dst = append(dst, s[start:i]...)
			switch c {
			case '"', '\\':
				dst = append(dst, '\\', c)
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 || r == '\u2028' || r == '\u2029' {
			dst = append(dst, s[start:i]...)
			switch r {
			case utf8.RuneError:
				dst = append(dst, "\ufffd"...) // invalid UTF-8, replaced as encoding/json replaces it
			default:
				dst = append(dst, '\\', 'u', '2', '0', '2', hex[r&0xf])
			}
			i += size
			start = i
			continue
		}
		i += size
	}
	return append(append(dst, s[start:]...), '"')
}

const hex = "0123456789abcdef"
