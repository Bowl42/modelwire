package catalog

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// The catalog this repository publishes passes validation.
func TestEmbeddedValidates(t *testing.T) {
	fsys := os.DirFS("embedded")
	start := time.Now()
	_, err := Load(fsys, WithValidation())
	t.Logf("validated load: %v", time.Since(start))
	var ve *ValidationError
	if errors.As(err, &ve) {
		for i, p := range ve.Problems {
			if i < 60 {
				t.Error(p)
			}
		}
		t.Fatalf("%d problems", len(ve.Problems))
	}
	if err != nil {
		t.Fatal(err)
	}
}

// lintCase is a case of tools/testdata/lint (see tools/lint_test.py): a small catalog, whether the JSON
// Schemas take it and the rule problems it has.
type lintCase struct {
	Description string         `json:"description"`
	Registry    map[string]any `json:"registry"`
	Files       map[string]any `json:"files"`
	SchemaValid bool           `json:"schema_valid"`
	Lint        []string       `json:"lint"`
}

func readLintCase(t *testing.T, name string) lintCase {
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	v, err := parseValue(b)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	m := asObj(v)
	c := lintCase{Description: asStr(m["description"]), Registry: asObj(m["registry"]), Files: asObj(m["files"]),
		SchemaValid: m["schema_valid"] == true}
	c.Lint = strs(m["lint"])
	return c
}

// Every case of tools/testdata/lint, the cases tools/lint_test.py runs tools/validate.mjs and tools/lint.py
// on, gives WithValidation the verdict it gives them: refused by the schemas, or the same rule problems (each
// expected substring in one problem, as many problems as expected).
func TestValidateLintCases(t *testing.T) {
	base := readLintCase(t, "../tools/testdata/lint/_base.json")
	var reg map[string]any
	if v, err := parseValue(registryJSON); err != nil {
		t.Fatal(err)
	} else {
		reg = asObj(v)
	}
	names, err := filepath.Glob("../tools/testdata/lint/[^_]*.json")
	if err != nil || len(names) == 0 {
		t.Fatal("no cases", err)
	}
	for _, name := range names {
		t.Run(strings.TrimSuffix(filepath.Base(name), ".json"), func(t *testing.T) {
			t.Parallel()
			lc := readLintCase(t, name)
			r := merge(merge(reg, base.Registry), lc.Registry)
			rb, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			c, err := newChecker(rb)
			if err != nil {
				t.Fatal(err)
			}
			fsys := fstest.MapFS{}
			files := map[string]any{}
			for k, v := range base.Files {
				files[k] = v
			}
			for k, v := range lc.Files {
				files[k] = v
			}
			for k, v := range files {
				if v == nil {
					continue
				}
				b, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				fsys[k] = &fstest.MapFile{Data: b}
			}
			tree, err := readDocs(fsys)
			var problems []string
			schemaOK := false
			if err != nil {
				problems = []string{err.Error()} // a document Load cannot read at all
			} else {
				problems, schemaOK = c.check(tree, fsys)
			}
			if schemaOK != lc.SchemaValid {
				t.Fatalf("schemas take it: %v, want %v (%s)\n  %s", schemaOK, lc.SchemaValid, lc.Description, strings.Join(problems, "\n  "))
			}
			if !schemaOK {
				return
			}
			if _, err := tree.build(); err != nil && !in(problems, err.Error()) {
				problems = append(problems, err.Error())
			}
			for _, want := range lc.Lint {
				found := false
				for _, p := range problems {
					if strings.Contains(p, want) {
						found = true
					}
				}
				if !found {
					t.Errorf("missing %q", want)
				}
			}
			if len(problems) != len(lc.Lint) {
				t.Errorf("%d problems, want %d:\n  %s", len(problems), len(lc.Lint), strings.Join(problems, "\n  "))
			}
		})
	}
}

// BenchmarkValidate measures what WithValidation adds to Load on the embedded catalog: the documents parsed
// and checked against the schemas and the rules (Load's own work, readDocs and build, is not in it).
func BenchmarkValidate(b *testing.B) {
	fsys := os.DirFS("embedded")
	tree, err := readDocs(fsys)
	if err != nil {
		b.Fatal(err)
	}
	c, err := defaultChecker()
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		if problems, ok := c.check(tree, fsys); !ok || len(problems) > 0 {
			b.Fatal(problems)
		}
	}
}

// BenchmarkLoad is Load alone on the embedded catalog, for comparison.
func BenchmarkLoad(b *testing.B) {
	fsys := os.DirFS("embedded")
	for b.Loop() {
		if _, err := Load(fsys); err != nil {
			b.Fatal(err)
		}
	}
}
