package pricing

import (
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/neutral"
)

// The formula identity of DefaultProfile, pinned: a change of the canonical cases (formula.json) or of
// DefaultProfile changes it, and must update this constant on purpose.
const defaultFormula = "f-77b0f988fc36"

func TestFormula(t *testing.T) {
	if got := DefaultProfile().Formula(); got != defaultFormula {
		t.Errorf("DefaultProfile().Formula() = %s, pinned %s: update the constant only for a deliberate change of semantics", got, defaultFormula)
	}
	b, err := os.ReadFile("testdata/borrowing.json")
	if err != nil {
		t.Fatal(err)
	}
	var f vectorFile
	if err := json.Unmarshal(b, &f); err != nil || f.Profile == nil {
		t.Fatal(err)
	}
	contract := *f.Profile
	seen := map[string]string{}
	for name, p := range map[string]Profile{
		"default":     DefaultProfile(),
		"zero":        {},
		"contract":    contract,
		"no split":    {Borrow: contract.Borrow},
		"other order": {SplitAsMeter: true, Borrow: map[string][]string{"cache_write": {"text_in", "cache_write_5m"}}},
		"in order":    {SplitAsMeter: true, Borrow: map[string][]string{"cache_write": {"cache_write_5m", "text_in"}}},
	} {
		id := p.Formula()
		if !strings.HasPrefix(id, "f-") || len(id) != 14 {
			t.Errorf("%s: formula %q", name, id)
		}
		if other, ok := seen[id]; ok {
			t.Errorf("%s and %s share formula %s", name, other, id)
		}
		seen[id] = name
	}

	book := catalog.PriceBook{Currency: "USD", Rules: []catalog.PriceRule{{Meter: catalog.Meters{"text_in"}, Price: "3", Per: "1000000"}}}
	qs := []Quantity{{Meter: "cache_write", Quantity: big.NewRat(1000, 1)}}
	a, err := Assess(Books(book), qs, catalog.Attrs{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Formula != defaultFormula {
		t.Errorf("Assess without a profile: formula %s", a.Formula)
	}
	p := Profile{Borrow: map[string][]string{"cache_write": {"text_in"}}}
	opt := WithProfile(p)
	p.Borrow["cache_write"][0] = "text_out" // the option holds a copy
	a, err = Assess(Books(book), qs, catalog.Attrs{}, opt)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Profile{Borrow: map[string][]string{"cache_write": {"text_in"}}}).Formula(); a.Formula != want || !a.AllPriced() {
		t.Errorf("WithProfile: formula %s, want %s; missing %v", a.Formula, want, a.Missing)
	}
}

func TestPriceVersion(t *testing.T) {
	book := func(price string) catalog.PriceBook {
		return catalog.PriceBook{Currency: "USD", Rules: []catalog.PriceRule{{Meter: catalog.Meters{"text_in"}, Price: price, Per: "1000000"}}}
	}
	qs := []Quantity{{Meter: "text_in", Quantity: big.NewRat(1000, 1)}}
	version := func(src Source, opts ...Option) string {
		t.Helper()
		a, err := Assess(src, qs, catalog.Attrs{}, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return a.PriceVersion
	}
	v3, v4 := version(Books(book("3"))), version(Books(book("4")))
	if !strings.HasPrefix(v3, "p-") || v3 == v4 || version(Books(book("3"))) != v3 {
		t.Errorf("Books versions %q %q: want stable, and different for different prices", v3, v4)
	}
	if got := version(Layered(Books(book("4")), Books(book("3")))); got != v4+"+"+v3 {
		t.Errorf("Layered version %q", got)
	}
	raw := &catalog.Model{Prices: []catalog.PriceBook{book("3")}}
	if got := version(raw); got != "" {
		t.Errorf("an unprepared model tells no version, got %q", got)
	}
	if got := version(Layered(Books(book("4")), raw)); got != "" {
		t.Errorf("Layered over an unversioned source: %q", got)
	}
	if got := version(Prepare(raw)); got != v3 {
		t.Errorf("Prepare of the same books: %q, want %q", got, v3)
	}
	if got := version(raw, WithPriceVersion("contract-7")); got != "contract-7" {
		t.Errorf("WithPriceVersion: %q", got)
	}
	m := model(t, "claude-opus-5-5")
	if got := version(Prepare(m)); !strings.HasPrefix(got, "p-") {
		t.Errorf("Prepare of a catalog model: %q", got)
	}
}

// AllPriced and the usage status are apart: every quantity of partial usage can be priced.
func TestUsageStatus(t *testing.T) {
	m := model(t, "claude-opus-5-5")
	u := neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 1000, OutputTokens: 10}
	a, err := AssessUsage(Prepare(m), u, m, attrs(), WithUsageStatus(neutral.UsagePartial))
	if err != nil {
		t.Fatal(err)
	}
	if !a.AllPriced() || a.UsageStatus != neutral.UsagePartial {
		t.Errorf("AllPriced %v, usage status %q", a.AllPriced(), a.UsageStatus)
	}
	if a, err = AssessUsage(Prepare(m), u, m, attrs()); err != nil || a.UsageStatus != "" {
		t.Errorf("no status stated: %q %v", a.UsageStatus, err)
	}
}

// snapshotData is a model and its provider whose prices read every kind of price data: rules with
// conditions, an adjustment in a named time window that excludes a calendar's days, a table keyed by a
// parameter the model defaults, a provider book conditioned on a parameter the provider defaults, and a site
// whose endpoint may bill from a plan.
func snapshotData(t *testing.T) *catalog.Model {
	t.Helper()
	var p catalog.Provider
	if err := json.Unmarshal([]byte(`{"key": "acme", "display_name": "Acme", "url": "https://example.com",
  "sites": [{"key": "intl", "endpoints": [{"key": "api", "base_url": "https://api.example.com", "dialects": ["openai"]}],
    "plans": [{"key": "pro", "endpoints": ["api"]}]}],
  "parameters": [{"name": "tier", "values": ["standard", "premium"], "default": "standard"}],
  "time_windows": {"peak": {"time_zone": "UTC", "windows": [{"weekdays": [1, 2, 3, 4, 5], "hours": ["09:00-17:00"]}],
    "except_calendars": ["holidays"]}},
  "calendars": [{"key": "holidays", "name": "Holidays", "dates": ["2026-12-25"]}],
  "prices": [{"currency": "USD", "rules": [{"meter": "text_out", "price": "10", "per": 1000000},
    {"meter": "text_out", "price": "20", "per": 1000000, "when": [{"attr": "parameters.tier", "op": "is", "string": "premium"}]}]}]}`), &p); err != nil {
		t.Fatal(err)
	}
	m := &catalog.Model{Provider: &p}
	if err := json.Unmarshal([]byte(`[{"currency": "USD",
  "rules": [{"meter": "text_in", "price": "3", "per": 1000000},
    {"meter": "text_in", "price": "6", "per": 1000000, "when": [{"attr": "input_tokens", "op": ">", "number": 200000}]}],
  "adjustments": [{"factor": "2", "meters": ["text_in"], "when": [{"attr": "time", "op": "within", "window": "peak"}]}],
  "tables": [{"keys": ["parameters.quality"], "columns": [{"meter": "images_out", "per": 1}],
    "rows": [{"parameters.quality": "standard", "cells": ["0.04"]}, {"parameters.quality": "hd", "cells": ["0.08"]}]}]}]`), &m.Prices); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`[{"name": "quality", "values": ["standard", "hd"], "default": "standard"}]`), &m.Parameters); err != nil {
		t.Fatal(err)
	}
	return m
}

// A prepared source is a snapshot: changing the caller's model, provider or books afterwards, however deep,
// changes neither what it prices nor its version; the changed data, prepared again, has another version.
func TestSnapshot(t *testing.T) {
	peak, off := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC), time.Date(2026, 11, 18, 22, 0, 0, 0, time.UTC)
	probe := func(when time.Time, tokens int64, kv ...string) catalog.Attrs {
		a := catalog.Attrs{Strings: map[string]string{"site": "intl", "endpoint": "api"},
			Numbers: map[string]*big.Rat{"input_tokens": big.NewRat(tokens, 1)}, Time: when}
		for i := 0; i < len(kv); i += 2 {
			a.Strings[kv[i]] = kv[i+1]
		}
		return a
	}
	probes := []struct {
		meter string
		a     catalog.Attrs
	}{
		{"text_in", probe(peak, 1000)}, {"text_in", probe(off, 1000)}, {"text_in", probe(off, 300000)},
		{"images_out", probe(off, 0)}, {"images_out", probe(off, 0, "parameters.quality", "hd")}, {"text_out", probe(off, 0)},
	}
	render := func(src Source) string {
		var b strings.Builder
		for _, p := range probes {
			qs, err := src.Price(p.meter, p.a)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range qs {
				fmt.Fprintf(&b, "%s %v %v; ", p.meter, q.Plans, q.Tiers)
			}
			b.WriteString("\n")
		}
		return b.String()
	}
	for _, c := range []struct {
		name   string
		change func(m *catalog.Model)
		of     string // what changes: the model's books (every source reads them), its parameters, its provider
	}{
		{"rule price", func(m *catalog.Model) { m.Prices[0].Rules[0].Price = "4" }, "books"},
		{"condition number", func(m *catalog.Model) { *m.Prices[0].Rules[1].When[0].Number = "500" }, "books"},
		{"adjustment factor", func(m *catalog.Model) { m.Prices[0].Adjustments[0].Factor = "3" }, "books"},
		{"table cell", func(m *catalog.Model) { m.Prices[0].Tables[0].Rows[0].Cells[0].Price = "0.05" }, "books"},
		{"table row key", func(m *catalog.Model) { m.Prices[0].Tables[0].Rows[1].Keys["parameters.quality"][0].String = "uhd" }, "books"},
		{"model parameter default", func(m *catalog.Model) { m.Parameters[0].Default = "hd" }, "parameters"},
		{"provider book", func(m *catalog.Model) { m.Provider.Prices[0].Rules[0].Price = "12" }, "provider"},
		{"provider parameter default", func(m *catalog.Model) { m.Provider.Parameters[0].Default = "premium" }, "provider"},
		{"time window", func(m *catalog.Model) { m.Provider.TimeWindows["peak"].Windows[0].Hours[0] = "09:00-23:00" }, "provider"},
		{"calendar", func(m *catalog.Model) { m.Provider.Calendars[0].Dates[0] = "2026-11-18" }, "provider"},
		{"site endpoint", func(m *catalog.Model) { m.Provider.Sites[0].Endpoints[0].Bills = "plan" }, "provider"},
	} {
		m := snapshotData(t)
		srcs := map[string]func() Source{
			"Prepare":       func() Source { return Prepare(m) },
			"ProviderBooks": func() Source { return ProviderBooks(m.Provider, m.Prices...) },
		}
		switch c.of {
		case "books":
			srcs["Books"] = func() Source { return Books(m.Prices...) }
		case "parameters":
			delete(srcs, "ProviderBooks")
		}
		type before struct {
			src     Source
			version string
			prices  string
		}
		was := map[string]before{}
		for name, mk := range srcs {
			src := mk()
			was[name] = before{src, src.(Versioned).PriceVersion(), render(src)}
		}
		live := render(m)
		c.change(m)
		if render(m) == live {
			t.Fatalf("%s: the change does not change the model's prices; the probes miss it", c.name)
		}
		for name, mk := range srcs {
			w := was[name]
			if got := render(w.src); got != w.prices {
				t.Errorf("%s: %s source prices the caller's change:\n%s\nwas\n%s", c.name, name, got, w.prices)
			}
			if got := w.src.(Versioned).PriceVersion(); got != w.version {
				t.Errorf("%s: %s source version %s, was %s", c.name, name, got, w.version)
			}
			if again := mk().(Versioned).PriceVersion(); again == w.version {
				t.Errorf("%s: %s of the changed data has the same version %s", c.name, name, again)
			}
		}
	}

	// Layered holds its own list of sources
	a, b := snapshotData(t), snapshotData(t)
	b.Prices[0].Rules[0].Price = "4"
	list := []Source{Prepare(a)}
	l := Layered(list...)
	version, prices := l.(Versioned).PriceVersion(), render(l)
	list[0] = Prepare(b)
	if l.(Versioned).PriceVersion() != version || render(l) != prices {
		t.Error("Layered follows a change to the caller's list")
	}
}

// Prepare's snapshot prices every catalog model and offer view exactly as the model itself does: the
// snapshot's encoding keeps everything the evaluation reads.
func TestPrepareFaithful(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	var views []*catalog.Model
	for _, m := range c.Models() {
		views = append(views, m)
		for _, o := range c.Offers(m) {
			v, err := o.Model()
			if err != nil {
				t.Fatal(err)
			}
			views = append(views, v)
		}
	}
	n := 0
	for _, m := range views {
		src := Prepare(m)
		meters := map[string]bool{}
		sites := []string{""}
		books := m.Prices
		if m.Provider != nil {
			books = append(slices.Clone(books), m.Provider.Prices...)
			for _, s := range m.Provider.Sites {
				sites = append(sites, s.Key)
			}
		}
		for _, b := range books {
			rs, err := b.Expanded()
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rs {
				for _, x := range r.Meter {
					meters[x] = true
				}
			}
		}
		for meter := range meters {
			for _, site := range sites {
				for _, when := range []time.Time{time.Date(2026, 11, 18, 3, 0, 0, 0, time.UTC), time.Date(2026, 11, 18, 14, 0, 0, 0, time.UTC)} {
					for _, tokens := range []int64{1000, 300000} {
						a := catalog.Attrs{Strings: map[string]string{"site": site}, Numbers: map[string]*big.Rat{"input_tokens": big.NewRat(tokens, 1)}, Time: when}
						want, werr := m.Price(meter, a)
						got, gerr := src.Price(meter, a)
						w, _ := json.Marshal(want)
						g, _ := json.Marshal(got)
						if (werr == nil) != (gerr == nil) || string(w) != string(g) {
							t.Fatalf("%s %s site %q: prepared %s %v, model %s %v", m.ID, meter, site, g, gerr, w, werr)
						}
						n++
					}
				}
			}
		}
	}
	if n < 1000 {
		t.Fatalf("only %d evaluations compared", n)
	}
}
