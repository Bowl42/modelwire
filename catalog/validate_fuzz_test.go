package catalog

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

// A provider file whose key is not its directory's is refused with the problems lint.py reports (the key, and
// the offers of its models, which now name a publisher the catalog lacks), not a crash.
func TestValidateProviderKeyNotDirectory(t *testing.T) {
	fsys := copyTree(t, os.DirFS("embedded"))
	b := fsys["writer/provider.json"].Data
	var p map[string]any
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	p["key"] = "palmyra-x"
	fsys["writer/provider.json"] = &fstest.MapFile{Data: mustJSON(t, p)}
	_, err := Load(fsys, WithValidation())
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("got %v, want a ValidationError", err)
	}
	found := false
	for _, x := range ve.Problems {
		if strings.Contains(x, "internal error") {
			t.Error(x)
		}
		if strings.Contains(x, "writer/provider.json: key palmyra-x is not the provider's directory, writer") {
			found = true
		}
	}
	for _, want := range []string{"us.writer.palmyra-x4-v1-0.json: no model writer/palmyra-x4 in the catalog",
		"us.writer.palmyra-x5-v1-0.json: no model writer/palmyra-x5 in the catalog"} {
		if !in(ve.Problems, "amazon/offers/writer/"+want) {
			t.Errorf("missing %s", want)
		}
	}
	if len(ve.Problems) != 3 {
		t.Errorf("%d problems, want lint.py's 3", len(ve.Problems))
	}
	if !found {
		t.Errorf("no key problem in:\n  %s", strings.Join(ve.Problems, "\n  "))
	}
}

// A number beyond a double is JavaScript's Infinity: not a number to Ajv, and equal to any other such number.
func TestSchemaNumberBeyondDouble(t *testing.T) {
	n := &schemaNode{types: []string{"number"}}
	for _, lit := range []string{"1e400", "-1e400", "1" + strings.Repeat("0", 400)} {
		if n.valid(quiet, json.Number(lit), nil) {
			t.Errorf("%s is a number", lit)
		}
	}
	for _, lit := range []string{"1e300", "1e-400", "0"} {
		if !n.valid(quiet, json.Number(lit), nil) {
			t.Errorf("%s is not a number", lit)
		}
	}
	if !jsonEqual(json.Number("1e400"), json.Number("2e400")) || jsonEqual(json.Number("1e400"), json.Number("-1e400")) {
		t.Error("numbers beyond a double compare as Infinity")
	}
	u := &schemaNode{uniqueItems: true, minItems: -1, maxItems: -1}
	if u.valid(quiet, []any{json.Number("1e400"), json.Number("2e400")}, nil) {
		t.Error("two Infinities are not unique")
	}
}

func copyTree(t testing.TB, src fs.FS) fstest.MapFS {
	out := fstest.MapFS{}
	err := fs.WalkDir(src, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".json") {
			return err
		}
		b, err := fs.ReadFile(src, name)
		out[name] = &fstest.MapFile{Data: b}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mustJSON(t testing.TB, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fuzzTree is the embedded tree's documents, read once, and its provider, model and offer files.
var fuzzTree = sync.OnceValues(func() (fuzzDocs, error) {
	t, err := readDocs(os.DirFS("embedded"))
	if err != nil {
		return fuzzDocs{}, err
	}
	d := fuzzDocs{tree: t}
	for i := range t {
		d.files = append(d.files, t[i].provider.name)
		for _, f := range append(append([]docFile{}, t[i].models...), t[i].offers...) {
			d.files = append(d.files, f.name)
		}
	}
	return d, nil
})

type fuzzDocs struct {
	tree  docTree
	files []string
}

// doc returns a copy of the tree with a pointer to one of its documents, by name.
func (d fuzzDocs) doc(name string) (docTree, *docFile) {
	t := make(docTree, len(d.tree))
	copy(t, d.tree)
	var target *docFile
	for i := range t {
		t[i].models = append([]docFile(nil), t[i].models...)
		t[i].offers = append([]docFile(nil), t[i].offers...)
		if t[i].provider.name == name {
			target = &t[i].provider
		}
		for j := range t[i].models {
			if t[i].models[j].name == name {
				target = &t[i].models[j]
			}
		}
		for j := range t[i].offers {
			if t[i].offers[j].name == name {
				target = &t[i].offers[j]
			}
		}
	}
	return t, target
}

// leaf is a string value of a document and how to change it.
type leaf struct {
	value string
	set   func(string)
}

// stringLeaves are a document's string values, in a fixed order.
func stringLeaves(v any) []leaf {
	var out []leaf
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			ks := make([]string, 0, len(x))
			for k := range x {
				ks = append(ks, k)
			}
			sort.Strings(ks)
			for _, k := range ks {
				if s, ok := x[k].(string); ok {
					out = append(out, leaf{s, func(n string) { x[k] = n }})
				} else {
					walk(x[k])
				}
			}
		case []any:
			for i := range x {
				if s, ok := x[i].(string); ok {
					out = append(out, leaf{s, func(n string) { x[i] = n }})
				} else {
					walk(x[i])
				}
			}
		}
	}
	walk(v)
	return out
}

// FuzzValidate changes one string of one provider, model or offer file of the embedded tree, to a string of
// another file (so that it stays a name the schemas take: a key, an id, a dialect, a meter) or, given one, to
// the fuzzer's, and validates the tree as a bundle: whatever the change, validation reports problems, never
// an internal error (a panic its guards caught).
func FuzzValidate(f *testing.F) {
	d, err := fuzzTree()
	if err != nil {
		f.Fatal(err)
	}
	c, err := defaultChecker()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(uint(0), uint(0), uint(1), uint(0), "")
	f.Add(uint(3), uint(5), uint(7), uint(2), "")
	f.Add(uint(400), uint(12), uint(20), uint(3), "")
	f.Add(uint(700), uint(30), uint(300), uint(9), "openai.chat_completions")
	f.Fuzz(func(t *testing.T, doc, at, donorDoc, donorAt uint, value string) {
		tree, target := d.doc(d.files[doc%uint(len(d.files))])
		v, err := parseValue(target.data)
		if err != nil {
			t.Fatal(err)
		}
		leaves := stringLeaves(v)
		if len(leaves) == 0 {
			return
		}
		if value == "" {
			_, donor := d.doc(d.files[donorDoc%uint(len(d.files))])
			dv, err := parseValue(donor.data)
			if err != nil {
				t.Fatal(err)
			}
			dl := stringLeaves(dv)
			if len(dl) == 0 {
				return
			}
			value = dl[donorAt%uint(len(dl))].value
		}
		leaves[at%uint(len(leaves))].set(value)
		if target.data, err = json.Marshal(v); err != nil {
			t.Fatal(err)
		}
		_, problems := c.validate(tree, nil)
		for _, p := range problems {
			if strings.Contains(p, "internal error") {
				t.Fatal(p)
			}
		}
	})
}
