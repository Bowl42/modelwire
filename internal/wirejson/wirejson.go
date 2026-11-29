// Package wirejson holds JSON helpers the codecs share: objects that keep their unknown fields.
package wirejson

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
)

// Object is a JSON object read field by field; what the codec does not take stays for Rest.
type Object map[string]json.RawMessage

// Parse reads a JSON object: its members' values are the slices of b they span (not copied, not
// decoded until taken), so a large object is scanned once. A value that is not valid JSON fails when
// taken; the object's own structure must be.
func Parse(b []byte) (Object, error) {
	it := jsonscan.Open(b)
	o := Object{}
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		name := m.Name()
		o[name] = json.RawMessage(b[m.Start:m.End:m.End])
	}
	if err := it.Err(); err != nil {
		var probe map[string]json.RawMessage
		if jerr := json.Unmarshal(b, &probe); jerr != nil {
			return nil, jerr // the decoder's own words for the syntax error
		}
		return nil, err
	}
	return o, nil
}

// Take removes a field and decodes it into v; it reports whether the field was there (and not null).
// Integers, plain strings and booleans are read without encoding/json, as it reads them.
func (o Object) Take(name string, v any) (bool, error) {
	raw, ok := o[name]
	if !ok {
		return false, nil
	}
	delete(o, name)
	if string(raw) == "null" {
		return false, nil
	}
	switch x := v.(type) {
	case *int:
		if n, ok := jsonscan.Int(raw); ok {
			*x = n
			return true, nil
		}
	case *string:
		if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' && plain(raw[1:len(raw)-1]) {
			*x = string(raw[1 : len(raw)-1])
			return true, nil
		}
	case *bool:
		switch string(raw) {
		case "true", "false":
			*x = string(raw) == "true"
			return true, nil
		}
	}
	return true, json.Unmarshal(raw, v)
}

// plain reports whether a string's text has nothing encoding/json would unescape or replace: no
// backslash, no control character, ASCII only.
func plain(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c == '\\' || c >= 0x80 || c == '"' {
			return false
		}
	}
	return true
}

// TakeRaw removes a field and returns it as it was.
func (o Object) TakeRaw(name string) (json.RawMessage, bool) {
	raw, ok := o[name]
	if ok {
		delete(o, name)
	}
	return raw, ok
}

// GetPath returns the field at a dotted path (thinking.type) as it is, without removing it.
func (o Object) GetPath(path string) (json.RawMessage, bool) {
	head, rest, nested := strings.Cut(path, ".")
	raw, ok := o[head]
	if !ok || !nested {
		return raw, ok
	}
	sub, err := Parse(raw)
	if err != nil {
		return nil, false
	}
	return sub.GetPath(rest)
}

// TakePath removes the field at a dotted path and returns it; an object the removal leaves empty is removed
// from its parent too.
func (o Object) TakePath(path string) (json.RawMessage, bool) {
	head, rest, nested := strings.Cut(path, ".")
	if !nested {
		return o.TakeRaw(path)
	}
	raw, ok := o[head]
	if !ok {
		return nil, false
	}
	sub, err := Parse(raw)
	if err != nil {
		return nil, false
	}
	v, ok := sub.TakePath(rest)
	if !ok {
		return nil, false
	}
	if len(sub) == 0 {
		delete(o, head)
	} else {
		o[head], _ = json.Marshal(sub)
	}
	return v, true
}

// String removes a string field; "" when absent.
func (o Object) String(name string) string {
	var s string
	_, _ = o.Take(name, &s)
	return s
}

// Rest returns the fields left, or nil.
func (o Object) Rest() map[string]json.RawMessage {
	if len(o) == 0 {
		return nil
	}
	return map[string]json.RawMessage(o)
}

// Builder writes a JSON object with fields in insertion order.
type Builder struct {
	keys []string
	vals map[string]json.RawMessage
}

// Set adds or replaces a field.
func (b *Builder) Set(name string, v any) {
	raw, ok := v.(json.RawMessage)
	if !ok {
		var err error
		raw, err = json.Marshal(v)
		if err != nil {
			panic(err)
		}
	}
	if b.vals == nil {
		b.vals = map[string]json.RawMessage{}
	}
	if _, ok := b.vals[name]; !ok {
		b.keys = append(b.keys, name)
	}
	b.vals[name] = raw
}

// SetPath sets a field by dotted path (background_options.completion_window), merging into an object
// already set at the parent.
func (b *Builder) SetPath(path string, v any) {
	head, rest, nested := strings.Cut(path, ".")
	if !nested {
		b.Set(path, v)
		return
	}
	var sub Builder
	if raw, ok := b.vals[head]; ok {
		if o, err := Parse(raw); err == nil {
			names := make([]string, 0, len(o))
			for k := range o {
				names = append(names, k)
			}
			sort.Strings(names)
			for _, k := range names {
				sub.Set(k, o[k])
			}
		}
	}
	sub.SetPath(rest, v)
	b.Set(head, json.RawMessage(sub.Bytes()))
}

// Delete removes a field.
func (b *Builder) Delete(name string) {
	if _, ok := b.vals[name]; !ok {
		return
	}
	delete(b.vals, name)
	for i, k := range b.keys {
		if k == name {
			b.keys = append(b.keys[:i], b.keys[i+1:]...)
			break
		}
	}
}

// Get returns a field's JSON.
func (b *Builder) Get(name string) (json.RawMessage, bool) {
	raw, ok := b.vals[name]
	return raw, ok
}

// Has reports whether a field is set.
func (b *Builder) Has(name string) bool {
	_, ok := b.vals[name]
	return ok
}

// Private reports whether an Extra key is a codec's private marker ("@..." or "$..."), never sent.
func Private(name string) bool { return strings.HasPrefix(name, "@") || strings.HasPrefix(name, "$") }

// Merge adds fields that are not set yet, in name order; private markers are never added.
func (b *Builder) Merge(extra map[string]json.RawMessage) {
	names := make([]string, 0, len(extra))
	for k := range extra {
		if Private(k) {
			continue
		}
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !b.Has(k) {
			b.Set(k, extra[k])
		}
	}
}

// MarshalJSON writes the object.
func (b *Builder) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range b.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(b.vals[k])
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// Bytes returns the object as JSON.
func (b *Builder) Bytes() []byte {
	out, _ := b.MarshalJSON()
	return out
}

// Equal reports whether two JSON texts hold the same value (numbers compared as written).
func Equal(a, b []byte) bool {
	var x, y any
	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()
	if da.Decode(&x) != nil || db.Decode(&y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return bytes.Equal(xb, yb)
}
