package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// Every model and offer file of the embedded catalog lies where ModelPath and OfferPath put it.
func TestEmbeddedPathsAreTheLayout(t *testing.T) {
	fsys := os.DirFS("embedded")
	n := 0
	for _, pattern := range []string{"*/models/*.json", "*/offers/*/*.json"} {
		names, err := fs.Glob(fsys, pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			b, err := fs.ReadFile(fsys, name)
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				ID    string `json:"id"`
				Model *struct {
					Publisher string `json:"publisher"`
				} `json:"model"`
				IDs []struct {
					ID string `json:"id"`
				} `json:"ids"`
			}
			if err := json.Unmarshal(b, &doc); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			provider := strings.SplitN(name, "/", 2)[0]
			var want string
			if strings.Contains(pattern, "models") {
				want = ModelPath(provider, doc.ID)
			} else {
				pub := NoPublisher
				if doc.Model != nil {
					pub = doc.Model.Publisher
				}
				want = OfferPath(provider, pub, doc.IDs[0].ID)
			}
			if name != want {
				t.Errorf("%s: the layout puts it at %s", name, want)
			}
			n++
		}
	}
	if n < 100 {
		t.Fatalf("only %d files", n)
	}
}

// The slug rule, on the ids every case of tools/testdata/slugs.json gives (tools/lint_test.py checks lint.py's
// slug on the same file).
func TestSlug(t *testing.T) {
	b, err := os.ReadFile("../tools/testdata/slugs.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := Slug(c.ID); got != c.Slug {
			t.Errorf("Slug(%q) = %q, want %q", c.ID, got, c.Slug)
		}
	}
}

// A tree whose files are put where ModelPath and OfferPath say, documents unchanged, bundles to the same bytes
// as the catalog it was taken from, whatever its files' formatting.
func TestLayoutGivesTheSameDigest(t *testing.T) {
	src := os.DirFS("embedded")
	want, digest, err := Bundle(src)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(src)
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	put := func(name string, b []byte) {
		// reformatted: the bundle keeps members and spellings, not whitespace
		var indented bytes.Buffer
		if err := json.Indent(&indented, b, "", "    "); err != nil {
			t.Fatal(err)
		}
		out[name] = &fstest.MapFile{Data: indented.Bytes()}
	}
	for key, p := range c.Providers {
		b, err := fs.ReadFile(src, key+"/provider.json")
		if err != nil {
			t.Fatal(err)
		}
		put(key+"/provider.json", b)
		if b, err := fs.ReadFile(src, key+"/sources.json"); err == nil {
			put(key+"/sources.json", b)
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		for _, o := range p.Offers() {
			pub := NoPublisher
			if o.ModelRef != nil {
				pub = o.ModelRef.Publisher
			}
			put(OfferPath(key, pub, o.IDs[0].ID), o.Raw())
		}
	}
	for _, m := range c.Models() {
		put(ModelPath(m.Publisher.Key, m.ID), m.raw)
	}
	got, gotDigest, err := Bundle(out)
	if err != nil {
		t.Fatal(err)
	}
	if gotDigest != digest || string(got) != string(want) {
		t.Fatalf("digest %s, want %s", gotDigest, digest)
	}
}

// A bundle is validated as the tree it was made from, its documents' order standing for the tree's file names.
func TestValidateBundle(t *testing.T) {
	b, _, err := Bundle(os.DirFS("embedded"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBundle(b, WithValidation()); err != nil {
		t.Fatal(err)
	}
	tree, err := readDocs(os.DirFS("embedded"))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := facts(registryJSON)
	if err != nil {
		t.Fatal(err)
	}
	for i := range tree {
		if len(tree[i].models) > 1 {
			m := tree[i].models
			m[0], m[1] = m[1], m[0]
			break
		}
	}
	swapped, _, err := tree.bundle(reg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBundle(swapped); err != nil {
		t.Fatalf("without validation the order does not matter: %v", err)
	}
	_, err = LoadBundle(swapped, WithValidation())
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Problems) != 1 || !strings.Contains(ve.Problems[0], "path order") {
		t.Fatalf("got %v, want one problem of path order", err)
	}
}
