package catalog

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// Every property the schemas give a model, an offer, a provider file or an overlay has a Go field with its JSON name, all the
// way down, so no fact is reachable only through Raw. The test walks the JSON Schemas (following $ref, allOf,
// oneOf and anyOf) beside the Go types and fails with the paths that have no field.
func TestEveryPropertyIsTyped(t *testing.T) {
	w := schemaWalker{docs: map[string]map[string]any{}, seen: map[string]bool{}}
	for _, n := range []string{"common", "model", "offer", "provider", "overlay"} {
		b, err := os.ReadFile("../schema/" + n + ".schema.json")
		if err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		w.docs[n] = d
	}
	w.walk("model", w.docs["model"], reflect.TypeOf(Model{}), "model")
	w.walk("provider", w.docs["provider"], reflect.TypeOf(Provider{}), "provider")
	w.walk("overlay", w.docs["overlay"], reflect.TypeOf(Overlay{}), "overlay")
	// an offer's facts are its merged view (a Model); what only an offer has is the Offer's own
	offer := w.docs["offer"]["properties"].(map[string]any)
	viewProps, ownProps := map[string]any{}, map[string]any{}
	for k, v := range offer {
		if _, ok := w.docs["model"]["properties"].(map[string]any)[k]; ok {
			viewProps[k] = v
		} else {
			ownProps[k] = v
		}
	}
	w.walk("offer", map[string]any{"properties": viewProps}, reflect.TypeOf(Model{}), "offer")
	w.walk("offer", map[string]any{"properties": ownProps}, reflect.TypeOf(Offer{}), "offer")
	sort.Strings(w.missing)
	for _, m := range w.missing {
		t.Error(m)
	}
}

type schemaWalker struct {
	docs    map[string]map[string]any
	seen    map[string]bool
	missing []string
}

// resolve follows a $ref to its node and the document it is in.
func (w *schemaWalker) resolve(doc string, n map[string]any) (string, map[string]any) {
	for {
		ref, ok := n["$ref"].(string)
		if !ok {
			return doc, n
		}
		file, frag, _ := strings.Cut(ref, "#")
		if file != "" {
			doc = strings.TrimSuffix(file, ".schema.json")
		}
		var x any = w.docs[doc]
		for _, p := range strings.Split(strings.Trim(frag, "/"), "/") {
			if p != "" {
				x = x.(map[string]any)[p]
			}
		}
		n = x.(map[string]any)
	}
}

// parts are the node and every subschema whose properties it also has (allOf, oneOf, anyOf, if/then/else).
func (w *schemaWalker) parts(doc string, n map[string]any) []struct {
	doc string
	n   map[string]any
} {
	doc, n = w.resolve(doc, n)
	out := []struct {
		doc string
		n   map[string]any
	}{{doc, n}}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		l, _ := n[k].([]any)
		for _, x := range l {
			if m, ok := x.(map[string]any); ok {
				out = append(out, w.parts(doc, m)...)
			}
		}
	}
	for _, k := range []string{"then", "else"} {
		if m, ok := n[k].(map[string]any); ok {
			out = append(out, w.parts(doc, m)...)
		}
	}
	return out
}

func (w *schemaWalker) walk(doc string, n map[string]any, t reflect.Type, path string) {
	t = elem(t)
	key := path + "|" + t.String()
	if w.seen[key] {
		return
	}
	w.seen[key] = true
	var props map[string]any
	var items, values []struct {
		doc string
		n   map[string]any
	}
	for _, p := range w.parts(doc, n) {
		if ps, ok := p.n["properties"].(map[string]any); ok {
			if props == nil {
				props = map[string]any{}
			}
			for k, v := range ps {
				// a property a part only restricts (a pattern in an if/then) has its schema elsewhere
				if vm, ok := v.(map[string]any); ok && (len(vm) > 1 || vm["$ref"] != nil || vm["type"] != nil || props[k] == nil) {
					props[k] = withDoc(p.doc, vm)
				}
			}
		}
		if it, ok := p.n["items"].(map[string]any); ok {
			items = append(items, struct {
				doc string
				n   map[string]any
			}{p.doc, it})
		}
		if ap, ok := p.n["additionalProperties"].(map[string]any); ok {
			values = append(values, struct {
				doc string
				n   map[string]any
			}{p.doc, ap})
		}
	}
	for _, it := range items {
		w.walk(it.doc, it.n, sliceElem(t), path+"[]")
	}
	for _, v := range values {
		if t.Kind() == reflect.Map {
			w.walk(v.doc, v.n, t.Elem(), path+".*")
		} else if t.Kind() == reflect.Struct {
			w.missing = append(w.missing, path+": a map in the schema, "+t.String()+" in Go")
		}
	}
	if len(props) == 0 {
		return
	}
	if t.Kind() != reflect.Struct {
		w.missing = append(w.missing, path+": an object in the schema, "+t.String()+" in Go")
		return
	}
	fields := jsonFields(t)
	for _, k := range sortedKeys(props) {
		if k == "$schema" {
			continue
		}
		f, ok := fields[k]
		if !ok {
			w.missing = append(w.missing, path+"."+k)
			continue
		}
		pn := props[k].(map[string]any)
		w.walk(pn["\x00doc"].(string), pn, f.Type, path+"."+k)
	}
}

func withDoc(doc string, n map[string]any) map[string]any {
	out := map[string]any{"\x00doc": doc}
	for k, v := range n {
		out[k] = v
	}
	return out
}

func elem(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func sliceElem(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		return t.Elem()
	}
	return t
}

// jsonFields are a struct's fields by JSON name, embedded structs' included.
func jsonFields(t reflect.Type) map[string]reflect.StructField {
	out := map[string]reflect.StructField{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous && name == "" {
			for k, v := range jsonFields(elem(f.Type)) {
				out[k] = v
			}
			continue
		}
		if name == "" || name == "-" {
			continue
		}
		out[name] = f
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		if k != "\x00doc" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
