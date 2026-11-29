package catalog

import (
	"encoding/json"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// embeddedTree is the embedded catalog's files, to change one of them: a catalog merged from the embedded
// one and a patch.
func embeddedTree(t *testing.T) fstest.MapFS {
	t.Helper()
	tree := fstest.MapFS{}
	root := os.DirFS("embedded")
	err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		b, err := fs.ReadFile(root, p)
		tree[p] = &fstest.MapFile{Data: b}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// patched is the tree with one file's JSON changed by edit.
func patched(t *testing.T, tree fstest.MapFS, file string, edit func(doc map[string]any)) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	for k, v := range tree {
		out[k] = v
	}
	var doc map[string]any
	if err := json.Unmarshal(tree[file].Data, &doc); err != nil {
		t.Fatal(err)
	}
	edit(doc)
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	out[file] = &fstest.MapFile{Data: b}
	return out
}

// rules calls f on every price rule of a document's books, with its meters.
func rules(doc map[string]any, f func(r map[string]any)) {
	books, _ := doc["prices"].([]any)
	for _, b := range books {
		rs, _ := b.(map[string]any)["rules"].([]any)
		for _, r := range rs {
			f(r.(map[string]any))
		}
	}
}

// dropRules removes the rules keep refuses from a document's books.
func dropRules(doc map[string]any, keep func(r map[string]any) bool) {
	books, _ := doc["prices"].([]any)
	for _, b := range books {
		bm := b.(map[string]any)
		rs, _ := bm["rules"].([]any)
		var out []any
		for _, r := range rs {
			if keep(r.(map[string]any)) {
				out = append(out, r)
			}
		}
		bm["rules"] = out
	}
}

// loads reads a tree both ways the catalog is read: as a tree (Load) and as its bundle (LoadBundle).
func loads(t *testing.T, tree fs.FS) []error {
	t.Helper()
	_, err := Load(tree)
	b, _, berr := Bundle(tree)
	if berr == nil {
		_, berr = LoadBundle(b)
	}
	return []error{err, berr}
}

const haiku = "anthropic/models/claude-haiku-4-5-20251001.json"

// A model with several cache lifetimes whose books price its writes by a plain cache_write, or price some
// lifetimes' writes and not the others', is refused, by Load and LoadBundle alike, in a catalog merged from
// the embedded one and a patch; its writes priced lifetime by lifetime, or by one rule naming every
// lifetime's meter (a source's one price for every lifetime), it is read.
func TestCacheWritesOfSeveralLifetimes(t *testing.T) {
	tree := embeddedTree(t)
	for _, err := range loads(t, tree) {
		if err != nil {
			t.Fatalf("the embedded catalog: %v", err)
		}
	}
	refused := map[string]fstest.MapFS{
		// the 5m price as the price of every write: what a consumer would bill a 1h write at
		"plain": patched(t, tree, haiku, func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool { return r["meter"] != "cache_write_1h" })
			rules(doc, func(r map[string]any) {
				if r["meter"] == "cache_write_5m" {
					r["meter"] = "cache_write"
				}
			})
		}),
		"one lifetime of two": patched(t, tree, haiku, func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool { return r["meter"] != "cache_write_1h" })
		}),
		"a plain price beside the lifetimes'": patched(t, tree, haiku, func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool { return r["meter"] != "cache_write_1h" })
			rules(doc, func(r map[string]any) {
				if r["meter"] == "cache_write_5m" && r["when"] == nil {
					r["meter"] = []any{"cache_write_5m", "cache_write"}
				}
			})
		}),
		// lifetimes a dialect's view lists, the file's own listing none
		"a dialect's lifetimes": patched(t, tree, haiku, func(doc map[string]any) {
			cache := doc["cache"].(map[string]any)
			lifetimes := cache["lifetimes"]
			delete(cache, "lifetimes")
			apis := doc["apis"].([]any)
			apis[0].(map[string]any)["cache"] = map[string]any{"lifetimes": lifetimes}
			dropRules(doc, func(r map[string]any) bool { return r["meter"] != "cache_write_1h" })
		}),
	}
	for name, tr := range refused {
		for i, err := range loads(t, tr) {
			if err == nil || !strings.Contains(err.Error(), "claude-haiku-4-5-20251001") {
				t.Errorf("%s (%s): %v", name, []string{"Load", "LoadBundle"}[i], err)
			}
		}
	}
	read := map[string]fstest.MapFS{
		// one price for every lifetime, as a source that says so is written
		"one rule for every lifetime": patched(t, tree, haiku, func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool { return r["meter"] != "cache_write_1h" })
			rules(doc, func(r map[string]any) {
				if r["meter"] == "cache_write_5m" {
					r["meter"] = []any{"cache_write_5m", "cache_write_1h"}
				}
			})
		}),
		// a book that bills no writes says nothing of their lifetimes
		"no writes billed": patched(t, tree, haiku, func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool {
				m, _ := r["meter"].(string)
				return !strings.HasPrefix(m, "cache_write")
			})
		}),
	}
	for name, tr := range read {
		for i, err := range loads(t, tr) {
			if err != nil {
				t.Errorf("%s (%s): %v", name, []string{"Load", "LoadBundle"}[i], err)
			}
		}
	}
}

// An offer is checked on its own facts: a platform's offer with several lifetimes and a plain cache_write
// is refused.
func TestCacheWritesOfAnOffer(t *testing.T) {
	const offer = "amazon/offers/anthropic/anthropic.claude-haiku-4-5.json"
	tree := patched(t, embeddedTree(t), offer, func(doc map[string]any) {
		doc["prices"] = []any{map[string]any{"currency": "USD", "rules": []any{
			map[string]any{"meter": "text_in", "price": "1", "per": 1000000},
			map[string]any{"meter": "cache_write", "price": "1.25", "per": 1000000}}}}
	})
	for i, err := range loads(t, tree) {
		if err == nil || !strings.Contains(err.Error(), "anthropic.claude-haiku-4-5") {
			t.Errorf("%s: %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
}

// isMeter reports whether a rule's meter is one of these.
func isMeter(r map[string]any, ms ...string) bool {
	m, _ := r["meter"].(string)
	return slices.Contains(ms, m)
}

// The review's cases. The check follows Price: the books a view is billed by at its site, the provider's
// meter by meter, every case a write is billed in.
func TestCacheWritesAsPriced(t *testing.T) {
	tree := embeddedTree(t)
	onSite := func(doc map[string]any) {
		doc["sites"] = []any{map[string]any{"site": "api"}}
		for _, b := range doc["prices"].([]any) {
			b.(map[string]any)["site"] = "api"
		}
	}
	plain5m := func(doc map[string]any) {
		dropRules(doc, func(r map[string]any) bool { return !isMeter(r, "cache_write_1h") })
		rules(doc, func(r map[string]any) {
			if isMeter(r, "cache_write_5m") {
				r["meter"] = "cache_write"
			}
		})
	}
	noWrites := func(doc map[string]any) {
		dropRules(doc, func(r map[string]any) bool { return !isMeter(r, "cache_write_5m", "cache_write_1h", "cache_write") })
	}
	withProvider := func(tr fstest.MapFS, rule map[string]any) fstest.MapFS {
		return patched(t, tr, "anthropic/provider.json", func(doc map[string]any) {
			b := doc["prices"].([]any)[0].(map[string]any)
			b["rules"] = append(b["rules"].([]any), rule)
		})
	}
	refused := map[string]fstest.MapFS{
		// 1: the file's lifetimes at a listed site, billed by that site's books
		"the file's lifetimes at a listed site": patched(t, tree, haiku, func(doc map[string]any) { onSite(doc); plain5m(doc) }),
		"a dialect's lifetimes at a listed site": patched(t, tree, haiku, func(doc map[string]any) {
			onSite(doc)
			plain5m(doc)
			cache := doc["cache"].(map[string]any)
			doc["apis"].([]any)[0].(map[string]any)["cache"] = map[string]any{"lifetimes": cache["lifetimes"]}
			delete(cache, "lifetimes")
		}),
		// 2: the provider's books bill a meter the model's do not, whatever else the model's bill in USD
		"the provider's plain cache_write": withProvider(patched(t, tree, haiku, noWrites),
			map[string]any{"meter": "cache_write", "price": "9", "per": 1000000}),
		"the provider's one lifetime": withProvider(patched(t, tree, haiku, noWrites),
			map[string]any{"meter": "cache_write_5m", "price": "9", "per": 1000000}),
		// 3: a plain cache_write beside every lifetime's
		"a plain price beside a whole set": patched(t, tree, haiku, func(doc map[string]any) {
			b := doc["prices"].([]any)[0].(map[string]any)
			b["rules"] = append(b["rules"].([]any), map[string]any{"meter": "cache_write", "price": "1.25", "per": 1000000})
		}),
		// 4: a case one lifetime is billed in and another is not
		"no standard 1h price": patched(t, tree, haiku, func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool { return !isMeter(r, "cache_write_1h") || r["when"] != nil })
		}),
		"a 1h price that has ended": patched(t, tree, haiku, func(doc map[string]any) {
			rules(doc, func(r map[string]any) {
				if isMeter(r, "cache_write_1h") && r["when"] == nil {
					r["effective_until"] = "2020-01-01"
				}
			})
		}),
	}
	for name, tr := range refused {
		for i, err := range loads(t, tr) {
			if err == nil || !strings.Contains(err.Error(), "claude-haiku-4-5-20251001") {
				t.Errorf("%s (%s): %v", name, []string{"Load", "LoadBundle"}[i], err)
			}
		}
	}
	// 5: lifetimes billed by two books, as Price takes each meter from the first book that bills it: the
	// file's 5m and 1h, and at site api, whose listing chooses 5m and 30m, the api book's 30m
	split := patched(t, tree, haiku, func(doc map[string]any) {
		doc["prices"] = []any{
			map[string]any{"site": "api", "currency": "USD", "rules": []any{
				map[string]any{"meter": "cache_write_30m", "price": "1.5", "per": 1000000}}},
			map[string]any{"currency": "USD", "rules": []any{
				map[string]any{"meter": "text_in", "price": "1", "per": 1000000},
				map[string]any{"meter": "cache_write_5m", "price": "1.25", "per": 1000000},
				map[string]any{"meter": "cache_write_1h", "price": "2", "per": 1000000}}},
		}
		doc["sites"] = []any{map[string]any{"site": "api", "cache": map[string]any{"lifetimes": []any{
			map[string]any{"name": "5m", "ttl": "PT5M", "default": true}, map[string]any{"name": "30m", "ttl": "PT30M"}}}}}
	})
	for i, err := range loads(t, split) {
		if err != nil {
			t.Errorf("lifetimes billed by two books (%s): %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
}

// A rule stating a meter unpriced resolves as Price resolves any rule: the book that has it bills the
// meter, the quote's tier is Unpriced, and the provider's book is not read for it. The check counts such a
// lifetime as covered.
func TestUnpricedLifetime(t *testing.T) {
	unpriced1h := func(doc map[string]any) {
		rules(doc, func(r map[string]any) {
			if isMeter(r, "cache_write_1h") && r["when"] == nil {
				delete(r, "price")
				r["unpriced"] = true
			}
		})
	}
	tree := patched(t, patched(t, embeddedTree(t), haiku, unpriced1h), "anthropic/provider.json", func(doc map[string]any) {
		b := doc["prices"].([]any)[0].(map[string]any)
		b["rules"] = append(b["rules"].([]any), map[string]any{"meter": "cache_write_1h", "price": "9", "per": 1000000})
	})
	for i, err := range loads(t, tree) {
		if err != nil {
			t.Fatalf("an unpriced lifetime (%s): %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
	c, err := Load(tree)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := c.Model("claude-haiku-4-5-20251001")
	q, err := m.Price("cache_write_1h", Attrs{})
	if err != nil || len(q) != 1 || q[0].Currency != "USD" || len(q[0].Tiers) != 1 || !q[0].Tiers[0].Unpriced || q[0].Tiers[0].Price != nil {
		t.Errorf("an unpriced 1h write: %+v, %v", q, err)
	}
	// a 5m write is priced as before
	if q, err := m.Price("cache_write_5m", Attrs{}); err != nil || len(q) != 1 || q[0].Tiers[0].Unpriced || q[0].Tiers[0].Price.RatString() != "5/4" {
		t.Errorf("a 5m write: %+v, %v", q, err)
	}
}

// The second review's cases. Where a lifetime is billed is read by meaning, as Price reads it: the order
// of an in list and how conditions are split do not matter; a price change or a surcharge of one lifetime
// is covered by the other lifetimes' rules that apply there; a quantity tier of one lifetime is covered by
// another's price that applies at every quantity. A service's sites are checked as a model's.
func TestCacheWritesByMeaning(t *testing.T) {
	tree := embeddedTree(t)
	writes := func(rs ...map[string]any) func(doc map[string]any) {
		return func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool { return !isMeter(r, "cache_write_5m", "cache_write_1h") })
			b := doc["prices"].([]any)[0].(map[string]any)
			for _, r := range rs {
				b["rules"] = append(b["rules"].([]any), r)
			}
		}
	}
	region := func(op string, v any) []any {
		c := map[string]any{"attr": "region", "op": op}
		if s, ok := v.(string); ok {
			c["string"] = s
		} else {
			c["strings"] = v
		}
		return []any{c}
	}
	rule := func(meter, price string, when []any) map[string]any {
		r := map[string]any{"meter": meter, "price": price, "per": 1000000}
		if when != nil {
			r["when"] = when
		}
		return r
	}
	read := map[string]fstest.MapFS{
		"in lists in another order": patched(t, tree, haiku, writes(
			rule("cache_write_5m", "1.25", region("in", []any{"a", "b"})),
			rule("cache_write_1h", "2", region("in", []any{"b", "a"})))),
		"one in list against two is": patched(t, tree, haiku, writes(
			rule("cache_write_5m", "1.25", region("in", []any{"a", "b"})),
			rule("cache_write_1h", "2", region("is", "a")),
			rule("cache_write_1h", "2", region("is", "b")))),
		"a 5m price that changes": patched(t, tree, haiku, func(doc map[string]any) {
			rules(doc, func(r map[string]any) {
				if isMeter(r, "cache_write_5m") && r["when"] == nil {
					r["effective_until"] = "2026-05-31"
				}
			})
			b := doc["prices"].([]any)[0].(map[string]any)
			b["rules"] = append(b["rules"].([]any), map[string]any{"meter": "cache_write_5m", "price": "1.30", "per": 1000000,
				"effective_from": "2026-06-01"})
		}),
		"a 5m surcharge in one region": patched(t, tree, haiku, func(doc map[string]any) {
			b := doc["prices"].([]any)[0].(map[string]any)
			b["rules"] = append(b["rules"].([]any), rule("cache_write_5m", "1.50", region("is", "x")))
		}),
		// deliberate: 1h has one price at every quantity, which applies above 200k as below
		"a 5m tier above 200k": patched(t, tree, haiku, func(doc map[string]any) {
			b := doc["prices"].([]any)[0].(map[string]any)
			b["rules"] = append(b["rules"].([]any), map[string]any{"meter": "cache_write_5m", "price": "2.5", "per": 1000000,
				"above": 200000})
		}),
	}
	for name, tr := range read {
		for i, err := range loads(t, tr) {
			if err != nil {
				t.Errorf("%s (%s): %v", name, []string{"Load", "LoadBundle"}[i], err)
			}
		}
	}
	refused := map[string]fstest.MapFS{
		// an in list's value the other lifetime lacks
		"a value of an in list": patched(t, tree, haiku, writes(
			rule("cache_write_5m", "1.25", region("in", []any{"a", "b"})),
			rule("cache_write_1h", "2", region("is", "a")))),
		// a 1h price that ends while 5m goes on
		"a 1h price that ends": patched(t, tree, haiku, func(doc map[string]any) {
			rules(doc, func(r map[string]any) {
				if isMeter(r, "cache_write_1h") && r["when"] == nil {
					r["effective_until"] = "2026-05-31"
				}
			})
		}),
	}
	for name, tr := range refused {
		for i, err := range loads(t, tr) {
			if err == nil || !strings.Contains(err.Error(), "claude-haiku-4-5-20251001") {
				t.Errorf("%s (%s): %v", name, []string{"Load", "LoadBundle"}[i], err)
			}
		}
	}
	// a service whose site listing chooses among lifetimes, billed by a plain cache_write
	service := patched(t, tree, "openai/provider.json", func(doc map[string]any) {
		doc["services"] = append(doc["services"].([]any), map[string]any{
			"key": "cached", "kind": "voice_creation", "display_name": "Cached",
			"sites": []any{map[string]any{"site": "api", "cache": map[string]any{"lifetimes": []any{
				map[string]any{"name": "5m", "ttl": "PT5M", "default": true}, map[string]any{"name": "1h", "ttl": "PT1H"}}}}},
			"prices": []any{map[string]any{"currency": "USD", "rules": []any{
				map[string]any{"meter": "cache_write", "price": "1", "per": 1000000}}}},
		})
	})
	for i, err := range loads(t, service) {
		if err == nil || !strings.Contains(err.Error(), "openai service cached") {
			t.Errorf("a service (%s): %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
}

// The third review's cases: the probes stand for every request, cell by cell of the partition the write
// rules' conditions make (not_in lists, number ranges, sets, time-of-week windows), and each probe takes
// the view's parameter defaults as Price does.
func TestCacheWritesEveryRequest(t *testing.T) {
	tree := embeddedTree(t)
	writes := func(rs ...map[string]any) func(doc map[string]any) {
		return func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool { return !isMeter(r, "cache_write_5m", "cache_write_1h") })
			b := doc["prices"].([]any)[0].(map[string]any)
			for _, r := range rs {
				b["rules"] = append(b["rules"].([]any), r)
			}
		}
	}
	rule := func(meter string, when ...map[string]any) map[string]any {
		r := map[string]any{"meter": meter, "price": "1", "per": 1000000}
		if len(when) > 0 {
			var w []any
			for _, c := range when {
				w = append(w, c)
			}
			r["when"] = w
		}
		return r
	}
	cond := func(attr, op string, v any) map[string]any {
		c := map[string]any{"attr": attr, "op": op}
		switch x := v.(type) {
		case string:
			c["string"] = x
		case []any:
			c["strings"] = x
		case float64:
			c["number"] = x
		}
		return c
	}
	night := map[string]any{"attr": "time", "op": "within", "time": map[string]any{"time_zone": "UTC",
		"windows": []any{map[string]any{"weekdays": []any{1, 2, 3, 4, 5, 6, 7}, "hours": []any{"00:00-06:00"}}}}}
	refused := map[string]fstest.MapFS{
		"not_in lists that differ": patched(t, tree, haiku, writes(
			rule("cache_write_5m", cond("region", "not_in", []any{"x"})),
			rule("cache_write_1h", cond("region", "not_in", []any{"x", "y"})))),
		"is_not conditions that differ": patched(t, tree, haiku, writes(
			rule("cache_write_5m", cond("region", "is_not", "x")),
			rule("cache_write_1h", cond("region", "is_not", "x"), cond("region", "is_not", "y")))),
		"a range with a gap": patched(t, tree, haiku, writes(
			rule("cache_write_5m", cond("input_tokens", ">=", 100.0), cond("input_tokens", "<", 300.0)),
			rule("cache_write_1h", cond("input_tokens", ">=", 150.0), cond("input_tokens", "<", 300.0)))),
		"a gap below one": patched(t, tree, haiku, writes(
			rule("cache_write_5m", cond("input_tokens", ">", 100.0)),
			rule("cache_write_1h", cond("input_tokens", ">", 100.0), cond("input_tokens", ">=", 101.0)))),
		"a set that lacks a value": patched(t, tree, haiku, writes(
			rule("cache_write_5m", cond("tool_types", "has", "a")),
			rule("cache_write_1h", cond("tool_types", "has", "a"), cond("tool_types", "lacks", "b")))),
		"a time-of-week window": patched(t, tree, haiku, writes(
			rule("cache_write_5m"),
			rule("cache_write_1h", night))),
	}
	for name, tr := range refused {
		for i, err := range loads(t, tr) {
			if err == nil || !strings.Contains(err.Error(), "claude-haiku-4-5-20251001") {
				t.Errorf("%s (%s): %v", name, []string{"Load", "LoadBundle"}[i], err)
			}
		}
	}
	// a parameter's default: 1h is billed slow and fast, and a request that names no speed is slow
	defaults := patched(t, tree, haiku, func(doc map[string]any) {
		doc["parameters"] = append(anys(doc["parameters"]), map[string]any{"name": "speed", "values": []any{"slow", "fast"}, "default": "slow"})
		writes(rule("cache_write_5m"),
			rule("cache_write_1h", cond("parameters.speed", "is", "slow")),
			rule("cache_write_1h", cond("parameters.speed", "is", "fast")))(doc)
	})
	for i, err := range loads(t, defaults) {
		if err != nil {
			t.Errorf("a parameter's default (%s): %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
}

func anys(v any) []any { x, _ := v.([]any); return x }

// The partition the embedded catalog reaches stays far under the bound.
func TestCacheWriteProbes(t *testing.T) {
	if _, err := Load(os.DirFS("embedded")); err != nil {
		t.Fatal(err)
	}
	t.Logf("the largest number of probes at one site in one currency: %d (bound %d)", maxProbes.n.Load(), probeLimit)
}

// The fourth review's cases: every subset of a set's named values is a case, however many; a view's own
// dialect is the only one its requests are on; an excepted calendar day before the first window edge is
// tried too.
func TestCacheWritesWholePartition(t *testing.T) {
	tree := embeddedTree(t)
	writes := func(rs ...map[string]any) func(doc map[string]any) {
		return func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool { return !isMeter(r, "cache_write_5m", "cache_write_1h") })
			b := doc["prices"].([]any)[0].(map[string]any)
			for _, r := range rs {
				b["rules"] = append(b["rules"].([]any), r)
			}
		}
	}
	rule := func(meter string, when ...map[string]any) map[string]any {
		r := map[string]any{"meter": meter, "price": "1", "per": 1000000}
		if len(when) > 0 {
			w := make([]any, 0, len(when))
			for _, c := range when {
				w = append(w, c)
			}
			r["when"] = w
		}
		return r
	}
	set := func(op, v string) map[string]any {
		return map[string]any{"attr": "tool_types", "op": op, "string": v}
	}
	manyValues := patched(t, tree, haiku, writes(
		rule("cache_write_5m", set("has", "a")),
		rule("cache_write_5m", set("has", "a"), set("lacks", "e"), set("lacks", "f"), set("lacks", "g")),
		rule("cache_write_1h", set("has", "a"), set("lacks", "b")),
		rule("cache_write_1h", set("has", "a"), set("has", "c")),
		rule("cache_write_1h", set("has", "a"), set("has", "d"), set("lacks", "c"))))
	night := map[string]any{"attr": "time", "op": "within", "time": map[string]any{"time_zone": "UTC",
		"windows":          []any{map[string]any{"weekdays": []any{1, 2, 3, 4, 5, 6, 7}, "hours": []any{"00:00-24:00"}}},
		"except_calendars": []any{"hol"}}}
	holiday := patched(t, patched(t, tree, haiku, func(doc map[string]any) {
		r5 := rule("cache_write_5m")
		r5["effective_until"] = "2026-05-31"
		r5b := rule("cache_write_5m")
		r5b["effective_from"] = "2026-06-01"
		writes(r5, r5b, rule("cache_write_1h", night))(doc)
	}), "anthropic/provider.json", func(doc map[string]any) {
		doc["calendars"] = append(anys(doc["calendars"]), map[string]any{"key": "hol", "name": "Holidays", "dates": []any{"2026-01-01"}})
	})
	for name, tr := range map[string]fstest.MapFS{"seven set values": manyValues, "a calendar day before the first edge": holiday} {
		for i, err := range loads(t, tr) {
			if err == nil || !strings.Contains(err.Error(), "claude-haiku-4-5-20251001") {
				t.Errorf("%s (%s): %v", name, []string{"Load", "LoadBundle"}[i], err)
			}
		}
	}
	// Chat Completions offers 5m alone: its requests choose no 1h, so 1h need not be billed there
	ownDialect := patched(t, tree, haiku, func(doc map[string]any) {
		doc["apis"].([]any)[0].(map[string]any)["cache"] = map[string]any{"lifetimes": []any{
			map[string]any{"name": "5m", "ttl": "PT5M", "default": true}}}
		writes(rule("cache_write_5m", map[string]any{"attr": "dialect", "op": "in", "strings": []any{"anthropic.messages", "openai.chat_completions"}}),
			rule("cache_write_1h", map[string]any{"attr": "dialect", "op": "is", "string": "anthropic.messages"}))(doc)
	})
	for i, err := range loads(t, ownDialect) {
		if err != nil {
			t.Errorf("a dialect with one lifetime (%s): %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
}

// The fifth review's cases: a site only a condition names is probed; a region a listing of a site names is
// that listing's, not the rest of the site's.
func TestCacheWritesSites(t *testing.T) {
	tree := embeddedTree(t)
	writes := func(rs ...map[string]any) func(doc map[string]any) {
		return func(doc map[string]any) {
			dropRules(doc, func(r map[string]any) bool { return !isMeter(r, "cache_write_5m", "cache_write_1h") })
			b := doc["prices"].([]any)[0].(map[string]any)
			for _, r := range rs {
				b["rules"] = append(b["rules"].([]any), r)
			}
		}
	}
	rule := func(meter, attr, op, v string) map[string]any {
		return map[string]any{"meter": meter, "price": "1", "per": 1000000,
			"when": []any{map[string]any{"attr": attr, "op": op, "string": v}}}
	}
	// 5m billed at site api by a book of no site; 1h nowhere
	siteOnly := patched(t, tree, haiku, writes(rule("cache_write_5m", "site", "is", "api")))
	for i, err := range loads(t, siteOnly) {
		if err == nil || !strings.Contains(err.Error(), "claude-haiku-4-5-20251001 at api") {
			t.Errorf("a site a condition names (%s): %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
	// at api, region r1 is the listing's, which offers 5m alone; the rest of api bills both
	listedRegion := patched(t, tree, haiku, func(doc map[string]any) {
		writes(rule("cache_write_5m", "region", "is_not", "r1"), rule("cache_write_5m", "region", "is", "r1"),
			rule("cache_write_1h", "region", "is_not", "r1"))(doc)
		for _, b := range doc["prices"].([]any) {
			b.(map[string]any)["site"] = "api"
		}
		doc["sites"] = []any{map[string]any{"site": "api", "regions": []any{"r1"}, "cache": map[string]any{"lifetimes": []any{
			map[string]any{"name": "5m", "ttl": "PT5M", "default": true}}}}}
	})
	for i, err := range loads(t, listedRegion) {
		if err != nil {
			t.Errorf("a listing's region (%s): %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
}

// The sixth review's cases: each request is checked against the view that serves it, a listing matching
// only where all its parts do; a site that does not serve the model is not asked.
func TestCacheWritesServingView(t *testing.T) {
	tree := embeddedTree(t)
	rule := func(meter, op, v string) map[string]any {
		return map[string]any{"meter": meter, "price": "1", "per": 1000000,
			"when": []any{map[string]any{"attr": "region", "op": op, "string": v}}}
	}
	fiveOnly := map[string]any{"lifetimes": []any{map[string]any{"name": "5m", "ttl": "PT5M", "default": true}}}
	// region r1 in scope s2 is not the listing's (it holds r1 in s1 only): the file's view serves it
	partial := patched(t, tree, haiku, func(doc map[string]any) {
		dropRules(doc, func(r map[string]any) bool { return !isMeter(r, "cache_write_5m", "cache_write_1h") })
		b := doc["prices"].([]any)[0].(map[string]any)
		b["rules"] = append(b["rules"].([]any), rule("cache_write_5m", "is_not", "r1"), rule("cache_write_5m", "is", "r1"),
			rule("cache_write_1h", "is_not", "r1"))
		for _, b := range doc["prices"].([]any) {
			b.(map[string]any)["site"] = "api"
		}
		doc["sites"] = []any{map[string]any{"site": "api", "regions": []any{"r1"}, "scopes": []any{"s1"}, "cache": fiveOnly}}
	})
	for i, err := range loads(t, partial) {
		if err == nil || !strings.Contains(err.Error(), "claude-haiku-4-5-20251001 at api") {
			t.Errorf("a listing matched in part (%s): %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
	// a book of haiku's for site cn, which does not serve it (it lists api alone)
	elsewhere := patched(t, tree, haiku, func(doc map[string]any) {
		doc["sites"] = []any{map[string]any{"site": "api"}}
		doc["prices"] = append(doc["prices"].([]any), map[string]any{"site": "cn", "currency": "USD", "rules": []any{
			map[string]any{"meter": "cache_write", "price": "1", "per": 1000000}}})
	})
	for i, err := range loads(t, elsewhere) {
		if err != nil {
			t.Errorf("a site that does not serve the model (%s): %v", []string{"Load", "LoadBundle"}[i], err)
		}
	}
}
