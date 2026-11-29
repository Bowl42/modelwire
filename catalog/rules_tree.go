package catalog

import (
	"fmt"
	"io/fs"
	"math/big"
	"path"
	"regexp"
	"strings"
)

// treeDoc is one parsed document and the name problems give it.
type treeDoc struct {
	name string
	v    obj
}

// provDocs are a provider's parsed documents.
type provDocs struct {
	key            string
	provider       treeDoc
	sources        *treeDoc // nil without a source table
	models, offers []treeDoc
}

// docKey is the key the provider file states: what its models, offers and conditions are checked by, as lint.py
// does (Load refuses a key that is not the directory's).
func (p *provDocs) docKey() string { return asStr(p.provider.v["key"]) }

type modelDoc struct {
	where string
	doc   obj
	prov  obj
}

type offerDoc struct {
	where  string
	doc    obj
	prov   obj
	target *modelDoc
}

type siteKey = [2]string

// ruleRun is one run of the rules over a tree: lint.py's module state.
type ruleRun struct {
	c    *checker
	reg  obj
	errs []string

	provs        []*provDocs
	providers    map[string]obj
	pctx         map[string]*lctx
	siteRegions  map[siteKey]map[string]bool
	siteDialects map[siteKey]map[string]bool
	siteScopes   map[siteKey]map[string]bool
	siteEps      map[siteKey]map[string]bool
	models       map[string]*modelDoc
	modelList    []*modelDoc
	ids          map[string]string
	offers       []*offerDoc
	platformIDs  map[string]map[string]bool
}

func (r *ruleRun) add(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

// runRules checks the tree's documents (every one valid against its schema) as lint.py does. fsys is the
// tree's file system (nil for a bundle): its layout is checked from the file names; a bundle's from the
// order of its documents.
func (c *checker) runRules(provs []*provDocs, fsys fs.FS) []string {
	r := &ruleRun{c: c, reg: c.reg, provs: provs, providers: map[string]obj{}, pctx: map[string]*lctx{},
		siteRegions: map[siteKey]map[string]bool{}, siteDialects: map[siteKey]map[string]bool{},
		siteScopes: map[siteKey]map[string]bool{}, siteEps: map[siteKey]map[string]bool{},
		models: map[string]*modelDoc{}, ids: map[string]string{}, platformIDs: map[string]map[string]bool{}}
	for _, p := range provs {
		r.providers[p.docKey()] = p.provider.v
	}
	// a bug in a check reports the document it was checking instead of taking the program down (guard)
	if fsys != nil {
		r.guard(".", func() { r.checkTreeLayout(fsys) })
	}
	r.guard("registry.json", r.checkRegistryProviders)
	for _, p := range provs {
		r.guard(p.provider.name, func() { r.checkProvider(p) })
	}
	r.guard("the catalog's models", func() { r.indexModels(fsys == nil) })
	r.guard("the catalog's offers", func() { r.indexOffers(fsys == nil) })
	// each model, offer and provider is checked on its own, in parallel; problems keep their order
	type task struct {
		where string
		check func(*ruleRun)
	}
	var tasks []task
	for _, m := range r.modelList {
		tasks = append(tasks, task{m.where, func(r *ruleRun) {
			r.checkModel(m.where, m.doc, m.prov, m.prov, nil)
			for _, x := range objs(m.doc["sites"]) {
				r.checkIDs(m.where, objs(x["ids"]), m.doc, m.prov)
			}
		}})
	}
	for _, o := range r.offers {
		tasks = append(tasks, task{o.where, func(r *ruleRun) { r.checkOffer(o) }})
	}
	for _, p := range provs {
		tasks = append(tasks, task{p.provider.name, func(r *ruleRun) { r.checkProviderModels(p) }})
	}
	tasks = append(tasks, task{"the source tables", func(r *ruleRun) { r.checkSources() }})
	results := make([][]string, len(tasks))
	parallel(len(tasks), func(i int) {
		w := *r
		w.errs = nil
		w.guard(tasks[i].where, func() { tasks[i].check(&w) })
		results[i] = w.errs
	})
	for _, x := range results {
		r.errs = append(r.errs, x...)
	}
	return r.errs
}

// guard runs a check, turning a panic in it into a problem of the document it was checking.
func (r *ruleRun) guard(where string, check func()) {
	defer func() {
		if x := recover(); x != nil {
			r.add("%s: internal error while checking it (please report): %v", where, x)
		}
	}()
	check()
}

// checkOffer checks an offer's merged view as a model file is checked, and what only an offer has.
func (r *ruleRun) checkOffer(o *offerDoc) {
	var model, pub obj
	if o.target != nil {
		model, pub = asObj(deepCopy(o.target.doc)), o.target.prov
	}
	r.checkModel(o.where, offerView(model, asObj(deepCopy(o.doc))), pub, o.prov, o.doc)
	r.checkIDs(o.where, objs(o.doc["ids"]), o.doc, o.prov)
	if sw, ok := o.doc["same_weights_as"].(string); ok {
		found := false
		for _, x := range r.offers {
			if sameObj(x.prov, o.prov) && asStr(objs(x.doc["ids"])[0]["id"]) == sw {
				found = true
			}
		}
		if sw == asStr(objs(o.doc["ids"])[0]["id"]) || !found {
			r.add("%s: same weights as %s, which is not the first id of another offer of %s", o.where, sw, asStr(o.prov["key"]))
		}
	}
	for _, p := range strs(o.doc["unknown"]) {
		if !r.c.pathOK(p) {
			r.add("%s: unknown path %s is not a model field", o.where, p)
		}
	}
}

// ---------------------------------------------------------------- layout

// Slug is the file name stem of a model or offer id: the id with ASCII letters lower-cased and every
// character other than a-z, 0-9, ".", "_" and "-" replaced by "-" (one "-" per character).
func Slug(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for _, c := range id {
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteRune(c + 'a' - 'A')
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
			b.WriteRune(c)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// NoPublisher is the publisher directory of an offer that names no catalog model (OfferPath).
const NoPublisher = "_"

// ModelPath is where a model file lies in a catalog tree (Load): <provider>/models/<Slug(id)>.json.
func ModelPath(provider, id string) string {
	return path.Join(provider, "models", Slug(id)+".json")
}

// OfferPath is where an offer file lies in a catalog tree (Load): <platform>/offers/<publisher>/<Slug of its
// first id>.json, publisher being the provider key of the model it names (NoPublisher for none).
//
// A bundle (Bundle) lists each provider's models and offers in path order, so a tree laid out by ModelPath
// and OfferPath, with each document's members and spellings as the source's, bundles to the same bytes and
// digest as the source does.
func OfferPath(platform, publisher, firstID string) string {
	return path.Join(platform, "offers", publisher, Slug(firstID)+".json")
}

// checkTreeLayout: every directory is a provider's; a provider directory holds only its files.
func (r *ruleRun) checkTreeLayout(fsys fs.FS) {
	top, err := fs.ReadDir(fsys, ".")
	if err != nil {
		r.add(".: %v", err)
		return
	}
	for _, e := range top {
		if strings.HasPrefix(e.Name(), ".") || !e.IsDir() {
			continue
		}
		if _, err := fs.Stat(fsys, path.Join(e.Name(), "provider.json")); err != nil {
			r.add("%s: directory without provider.json", e.Name())
			continue
		}
		files, err := fs.ReadDir(fsys, e.Name())
		if err != nil {
			r.add("%s: %v", e.Name(), err)
			continue
		}
		for _, f := range files {
			switch f.Name() {
			case "provider.json", "models", "offers", "sources.json":
			default:
				if !strings.HasPrefix(f.Name(), ".") {
					r.add("%s: unexpected file", path.Join(e.Name(), f.Name()))
				}
			}
		}
	}
}

// ---------------------------------------------------------------- registry

// registryProblems are the registry's own problems, apart from those that depend on a tree's providers.
func registryProblems(reg obj) []string {
	r := &ruleRun{reg: reg}
	dialects := asObj(reg["dialects"])
	for _, d := range keys(asObj(reg["tool_types"])) {
		if !has(dialects, d) {
			r.add("registry.json: tool types of unknown dialect %s", d)
		}
		types := asObj(asObj(reg["tool_types"])[d])
		for _, typ := range keys(types) {
			if t := asStr(asObj(types[typ])["tool"]); !r.registry("tools", t) {
				r.add("registry.json: tool type %s %s is unknown tool %s", d, typ, t)
			}
		}
	}
	for _, name := range keys(asObj(reg["controls"])) {
		for _, x := range objs(asObj(asObj(reg["controls"])[name])["fields"]) {
			if d := asStr(x["dialect"]); !has(dialects, d) {
				r.add("registry.json: control %s names unknown dialect %s", name, d)
			}
		}
	}
	for _, name := range keys(dialects) {
		x := asObj(dialects[name])
		if base, ok := x["siblings_of"].(string); ok {
			if !has(dialects, base) {
				r.add("registry.json: dialect %s is a sibling of unknown dialect %s", name, base)
			} else if base == name || has(asObj(dialects[base]), "siblings_of") {
				r.add("registry.json: dialect %s is a sibling of %s, which is itself a sibling", name, base)
			}
		}
		var words []string
		for _, v := range objs(x["embedding_purpose_values"]) {
			words = append(words, asStr(v["word"]))
		}
		for _, w := range words {
			if !r.registry("embedding_purposes", w) {
				r.add("registry.json: dialect %s gives a value to unknown embedding purpose %s", name, w)
			}
		}
		for _, w := range dups(words) {
			r.add("registry.json: dialect %s gives embedding purpose %s two values", name, w)
		}
		var fields []string
		for _, f := range objs(x["field_defaults"]) {
			fields = append(fields, asStr(f["field"]))
		}
		for _, f := range dups(fields) {
			r.add("registry.json: dialect %s has two defaults for %s", name, f)
		}
	}
	for _, name := range keys(asObj(reg["audio_formats"])) {
		x := asObj(asObj(reg["audio_formats"])[name])
		if c, ok := x["container"].(string); ok && !r.registry("audio_containers", c) {
			r.add("registry.json: audio format %s has unknown container %s", name, c)
		}
		if c, ok := x["codec"].(string); ok && !r.registry("audio_codecs", c) {
			r.add("registry.json: audio format %s has unknown codec %s", name, c)
		}
	}
	rest := obj{}
	for k, v := range reg {
		if k != "sources" {
			rest[k] = v
		}
	}
	var cited []string
	refs(rest, &cited)
	r.checkTable("registry.json", asObj(reg["sources"]), cited)
	return r.errs
}

// checkRegistryProviders: a dialect's base_path only where its publisher's endpoints do not show its base.
func (r *ruleRun) checkRegistryProviders() {
	dialects := asObj(r.reg["dialects"])
	for _, name := range keys(dialects) {
		x := asObj(dialects[name])
		pub, ok := r.providers[asStr(x["publisher"])]
		if !has(x, "base_path") || !ok {
			continue
		}
		for _, s := range objs(pub["sites"]) {
			for _, e := range objs(s["endpoints"]) {
				if in(strs(e["dialects"]), name) {
					r.add("registry.json: dialect %s has a base_path though its publisher's endpoints show its base", name)
					return
				}
			}
		}
	}
}

// ---------------------------------------------------------------- providers

var placeholderRE = regexp.MustCompile(`\{([^}]*)\}`)

func placeholders(s string) []string {
	var out []string
	for _, m := range placeholderRE.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

func keyList(v any, k string) []string {
	var out []string
	for _, x := range objs(v) {
		if s, ok := x[k].(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func registryKeys(reg obj, k string) []string { return keys(asObj(reg[k])) }

func (r *ruleRun) checkProvider(pd *provDocs) {
	k, p, where := pd.docKey(), pd.provider.v, pd.provider.name
	sites := objs(p["sites"])
	var endpoints, scopes, keyKinds []string
	for _, s := range sites {
		for _, e := range objs(s["endpoints"]) {
			if key, ok := e["key"].(string); ok {
				endpoints = append(endpoints, key)
			}
		}
		scopes = append(scopes, keyList(s["scopes"], "key")...)
		keyKinds = append(keyKinds, keyList(s["key_kinds"], "key")...)
	}
	ctx := &lctx{vals: map[string][]string{
		"provider.billing_tiers":    keyList(p["billing_tiers"], "name"),
		"provider.container_memory": strs(asObj(p["container_memory"])["values"]),
		"provider.api_versions":     keyList(p["api_versions"], "name"),
		"provider.sites":            keyList(p["sites"], "key"),
		"provider.endpoints":        endpoints,
		"provider.scopes":           scopes,
		"provider.key_kinds":        keyKinds,
		"provider.time_windows":     keys(asObj(p["time_windows"])),
		"provider.calendars":        keyList(p["calendars"], "key"),
		"registry.account_features": registryKeys(r.reg, "account_features"),
		"registry.request_features": registryKeys(r.reg, "request_features"),
		"registry.outcomes":         registryKeys(r.reg, "outcomes"),
		"registry.voice_kinds":      registryKeys(r.reg, "voice_kinds"),
	}}
	r.pctx[k] = ctx
	r.checkNames(where, "api version", p["api_versions"], "name", false)
	r.checkNames(where, "billing tier", p["billing_tiers"], "name", false)
	r.checkNames(where, "site", p["sites"], "key", false)
	r.checkNames(where, "fee", p["fees"], "name", false)
	for _, f := range objs(p["fees"]) {
		for _, pm := range strs(f["except_payment_methods"]) {
			found := false
			for _, g := range objs(p["fees"]) {
				if jsonEqual(g["on"], f["on"]) && in(strs(g["payment_methods"]), pm) {
					found = true
				}
			}
			if !found {
				r.add("%s: fee %s excepts %s, but no %s fee names it", where, asStr(f["name"]), pm, pyStr(f["on"]))
			}
		}
	}
	r.checkNames(where, "calendar", p["calendars"], "key", false)
	r.checkNames(where, "pack", p["packs"], "key", false)
	r.checkNames(where, "service", p["services"], "key", false)
	r.checkNames(where, "operator", p["operators"], "key", false)
	for _, x := range objs(p["operators"]) {
		if _, ok := r.providers[asStr(x["key"])]; ok {
			r.add("%s: operator %s has a provider file; name the provider instead", where, asStr(x["key"]))
		}
	}
	tw := asObj(p["time_windows"])
	for _, name := range keys(tw) {
		for _, c := range strs(asObj(tw[name])["except_calendars"]) {
			if !in(ctx.vals["provider.calendars"], c) {
				r.add("%s: time window %s excepts unknown calendar %s", where, name, c)
			}
		}
	}
	for _, s := range sites {
		sk := asStr(s["key"])
		sw := where + " site " + sk
		key := siteKey{k, sk}
		regions := strs(s["regions"])
		r.siteRegions[key] = set(regions)
		r.siteDialects[key] = map[string]bool{}
		r.siteScopes[key] = set(keyList(s["scopes"], "key"))
		var eps []string
		for _, e := range objs(s["endpoints"]) {
			if key, ok := e["key"].(string); ok {
				eps = append(eps, key)
			}
		}
		r.siteEps[key] = set(eps)
		var keyed []any
		for _, e := range objs(s["endpoints"]) {
			if has(e, "key") {
				keyed = append(keyed, e)
			}
		}
		r.checkNames(sw, "endpoint", keyed, "key", false)
		r.checkNames(sw, "scope", s["scopes"], "key", false)
		r.checkNames(sw, "key kind", s["key_kinds"], "key", false)
		r.checkNames(sw, "plan", s["plans"], "key", false)
		for _, x := range objs(s["scopes"]) {
			for _, rg := range strs(x["regions"]) {
				if !in(regions, rg) {
					r.add("%s: scope %s names unknown region %s", sw, asStr(x["key"]), rg)
				}
			}
		}
		for _, x := range objs(s["deployment_ids"]) {
			if _, err := regexp.Compile(asStr(x["pattern"])); err != nil {
				r.add("%s: deployment id pattern does not compile: %v", sw, err)
			}
		}
		for _, pl := range objs(s["plans"]) {
			for _, e := range strs(pl["endpoints"]) {
				if !r.siteEps[key][e] {
					r.add("%s: plan %s names unknown endpoint %s", sw, asStr(pl["key"]), e)
				}
			}
		}
		for _, e := range objs(s["endpoints"]) {
			base := asStr(e["base_url"])
			if asStr(e["bills"]) == "plan" {
				listed := false
				for _, pl := range objs(s["plans"]) {
					if key, ok := e["key"].(string); ok && in(strs(pl["endpoints"]), key) {
						listed = true
					}
				}
				if !listed {
					r.add("%s: endpoint %s bills plans, but no plan of the site lists it", sw, endpointName(e))
				}
			}
			eds := strs(e["dialects"])
			for _, dl := range eds {
				if !r.dialect(dl) {
					r.add("%s: unknown dialect %s", sw, dl)
				} else if sib, ok := asObj(asObj(r.reg["dialects"])[dl])["siblings_of"].(string); ok && !in(eds, sib) {
					r.add("%s: endpoint %s serves %s but not %s, whose sibling it is", sw, base, dl, sib)
				}
				r.siteDialects[key][dl] = true
			}
			for _, rg := range strs(e["regions"]) {
				if !in(regions, rg) {
					r.add("%s: endpoint %s names unknown region %s", sw, base, rg)
				}
			}
			if strings.Contains(base, "{region}") && !truthy(e["regions"]) {
				r.add("%s: endpoint %s has {region} but no regions", sw, base)
			}
			names := keyList(e["variables"], "name")
			for _, ph := range placeholders(base) {
				if ph != "region" && !in(names, ph) {
					r.add("%s: endpoint %s has {%s}, which is not one of its variables", sw, base, ph)
				}
			}
			for _, n := range sortedSet(names) {
				if !strings.Contains(base, "{"+n+"}") {
					r.add("%s: endpoint %s declares variable %s it does not use", sw, base, n)
				}
			}
		}
	}
	r.checkBooks(where, p["prices"], ctx, p)
	r.checkTariffs(where, p["prices"], nil)
	for _, x := range objs(p["packs"]) {
		pk := asStr(x["key"])
		for _, mt := range strs(x["meters"]) {
			if !r.registry("meters", mt) {
				r.add("%s: pack %s draws unknown meter %s", where, pk, mt)
			}
		}
		if s, ok := x["site"].(string); ok && !in(ctx.vals["provider.sites"], s) {
			r.add("%s: pack %s for unknown site %s", where, pk, s)
		}
		var whens []string
		for _, d := range objs(x["draw"]) {
			r.checkConditions(where+" pack "+pk, objs(d["when"]), ctx)
			w := d["when"]
			if w == nil {
				w = []any{}
			}
			whens = append(whens, canonical(w))
		}
		if mx, ok := x["max_purchase"]; ok {
			mn := any(nil)
			if v, ok := x["min_purchase"]; ok {
				mn = v
			}
			lo := big.NewRat(1, 1)
			if mn != nil {
				lo = dec(mn)
			}
			if hi := dec(mx); hi != nil && lo != nil && hi.Cmp(lo) < 0 {
				r.add("%s: pack %s max_purchase %s below its min_purchase", where, pk, pyStr(mx))
			}
		}
		if len(sortedSet(whens)) != len(whens) {
			r.add("%s: pack %s has two draw ratios with the same conditions", where, pk)
		}
	}
	for _, s := range sites {
		sk := asStr(s["key"])
		sw := where + " site " + sk
		for _, x := range objs(s["region_features"]) {
			for _, rg := range strs(x["regions"]) {
				if !in(strs(s["regions"]), rg) {
					r.add("%s: feature %s names unknown region %s", sw, pyStr(x["feature"]), rg)
				}
			}
		}
		for _, e := range objs(s["endpoints"]) {
			base := asStr(e["base_url"])
			eds := strs(e["dialects"])
			for _, b := range objs(e["dialect_behavior"]) {
				dl := asStr(b["dialect"])
				if !in(eds, dl) {
					r.add("%s: endpoint %s behaviour for %s, which it does not serve", sw, base, dl)
				}
				if has(b, "verifies_credentials") && r.kind(dl) != "models" {
					r.add("%s: endpoint %s says whether %s verifies credentials, which only a model list (a dialect of kind models) does", sw, asStr(e["key"]), dl)
				}
				var fields []string
				for _, f := range objs(b["field_defaults"]) {
					fields = append(fields, asStr(f["field"]))
				}
				for _, f := range dups(fields) {
					r.add("%s: endpoint %s has two %s defaults for %s", sw, base, dl, f)
				}
			}
			for _, mp := range objs(e["id_mapping"]) {
				r.checkConditions(sw, objs(mp["when"]), ctx)
			}
			r.checkModelList(sw, s, e)
			if pu, ok := e["purpose"]; ok {
				if kind := asStr(asObj(pu)["kind"]); !r.registry("endpoint_purposes", kind) {
					r.add("%s: endpoint %s has unknown purpose kind %s", sw, endpointName(e), kind)
				}
			}
			seen := map[[2]string]bool{}
			for _, h := range objs(e["required_headers"]) {
				name := asStr(h["name"])
				for _, dl := range strs(h["dialects"]) {
					if !in(eds, dl) {
						r.add("%s: endpoint %s requires header %s for %s, which it does not serve", sw, base, name, dl)
					}
					hk := [2]string{strings.ToLower(name), dl}
					if seen[hk] {
						r.add("%s: endpoint %s requires header %s twice for %s", sw, base, name, dl)
					}
					seen[hk] = true
				}
			}
		}
		for _, kk := range objs(s["key_kinds"]) {
			for _, b := range objs(kk["billing"]) {
				r.checkConditions(sw, objs(b["when"]), ctx)
				for _, e := range strs(b["endpoints"]) {
					if !r.siteEps[siteKey{k, sk}][e] {
						r.add("%s: key kind %s billing names unknown endpoint %s", sw, asStr(kk["key"]), e)
					}
				}
			}
		}
		for _, pl := range objs(s["plans"]) {
			cr := asObj(pl["credit_rule"])
			for _, x := range objs(cr["multipliers"]) {
				if m := asStr(x["meter"]); !r.registry("meters", m) {
					r.add("%s: plan %s credit multiplier on unknown meter %s", sw, asStr(pl["key"]), m)
				}
			}
			for _, x := range objs(cr["rates"]) {
				r.checkConditions(sw, objs(x["when"]), ctx)
			}
		}
		r.checkAccess(where+" site "+sk, s["access_conditions"], p, nil)
		siteAuth := objs(s["auth"])
		for _, e := range objs(s["endpoints"]) {
			auth := objs(e["auth"])
			own := truthy(e["auth"])
			if !own {
				auth = siteAuth
			}
			for _, a := range auth {
				for _, dl := range strs(a["dialects"]) {
					if !in(strs(e["dialects"]), dl) && own {
						r.add("%s site %s: endpoint %s auth %s names %s, which it does not serve", where, sk, asStr(e["base_url"]), pyStr(a["kind"]), dl)
					}
				}
			}
		}
		for _, a := range siteAuth {
			for _, dl := range strs(a["dialects"]) {
				served := false
				for _, e := range objs(s["endpoints"]) {
					if !truthy(e["auth"]) && in(strs(e["dialects"]), dl) {
						served = true
					}
				}
				if !served {
					r.add("%s site %s: auth %s names %s, which no endpoint taking the site's auth serves", where, sk, pyStr(a["kind"]), dl)
				}
			}
		}
		all := append([]obj{}, siteAuth...)
		for _, e := range objs(s["endpoints"]) {
			all = append(all, objs(e["auth"])...)
		}
		for _, a := range all {
			if truthy(a["deployment_ids_only"]) && !has(s, "deployment_ids") {
				r.add("%s site %s: auth %s takes only deployment ids, but the site has no deployment_ids", where, sk, pyStr(a["kind"]))
			}
		}
		for _, x := range objs(p["packs"]) {
			kk, ok := x["key_kind"].(string)
			if !ok {
				continue
			}
			if xs, ok := x["site"].(string); ok && xs != sk {
				continue
			}
			if in(keyList(s["key_kinds"], "key"), kk) {
				continue
			}
			found := false
			for _, t := range sites {
				if in(keyList(t["key_kinds"], "key"), kk) {
					found = true
				}
			}
			if !found {
				r.add("%s: pack %s names unknown key kind %s", where, asStr(x["key"]), kk)
			}
		}
	}
	if len(pd.models) > 0 && !truthy(p["families"]) {
		r.add("%s: models but no families", where)
	}
	if len(pd.offers) > 0 && len(sites) == 0 {
		r.add("%s: offers but no sites", where)
	}
}

func set(l []string) map[string]bool {
	m := make(map[string]bool, len(l))
	for _, x := range l {
		m[x] = true
	}
	return m
}

func endpointName(e obj) string {
	if k := asStr(e["key"]); k != "" {
		return k
	}
	return asStr(e["base_url"])
}

// checkModelList: an endpoint's model_list only where the endpoint serves no models dialect itself; a dialect of
// kind models served by the endpoint it names (or by some endpoint of the site); a url's placeholders the endpoint's.
func (r *ruleRun) checkModelList(sw string, s, e obj) {
	ml, ok := e["model_list"].(map[string]any)
	if !ok {
		return
	}
	where := sw + ": endpoint " + endpointName(e) + " model_list"
	for _, d := range strs(e["dialects"]) {
		if r.kind(d) == "models" {
			r.add("%s: the endpoint serves a models dialect itself", where)
			break
		}
	}
	if dl, ok := ml["dialect"].(string); ok {
		if r.kind(dl) != "models" {
			r.add("%s: %s is not a dialect of kind models", where, dl)
		}
		if ep, ok := ml["endpoint"].(string); ok {
			var target obj
			for _, x := range objs(s["endpoints"]) {
				if asStr(x["key"]) == ep && has(x, "key") {
					target = x
					break
				}
			}
			if target == nil {
				r.add("%s: unknown endpoint %s", where, ep)
			} else if !in(strs(target["dialects"]), dl) {
				r.add("%s: endpoint %s does not serve %s", where, ep, dl)
			}
		} else {
			served := false
			for _, x := range objs(s["endpoints"]) {
				if in(strs(x["dialects"]), dl) {
					served = true
				}
			}
			if !served {
				r.add("%s: no endpoint of the site serves %s", where, dl)
			}
		}
	}
	if u, ok := ml["url"].(string); ok {
		names := keyList(e["variables"], "name")
		for _, ph := range placeholders(u) {
			if ph == "region" && !truthy(e["regions"]) {
				r.add("%s: url has {region} but the endpoint has no regions", where)
			} else if ph != "region" && !in(names, ph) {
				r.add("%s: url has {%s}, which is not one of the endpoint's variables", where, ph)
			}
		}
	}
}

// servedSites are the provider's sites that serve a model, offer or service (its site listings; absent: every site).
func servedSites(m, prov obj) []string {
	sites := keyList(prov["sites"], "key")
	if !has(m, "sites") {
		return sites
	}
	listed := set(keyList(m["sites"], "site"))
	var out []string
	for _, s := range sites {
		if listed[s] {
			out = append(out, s)
		}
	}
	return out
}

// checkServing: the sites, dialects, regions and scopes of a model, offer or service are ones the provider's
// sites declare.
func (r *ruleRun) checkServing(where string, m, prov obj) {
	pk := asStr(prov["key"])
	sites := keyList(prov["sites"], "key")
	for _, x := range objs(m["sites"]) {
		s := asStr(x["site"])
		if has(x, "models") && !has(m, "kind") {
			r.add("%s: site %s listing names models, which only a service's listing does", where, s)
		}
		if !in(sites, s) {
			r.add("%s: unknown site %s", where, s)
			continue
		}
		for _, rg := range strs(x["regions"]) {
			if !r.siteRegions[siteKey{pk, s}][rg] {
				r.add("%s: site %s lists region %s it does not have", where, s, rg)
			}
		}
		for _, c := range strs(x["scopes"]) {
			if !r.siteScopes[siteKey{pk, s}][c] {
				r.add("%s: site %s lists scope %s it does not have", where, s, c)
			}
		}
	}
	mine := servedSites(m, prov)
	if has(m, "sites") && len(mine) == 0 {
		for _, x := range []string{"dialects", "prices", "modes", "regions", "apis", "inference_geos", "scopes"} {
			if has(m, x) {
				r.add("%s: %s though none of %s's sites serves it", where, x, pk)
			}
		}
		return
	}
	ds := strs(m["dialects"])
	if d, ok := m["dialect"].(string); ok {
		ds = append(ds, d)
	}
	for _, dl := range ds {
		if !r.dialect(dl) {
			r.add("%s: unknown dialect %s", where, dl)
			continue
		}
		served := false
		for _, s := range mine {
			if r.siteDialects[siteKey{pk, s}][dl] {
				served = true
			}
		}
		if !served {
			r.add("%s: no endpoint of %s serves %s", where, pk, dl)
		}
	}
	union := func(idx map[siteKey]map[string]bool) map[string]bool {
		out := map[string]bool{}
		for _, s := range mine {
			for x := range idx[siteKey{pk, s}] {
				out[x] = true
			}
		}
		return out
	}
	regions := union(r.siteRegions)
	for _, rg := range strs(m["regions"]) {
		if !regions[rg] {
			r.add("%s: region %s is not a region of its sites", where, rg)
		}
	}
	listings := objs(m["sites"])
	for _, s := range sortedSet(keyList(m["sites"], "site")) {
		seen := map[[3]string]bool{}
		for _, x := range listings {
			if asStr(x["site"]) != s {
				continue
			}
			for _, rg := range strs(x["regions"]) {
				if truthy(m["regions"]) && !in(strs(m["regions"]), rg) {
					r.add("%s: site %s lists region %s, which is not in its regions", where, s, rg)
				}
			}
			for _, e := range strs(x["endpoints"]) {
				if !r.siteEps[siteKey{pk, s}][e] {
					r.add("%s: site %s lists endpoint %s it does not have", where, s, e)
				}
			}
			or := func(k string) []string {
				if has(x, k) {
					return sortedSet(strs(x[k]))
				}
				return []string{"*"}
			}
			for _, rg := range or("regions") {
				for _, c := range or("scopes") {
					for _, e := range or("endpoints") {
						t := [3]string{rg, c, e}
						if seen[t] {
							r.add("%s: site %s has two listings for region %s, scope %s, endpoint %s", where, s, rg, c, e)
						}
						seen[t] = true
					}
				}
			}
		}
	}
	scopes := union(r.siteScopes)
	for _, c := range strs(m["scopes"]) {
		if !scopes[c] {
			r.add("%s: scope %s is not a scope of its sites", where, c)
		}
	}
	eps := union(r.siteEps)
	for _, e := range strs(m["endpoints"]) {
		if !eps[e] {
			r.add("%s: unknown endpoint %s", where, e)
		}
	}
}

// ---------------------------------------------------------------- models and offers

func aliasIDs(m obj) []string {
	var out []string
	for _, a := range asArr(m["aliases"]) {
		if s, ok := a.(string); ok {
			out = append(out, s)
		} else {
			out = append(out, asStr(asObj(a)["id"]))
		}
	}
	return out
}

// indexModels indexes the models and the names they answer to. Two models answering one id, alias or site id
// is Load's check (build) and reported there; a legacy id is lint's alone.
func (r *ruleRun) indexModels(bundle bool) {
	cond := map[string]string{}
	for _, pd := range r.provs {
		for i, f := range pd.models {
			m := f.v
			id := asStr(m["id"])
			md := &modelDoc{where: f.name, doc: m, prov: pd.provider.v}
			r.models[id] = md
			r.modelList = append(r.modelList, md)
			if !bundle {
				if path.Base(f.name) != Slug(id)+".json" {
					r.add("%s: file name is not the slug of %s", f.name, id)
				}
			} else if i > 0 {
				if prev := ModelPath(pd.key, asStr(pd.models[i-1].v["id"])); prev >= ModelPath(pd.key, id) {
					r.add("%s: not after %s in path order (%s)", f.name, pd.models[i-1].name, ModelPath(pd.key, id))
				}
			}
			for _, x := range objs(m["legacy_ids"]) {
				if !has(x, "when") {
					continue
				}
				lid := asStr(x["id"])
				if other, ok := cond[lid]; ok {
					r.add("%s: conditional legacy id %s also names %s", f.name, lid, other)
				}
				cond[lid] = id
			}
		}
	}
	// the names Load indexes (id, aliases, site ids), then unconditional legacy ids
	for _, md := range r.modelList {
		id := asStr(md.doc["id"])
		names := append([]string{id}, aliasIDs(md.doc)...)
		for _, x := range objs(md.doc["sites"]) {
			for _, i := range objs(x["ids"]) {
				names = append(names, asStr(i["id"]))
			}
		}
		for _, n := range names {
			if _, ok := r.ids[n]; !ok {
				r.ids[n] = id
			}
		}
	}
	for _, md := range r.modelList {
		id := asStr(md.doc["id"])
		// Load takes a site id that is the model's own alias as that alias; lint does not
		aliases := aliasIDs(md.doc)
		var siteIDs []string
		for _, x := range objs(md.doc["sites"]) {
			for _, i := range objs(x["ids"]) {
				if s := asStr(i["id"]); s != id {
					siteIDs = append(siteIDs, s)
				}
			}
		}
		for _, s := range sortedSet(siteIDs) {
			if in(aliases, s) {
				r.add("%s: id %s also names %s", md.where, s, id)
			}
		}
		for _, x := range objs(md.doc["legacy_ids"]) {
			if has(x, "when") {
				continue
			}
			lid := asStr(x["id"])
			if other, ok := r.ids[lid]; ok {
				r.add("%s: id %s also names %s", md.where, lid, other)
			}
			r.ids[lid] = id
		}
	}
}

// indexOffers indexes the offers and the ids each platform serves, and checks where each offer lies and the
// model it names. Two offers of a platform answering one id is Load's check.
func (r *ruleRun) indexOffers(bundle bool) {
	for _, pd := range r.provs {
		ids := map[string]bool{}
		for _, md := range r.modelList {
			if !sameObj(md.prov, pd.provider.v) {
				continue
			}
			ids[asStr(md.doc["id"])] = true
			for _, a := range aliasIDs(md.doc) {
				ids[a] = true
			}
			for _, s := range objs(md.doc["sites"]) {
				for _, x := range objs(s["ids"]) {
					ids[asStr(x["id"])] = true
				}
			}
		}
		r.platformIDs[pd.docKey()] = ids
	}
	for _, pd := range r.provs {
		k, p := pd.docKey(), pd.provider.v
		prevPath := ""
		for _, f := range pd.offers {
			o, where := f.v, f.name
			pub := NoPublisher
			if m := asObj(o["model"]); m != nil {
				pub = asStr(m["publisher"])
			}
			first := asStr(objs(o["ids"])[0]["id"])
			if !bundle {
				if path.Base(path.Dir(where)) != pub {
					r.add("%s: not in the directory %s (the publisher of its model, or _ for an offer naming none)", where, pub)
				}
				if path.Base(where) != Slug(first)+".json" {
					r.add("%s: file name is not the slug of its first id %s", where, first)
				}
			} else {
				at := OfferPath(pd.key, pub, first)
				if prevPath != "" && prevPath >= at {
					r.add("%s: not after the offer before it in path order (%s)", where, at)
				}
				prevPath = at
			}
			if pub == k {
				r.add("%s: a provider's own model is a model file, not an offer", where)
			}
			if op, ok := o["operator"].(string); ok {
				if op == k {
					r.add("%s: operator is the platform itself (leave it out)", where)
				} else if _, prov := r.providers[op]; !prov && !in(keyList(p["operators"], "key"), op) {
					r.add("%s: operator %s is neither a provider nor one of %s's operators", where, op, k)
				}
			}
			od := &offerDoc{where: where, doc: o, prov: p}
			if m := asObj(o["model"]); m != nil {
				t, ok := r.models[asStr(m["id"])]
				if !ok || asStr(t.prov["key"]) != pub {
					r.add("%s: no model %s/%s in the catalog", where, pub, asStr(m["id"]))
					continue
				}
				od.target = t
			}
			for _, x := range objs(o["ids"]) {
				r.platformIDs[k][asStr(x["id"])] = true
			}
			r.offers = append(r.offers, od)
		}
	}
}

// targets are the ids a migration or fallback-credit target may name: in a model file, catalog ids; in an
// offer, the ids the platform serves.
func (r *ruleRun) targets(prov, offer obj) func(string) bool {
	if offer == nil {
		return func(i string) bool { _, ok := r.ids[i]; return ok }
	}
	ids := r.platformIDs[asStr(prov["key"])]
	return func(i string) bool { return ids[i] }
}

func (r *ruleRun) checkMigration(where string, mg obj, ctx *lctx, prov, offer obj) {
	if len(mg) == 0 {
		return
	}
	known := r.targets(prov, offer)
	unlisted := strs(mg["uncatalogued"])
	what := "in the catalog"
	if offer != nil {
		what = "an id " + asStr(prov["key"]) + " serves"
	}
	named := strs(mg["suggested"])
	for _, s := range objs(mg["automatic"]) {
		if to, ok := s["to"].(string); ok {
			named = append(named, to)
		}
	}
	for _, x := range named {
		if !known(x) && !in(unlisted, x) {
			r.add("%s: migration names %s, which is not %s (list it in uncatalogued)", where, x, what)
		}
	}
	for _, x := range sortedSet(unlisted) {
		if known(x) {
			r.add("%s: migration lists %s as uncatalogued, but the catalog has it", where, x)
		}
		if !in(named, x) {
			r.add("%s: migration lists %s as uncatalogued, but names it nowhere", where, x)
		}
	}
	var whens []string
	for _, s := range objs(mg["automatic"]) {
		r.checkConditions(where, objs(s["when"]), ctx)
		w := s["when"]
		if w == nil {
			w = []any{}
		}
		whens = append(whens, canonical(w))
	}
	if len(sortedSet(whens)) != len(whens) {
		r.add("%s: migration has two automatic steps with the same conditions", where)
	}
}

func (r *ruleRun) checkFallbackCredit(where string, fc, prov, offer obj) {
	if len(fc) == 0 {
		return
	}
	known := r.targets(prov, offer)
	what := "in the catalog"
	if offer != nil {
		what = "an id " + asStr(prov["key"]) + " serves"
	}
	for _, x := range strs(fc["redeemable_on"]) {
		if !known(x) {
			r.add("%s: fallback credit redeemable on %s, which is not %s", where, x, what)
		}
	}
	eps := map[string]bool{}
	for _, s := range objs(prov["sites"]) {
		for _, e := range objs(s["endpoints"]) {
			if k, ok := e["key"].(string); ok {
				eps[k] = true
			}
		}
	}
	for _, e := range strs(fc["endpoints"]) {
		if !eps[e] {
			r.add("%s: fallback credit names unknown endpoint %s", where, e)
		}
	}
}

// checkToolTypes: every built-in tool type the model lists, as each of its dialects sees it, is in the
// registry's tool_types for that dialect with the same tool and, where the registry fixes it, the same side.
func (r *ruleRun) checkToolTypes(where string, m obj) {
	for _, d := range strs(m["dialects"]) {
		tools := m["tools"]
		for _, a := range objs(m["apis"]) {
			if asStr(a["dialect"]) == d && has(a, "tools") {
				tools = merge(tools, a["tools"])
			}
		}
		known := asObj(asObj(r.reg["tool_types"])[d])
		for _, side := range []string{"server", "client"} {
			for _, b := range objs(asObj(tools)[side]) {
				for _, typ := range strs(b["types"]) {
					x, ok := known[typ].(map[string]any)
					switch {
					case !ok:
						r.add("%s: tool type %s is not in registry tool_types for %s", where, typ, d)
					case asStr(x["tool"]) != asStr(b["name"]):
						r.add("%s: tool type %s is %s in registry tool_types for %s, not %s", where, typ, asStr(x["tool"]), d, asStr(b["name"]))
					case has(x, "runs") && asStr(x["runs"]) != side:
						r.add("%s: tool type %s runs on the %s in registry tool_types for %s, not the %s", where, typ, asStr(x["runs"]), d, side)
					}
				}
			}
		}
	}
}

// paramMap is the parameters conditions may name, by name and key (lint.py's param_map).
func paramMap(provider, own []obj, byDialect [][2]any, dialects []string, dialect string, oneDialect bool) map[string]obj {
	type def struct {
		dl  string
		has bool
		x   obj
	}
	var defs []def
	for _, x := range append(append([]obj{}, provider...), own...) {
		d, ok := x["dialect"].(string)
		if ok && in(dialects, d) {
			defs = append(defs, def{d, true, x})
		} else {
			defs = append(defs, def{"", false, x})
		}
	}
	for _, bd := range byDialect {
		for _, x := range objs(bd[1]) {
			defs = append(defs, def{bd[0].(string), true, x})
		}
	}
	out := map[string]obj{}
	for _, d := range defs {
		if oneDialect && d.has && d.dl != dialect {
			continue
		}
		x := d.x
		name := asStr(x["name"])
		ks := []string{name}
		if k, ok := x["key"].(string); ok && k != name {
			ks = append(ks, k)
		}
		for _, k := range ks {
			prev, ok := out[k]
			if !oneDialect && ok && has(prev, "values") && has(x, "values") {
				vals := append([]any{}, asArr(prev["values"])...)
				for _, v := range asArr(x["values"]) {
					if !valueIn(asArr(prev["values"]), v) {
						vals = append(vals, v)
					}
				}
				x = with(x, "values", vals)
			}
			out[k] = x
		}
	}
	return out
}

func apiParams(apis []obj) [][2]any {
	out := make([][2]any, 0, len(apis))
	for _, a := range apis {
		out = append(out, [2]any{asStr(a["dialect"]), a["parameters"]})
	}
	return out
}

func toolTypes(b obj) []string {
	var out []string
	for _, side := range []string{"server", "client"} {
		for _, t := range objs(asObj(b["tools"])[side]) {
			out = append(out, strs(t["types"])...)
		}
	}
	return out
}

var dimensionsRE = regexp.MustCompile(`^[1-9][0-9]*x[1-9][0-9]*$`)

// checkModel: everything a model file, or an offer's merged view, must satisfy. p publishes the model; prov
// serves it; offer is the offer's own document (nil for a model file).
func (r *ruleRun) checkModel(where string, m, p, prov, offer obj) {
	if p != nil && !in(keyList(p["families"], "key"), asStr(m["family"])) {
		r.add("%s: family %s is not in %s/provider.json", where, asStr(m["family"]), asStr(p["key"]))
	}
	pk := asStr(prov["key"])
	if truthy(prov["sites"]) {
		if !truthy(m["dialects"]) && len(servedSites(m, prov)) > 0 {
			r.add("%s: no dialects though %s serves an API", where, pk)
		}
		r.checkServing(where, m, prov)
	} else {
		for _, x := range []string{"dialects", "sites", "regions", "scopes", "modes", "prices", "apis", "inference_geos"} {
			if has(m, x) {
				r.add("%s: %s though %s serves no API of its own", where, x, pk)
			}
		}
	}
	th := asObj(m["thinking"])
	types := toolTypes(m)
	for _, a := range append(append(objs(m["apis"]), objs(m["sites"])...), siteAPIs(m)...) {
		types = append(types, toolTypes(a)...)
	}
	dialects := strs(m["dialects"])
	var resolutions []string
	for _, x := range append(objs(asObj(m["image"])["outputs"]), objs(asObj(m["video"])["output_modes"])...) {
		if res, ok := x["resolution"]; ok {
			resolutions = append(resolutions, pyStr(res))
		}
	}
	ctx := r.pctx[pk].clone()
	ctx.set("model.regions", strs(m["regions"])).
		set("model.modes", keyList(m["modes"], "name")).
		set("model.dialects", dialects).
		set("model.inference_geos", strs(asObj(m["inference_geos"])["values"])).
		set("model.thinking.modes", keyList(th["modes"], "name")).
		set("model.thinking.levels", keyList(th["levels"], "name")).
		set("model.tools.types", types).
		set("model.text_modes", keyList(m["text_modes"], "mode")).
		set("model.output_resolutions", resolutions)
	ctx.vals["modes"] = ctx.vals["model.modes"]
	ctx.params = paramMap(objs(prov["parameters"]), objs(m["parameters"]), apiParams(objs(m["apis"])), dialects, "", false)
	ctx.doc = m
	// thinking-level aliases are model facts naming the publisher's endpoints; an offer's view inherits them
	if offer == nil {
		ctx.ownEndpoints, ctx.hasOwnEps = ctx.vals["provider.endpoints"], true
	} else {
		ctx.ownEndpoints, ctx.hasOwnEps = nil, false
	}
	r.checkCapabilities(where, m, ctx)
	r.checkKinds(where, m, dialects)
	r.checkHeaderlessDisplays(where, m)
	r.checkThinkingOff(where, th)
	for _, a := range append(objs(m["apis"]), objs(m["sites"])...) {
		if truthy(a["thinking"]) {
			label := asStr(a["dialect"])
			if label == "" {
				label = asStr(a["site"])
			}
			r.checkThinkingOff(where+" "+label, asObj(merge(m["thinking"], a["thinking"])))
		}
	}
	// blockCtx is the context of conditions in an apis block or site listing: thinking modes and levels as that
	// view has them, and in a dialect's block the parameters of that dialect.
	blockCtx := func(bs ...obj) *lctx {
		var t any = th
		for _, b := range bs {
			if truthy(b["thinking"]) {
				t = merge(t, b["thinking"])
			}
		}
		out := ctx.clone()
		out.set("model.thinking.modes", keyList(asObj(t)["modes"], "name")).
			set("model.thinking.levels", keyList(asObj(t)["levels"], "name"))
		dl := ""
		for i := len(bs) - 1; i >= 0; i-- {
			if d := asStr(bs[i]["dialect"]); d != "" {
				dl = d
				break
			}
		}
		if dl != "" {
			apis := objs(m["apis"])
			for _, b := range bs {
				apis = append(apis, objs(b["apis"])...)
			}
			out.params = paramMap(objs(prov["parameters"]), objs(m["parameters"]), apiParams(apis), dialects, dl, true)
		}
		return out
	}
	for _, a := range objs(m["apis"]) {
		r.checkCapabilities(where+" api "+asStr(a["dialect"]), a, blockCtx(a))
	}
	r.checkToolTypes(where, m)
	for _, x := range objs(m["sites"]) {
		lw := fmt.Sprintf("%s site %s %s %s %s", where, asStr(x["site"]), optRepr(x, "regions"), optRepr(x, "scopes"), optRepr(x, "endpoints"))
		r.checkCapabilities(lw, x, blockCtx(x))
		r.checkConstraints(lw, x["constraints"], blockCtx(x))
		for _, p := range strs(x["unknown"]) {
			if !r.c.pathOK(p) {
				r.add("%s: unknown path %s is not a model field", lw, p)
			}
		}
		seen := map[string]bool{}
		for _, a := range objs(x["apis"]) {
			dl := asStr(a["dialect"])
			aw := lw + " api " + dl
			if !in(dialects, dl) {
				r.add("%s: dialect not in dialects", aw)
			}
			if seen[dl] {
				r.add("%s: twice", aw)
			}
			seen[dl] = true
			api := obj{}
			for _, y := range objs(m["apis"]) {
				if asStr(y["dialect"]) == dl {
					api = y
					break
				}
			}
			r.checkCapabilities(aw, a, blockCtx(api, x, a))
			r.checkConstraints(aw, a["constraints"], blockCtx(api, x, a))
			if truthy(a["thinking"]) {
				r.checkThinkingOff(aw, asObj(merge(merge(merge(m["thinking"], api["thinking"]), x["thinking"]), a["thinking"])))
			}
			for _, p := range strs(a["unknown"]) {
				if !r.c.pathOK(p) {
					r.add("%s: unknown path %s is not a model field", aw, p)
				}
			}
		}
	}
	for _, c := range objs(m["conflicts"]) {
		if truthy(c["undecided"]) && !strings.HasPrefix(asStr(c["written"]), "Neither") {
			r.add("%s: undecided conflict about %s needs a written that starts with Neither", where, asStr(c["about"]))
		}
		about := asStr(c["about"])
		if strings.HasPrefix(about, "apis.") {
			dl, found := "", false
			for _, x := range dialects {
				if about == "apis."+x || strings.HasPrefix(about, "apis."+x+".") {
					dl, found = x, true
					break
				}
			}
			if !found {
				r.add("%s: conflict about %s: no such dialect", where, about)
				continue
			}
			about = strings.TrimPrefix(about, "apis."+dl)
			about = strings.TrimPrefix(about, ".")
			if about == "" {
				about = "dialects"
			}
		}
		parts := strings.Split(about, ".")
		switch {
		case parts[0] == "modes" && len(parts) == 2:
			if !in(ctx.vals["modes"], parts[1]) {
				r.add("%s: conflict about unknown mode %s", where, about)
			}
		case (parts[0] == "ids" || parts[0] == "model") && offer != nil:
		case !r.c.pathOK(about):
			r.add("%s: conflict about %s is not a model field", where, asStr(c["about"]))
		}
	}
	// an offer's view carries the model's constraints too; they are checked in the model file
	if offer != nil {
		r.checkConstraints(where, offer["constraints"], ctx)
	} else {
		r.checkConstraints(where, m["constraints"], ctx)
	}
	for i, b := range append([]obj{m}, objs(m["apis"])...) {
		for _, x := range objs(asObj(asObj(b["thinking"])["replay"])["rules"]) {
			if i == 0 {
				r.checkConditions(where, objs(x["when"]), ctx)
			} else {
				r.checkConditions(where, objs(x["when"]), blockCtx(b))
			}
		}
	}
	r.checkBooks(where, m["prices"], ctx, prov)
	r.checkTariffs(where, m["prices"], m)
	r.checkMigration(where, asObj(m["migration"]), ctx, prov, offer)
	r.checkFallbackCredit(where, asObj(m["fallback_credit"]), prov, offer)
	r.checkAccess(where, m["access_conditions"], prov, nil)
	for _, x := range objs(m["sites"]) {
		sw := where + " site " + asStr(x["site"])
		r.checkMigration(sw, asObj(x["migration"]), ctx, prov, offer)
		r.checkFallbackCredit(sw, asObj(x["fallback_credit"]), prov, offer)
		r.checkAccess(sw, x["access_conditions"], prov, nil)
	}
	conflictsAboutOutputFields := false
	for _, c := range objs(m["conflicts"]) {
		if strings.HasPrefix(asStr(c["about"]), "text.output_fields") {
			conflictsAboutOutputFields = true
		}
	}
	for _, blk := range blocks(m) {
		seen := map[[2]string]bool{}
		for _, of := range objs(asObj(blk["text"])["output_fields"]) {
			dl, field := asStr(of["dialect"]), asStr(of["field"])
			if !in(dialects, dl) {
				r.add("%s: output field %s on dialect %s the file does not serve", where, field, dl)
			}
			if seen[[2]string{dl, field}] {
				r.add("%s: output field %s on %s twice", where, field, dl)
			}
			seen[[2]string{dl, field}] = true
			if has(of, "default") && has(of, "max") && !conflictsAboutOutputFields {
				if d, mx := dec(of["default"]), dec(of["max"]); d != nil && mx != nil && d.Cmp(mx) > 0 {
					r.add("%s: output field %s default above max (and no conflicts entry about it)", where, field)
				}
			}
		}
		for _, om := range objs(asObj(blk["video"])["output_modes"]) {
			for _, it := range keys(asObj(om["follows_input_tolerance"])) {
				if !in(strs(om["follows_input"]), it) {
					r.add("%s: an output mode has a tolerance for %s, which does not follow the input", where, it)
				}
			}
		}
		for _, t := range objs(asObj(blk["image"])["transparency"]) {
			r.checkConditions(where, objs(t["when"]), ctx)
		}
		for _, x := range append(append(objs(asObj(blk["image"])["when"]), objs(asObj(blk["video"])["output_encodings"])...),
			objs(blk["request_field_defaults"])...) {
			r.checkConditions(where, objs(x["when"]), ctx)
		}
		ca := asObj(blk["cache"])
		for _, x := range objs(ca["by_mode"]) {
			if truthy(ca["modes"]) && !in(strs(ca["modes"]), asStr(x["mode"])) {
				r.add("%s: cache minimum for mode %s, which is not one of its cache modes", where, asStr(x["mode"]))
			}
		}
		for _, x := range objs(blk["parameters"]) {
			name := asStr(x["name"])
			values := asArr(x["values"])
			for _, d := range objs(x["defaults"]) {
				r.checkConditions(where, objs(d["when"]), ctx)
				if len(values) > 0 && !valueIn(values, d["value"]) {
					r.add("%s: parameter %s defaults to %s, not one of its values", where, name, pyStr(d["value"]))
				}
			}
			if len(values) > 0 && has(x, "default") && !valueIn(values, x["default"]) {
				r.add("%s: parameter %s defaults to %s, not one of its values", where, name, pyStr(x["default"]))
			}
			if dl := asStr(x["dialect"]); dl != "" && !r.dialect(dl) {
				r.add("%s: parameter %s of unknown dialect %s", where, name, dl)
			}
			for _, v := range objs(x["value_meanings"]) {
				r.checkConditions(where, objs(v["when"]), ctx)
				if len(values) > 0 && !valueIn(values, v["value"]) {
					r.add("%s: parameter %s gives a meaning to %s, not one of its values", where, name, pyStr(v["value"]))
				}
			}
			forms := objs(x["forms"])
			for _, fm := range forms {
				r.checkConditions(where, objs(fm["when"]), ctx)
			}
			if len(forms) > 0 && has(x, "default") {
				ok := false
				for _, fm := range forms {
					s, isStr := x["default"].(string)
					if valueIn(asArr(fm["values"]), x["default"]) || has(fm, "dimensions") && isStr && dimensionsRE.MatchString(s) {
						ok = true
					}
				}
				if !ok {
					r.add("%s: parameter %s defaults to %s, which none of its forms takes", where, name, pyStr(x["default"]))
				}
			}
			if has(x, "step") && has(x, "max") {
				mx, mn, st := dec(x["max"]), dec(x["min"]), dec(x["step"])
				if mx != nil && mn != nil && st != nil && st.Sign() != 0 {
					q := new(big.Rat).Quo(new(big.Rat).Sub(mx, mn), st)
					if !q.IsInt() {
						r.add("%s: parameter %s: max is not min plus a multiple of step", where, name)
					}
				}
			}
		}
	}
	if truthy(m["versions"]) && asStr(m["versioning"]) != "moving" {
		r.add("%s: versions, but versioning is not moving", where)
	}
	current := 0
	for _, x := range objs(m["versions"]) {
		if truthy(x["current"]) {
			current++
		}
	}
	if current > 1 {
		r.add("%s: more than one current version", where)
	}
	if vo, ok := asObj(m["variant_of"])["id"].(string); ok {
		if other, known := r.ids[vo]; !known || other == asStr(m["id"]) {
			r.add("%s: variant of %s, which is not another model in the catalog", where, vo)
		}
	}
	for _, sv := range objs(m["served_via"]) {
		if t := asStr(sv["tool"]); !r.registry("tools", t) {
			r.add("%s: served via unknown tool %s", where, t)
		}
		for _, dl := range strs(sv["dialects"]) {
			if !r.dialect(dl) {
				r.add("%s: served via unknown dialect %s", where, dl)
			}
		}
	}
	for _, g := range objs(th["reads_blocks_from"]) {
		for _, x := range strs(g["models"]) {
			if _, ok := r.models[x]; !ok {
				r.add("%s: reads blocks from unknown model %s", where, x)
			}
		}
		for _, x := range strs(g["families"]) {
			if !in(keyList(p["families"], "key"), x) {
				r.add("%s: reads blocks from unknown family %s", where, x)
			}
		}
	}
	levels := keyList(th["levels"], "name")
	for _, md := range objs(th["modes"]) {
		for _, l := range strs(md["levels"]) {
			if !in(levels, l) {
				r.add("%s: thinking mode %s names unknown level %s", where, asStr(md["name"]), l)
			}
		}
	}
	for _, l := range objs(th["levels"]) {
		if t, ok := l["treated_as"]; ok && t != nil && (!in(levels, asStr(t)) || asStr(t) == asStr(l["name"])) {
			r.add("%s: level %s treated as unknown level %s", where, asStr(l["name"]), pyStr(t))
		}
	}
	for _, x := range objs(m["legacy_ids"]) {
		r.checkConditions(where, objs(x["when"]), ctx)
		if t, ok := x["thinking_level"]; ok && t != nil && !in(levels, asStr(t)) {
			r.add("%s: legacy id %s names unknown level %s", where, asStr(x["id"]), pyStr(t))
		}
	}
	text := asObj(m["text"])
	for _, x := range objs(text["when"]) {
		r.checkConditions(where, objs(x["when"]), ctx)
	}
	for _, k := range keys(asObj(text["as_published"])) {
		if has(text, k) {
			r.add("%s: text.%s both as a count and as published", where, k)
		}
	}
	if truthy(text["output_unlimited"]) && has(text, "max_output_tokens") {
		r.add("%s: output_unlimited with max_output_tokens", where)
	}
	seen := map[string]bool{}
	for _, a := range objs(m["apis"]) {
		dl := asStr(a["dialect"])
		aw := where + " api " + dl
		if !in(dialects, dl) {
			r.add("%s: dialect not in dialects", aw)
		}
		if seen[dl] {
			r.add("%s: twice", aw)
		}
		seen[dl] = true
		r.checkConstraints(aw, a["constraints"], blockCtx(a))
		for _, p := range strs(a["unknown"]) {
			if !r.c.pathOK(p) {
				r.add("%s: unknown path %s is not a model field", aw, p)
			}
		}
	}
}

func siteAPIs(m obj) []obj {
	var out []obj
	for _, x := range objs(m["sites"]) {
		out = append(out, objs(x["apis"])...)
	}
	return out
}

// optRepr is a member as an f-string prints it: its repr, or nothing when absent.
func optRepr(x obj, k string) string {
	v, ok := x[k]
	if !ok {
		return ""
	}
	return pyStr(v)
}

// checkIDs: ids with where they are used (offer ids, site listing ids): geos, regions, dialects and endpoints
// the file declares.
func (r *ruleRun) checkIDs(where string, ids []obj, d, prov obj) {
	geos := strs(asObj(d["inference_geos"])["values"])
	eps := map[string]bool{}
	for _, s := range objs(prov["sites"]) {
		for _, e := range objs(s["endpoints"]) {
			if k, ok := e["key"].(string); ok {
				eps[k] = true
			}
		}
	}
	regions, dialects := strs(d["regions"]), strs(d["dialects"])
	for _, x := range ids {
		id := asStr(x["id"])
		if g, ok := x["inference_geo"].(string); ok && !in(geos, g) {
			r.add("%s: id %s names unknown inference geo %s", where, id, g)
		}
		for _, rg := range append(strs(x["regions"]), strs(x["undecided_regions"])...) {
			if !in(regions, rg) {
				r.add("%s: id %s names region %s the file does not list", where, id, rg)
			}
		}
		und := set(strs(x["undecided_regions"]))
		for _, rg := range strs(x["regions"]) {
			if und[rg] {
				r.add("%s: id %s lists a region both as served and as undecided", where, id)
				break
			}
		}
		for _, dl := range strs(x["dialects"]) {
			if !in(dialects, dl) {
				r.add("%s: id %s names dialect %s the file does not list", where, id, dl)
			}
		}
		for _, e := range strs(x["endpoints"]) {
			if !eps[e] {
				r.add("%s: id %s names unknown endpoint %s", where, id, e)
			}
		}
		for _, op := range strs(x["operations"]) {
			if !r.registry("operations", op) {
				r.add("%s: id %s names unknown operation %s (registry operations)", where, id, op)
			}
		}
	}
}

// checkProviderModels: the models a provider's packs, plans, id mappings and services name are catalogued;
// its services' facts.
func (r *ruleRun) checkProviderModels(pd *provDocs) {
	k, p, where := pd.docKey(), pd.provider.v, pd.provider.name
	known := func(i string) bool { _, ok := r.ids[i]; return ok }
	for _, x := range objs(p["packs"]) {
		for _, i := range strs(x["models"]) {
			if !known(i) {
				r.add("%s: pack %s covers %s, which is not in the catalog", where, asStr(x["key"]), i)
			}
		}
	}
	for _, s := range objs(p["sites"]) {
		for _, pl := range objs(s["plans"]) {
			for _, i := range strs(pl["models"]) {
				if !known(i) {
					r.add("%s site %s: plan %s covers %s, which is not in the catalog", where, asStr(s["key"]), asStr(pl["key"]), i)
				}
			}
		}
		for _, e := range objs(s["endpoints"]) {
			for _, mp := range objs(e["id_mapping"]) {
				ids := []string{asStr(mp["model"])}
				if b, ok := mp["billed_as"].(string); ok {
					ids = append(ids, b)
				}
				for _, i := range ids {
					if !known(i) {
						r.add("%s site %s: endpoint %s maps to %s, which is not in the catalog", where, asStr(s["key"]), asStr(e["base_url"]), i)
					}
				}
			}
		}
	}
	for _, sv := range objs(p["services"]) {
		sw := where + " service " + asStr(sv["key"])
		if !truthy(p["sites"]) {
			r.add("%s: a service though %s serves no API of its own", sw, k)
			continue
		}
		r.checkServing(sw, sv, p)
		accepted := strs(sv["models"])
		for _, x := range objs(sv["sites"]) {
			accepted = append(accepted, strs(x["models"])...)
		}
		for _, i := range accepted {
			if !known(i) {
				r.add("%s: accepts model %s, which is not in the catalog", sw, i)
			}
		}
		sctx := r.pctx[k].clone()
		sctx.params = map[string]obj{}
		for _, x := range append(objs(p["parameters"]), objs(sv["parameters"])...) {
			sctx.params[asStr(x["name"])] = x
			if key, ok := x["key"].(string); ok {
				sctx.params[key] = x
			}
		}
		sctx.doc = sv
		kind := asStr(sv["kind"])
		want := map[string]string{"speech_synthesis": "speech", "transcription": "transcriptions", "embedding": "embeddings"}[kind]
		if dl, ok := sv["dialect"].(string); ok && want != "" && r.kind(dl) != want {
			r.add("%s: a %s service on %s, which is not a %s dialect", sw, kind, dl, want)
		}
		if !has(sv, "dialect") && kind != "voice_creation" {
			r.add("%s: no dialect", sw)
		}
		r.checkMedia(sw, sv, sctx)
		for _, x := range objs(sv["sites"]) {
			r.checkMedia(sw+" site "+asStr(x["site"]), x, sctx)
		}
		var ds []string
		if dl, ok := sv["dialect"].(string); ok {
			ds = []string{dl}
		}
		r.checkKinds(sw, sv, ds)
		r.checkConstraints(sw, sv["constraints"], sctx.clone().set("modes", nil))
		r.checkBooks(sw, sv["prices"], sctx, p)
		r.checkTariffs(sw, sv["prices"], sv)
	}
}

// ---------------------------------------------------------------- source tables

// refs collects every citation {ref, note?} in a document.
func refs(v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["ref"].(string); ok {
			only := true
			for k := range x {
				if k != "ref" && k != "note" {
					only = false
				}
			}
			if only {
				*out = append(*out, ref)
				return
			}
		}
		for _, e := range x {
			refs(e, out)
		}
	case []any:
		for _, e := range x {
			refs(e, out)
		}
	}
}

// checkTable: every key cited is in the table, every entry is cited, no URL is in it twice.
func (r *ruleRun) checkTable(where string, table obj, cited []string) {
	c := set(cited)
	for _, k := range sortedSet(cited) {
		if !has(table, k) {
			r.add("%s: cites unknown source %s", where, k)
		}
	}
	seen := map[string]string{}
	for _, k := range keys(table) {
		if !c[k] {
			r.add("%s: source %s is cited nowhere", where, k)
		}
	}
	for _, k := range keys(table) {
		u := asStr(asObj(table[k])["url"])
		if prev, ok := seen[u]; ok {
			r.add("%s: %s is both %s and %s", where, u, prev, k)
		}
		seen[u] = k
	}
}

func (r *ruleRun) checkSources() {
	for _, pd := range r.provs {
		var table obj
		where := pd.key + "/sources.json"
		if pd.sources != nil {
			table, where = pd.sources.v, pd.sources.name
		}
		var cited []string
		refs(pd.provider.v, &cited)
		for _, f := range pd.models {
			refs(f.v, &cited)
		}
		for _, f := range pd.offers {
			refs(f.v, &cited)
		}
		r.checkTable(where, table, cited)
	}
}

// ---------------------------------------------------------------- constraint targets

// deref follows a node's $ref (or a lone allOf's first $ref) to the node it names, and the schema it is in.
func (c *checker) deref(node obj, here string) (obj, string) {
	for {
		ref, ok := node["$ref"].(string)
		if !ok {
			all := asArr(node["allOf"])
			if len(all) == 0 || has(node, "properties") || !has(asObj(all[0]), "$ref") {
				return node, here
			}
			node = asObj(all[0])
			ref = asStr(node["$ref"])
		}
		file, frag, _ := strings.Cut(ref, "#")
		if file != "" {
			here = strings.TrimSuffix(file, ".schema.json")
		}
		node = c.schemas.docs[here+".schema.json"]
		for _, part := range strings.Split(strings.Trim(frag, "/"), "/") {
			if part != "" {
				node = asObj(node[part])
			}
		}
	}
}

// pathOK reports whether a path runs through the model schema: object fields, then optionally one value of an
// array of names or of objects with a name (tools.client.computer, structured_output.formats.json_schema).
func (c *checker) pathOK(p string) bool {
	if v, ok := c.paths.Load(p); ok {
		return v.(bool)
	}
	ok := c.pathOK1(p)
	c.paths.Store(p, ok)
	return ok
}

func (c *checker) pathOK1(p string) bool {
	if p == "model" || strings.HasPrefix(p, "request_fields.") && len(p) > len("request_fields.") {
		return true
	}
	node, here := c.schemas.docs["model.schema.json"], "model"
	parts := strings.Split(p, ".")
	for i, part := range parts {
		node, here = c.deref(node, here)
		props := asObj(node["properties"])
		if x, ok := props[part]; ok {
			node = asObj(x)
			continue
		}
		ap, hasAP := node["additionalProperties"]
		if asStr(node["type"]) == "object" && (hasAP && ap != false || has(node, "patternProperties")) {
			return i == len(parts)-1
		}
		if asStr(node["type"]) == "array" {
			item, ihere := c.deref(asObj(node["items"]), here)
			ip := asObj(item["properties"])
			if x, ok := ip[part]; ok && !has(ip, "name") {
				node, here = asObj(x), ihere // a field of every member (prices.effective_until)
				continue
			}
		}
		if asStr(node["type"]) == "array" && i == len(parts)-1 {
			item, _ := c.deref(asObj(node["items"]), here)
			if e, ok := item["enum"]; ok {
				return valueIn(asArr(e), part)
			}
			if has(asObj(item["properties"]), "name") {
				return true // a member named part
			}
			return asStr(item["type"]) == "string" && !has(item, "enum")
		}
		return false
	}
	return true
}
