package generatecontent

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/internal/wirejson"
)

// parse reads a JSON object and renames its snake_case keys to the lowerCamelCase names the API
// reference uses: the API's JSON mapping accepts both (the guides' REST examples write inline_data,
// mime_type, thinking_config, service_tier), and the codec reads one.
func parse(b []byte) (wirejson.Object, error) {
	o, err := wirejson.Parse(b)
	if err != nil {
		return nil, err
	}
	for k, v := range o {
		if !strings.Contains(k, "_") {
			continue
		}
		c := camel(k)
		if _, ok := o[c]; !ok {
			o[c] = v
			delete(o, k)
		}
	}
	return o, nil
}

func camel(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

// rest returns the fields left in o as one JSON object, or nil.
func rest(o wirejson.Object) json.RawMessage {
	if len(o) == 0 {
		return nil
	}
	b, _ := json.Marshal(map[string]json.RawMessage(o))
	return b
}

// obj builds a JSON object with fields in insertion order, and can merge kept fields into it.
type obj struct {
	keys []string
	vals map[string]json.RawMessage
}

func (b *obj) set(name string, v any) {
	raw, ok := v.(json.RawMessage)
	if !ok {
		var err error
		if raw, err = json.Marshal(v); err != nil {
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

func (b *obj) empty() bool { return len(b.keys) == 0 }

// merge adds the fields of a kept JSON object that are not set yet; where both hold an object, it
// merges the kept one into the built one, field by field. Private markers ("@..." or "$..." at the
// top of an Extra) are never written.
func (b *obj) merge(kept json.RawMessage) {
	b.mergeKept(kept, true)
}

func (b *obj) mergeKept(kept json.RawMessage, top bool) {
	if len(kept) == 0 {
		return
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(kept, &m) != nil {
		return
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if top && wirejson.Private(k) {
			continue
		}
		if cur, ok := b.vals[k]; ok {
			if isObject(cur) && isObject(m[k]) {
				b.vals[k] = mergeRaw(cur, m[k])
			}
			continue
		}
		b.set(k, m[k])
	}
}

func (b *obj) bytes() json.RawMessage {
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
	return buf.Bytes()
}

func (b *obj) MarshalJSON() ([]byte, error) { return b.bytes(), nil }

func mergeRaw(built, kept json.RawMessage) json.RawMessage {
	var bm map[string]json.RawMessage
	if json.Unmarshal(built, &bm) != nil {
		return built
	}
	var b obj
	names := make([]string, 0, len(bm))
	for k := range bm {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		b.set(k, bm[k])
	}
	b.mergeKept(kept, false)
	return b.bytes()
}

func isObject(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && t[0] == '{'
}

// takeRem removes a kept sub-object remainder (the fields of a wire sub-object the neutral form does
// not model) from a dialect's Extra copy.
func takeRem(extra map[string]json.RawMessage, name string) json.RawMessage {
	v, ok := extra[name]
	if !ok {
		return nil
	}
	delete(extra, name)
	return v
}

func copyMap(m map[string]json.RawMessage) map[string]json.RawMessage {
	if m == nil {
		return map[string]json.RawMessage{}
	}
	out := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// remObject reads a kept remainder as an Object (empty when absent).
func remObject(raw json.RawMessage) wirejson.Object {
	if len(raw) == 0 {
		return wirejson.Object{}
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return wirejson.Object{}
	}
	return o
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func jsonEqual(a, b []byte) bool { return len(a) > 0 && len(b) > 0 && wirejson.Equal(a, b) }
