package patchcore

import (
	"bytes"

	"github.com/Bowl42/modelwire/internal/jsonscan"
)

// ReqOp is what an edit of a request body's member does.
type ReqOp uint8

const (
	// ReqSet sets the member, adding it where absent (patch.Set).
	ReqSet ReqOp = iota
	// ReqAdd adds the member where absent; one present keeps its value (patch.SetIfAbsent).
	ReqAdd
	// ReqReplace sets the member where present only (patch.Replace).
	ReqReplace
	// ReqRename renames the member where present (patch.Rename).
	ReqRename
	// ReqDelete deletes the member (patch.Delete).
	ReqDelete
	// ReqDeleteValue deletes the elements of the member's array equal to a value (patch.DeleteValue).
	ReqDeleteValue
)

// ReqEdit is an edit of a member of the objects at one place of a request body.
type ReqEdit struct {
	Op   ReqOp
	Name string
	// Quoted is the member's name as a JSON string (set, add, replace), or the new name (rename).
	Quoted []byte
	// Value is the JSON value set, added or replaced, or the value whose elements are deleted.
	Value []byte
	// First: added, the member goes first in its object (patch.Option.First); else last.
	First bool
	// str and isStr: DeleteValue's value as a string, where it is one (elements compared unescaped).
	str   string
	isStr bool
}

// ReqNode is the edits of the objects at one place of a request body: the body itself (the root), a
// member's value (Name), or each element of an array (Name "*"), with the places below it.
type ReqNode struct {
	Name     string
	Edits    []ReqEdit
	Children []*ReqNode
	// Create is the object to add where the member is absent: the node's sets and adds, and its children's
	// that a path without "*" reaches (a child whose member the node sets or deletes adds nothing: an
	// edit of a member itself holds over the edits below it), rendered once; nil where nothing is added.
	Create []byte
}

// Makes reports whether the node makes its child ch's object where its member is absent: ch has one to
// make, and the node neither adds the member itself (Set, SetIfAbsent: the edit of a member holds over
// the edits below it) nor deletes it.
func (n *ReqNode) Makes(ch *ReqNode) bool {
	if ch.Create == nil || ch.Name == "*" || n.deletes(ch.Name) {
		return false
	}
	e := n.Set([]byte(ch.Name))
	return e == nil || e.Op == ReqReplace
}

// CreatesFirst reports whether the object the node makes goes first in its parent: an edit it adds, or
// an object it makes, is given First.
func (n *ReqNode) CreatesFirst() bool {
	for _, e := range n.Edits {
		if e.First && (e.Op == ReqSet || e.Op == ReqAdd) {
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

// MemberChild is the node of a member's value; nil when none (a member named "*" has none: "*" is an
// array's elements).
func (n *ReqNode) MemberChild(name string) *ReqNode {
	if name == "*" {
		return nil
	}
	return n.Child(name)
}

// Child is the node of a member's value (or, with "*", of an array's elements); nil when none.
func (n *ReqNode) Child(name string) *ReqNode {
	if n == nil {
		return nil
	}
	for _, c := range n.Children {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// child is the node for name, made where absent.
func (n *ReqNode) child(name string) *ReqNode {
	if c := n.Child(name); c != nil {
		return c
	}
	c := &ReqNode{Name: name}
	n.Children = append(n.Children, c)
	return c
}

// AddRequestEdit adds an edit at a path of member names ("*": each element of an array) below the
// request body. Of a set, an add and a replace of one member at one place, the later given holds; so of
// two renames; deletes and DeleteValue's values add up.
func (c *Compiled) AddRequestEdit(path []string, e ReqEdit) {
	if c.Request == nil {
		c.Request = &ReqNode{}
	}
	n := c.Request
	for _, s := range path {
		n = n.child(s)
	}
	if e.Op == ReqDeleteValue {
		e.str, e.isStr = jsonscan.String(bytes.TrimSpace(e.Value))
		e.isStr = e.isStr && bytes.HasPrefix(bytes.TrimSpace(e.Value), []byte{'"'})
	}
	for i := range n.Edits {
		x := &n.Edits[i]
		if x.Name != e.Name {
			continue
		}
		switch {
		case isSet(x.Op) && isSet(e.Op), x.Op == ReqRename && e.Op == ReqRename:
			*x = e
			return
		case x.Op == ReqDelete && e.Op == ReqDelete:
			return
		}
	}
	n.Edits = append(n.Edits, e)
}

func isSet(op ReqOp) bool { return op == ReqSet || op == ReqAdd || op == ReqReplace }

// FinishRequest renders, once every edit is added, what each node adds where its member is absent.
func (c *Compiled) FinishRequest() {
	if c.Request != nil {
		finish(c.Request)
	}
}

func finish(n *ReqNode) {
	for _, ch := range n.Children {
		finish(ch)
	}
	if n.Name == "*" {
		return // no element is made
	}
	var b []byte
	add := func(quoted, value []byte) {
		if b == nil {
			b = append(b, '{')
		} else {
			b = append(b, ',')
		}
		b = append(append(append(b, quoted...), ':'), value...)
	}
	// as an object present takes them (dialect's request walker): the members given First, then the
	// objects made First, then the others likewise
	for _, first := range [2]bool{true, false} {
		for _, e := range n.Edits {
			if (e.Op == ReqSet || e.Op == ReqAdd) && e.First == first {
				add(e.Quoted, e.Value)
			}
		}
		for _, ch := range n.Children {
			if n.Makes(ch) && ch.CreatesFirst() == first {
				add(Quote(nil, ch.Name), ch.Create)
			}
		}
	}
	if b != nil {
		b = append(b, '}')
	}
	n.Create = b
}

// Set is the set, add or replace of a member at the node; nil when none.
func (n *ReqNode) Set(name []byte) *ReqEdit {
	if n == nil {
		return nil
	}
	for i := range n.Edits {
		if e := &n.Edits[i]; isSet(e.Op) && e.Name == string(name) {
			return e
		}
	}
	return nil
}

// Renamed is the new name of a member, quoted; nil when it keeps its name.
func (n *ReqNode) Renamed(name []byte) []byte {
	if n == nil {
		return nil
	}
	for i := range n.Edits {
		if e := &n.Edits[i]; e.Op == ReqRename && e.Name == string(name) {
			return e.Quoted
		}
	}
	return nil
}

// Deletes reports whether a member is deleted.
func (n *ReqNode) Deletes(name []byte) bool { return n.deletes(string(name)) }

func (n *ReqNode) deletes(name string) bool {
	if n == nil {
		return false
	}
	for i := range n.Edits {
		if e := &n.Edits[i]; e.Op == ReqDelete && e.Name == name {
			return true
		}
	}
	return false
}

// DeletesValues reports whether elements of a member's array are deleted (DeleteValue).
func (n *ReqNode) DeletesValues(name []byte) bool {
	if n == nil {
		return false
	}
	for i := range n.Edits {
		if e := &n.Edits[i]; e.Op == ReqDeleteValue && e.Name == string(name) {
			return true
		}
	}
	return false
}

// DeletesElement reports whether an element v of a member's array is one DeleteValue deletes: a string
// equal, unescaped, to a string value given; another value equal, byte for byte, to one given.
func (n *ReqNode) DeletesElement(name, v []byte) bool {
	v = bytes.TrimSpace(v)
	var s string
	isStr := len(v) > 0 && v[0] == '"'
	if isStr {
		s, isStr = jsonscan.String(v)
	}
	for i := range n.Edits {
		e := &n.Edits[i]
		if e.Op != ReqDeleteValue || e.Name != string(name) {
			continue
		}
		if e.isStr && isStr && e.str == s || !e.isStr && !isStr && bytes.Equal(bytes.TrimSpace(e.Value), v) {
			return true
		}
	}
	return false
}
