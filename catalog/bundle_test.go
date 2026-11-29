package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
)

// embeddedFS is catalog/embedded as an in-memory file system the tests change.
func embeddedFS(t *testing.T) fstest.MapFS {
	t.Helper()
	m := fstest.MapFS{}
	err := fs.WalkDir(os.DirFS("embedded"), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		b, err := os.ReadFile("embedded/" + p)
		m[p] = &fstest.MapFile{Data: b}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Two exports of the same files are the same bytes; the digest is the SHA-256 of the bundle without its
// digest member, and the bundle is compact JSON with format and digest first.
func TestBundleIsDeterministic(t *testing.T) {
	a, da, err := Bundle(os.DirFS("embedded"))
	if err != nil {
		t.Fatal(err)
	}
	b, db, err := Bundle(embeddedFS(t))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) || da != db {
		t.Fatal("two exports of the same files differ")
	}
	head := `{"format":1,"digest":"` + da + `",`
	if !bytes.HasPrefix(a, []byte(head)) {
		t.Fatalf("bundle starts %.80s", a)
	}
	if want := digest(append([]byte(`{"format":1,`), a[len(head):]...)); da != want {
		t.Fatalf("digest %s, want %s", da, want)
	}
	var c bytes.Buffer
	if err := json.Compact(&c, a); err != nil || !bytes.Equal(c.Bytes(), a) {
		t.Fatalf("bundle is not compact JSON (%v)", err)
	}
	if bytes.Contains(a, []byte(`"$schema"`)) {
		t.Fatal("bundle carries a $schema member")
	}
}

// Changing any catalog file changes the digest: a member added to each provider's provider.json, sources.json,
// first model and first offer, and to the registry. Reformatting a file (whitespace only) changes nothing. Each
// changed file is read through readDocs (its provider's files alone) and spliced into the catalog's documents,
// so the test serializes the whole bundle once per change instead of rereading every file.
func TestBundleDigestFollowsEveryFile(t *testing.T) {
	base := embeddedFS(t)
	docs, err := readDocs(base)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := facts(registryJSON)
	if err != nil {
		t.Fatal(err)
	}
	b, want, err := docs.bundle(reg)
	if err != nil {
		t.Fatal(err)
	}
	if whole, _, _ := Bundle(base); !bytes.Equal(whole, b) {
		t.Fatal("documents read once bundle differently from Bundle")
	}
	// digestWith is the digest of the catalog with one file of provider k replaced.
	digestWith := func(k, p string, data []byte) string {
		t.Helper()
		one := fstest.MapFS{}
		for f, v := range base {
			if strings.HasPrefix(f, k+"/") {
				one[f] = v
			}
		}
		one[p] = &fstest.MapFile{Data: data}
		sub, err := readDocs(one)
		if err != nil || len(sub) != 1 {
			t.Fatalf("%s: %v", p, err)
		}
		changed := append(docTree(nil), docs...)
		for i := range changed {
			if changed[i].key == k {
				changed[i] = sub[0]
			}
		}
		_, d, err := changed.bundle(reg)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	picked := map[string]bool{}
	for _, p := range filePaths(base) {
		parts := strings.Split(p, "/")
		kind := parts[0] + "/" + parts[1]
		if picked[kind] {
			continue
		}
		picked[kind] = true
		d := base[p].Data
		var grown []byte
		if parts[1] == "sources.json" {
			grown = bytes.Replace(d, []byte(`"sources": {`), []byte(`"sources": {"x": {"url": "https://x.example", "verified_at": "2026-01-01T00:00:00Z"},`), 1)
		} else {
			i := bytes.LastIndexByte(d, '}')
			grown = append(append(append([]byte(nil), d[:i]...), `,"x":1`...), d[i:]...)
		}
		if digestWith(parts[0], p, grown) == want {
			t.Errorf("%s changed, digest did not", p)
		}
		var re bytes.Buffer
		if err := json.Indent(&re, d, "\t", "\t"); err != nil {
			t.Fatal(err)
		}
		if digestWith(parts[0], p, re.Bytes()) != want {
			t.Errorf("%s reformatted, digest changed", p)
		}
	}
	kinds := map[string]int{}
	for k := range picked {
		kinds[strings.SplitN(k, "/", 2)[1]]++
	}
	if kinds["provider.json"] == 0 || kinds["sources.json"] == 0 || kinds["models"] == 0 || kinds["offers"] == 0 {
		t.Fatalf("changed too few files: %v", kinds)
	}
	if _, got, _ := docs.bundle(append(reg[:len(reg)-1:len(reg)-1], `,"x":1}`...)); got == want {
		t.Error("registry changed, digest did not")
	}
}

func filePaths(m fstest.MapFS) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// A bundle loads into the catalog its files load into, Raw included.
func TestLoadBundleRoundTrips(t *testing.T) {
	b, _, err := Bundle(os.DirFS("embedded"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := LoadBundle(b)
	if err != nil {
		t.Fatal(err)
	}
	want, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("the bundle loads into another catalog than its files")
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, b, "", "  "); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBundle(pretty.Bytes()); err != nil {
		t.Fatalf("reformatted bundle: %v", err)
	}
}

// A synced bundle takes an overlay as the catalog does.
func TestLoadBundleWithOverlay(t *testing.T) {
	b, _, err := Bundle(overlayBase)
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadBundle(b)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open("testdata/overlay/house.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	o, err := LoadOverlay(f)
	if err != nil {
		t.Fatal(err)
	}
	over, err := c.WithOverlay(o)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := over.Resolve("house-chat"); !ok || r.Model.ID != "m-chat" || r.Origin != OriginOverlay {
		t.Fatalf("house-chat: %+v %v", r, ok)
	}
}

func TestLoadBundleRefuses(t *testing.T) {
	b, d, err := Bundle(overlayBase)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	reg, _ := facts(registryJSON)
	docs, _ := readDocs(overlayBase)
	foreign, _, _ := docs.bundle(append(reg[:len(reg)-1:len(reg)-1], `,"x":1}`...))
	for name, c := range map[string]struct{ bundle, err string }{
		"format":   {strings.Replace(s, `"format":1`, `"format":2`, 1), "format 2"},
		"digest":   {strings.Replace(s, `"M Chat"`, `"M Chat 2"`, 1), "does not match"},
		"order":    {`{"digest":"` + d + `","format":1,` + s[len(`{"format":1,"digest":"`+d+`",`):], "first two members"},
		"registry": {string(foreign), "registry"},
		"member":   {strings.Replace(s, `"providers":`, `"extra":1,"providers":`, 1), "unknown field"},
		"json":     {s[:len(s)-1], "bundle"},
	} {
		if _, err := LoadBundle([]byte(c.bundle)); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, want an error with %q", name, err, c.err)
		}
	}
}

// redigest returns a bundle with its digest recomputed: integrity holds, so only the shape checks remain.
func redigest(t *testing.T, b string) string {
	t.Helper()
	head := `{"format":1,`
	i := strings.Index(b, `"digest":"`)
	j := i + len(`"digest":"sha256:`) + 64 + len(`",`)
	body := head + b[j:]
	return head + `"digest":"` + digest([]byte(body)) + `",` + b[j:]
}

// A bundle whose digest is right but whose documents are not catalog documents is refused, not loaded or
// panicked on; one naming a member twice is refused because decoders disagree on what it holds.
func TestLoadBundleRefusesShapes(t *testing.T) {
	b, _, err := Bundle(overlayBase)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if _, err := LoadBundle([]byte(redigest(t, s))); err != nil {
		t.Fatalf("redigested bundle: %v", err)
	}
	for name, c := range map[string]struct{ from, to, err string }{
		"null service":    {`"key":"pub",`, `"key":"pub","services":[null],`, "services[0] is null"},
		"null model":      {`"models":[{`, `"models":[null,{`, "models[0] is not an object"},
		"null offer":      {`"offers":[{`, `"offers":[null,{`, "offers[0] is not an object"},
		"null provider":   {`"provider":{`, `"provider":null,"x":{`, "bundle"},
		"null sources":    {`"provider":{`, `"sources":null,"provider":{`, "sources is not an object"},
		"dup providers":   {`"providers":{`, `"providers":{},"providers":{`, `"providers" named twice`},
		"dup escaped":     {`"format":1,`, `"format":1,"for\u006dat":1,`, "named twice"},
		"dup in document": {`"key":"pub",`, `"key":"pub","key":"pub",`, `"key" named twice`},
	} {
		if !strings.Contains(s, c.from) {
			t.Fatalf("%s: bundle has no %s", name, c.from)
		}
		bad := redigest(t, strings.Replace(s, c.from, c.to, 1))
		if c.from == `"format":1,` {
			bad = strings.Replace(s, c.from, c.to, 1) // the digest member no longer follows format
		}
		if _, err := LoadBundle([]byte(bad)); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %v, want an error with %q", name, err, c.err)
		}
	}
}

func TestUniqueMembers(t *testing.T) {
	for doc, ok := range map[string]bool{
		`{}`: true, `{"a":1,"b":{"a":2},"c":[{"a":1},{"a":1}]}`: true, `{"a":"\"a\":1"}`: true,
		`{"a":1,"a":2}`: false, `{"a":1,"\u0061":2}`: false, `[{"x":{"a":1,"b":2,"a":3}}]`: false,
	} {
		if err := uniqueMembers([]byte(doc)); (err == nil) != ok {
			t.Errorf("%s: %v", doc, err)
		}
	}
	var big strings.Builder
	big.WriteString(`{`)
	for i := range 40 {
		fmt.Fprintf(&big, `"k%d":1,`, i)
	}
	big.WriteString(`"k3":1}`)
	if err := uniqueMembers([]byte(big.String())); err == nil {
		t.Error("a repeat past the 32nd name passes")
	}
}

// A sources.json member other than sources would be lost from a bundle: it is an error.
func TestBundleRefusesUnknownSourcesMembers(t *testing.T) {
	fsys := fstest.MapFS{}
	for k, v := range overlayBase {
		fsys[k] = v
	}
	fsys["pub/sources.json"] = &fstest.MapFile{Data: []byte(`{"sources": {"a": {"url": "https://a.example", "verified_at": "2026-01-01T00:00:00Z"}}, "x": 1}`)}
	if _, _, err := Bundle(fsys); err == nil || !strings.Contains(err.Error(), "pub/sources.json") {
		t.Fatalf("got %v", err)
	}
}

// facts keeps members in order and as spelled, without $schema.
func TestFacts(t *testing.T) {
	got, err := facts([]byte(`{"b": 1.50, "$schema": "../x.json",
  "a": "é <&>", "c": [ 1e3 , {"$schema": 1} ]}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"b":1.50,"a":"é <&>","c":[1e3,{"$schema":1}]}`; string(got) != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	for _, bad := range []string{`[]`, `{"a":1} {}`, `{"a":}`} {
		if _, err := facts([]byte(bad)); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
