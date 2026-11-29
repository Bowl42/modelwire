// Package embedwire is what the Bedrock embedding codecs (Titan, Nova, Cohere Embed) share: strict JSON
// objects, bodies that put inline media into JSON as lazy base64 segments, the checks of the request
// fields none of their bodies has a place for, and purpose tables.
package embedwire

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Object reads a JSON object strictly: a member named twice is an error (as a model named twice is), and
// so is a body that is not an object. Values are the slices of b they span, not copied.
func Object(origin, what string, b []byte) (wirejson.Object, error) {
	i := jsonscan.SkipSpace(b, 0)
	if i >= len(b) || b[i] != '{' {
		return nil, fmt.Errorf("%s %s: not a JSON object", origin, what)
	}
	it := jsonscan.Open(b)
	o := wirejson.Object{}
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		name := m.Name()
		if _, dup := o[name]; dup {
			return nil, fmt.Errorf("%s %s: member %q named twice", origin, what, name)
		}
		o[name] = json.RawMessage(b[m.Start:m.End:m.End])
	}
	if err := it.Err(); err != nil {
		var probe any
		if jerr := json.Unmarshal(b, &probe); jerr != nil {
			return nil, fmt.Errorf("%s %s: %w", origin, what, jerr)
		}
		return nil, fmt.Errorf("%s %s: %w", origin, what, err)
	}
	return o, nil
}

// Take decodes the member name of o into v, removing it; a value of the wrong type is an error naming
// the member.
func Take(origin string, o wirejson.Object, name string, v any) (bool, error) {
	ok, err := o.Take(name, v)
	if err != nil {
		return ok, fmt.Errorf("%s request: %s: %w", origin, name, err)
	}
	return ok, nil
}

// ---------------------------------------------------------------- bodies

// Writer writes a JSON body as segments: the JSON text as it is, and inline media as lazy base64
// segments (body.Base64) that alias the media's bytes. The text is written into one growing buffer;
// a segment never covers bytes written after it was cut, so the buffer may grow freely.
type Writer struct {
	buf   []byte
	cut   int // the start of the text not yet in a segment
	segs  []body.Segment
	first []bool // per open object or array: no member written yet
}

// Open writes c ('{' or '[') and opens a level.
func (w *Writer) Open(c byte) {
	w.buf = append(w.buf, c)
	w.first = append(w.first, true)
}

// Close writes c ('}' or ']') and closes the level.
func (w *Writer) Close(c byte) {
	w.buf = append(w.buf, c)
	w.first = w.first[:len(w.first)-1]
}

// sep writes the comma before a member or element that is not the first of its level.
func (w *Writer) sep() {
	n := len(w.first) - 1
	if !w.first[n] {
		w.buf = append(w.buf, ',')
	}
	w.first[n] = false
}

// Key writes a member's name and its colon; the value follows.
func (w *Writer) Key(name string) {
	w.sep()
	w.buf = wire.AppendJSONString(w.buf, []byte(name))
	w.buf = append(w.buf, ':')
}

// Elem starts an element of an array; the value follows.
func (w *Writer) Elem() { w.sep() }

// Value writes a value that cannot fail to marshal (a string, a number, a list of them, raw JSON).
func (w *Writer) Value(v any) {
	switch x := v.(type) {
	case json.RawMessage:
		w.buf = append(w.buf, x...)
	case string:
		b, _ := json.Marshal(x)
		w.buf = append(w.buf, b...)
	case int:
		w.buf = strconv.AppendInt(w.buf, int64(x), 10)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			panic(err)
		}
		w.buf = append(w.buf, b...)
	}
}

// Member writes a member: Key and Value.
func (w *Writer) Member(name string, v any) {
	w.Key(name)
	w.Value(v)
}

// Text writes JSON text as it is (a fixed piece of a string around a base64 segment).
func (w *Writer) Text(s string) { w.buf = append(w.buf, s...) }

// Base64 writes data as standard base64, lazily: the body encodes it while read.
func (w *Writer) Base64(data []byte) {
	w.flush()
	w.segs = append(w.segs, body.Base64(data))
}

func (w *Writer) flush() {
	if len(w.buf) > w.cut {
		w.segs = append(w.segs, body.Raw(w.buf[w.cut:len(w.buf):len(w.buf)]))
		w.cut = len(w.buf)
	}
}

// Extra writes the members of a dialect's Extra (not its private markers), in name order, but the names
// skip lists (members the codec wrote itself).
func (w *Writer) Extra(x map[string]json.RawMessage, skip ...string) {
	for _, k := range wire.SortedKeys(x) {
		if wirejson.Private(k) || contains(skip, k) {
			continue
		}
		w.Member(k, x[k])
	}
}

// Body is what was written.
func (w *Writer) Body() body.Body {
	w.flush()
	return body.New(w.segs...)
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- checks

// Fields are the request fields a body has a place for, beyond its inputs.
type Fields uint16

const (
	TakesDimensions Fields = 1 << iota
	TakesPurpose
	TakesTruncate
	TakesNormalize
	TakesDeferred // Deferred and Output: a job writing to storage the caller names
)

// Unsent reports, as issues of the dialect's scope, the request fields name's body has no place for (all
// but takes), base64 packing (every Bedrock embedding body answers in JSON numbers), and the data of
// other dialects in Extra; and per input, token ids, a title and other dialects' data. It allocates
// nothing where it finds nothing.
func Unsent(d *wire.Diagnosis, name string, r *neutral.EmbeddingRequest, takes Fields) {
	wire.EmbeddingForeign(d, r, name)
	type field struct {
		set  bool
		path string
		f    Fields
	}
	for _, f := range [...]field{
		{r.Dimensions != nil, "dimensions", TakesDimensions}, {r.Purpose != "", "purpose", TakesPurpose}, {r.Truncate != "", "truncate", TakesTruncate},
		{r.Normalize != nil, "normalize", TakesNormalize}, {r.Output != nil, "output", TakesDeferred}, {r.Deferred, "deferred", TakesDeferred},
		{r.Instructions != "", "instructions", 0}, {r.User != "", "user", 0},
	} {
		if f.set && takes&f.f == 0 {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the body of %s has no field for %s", name, f.path))
		}
	}
	wire.PackingJSONOnly(d, r, name)
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if len(in.Tokens) > 0 {
			d.Add(wire.Unrep("field_unrepresentable", wire.InputPath(i)+".tokens", wire.ImpactRemovesInput, "%s takes no token ids", name))
		}
		if in.Title != "" {
			d.Add(wire.Unrep("field_unrepresentable", wire.InputPath(i)+".title", wire.ImpactRemovesSetting, "an input of %s has no title", name))
		}
	}
}

// OneInput reports a request that does not hold exactly one input, for a body that embeds one: none is
// inputs_required, several inputs_unrepresentable (neutral.SplitEmbeddings(req, 1) makes one request per
// input). It reports whether the request has one input.
func OneInput(d *wire.Diagnosis, name string, r *neutral.EmbeddingRequest) bool {
	switch len(r.Inputs) {
	case 0:
		d.Add(wire.Issue{Code: "inputs_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs", Message: name + " embeds one input"})
		return false
	case 1:
		return true
	}
	d.Add(wire.InputsUnrepresentable("%s embeds one input per request, not %d", name, len(r.Inputs)))
	return false
}

// ExtraPath is the path of a member of an input's Extra under a dialect.
func ExtraPath(i int, dialectName, member string) string {
	return wire.InputPath(i) + ".extra[" + dialectName + "][" + member + "]"
}

// ---------------------------------------------------------------- purposes

// Purpose is a registry purpose word and the wire value a dialect's own definition gives it.
type Purpose struct{ Word, Value string }

// PurposeValue is the wire value of a purpose word: the model's (its embedding.purposes, m viewed for the
// dialect) where it states one, else the dialect's table.
func PurposeValue(m *catalog.Model, table []Purpose, word string) (string, bool) {
	if m != nil && m.Embedding != nil {
		for _, p := range m.Embedding.Purposes {
			if p.Word == word {
				return p.Value, true
			}
		}
	}
	for _, p := range table {
		if p.Word == word {
			return p.Value, true
		}
	}
	return "", false
}

// PurposeWord is the registry word the dialect's table gives a wire value.
func PurposeWord(table []Purpose, value string) (string, bool) {
	for _, p := range table {
		if p.Value == value {
			return p.Word, true
		}
	}
	return "", false
}

// ---------------------------------------------------------------- field paths

// IntValue is a FieldPath.Value for an integer field: a JSON number that is an integer.
func IntValue(v any, _ *catalog.Model) (any, bool) {
	f, ok := v.(float64)
	if !ok || f != float64(int(f)) {
		return nil, false
	}
	return int(f), true
}

// TypesValue is a FieldPath.Value for a list of vector types (a default stated as one type word, or a
// list of them): the neutral list.
func TypesValue(v any, _ *catalog.Model) (any, bool) {
	switch x := v.(type) {
	case string:
		return []neutral.VectorType{neutral.VectorType(x)}, true
	case []any:
		out := make([]neutral.VectorType, 0, len(x))
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return nil, false
			}
			out = append(out, neutral.VectorType(s))
		}
		return out, true
	}
	return nil, false
}

// UnsentMedia reports the fields of a media item a body has no place for beyond its bytes or location
// and its media type: filename, title, context, detail, citations (wire.UnsentMedia's issues, without
// reflection: a check that finds nothing allocates nothing). at is the item's path, called only to
// report one.
func UnsentMedia(d *wire.Diagnosis, at func() string, what string, m *neutral.Media) {
	if m == nil {
		return
	}
	for _, f := range [...]struct {
		set        bool
		name, word string
	}{{m.Filename != "", "filename", "filename"}, {m.Title != "", "title", "title"}, {m.Context != "", "context", "context"},
		{m.Detail != "", "detail", "detail"}, {m.Citations, "citations", "citations"}} {
		if f.set {
			d.Add(wire.Unrep("media_field_unrepresentable", at()+".media."+f.name, wire.ImpactRemovesMetadata, "%s has no %s", what, f.word))
		}
	}
}
