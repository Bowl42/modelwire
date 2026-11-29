// Package audiowire holds what the OpenAI audio and embedding codecs share: a strict reading of a JSON
// object (a member named twice is an error, as a form field given twice is), and JSON bodies whose
// inline media go as base64 segments encoded while the body is read, never as an encoded copy.
package audiowire

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wirejson"
)

// Parse reads a JSON object strictly: a member named twice, a body that is not one object, and data after
// it are errors (origin names the codec in them). Values are the slices of b they span, as wirejson.Parse
// gives them.
func Parse(origin string, b []byte) (wirejson.Object, error) {
	it := jsonscan.Open(b)
	o := wirejson.Object{}
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		name := m.Name()
		if _, dup := o[name]; dup {
			return nil, fmt.Errorf("%s: member %q named twice", origin, name)
		}
		o[name] = json.RawMessage(b[m.Start:m.End:m.End])
	}
	if err := it.Err(); err != nil {
		var probe map[string]json.RawMessage
		if jerr := json.Unmarshal(b, &probe); jerr != nil {
			return nil, fmt.Errorf("%s: %w", origin, jerr)
		}
		return nil, fmt.Errorf("%s: %w", origin, err)
	}
	// what follows the object: its closing brace (none read yet for a non-empty one), then white space
	i := jsonscan.SkipSpace(b, it.Pos())
	if len(o) > 0 {
		if i >= len(b) || b[i] != '}' {
			return nil, fmt.Errorf("%s: the object does not end", origin)
		}
		i++
	} else {
		i = jsonscan.SkipSpace(b, 0) // "{}": Open read nothing past it
		if end, err := jsonscan.Skip(b, i); err == nil {
			i = end
		}
	}
	if jsonscan.SkipSpace(b, i) != len(b) {
		return nil, fmt.Errorf("%s: data after the object", origin)
	}
	return o, nil
}

// Members lists the member names of an object in the order written (for checks that name members in
// the body's order); nil for a value that is not an object.
func Members(b []byte) []string {
	var out []string
	it := jsonscan.Open(b)
	for {
		m, ok := it.Next()
		if !ok {
			return out
		}
		out = append(out, m.Name())
	}
}

// placeholder marks, in JSON text, where the base64 of the next media goes: a raw NUL never appears in
// JSON a builder writes (control characters in strings are escaped).
const placeholder = 0

// Lazy collects the inline media of a JSON body: Media gives the string value that holds one (its
// prefix, a data: URL's head or nothing, then the base64), Body turns the JSON text into the body.
type Lazy struct {
	media [][]byte
}

// Media is the JSON string prefix followed by the base64 of data, as a value to set in a builder; the
// base64 is written when the body is read.
func (l *Lazy) Media(prefix string, data []byte) json.RawMessage {
	q, _ := json.Marshal(prefix)
	l.media = append(l.media, data)
	out := make([]byte, 0, len(q)+1)
	out = append(out, q[:len(q)-1]...)
	return append(append(out, placeholder), '"')
}

// Body is js with each placeholder replaced by the base64 of its media, in order: segments aliasing js
// and the media.
func (l *Lazy) Body(js []byte) (body.Body, error) {
	if len(l.media) == 0 {
		return body.Bytes(js), nil
	}
	segs := make([]body.Segment, 0, 2*len(l.media)+1)
	rest := js
	for _, m := range l.media {
		i := bytes.IndexByte(rest, placeholder)
		if i < 0 {
			return body.Body{}, fmt.Errorf("audiowire: a media value was not written")
		}
		segs = append(segs, body.Raw(rest[:i]), body.Base64(m))
		rest = rest[i+1:]
	}
	if bytes.IndexByte(rest, placeholder) >= 0 {
		return body.Body{}, fmt.Errorf("audiowire: a NUL byte outside a media value")
	}
	return body.New(append(segs, body.Raw(rest))...), nil
}

// Array joins JSON values into an array as they are, without validating them (a value holding a Media
// placeholder is not JSON until the body is made, so a builder must not marshal it).
func Array(items []json.RawMessage) json.RawMessage {
	n := 2
	for _, it := range items {
		n += len(it) + 1
	}
	out := make([]byte, 0, n)
	out = append(out, '[')
	for i, it := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, it...)
	}
	return append(out, ']')
}
