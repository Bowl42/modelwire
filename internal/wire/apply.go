package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Edits address a request by the JSON names of its fields: name.name for a member, name[i] for an element
// of a list, name[key] for a value of a map (a key may hold dots: extra[openai.responses][store]).

// pathSeg is one step of a path: a member name, or what is in brackets (an index or a key).
type pathSeg struct {
	name    string
	bracket bool
}

func parsePath(path string) ([]pathSeg, error) {
	var out []pathSeg
	for i := 0; i < len(path); {
		switch path[i] {
		case '.':
			i++
		case '[':
			j := strings.IndexByte(path[i:], ']')
			if j < 0 {
				return nil, fmt.Errorf("path %s: [ without ]", path)
			}
			out = append(out, pathSeg{name: path[i+1 : i+j], bracket: true})
			i += j + 1
		default:
			j := i
			for j < len(path) && path[j] != '.' && path[j] != '[' {
				j++
			}
			out = append(out, pathSeg{name: path[i:j]})
			i = j
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty path")
	}
	return out, nil
}

// jsonFields maps a struct type's JSON member names to its field indexes.
var jsonFields sync.Map // reflect.Type -> map[string]int

func fieldIndex(t reflect.Type, name string) (int, bool) {
	m, ok := jsonFields.Load(t)
	if !ok {
		fs := map[string]int{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			n, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if n == "-" {
				continue
			}
			if n == "" {
				n = f.Name
			}
			fs[n] = i
		}
		m, _ = jsonFields.LoadOrStore(t, fs)
	}
	i, ok := m.(map[string]int)[name]
	return i, ok
}

// ValueAt is the value at a path of a request, as a value the caller may keep (a copy of a struct, which
// shares what it points to); false where the path names nothing.
func ValueAt(req any, path string) (any, bool) {
	segs, err := parsePath(path)
	if err != nil {
		return nil, false
	}
	v := reflect.ValueOf(req)
	for _, s := range segs {
		for v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil, false
			}
			v = v.Elem()
		}
		switch {
		case v.Kind() == reflect.Struct && !s.bracket:
			i, ok := fieldIndex(v.Type(), s.name)
			if !ok {
				return nil, false
			}
			v = v.Field(i)
		case v.Kind() == reflect.Slice && s.bracket:
			i, err := strconv.Atoi(s.name)
			if err != nil || i < 0 || i >= v.Len() {
				return nil, false
			}
			v = v.Index(i)
		case v.Kind() == reflect.Map && s.bracket:
			k := reflect.ValueOf(s.name).Convert(v.Type().Key())
			v = v.MapIndex(k)
			if !v.IsValid() {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	if !v.IsValid() || v.IsZero() {
		return nil, true
	}
	return v.Interface(), true
}

// node is a step of the tree of edits: the edit made at it, or the edits below it, never both.
type node struct {
	edit     *Edit
	children map[pathSeg]*node
	order    []pathSeg
	// inserts are the elements inserted into the list at this node, by the index they go before
	inserts map[int][]*Edit
}

// ApplyEdits makes edits on a copy of req: what an edit passes through is copied, the rest shared; req
// is never changed. Edits that contradict each other (two values for one path, an edit inside what
// another removes or sets) are an error; the same edit twice is made once. Paths are req's: elements a
// removal leaves address as they did.
func ApplyEdits[Req any](req *Req, edits []Edit) (*Req, error) {
	root := &node{}
	for i := range edits {
		e := &edits[i]
		segs, err := parsePath(e.Path)
		if err != nil {
			return nil, err
		}
		if e.Op == OpInsert {
			last := segs[len(segs)-1]
			k, err := strconv.Atoi(last.name)
			if !last.bracket || err != nil || k < 0 {
				return nil, fmt.Errorf("%s: an insert names a list position", e.Path)
			}
			segs = segs[:len(segs)-1]
			n := root
			for _, s := range segs {
				if n.edit != nil {
					return nil, fmt.Errorf("%s: an insert inside what another edit at a path above it %s", e.Path, verb(n.edit))
				}
				c, ok := n.children[s]
				if !ok {
					if n.children == nil {
						n.children = map[pathSeg]*node{}
					}
					c = &node{}
					n.children[s] = c
					n.order = append(n.order, s)
				}
				n = c
			}
			if n.edit != nil {
				return nil, fmt.Errorf("%s: an insert into what another edit %s", e.Path, verb(n.edit))
			}
			if n.inserts == nil {
				n.inserts = map[int][]*Edit{}
			}
			dup := false
			for _, x := range n.inserts[k] {
				dup = dup || bytes.Equal(x.After, e.After)
			}
			if !dup {
				n.inserts[k] = append(n.inserts[k], e)
			}
			continue
		}
		n := root
		for _, s := range segs {
			if n.edit != nil {
				return nil, fmt.Errorf("%s: an edit inside what another edit at a path above it %s", e.Path, verb(n.edit))
			}
			c, ok := n.children[s]
			if !ok {
				if n.children == nil {
					n.children = map[pathSeg]*node{}
				}
				c = &node{}
				n.children[s] = c
				n.order = append(n.order, s)
			}
			n = c
		}
		switch {
		case n.edit != nil:
			if n.edit.Op != e.Op || !bytes.Equal(n.edit.After, e.After) && !rawEqual(n.edit.After, e.After) {
				return nil, fmt.Errorf("%s: two edits contradict (%s, and %s)", e.Path, verb(n.edit), verb(e))
			}
		case len(n.children) > 0 || len(n.inserts) > 0:
			return nil, fmt.Errorf("%s: an edit %s what other edits change inside", e.Path, verb(e))
		default:
			n.edit = e
		}
	}
	out := reflect.New(reflect.TypeOf(req).Elem())
	out.Elem().Set(reflect.ValueOf(req).Elem())
	if err := apply(out.Elem(), root, ""); err != nil {
		return nil, err
	}
	return out.Interface().(*Req), nil
}

func verb(e *Edit) string {
	if e.Op == OpSet {
		return "sets " + string(e.After)
	}
	return "removes"
}

// rawEqual reports whether two JSON texts hold the same value exactly: numbers compared as the exact
// decimals they write (9007199254740993 is not 9007199254740992), objects whatever their members' order.
func rawEqual(a, b json.RawMessage) bool {
	x, err1 := decodeExact(a)
	y, err2 := decodeExact(b)
	return err1 == nil && err2 == nil && exactEqual(x, y)
}

func decodeExact(raw json.RawMessage) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, fmt.Errorf("more than one value")
	}
	return v, nil
}

func exactEqual(x, y any) bool {
	switch a := x.(type) {
	case json.Number:
		b, ok := y.(json.Number)
		if !ok {
			return false
		}
		p, ok1 := new(big.Rat).SetString(string(a))
		q, ok2 := new(big.Rat).SetString(string(b))
		return ok1 && ok2 && p.Cmp(q) == 0
	case map[string]any:
		b, ok := y.(map[string]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for k, v := range a {
			w, ok := b[k]
			if !ok || !exactEqual(v, w) {
				return false
			}
		}
		return true
	case []any:
		b, ok := y.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range a {
			if !exactEqual(a[i], b[i]) {
				return false
			}
		}
		return true
	}
	return x == y
}

// apply makes the edits below n in v, a settable copy; what it descends into it copies first.
func apply(v reflect.Value, n *node, path string) error {
	switch v.Kind() {
	case reflect.Pointer:
		elem := reflect.New(v.Type().Elem())
		if !v.IsNil() {
			elem.Elem().Set(v.Elem())
		} else if !onlySets(n) {
			return fmt.Errorf("%s: not in the request", path)
		}
		if err := apply(elem.Elem(), n, path); err != nil {
			return err
		}
		v.Set(elem)
		return nil
	case reflect.Struct:
		for _, s := range n.order {
			c := n.children[s]
			p := joinSeg(path, s)
			i, ok := fieldIndex(v.Type(), s.name)
			if s.bracket || !ok {
				return fmt.Errorf("%s: not in the request", p)
			}
			if err := leaf(v.Field(i), c, p); err != nil {
				return err
			}
		}
		return nil
	case reflect.Slice:
		if v.IsNil() && len(n.order) > 0 {
			return fmt.Errorf("%s: not in the request", joinSeg(path, n.order[0]))
		}
		cp := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		reflect.Copy(cp, v)
		var removed []int
		for _, s := range n.order {
			c := n.children[s]
			p := joinSeg(path, s)
			i, err := strconv.Atoi(s.name)
			if !s.bracket || err != nil || i < 0 || i >= cp.Len() {
				return fmt.Errorf("%s: not in the request", p)
			}
			if c.edit != nil && c.edit.Op == OpRemove {
				removed = append(removed, i)
				continue
			}
			if err := leaf(cp.Index(i), c, p); err != nil {
				return err
			}
		}
		if len(removed) > 0 || len(n.inserts) > 0 {
			sort.Ints(removed)
			for k := range n.inserts {
				if k > cp.Len() {
					return fmt.Errorf("%s: no position %d in the list", path, k)
				}
			}
			keep := reflect.MakeSlice(v.Type(), 0, cp.Len()-len(removed)+len(n.inserts))
			insert := func(k int) error {
				for _, e := range n.inserts[k] {
					x := reflect.New(v.Type().Elem())
					if err := json.Unmarshal(e.After, x.Interface()); err != nil {
						return fmt.Errorf("%s: %s does not fit: %w", e.Path, e.After, err)
					}
					keep = reflect.Append(keep, x.Elem())
				}
				return nil
			}
			for i, r := 0, 0; i < cp.Len(); i++ {
				if err := insert(i); err != nil {
					return err
				}
				if r < len(removed) && removed[r] == i {
					r++
					continue
				}
				keep = reflect.Append(keep, cp.Index(i))
			}
			if err := insert(cp.Len()); err != nil {
				return err
			}
			if keep.Len() == 0 {
				keep = reflect.Zero(v.Type()) // a list left empty is no list, as a request without it
			}
			cp = keep
		}
		v.Set(cp)
		return nil
	case reflect.Map:
		cp := reflect.MakeMapWithSize(v.Type(), v.Len())
		it := v.MapRange()
		for it.Next() {
			cp.SetMapIndex(it.Key(), it.Value())
		}
		for _, s := range n.order {
			c := n.children[s]
			p := joinSeg(path, s)
			if !s.bracket {
				return fmt.Errorf("%s: not in the request", p)
			}
			k := reflect.ValueOf(s.name).Convert(v.Type().Key())
			old := cp.MapIndex(k)
			if c.edit != nil && c.edit.Op == OpRemove {
				if !old.IsValid() {
					return fmt.Errorf("%s: not in the request", p)
				}
				cp.SetMapIndex(k, reflect.Value{})
				continue
			}
			x := reflect.New(v.Type().Elem()).Elem()
			if old.IsValid() {
				x.Set(old)
			} else if c.edit == nil {
				return fmt.Errorf("%s: not in the request", p)
			}
			if err := leaf(x, c, p); err != nil {
				return err
			}
			if c.edit == nil && (x.Kind() == reflect.Map || x.Kind() == reflect.Slice) && x.IsNil() {
				cp.SetMapIndex(k, reflect.Value{}) // a map or list its edits left empty goes with its key
				continue
			}
			cp.SetMapIndex(k, x)
		}
		if cp.Len() == 0 {
			cp = reflect.Zero(v.Type()) // a map left empty is no map
		}
		v.Set(cp)
		return nil
	}
	return fmt.Errorf("%s: not a member, list or map", path)
}

// leaf makes n's edit at v, or the edits below it.
func leaf(v reflect.Value, n *node, path string) error {
	if n.edit == nil {
		return apply(v, n, path)
	}
	switch n.edit.Op {
	case OpRemove:
		v.Set(reflect.Zero(v.Type()))
	case OpSet:
		x := reflect.New(v.Type())
		if err := json.Unmarshal(n.edit.After, x.Interface()); err != nil {
			return fmt.Errorf("%s: %s does not fit: %w", path, n.edit.After, err)
		}
		v.Set(x.Elem())
	default:
		return fmt.Errorf("%s: no edit", path)
	}
	return nil
}

func joinSeg(path string, s pathSeg) string {
	if s.bracket {
		return path + "[" + s.name + "]"
	}
	if path == "" {
		return s.name
	}
	return path + "." + s.name
}

// onlySets reports whether every edit below n sets a value (what a missing member can be made for).
func onlySets(n *node) bool {
	if n.edit != nil {
		return n.edit.Op == OpSet
	}
	for _, c := range n.children {
		if !onlySets(c) {
			return false
		}
	}
	return true
}

// SameEdits reports whether two lists of edits make the same changes.
func SameEdits(a, b []Edit) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path || a[i].Op != b[i].Op || !bytes.Equal(a[i].After, b[i].After) {
			return false
		}
	}
	return true
}

// FirstChoice is the first action of each issue that offers one, leaving out those that would contradict
// an action chosen before them (an edit inside what another removes, or another value for a path): the
// actions a caller that takes every issue's first remedy can apply together.
func FirstChoice(issues []Issue) []Action {
	var out []Action
	var edits []Edit
	for _, is := range issues {
		if len(is.Actions) == 0 {
			continue
		}
		a := is.Actions[0]
		if clashes(a.Edits, edits) {
			continue
		}
		out = append(out, a)
		edits = append(edits, a.Edits...)
	}
	// a removal chosen later may hold an edit chosen before: leave out what is inside a removal
	var keep []Action
	for _, a := range out {
		inside := false
		for _, e := range a.Edits {
			for _, x := range edits {
				if x.Op == OpRemove && under(e.Path, x.Path) {
					inside = true
				}
			}
		}
		if !inside {
			keep = append(keep, a)
		}
	}
	return keep
}

// clashes reports whether edits contradict those chosen: another value for one path, or a path one of
// them is inside of (or holds) with a removal.
func clashes(a, chosen []Edit) bool {
	for _, e := range a {
		for _, x := range chosen {
			switch {
			case e.Op == OpInsert || x.Op == OpInsert:
				// an insert goes before an element: it never contradicts what is done to the element
			case e.Path == x.Path:
				if e.Op != x.Op || !bytes.Equal(e.After, x.After) {
					return true
				}
			case under(e.Path, x.Path) && x.Op == OpSet, under(x.Path, e.Path) && e.Op == OpSet:
				return true
			}
		}
	}
	return false
}

// under reports whether path is strictly inside of parent.
func under(path, parent string) bool {
	return len(path) > len(parent) && strings.HasPrefix(path, parent) && (path[len(parent)] == '.' || path[len(parent)] == '[')
}

// EditsOf lists the edits of actions, in order.
func EditsOf(as []Action) []Edit {
	var out []Edit
	for _, a := range as {
		out = append(out, a.Edits...)
	}
	return out
}
