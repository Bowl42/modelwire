package catalog

import (
	"fmt"
	"io/fs"
	"runtime"
	"strings"
	"sync"

	"github.com/Bowl42/modelwire/schema"
)

// A LoadOption changes how Load, LoadDir and LoadBundle read a catalog.
type LoadOption interface{ applyLoad(*loadConfig) }

type loadConfig struct{ validate bool }

type validation struct{}

func (validation) applyLoad(c *loadConfig) { c.validate = true }

// WithValidation makes Load, LoadDir and LoadBundle check the catalog as this repository checks its own
// (tools/validate.mjs and tools/lint.py, but for lint's canonical file formatting, a convention of the
// repository's own files and no fact: a bundle has no formatting at all) before parsing it: every document against its JSON Schema
// (schema/*.schema.json: unknown members, types, patterns, required members), then the rules no schema
// states (references between files, names the registry or the provider declares, sites, offers, constraint
// targets, price rules, the file layout), then Load's own checks. A catalog with any problem is refused with
// a *ValidationError listing every problem found: all schema problems; or, when the documents fit their
// schemas, all rule problems and the first of Load's own.
//
// It is for a catalog this module did not ship: one merged from the embedded catalog and a patch, or a bundle
// from a server. A tree is checked as laid out (file names, ModelPath and OfferPath); a bundle's documents
// are checked to be in that path order. Validation costs a few tens of milliseconds on the embedded catalog,
// on top of Load.
func WithValidation() LoadOption { return validation{} }

// ValidationError is every problem WithValidation found in a catalog, one line each: where (a file of the tree,
// a document of the bundle, and within it what) and what is wrong.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("catalog: %d problems:\n  %s", len(e.Problems), strings.Join(e.Problems, "\n  "))
}

// load parses a tree's documents into a catalog, validating them first where the options say.
func (t docTree) load(fsys fs.FS, opts []LoadOption) (*Catalog, error) {
	var cfg loadConfig
	for _, o := range opts {
		o.applyLoad(&cfg)
	}
	if !cfg.validate {
		return t.build()
	}
	c, err := defaultChecker()
	if err != nil {
		return nil, err
	}
	cat, problems := c.validate(t, fsys)
	if len(problems) > 0 {
		return nil, &ValidationError{problems}
	}
	return cat, nil
}

// validate checks a tree and builds it: every schema problem; or, where the documents fit their schemas,
// every rule problem and the first of Load's own (where the rules did not report it). The catalog is nil where there is any problem.
func (c *checker) validate(t docTree, fsys fs.FS) (*Catalog, []string) {
	problems, schemaOK := c.check(t, fsys)
	if !schemaOK {
		return nil, problems
	}
	cat, err := t.build()
	if err != nil && !in(problems, err.Error()) {
		problems = append(problems, err.Error()) // unless the rules said it already (an offer of a missing model)
	}
	if len(problems) > 0 {
		return nil, problems
	}
	return cat, nil
}

// checker checks documents against the schemas and the rules, with one registry.
type checker struct {
	schemas                                   *schemas
	model, offer, provider, sources, registry *schemaNode
	reg                                       obj
	regProblems                               []string // the registry's own
	regSchemaOK                               bool     // the registry fits its schema
	paths                                     sync.Map // constraint target -> pathOK
}

var compiledSchemas = sync.OnceValues(func() (*schemas, error) { return compileSchemas(schema.Files) })

// defaultChecker checks with the registry compiled into this package.
var defaultChecker = sync.OnceValues(func() (*checker, error) { return newChecker(registryJSON) })

// newChecker compiles a checker for a registry (registry.json's bytes), checking the registry itself.
func newChecker(registry []byte) (*checker, error) {
	s, err := compiledSchemas()
	if err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	c := &checker{schemas: s, model: s.nodes["model.schema.json#"], offer: s.nodes["offer.schema.json#"],
		provider: s.nodes["provider.schema.json#"], registry: s.nodes["registry.schema.json#"]}
	if c.sources, err = s.node("sources.schema.json", "/properties/sources"); err != nil {
		return nil, err
	}
	v, err := parseValue(registry)
	if err != nil {
		return nil, fmt.Errorf("registry.json: %w", err)
	}
	c.reg = asObj(v)
	if c.reg == nil {
		return nil, fmt.Errorf("registry.json: not an object")
	}
	c.regProblems = validateDoc(c.registry, "registry.json", c.reg)
	if c.regSchemaOK = len(c.regProblems) == 0; c.regSchemaOK {
		c.regProblems = registryProblems(c.reg)
	}
	return c, nil
}

// validateDoc reports every way a document does not fit a schema.
func validateDoc(n *schemaNode, name string, v any) []string {
	if n.valid(quiet, v, nil) {
		return nil // nearly always: then no path is built
	}
	var out []string
	n.valid(&schemaRun{report: func(p *instancePath, msg string) {
		at := p.String()
		if at == "" {
			at = "/"
		}
		out = append(out, name+": "+at+" "+msg)
	}}, v, nil)
	return out
}

// check validates a tree's documents; schemaOK is false where a document does not fit its schema (the rules
// then do not run: they read documents as the schemas define them). fsys is the tree's file system, nil for
// a bundle.
func (c *checker) check(t docTree, fsys fs.FS) (problems []string, schemaOK bool) {
	type job struct {
		doc      *docFile
		node     *schemaNode
		out      *obj
		problems []string
	}
	provs := make([]*provDocs, len(t))
	var jobs []*job
	for i := range t {
		tp := &t[i]
		pd := &provDocs{key: tp.key, provider: treeDoc{name: tp.provider.name},
			models: make([]treeDoc, len(tp.models)), offers: make([]treeDoc, len(tp.offers))}
		provs[i] = pd
		jobs = append(jobs, &job{doc: &tp.provider, node: c.provider, out: &pd.provider.v})
		if tp.sources.data != nil {
			pd.sources = &treeDoc{name: tp.sources.name}
			jobs = append(jobs, &job{doc: &tp.sources, node: c.sources, out: &pd.sources.v})
		}
		for j := range tp.models {
			pd.models[j].name = tp.models[j].name
			jobs = append(jobs, &job{doc: &tp.models[j], node: c.model, out: &pd.models[j].v})
		}
		for j := range tp.offers {
			pd.offers[j].name = tp.offers[j].name
			jobs = append(jobs, &job{doc: &tp.offers[j], node: c.offer, out: &pd.offers[j].v})
		}
	}
	parallel(len(jobs), func(i int) {
		j := jobs[i]
		defer func() {
			if x := recover(); x != nil {
				j.problems = append(j.problems, fmt.Sprintf("%s: internal error while checking it (please report): %v", j.doc.name, x))
			}
		}()
		v, err := parseValue(j.doc.data)
		if err != nil {
			j.problems = []string{j.doc.name + ": " + err.Error()}
			return
		}
		*j.out = asObj(v)
		j.problems = validateDoc(j.node, j.doc.name, v)
	})
	if !c.regSchemaOK {
		problems = append(problems, c.regProblems...)
	}
	for _, j := range jobs {
		problems = append(problems, j.problems...)
	}
	if len(problems) > 0 {
		return problems, false
	}
	return append(c.regProblems, c.runRules(provs, fsys)...), true
}

// parallel calls f(0), ..., f(n-1) on up to GOMAXPROCS goroutines and returns when all have returned.
func parallel(n int, f func(i int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(runtime.GOMAXPROCS(0), n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				f(i)
			}
		}()
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}
