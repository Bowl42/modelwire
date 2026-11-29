package gc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
)

// The Gemini API's JSON, read strictly and written as body segments.

// Member is one member of an object as it came: its name (as written) and its value.
type Member struct {
	Name  string
	Value json.RawMessage
}

// Object is a JSON object read strictly: no member named twice (lowerCamelCase and snake_case spellings
// of one name are the same member: the API's JSON mapping takes both), its members in order.
type Object struct {
	list []Member
	used []bool
}

// Parse reads a JSON object strictly; where names the object in errors.
func Parse(b []byte, where string) (*Object, error) {
	t := bytes.TrimSpace(b)
	if len(t) == 0 || t[0] != '{' {
		return nil, fmt.Errorf("%s is not an object", where)
	}
	if end, err := jsonscan.Skip(t, 0); err != nil || end != len(t) {
		return nil, fmt.Errorf("%s is not one JSON object", where)
	}
	o := &Object{}
	it := jsonscan.Open(t)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		name := m.Name()
		c := Camel(name)
		for _, x := range o.list {
			if Camel(x.Name) == c {
				return nil, fmt.Errorf("%s names %s twice", where, c)
			}
		}
		o.list = append(o.list, Member{Name: name, Value: json.RawMessage(t[m.Start:m.End:m.End])})
	}
	if err := it.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	o.used = make([]bool, len(o.list))
	return o, nil
}

// Take returns the member of a lowerCamelCase name (in either spelling) and marks it read; a null value
// is absent (read all the same).
func (o *Object) Take(name string) (json.RawMessage, bool) {
	for i, m := range o.list {
		if !o.used[i] && Camel(m.Name) == name {
			o.used[i] = true
			if jsonscan.IsNull(m.Value) {
				return nil, false
			}
			return m.Value, true
		}
	}
	return nil, false
}

// Has reports whether the object names a member (in either spelling), read or not.
func (o *Object) Has(name string) bool {
	for _, m := range o.list {
		if Camel(m.Name) == name {
			return true
		}
	}
	return false
}

// Spelling is the name, as written, of the member of a lowerCamelCase name; name where there is none.
func (o *Object) Spelling(name string) string {
	for _, m := range o.list {
		if Camel(m.Name) == name {
			return m.Name
		}
	}
	return name
}

// Rest is the members not read, by name as written; nil when none.
func (o *Object) Rest() map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for i, m := range o.list {
		if o.used[i] {
			continue
		}
		if out == nil {
			out = map[string]json.RawMessage{}
		}
		out[m.Name] = m.Value
	}
	return out
}

// RestNames are the names of the members not read, in the body's order.
func (o *Object) RestNames() []string {
	var out []string
	for i, m := range o.list {
		if !o.used[i] {
			out = append(out, m.Name)
		}
	}
	return out
}

// String takes a string member; ok is false where it is absent, and an error where it is not a string.
func (o *Object) String(name string) (string, bool, error) {
	raw, ok := o.Take(name)
	if !ok {
		return "", false, nil
	}
	s, good := jsonscan.String(raw)
	if !good {
		return "", false, fmt.Errorf("%s is not a string", name)
	}
	return s, true, nil
}

// Camel is a member name in lowerCamelCase (output_dimensionality: outputDimensionality).
func Camel(s string) string {
	if strings.IndexByte(s, '_') < 0 {
		return s
	}
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

// ---------------------------------------------------------------- writing

// Writer builds a JSON body of byte segments and lazy base64 segments (a media's bytes are never encoded
// into a copy: body.Base64 encodes them while the body is read).
type Writer struct {
	segs []body.Segment
	buf  []byte
}

// S appends s.
func (w *Writer) S(s string) { w.buf = append(w.buf, s...) }

// B appends b.
func (w *Writer) B(b []byte) { w.buf = append(w.buf, b...) }

// Str appends s as a JSON string.
func (w *Writer) Str(s string) { w.buf = wire.AppendJSONString(w.buf, []byte(s)) }

// Int appends n.
func (w *Writer) Int(n int) { w.buf = strconv.AppendInt(w.buf, int64(n), 10) }

// Key appends ,"name": (no comma after an opening brace).
func (w *Writer) Key(name string) {
	if n := len(w.buf); n > 0 && w.buf[n-1] != '{' && w.buf[n-1] != '[' {
		w.buf = append(w.buf, ',')
	}
	w.Str(name)
	w.buf = append(w.buf, ':')
}

// Base64 appends data as a lazy base64 segment (without its quotes).
func (w *Writer) Base64(data []byte) {
	n := len(w.buf)
	w.segs = append(w.segs, body.Raw(w.buf[:n:n]))
	w.buf = w.buf[n:]
	w.segs = append(w.segs, body.Base64(data))
}

// Merge appends the members of kept not in built, in name order.
func (w *Writer) Merge(kept map[string]json.RawMessage, built ...string) {
	for _, k := range sortedKeys(kept) {
		if k == "" || k[0] == '@' || k[0] == '$' || contains(built, Camel(k)) {
			continue
		}
		w.Key(k)
		w.B(kept[k])
	}
}

// Body is what was written.
func (w *Writer) Body() body.Body {
	if len(w.segs) == 0 {
		return body.Bytes(w.buf)
	}
	n := len(w.buf)
	return body.New(append(w.segs, body.Raw(w.buf[:n:n]))...)
}

// Len is the number of bytes written to the current byte segment (for tests).
func (w *Writer) Len() int { return len(w.buf) }

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]json.RawMessage) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// WriterOn is a Writer appending to dst (for a writer of byte segments only, read back with Bytes).
func WriterOn(dst []byte) Writer { return Writer{buf: dst} }

// Bytes is what was written to the current byte segment: the whole of a writer that wrote no base64
// segment.
func (w *Writer) Bytes() []byte { return w.buf }

// Float32 appends f as the shortest decimal that reads back as the same float32.
func (w *Writer) Float32(f float32) { w.buf = strconv.AppendFloat(w.buf, float64(f), 'g', -1, 32) }
