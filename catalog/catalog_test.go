package catalog

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// tree is the repository's catalog, read from catalog/embedded (package embedded imports this one, so tests
// here load its directory).
var tree = sync.OnceValues(func() (*Catalog, error) { return LoadDir("embedded") })

// The package compiles in the registry and nothing else: model data is package embedded's, so a program
// importing only catalog and the codecs carries none.
func TestEmbedsOnlyTheRegistry(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range af.Comments {
			for _, c := range g.List {
				if d, ok := strings.CutPrefix(c.Text, "//go:embed "); ok && strings.TrimSpace(d) != "registry.json" {
					t.Errorf("%s: go:embed %s", f, d)
				}
			}
		}
		for _, im := range af.Imports {
			if strings.Trim(im.Path.Value, `"`) == "github.com/Bowl42/modelwire/catalog/embedded" {
				t.Errorf("%s imports the embedded catalog", f)
			}
		}
	}
}

func TestToolTypes(t *testing.T) {
	r := Vocabulary()
	if x, ok := r.ToolType("anthropic.messages", "bash_20250124"); !ok || x.Tool != "shell" || x.Runs != "client" {
		t.Fatalf("bash_20250124: %+v %v", x, ok)
	}
	if x, ok := r.ToolType("openai.responses", "shell"); !ok || x.Tool != "shell" || x.Runs != "" {
		t.Fatalf("responses shell: %+v %v", x, ok)
	}
	if typ, ok := r.TypeOf("google.generate_content", "web_search"); !ok || typ != "googleSearch" {
		t.Fatalf("generateContent web_search: %q %v", typ, ok)
	}
	if _, ok := r.TypeOf("anthropic.messages", "web_search"); ok {
		t.Fatal("anthropic web_search has several versions: no one type without a model")
	}
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range c.Models() {
		for _, d := range m.Dialects {
			v, err := m.For(d)
			if err != nil || v.Tools == nil {
				continue
			}
			for i, l := range [][]BuiltinTool{v.Tools.Server, v.Tools.Client} {
				for _, bt := range l {
					for _, typ := range bt.Types {
						x, ok := r.ToolType(d, typ)
						if !ok || x.Tool != bt.Name || x.Runs != "" && (x.Runs == "client") != (i == 1) {
							t.Errorf("%s on %s: tool type %s (%s) is %+v in the registry", m.ID, d, typ, bt.Name, x)
						}
					}
				}
			}
		}
	}
}

func TestLoadsAndViews(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Models()) == 0 {
		t.Fatal("no models")
	}
	for _, m := range c.Models() {
		for _, d := range m.Dialects {
			v, err := m.For(d)
			if err != nil {
				t.Fatalf("%s on %s: %v", m.ID, d, err)
			}
			if v.ID != m.ID || v.Dialect != d {
				t.Fatalf("%s on %s: bad view", m.ID, d)
			}
		}
	}
	m, ok := c.Model("gemini-2.5-flash")
	if !ok {
		t.Fatal("gemini-2.5-flash missing")
	}
	gc, _ := m.For("google.generate_content")
	if gc.Thinking.Control != "gemini_thinking_budget" || gc.Thinking.Levels != nil {
		t.Fatalf("generateContent view of 2.5 Flash: control %q, levels %v", gc.Thinking.Control, gc.Thinking.Levels)
	}
	if tl, _, _ := gc.Tools.Builtin("web_search"); tl.Types[0] != "googleSearch" {
		t.Fatalf("generateContent tool type %v", tl.Types)
	}
	in, _ := m.For("google.interactions")
	if in.HasMode("batch") || !m.HasMode("batch") {
		t.Fatal("interactions view should drop batch")
	}
	if _, ok := c.Model("gemini-3-pro-preview"); !ok {
		t.Fatal("alias not resolved")
	}
}
