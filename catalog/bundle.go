package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
)

// BundleFormat is the version of the bundle layout (schema/bundle.schema.json) that Bundle writes and
// LoadBundle reads. It changes only when the layout around the documents changes (see the README's "The
// catalog bundle"); the documents themselves follow the catalog's schemas.
const BundleFormat = 1

// A bundle is the whole catalog as one JSON document, for programs that read the catalog without this
// module's file tree (schema/bundle.schema.json):
//
//	{"format":1,"digest":"sha256:<hex>","registry":{...},"providers":{"<key>":{"provider":{...},
//	"sources":{...},"models":[...],"offers":[...]}}}
//
// registry is catalog/registry.json; under providers, by key, provider is <key>/provider.json, sources the
// sources member of <key>/sources.json (absent when the provider has none), models <key>/models/*.json and
// offers <key>/offers/*/*.json, each list in file path order. Every document is the file's facts as written:
// its members in the file's order, numbers and strings as the file spells them, insignificant whitespace and
// the $schema member (a path into the repository) left out. Nothing is added or derived.
//
// The bundle is compact JSON with format and digest its first two members. Digest is "sha256:" and the hex
// SHA-256 of the bundle without its digest member, that is of the same bytes with `"digest":"sha256:<hex>",`
// removed; equal catalogs give equal bytes and so an equal digest, usable as an ETag.

// Bundle returns the catalog in fsys (laid out as Load reads it) and the compiled-in registry as a bundle,
// and the bundle's digest. The bytes depend on the files' contents alone.
func Bundle(fsys fs.FS) ([]byte, string, error) {
	t, err := readDocs(fsys)
	if err != nil {
		return nil, "", err
	}
	reg, err := facts(registryJSON)
	if err != nil {
		return nil, "", fmt.Errorf("registry.json: %w", err)
	}
	return t.bundle(reg)
}

// LoadBundle reads a bundle (Bundle) into a catalog. It refuses a bundle of another format, one whose digest
// does not match its contents, and one whose registry is not the one compiled into this package: its names
// would not mean what this module's code reads them as. Whitespace between tokens is ignored, so a bundle
// reformatted in transit still loads. Its facts are checked as Load checks a tree's (cache writes of a
// model with several lifetimes); WithValidation checks it as Load does a tree, its documents' order standing
// for the file names (path order). Layer an overlay over the result with Catalog.WithOverlay.
func LoadBundle(b []byte, opts ...LoadOption) (*Catalog, error) {
	var c bytes.Buffer
	if err := json.Compact(&c, b); err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	if err := uniqueMembers(c.Bytes()); err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	var doc struct {
		Format    *int                       `json:"format"`
		Digest    string                     `json:"digest"`
		Registry  json.RawMessage            `json:"registry"`
		Providers map[string]*bundleProvider `json:"providers"`
	}
	d := json.NewDecoder(bytes.NewReader(c.Bytes()))
	d.DisallowUnknownFields()
	if err := d.Decode(&doc); err != nil {
		return nil, fmt.Errorf("bundle: %w", err)
	}
	if d.More() {
		return nil, errors.New("bundle: more than one JSON value")
	}
	if doc.Format == nil || *doc.Format != BundleFormat {
		f := "none"
		if doc.Format != nil {
			f = strconv.Itoa(*doc.Format)
		}
		return nil, fmt.Errorf("bundle: format %s; this module reads format %d", f, BundleFormat)
	}
	head := fmt.Sprintf(`{"format":%d,`, BundleFormat)
	member := fmt.Sprintf(`"digest":%q,`, doc.Digest)
	rest, ok := bytes.CutPrefix(c.Bytes(), []byte(head+member))
	if !ok {
		return nil, errors.New("bundle: format and digest are not its first two members")
	}
	if want := digest(append([]byte(head), rest...)); doc.Digest != want {
		return nil, fmt.Errorf("bundle: digest %s does not match its contents (%s)", doc.Digest, want)
	}
	reg, err := facts(registryJSON)
	if err != nil {
		return nil, fmt.Errorf("registry.json: %w", err)
	}
	if !bytes.Equal(doc.Registry, reg) {
		return nil, errors.New("bundle: its registry is not this module's; read it with the module version that wrote it")
	}
	if doc.Providers == nil {
		return nil, errors.New("bundle: no providers")
	}
	t := make(docTree, 0, len(doc.Providers))
	for k, bp := range doc.Providers {
		if bp == nil || !object(bp.Provider) || bp.Models == nil || bp.Offers == nil {
			return nil, fmt.Errorf("bundle: provider %s lacks provider, models or offers", k)
		}
		if bp.Sources != nil && !object(bp.Sources) {
			return nil, fmt.Errorf("bundle: provider %s: sources is not an object", k)
		}
		tp := docProvider{key: k, provider: docFile{name: "bundle: " + k + ".provider", data: bp.Provider}}
		if bp.Sources != nil {
			tp.sources = docFile{name: "bundle: " + k + ".sources", data: bp.Sources}
		}
		for i, m := range bp.Models {
			if !object(m) {
				return nil, fmt.Errorf("bundle: %s.models[%d] is not an object", k, i)
			}
			tp.models = append(tp.models, docFile{name: fmt.Sprintf("bundle: %s.models[%d]", k, i), data: m})
		}
		for i, o := range bp.Offers {
			if !object(o) {
				return nil, fmt.Errorf("bundle: %s.offers[%d] is not an object", k, i)
			}
			tp.offers = append(tp.offers, docFile{name: fmt.Sprintf("bundle: %s.offers[%d]", k, i), data: o})
		}
		t = append(t, tp)
	}
	sort.Slice(t, func(i, j int) bool { return t[i].key < t[j].key })
	return t.load(nil, opts)
}

// bundleProvider is a provider's entry in a bundle.
type bundleProvider struct {
	Provider json.RawMessage   `json:"provider"`
	Sources  json.RawMessage   `json:"sources,omitempty"`
	Models   []json.RawMessage `json:"models"`
	Offers   []json.RawMessage `json:"offers"`
}

// docTree is a catalog's documents, one entry per provider in key order: what Load reads from a file tree and
// LoadBundle from a bundle, before either parses a fact.
type docTree []docProvider

type docProvider struct {
	key            string
	provider       docFile
	sources        docFile // its data the sources member of sources.json; nil without the file
	models, offers []docFile
}

// docFile is one document: the facts (facts) and the name errors give it.
type docFile struct {
	name string
	data []byte
}

// readDocs reads the documents of a catalog file tree, in path order.
func readDocs(fsys fs.FS) (docTree, error) {
	provs, err := fs.Glob(fsys, "*/provider.json")
	if err != nil {
		return nil, err
	}
	read := func(name string) (docFile, error) {
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return docFile{}, err
		}
		f, err := facts(b)
		if err != nil {
			return docFile{}, fmt.Errorf("%s: %w", name, err)
		}
		return docFile{name: name, data: f}, nil
	}
	readAll := func(pattern string) ([]docFile, error) {
		names, err := fs.Glob(fsys, pattern)
		if err != nil {
			return nil, err
		}
		out := []docFile{}
		for _, n := range names {
			d, err := read(n)
			if err != nil {
				return nil, err
			}
			out = append(out, d)
		}
		return out, nil
	}
	var t docTree
	for _, f := range provs {
		k := path.Dir(f)
		tp := docProvider{key: k}
		if tp.provider, err = read(f); err != nil {
			return nil, err
		}
		sf := path.Join(k, "sources.json")
		if _, err := fs.Stat(fsys, sf); err == nil {
			if tp.sources, err = read(sf); err != nil {
				return nil, err
			}
			var st struct {
				Sources json.RawMessage `json:"sources"`
			}
			d := json.NewDecoder(bytes.NewReader(tp.sources.data))
			d.DisallowUnknownFields()
			if err := d.Decode(&st); err != nil {
				return nil, fmt.Errorf("%s: %w", sf, err)
			}
			if st.Sources == nil {
				return nil, fmt.Errorf("%s: no sources", sf)
			}
			tp.sources.data = st.Sources
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if tp.models, err = readAll(path.Join(k, "models", "*.json")); err != nil {
			return nil, err
		}
		if tp.offers, err = readAll(path.Join(k, "offers", "*", "*.json")); err != nil {
			return nil, err
		}
		t = append(t, tp)
	}
	return t, nil
}

// bundle writes the tree and a registry's facts as a bundle.
func (t docTree) bundle(registry []byte) ([]byte, string, error) {
	head := fmt.Sprintf(`{"format":%d,`, BundleFormat)
	var b bytes.Buffer
	b.WriteString(head)
	b.WriteString(`"registry":`)
	b.Write(registry)
	b.WriteString(`,"providers":{`)
	list := func(name string, docs []docFile) {
		b.WriteString(`,"` + name + `":[`)
		for i, d := range docs {
			if i > 0 {
				b.WriteByte(',')
			}
			b.Write(d.data)
		}
		b.WriteByte(']')
	}
	for i, tp := range t {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := json.Marshal(tp.key)
		if err != nil {
			return nil, "", err
		}
		b.Write(k)
		b.WriteString(`:{"provider":`)
		b.Write(tp.provider.data)
		if tp.sources.data != nil {
			b.WriteString(`,"sources":`)
			b.Write(tp.sources.data)
		}
		list("models", tp.models)
		list("offers", tp.offers)
		b.WriteByte('}')
	}
	b.WriteString("}}")
	sum := digest(b.Bytes())
	out := make([]byte, 0, b.Len()+len(sum)+16)
	out = append(out, head...)
	out = append(out, `"digest":"`+sum+`",`...)
	out = append(out, b.Bytes()[len(head):]...)
	return out, sum, nil
}

// object reports whether a document (compact, valid JSON) is an object.
func object(d json.RawMessage) bool { return len(d) > 0 && d[0] == '{' }

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// facts returns a catalog file as one compact JSON object: its members in order, keys and values spelled as
// written, the $schema member (where the file sits relative to the schemas) left out.
func facts(b []byte) ([]byte, error) {
	var c bytes.Buffer
	if err := json.Compact(&c, b); err != nil {
		return nil, err
	}
	src := c.Bytes()
	if err := uniqueMembers(src); err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(src))
	if tok, err := d.Token(); err != nil {
		return nil, err
	} else if tok != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	out := []byte{'{'}
	for pos := d.InputOffset(); d.More(); {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		end := d.InputOffset()
		if key != "$schema" {
			if len(out) > 1 {
				out = append(out, ',')
			}
			out = append(out, bytes.TrimPrefix(src[pos:end], []byte{','})...)
		}
		pos = end
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err == nil {
		return nil, errors.New("more than one JSON value")
	}
	return append(out, '}'), nil
}
