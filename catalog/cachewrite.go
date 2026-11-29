package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The registry's cache_write covers writes of every lifetime (Containment bills cache_write_<L> under it),
// so a model whose requests choose among several cache lifetimes is never billed by it: a book bills each
// lifetime's cache_write_<L>, and a source's one price for every lifetime is one rule whose meters are all
// of them. The catalog checks this on what Price serves, with Price's own resolution and matching:
//
//   - The requests are every request Price can be asked about for the model (an offer's view, a service's
//     view): at no site and at each site that serves it (ServedOn: every site where the file lists none,
//     else the listed ones), with any attributes. Each is served by one view, as Price's callers resolve
//     it: the site listing that holds its region, scope and endpoint (At), then its dialect's apis
//     blocks (For); the file's own view serves a request on no dialect (a caller pricing the file), so a
//     gap there is refused too. A request whose view has fewer than two lifetimes, or that no view
//     serves (a dialect the model has not), is not checked.
//   - A meter resolves as Price resolves it (billingBooks): per currency, the first of the model's books
//     and then its provider's that bills the meter at the request's site.
//   - No plain cache_write may resolve for a request whose view has several lifetimes.
//   - Wherever a lifetime's write is billed, every lifetime of the serving view's is. "Wherever" is every
//     request: each probe of the partition the books' conditions and windows and the listings' parts and
//     dialects make (cacheprobe.go, with the proof sketch of why the probes stand for every request),
//     completed with its view's parameter defaults as Price completes a request, is asked of every
//     lifetime's meter as Price asks it (PriceBook.bills): whether the book that bills it in that
//     currency has a rule that applies, a priced one, a factor or one stating it unpriced (the source's
//     silence, written down). If any is billed and another is not, the model is refused. Conditions are
//     thus compared by what they mean, not how they are written, and a surcharge or a price change of one
//     lifetime is read as Price reads it: the other lifetimes' rules that apply.
//   - Quantity is not a case: a lifetime with one price at every quantity (no above tier) covers a tier
//     boundary another lifetime's prices have, as Price bills it so.

// cacheWriteViews is every breach of the rule in the catalog, one error each, in the order of the models,
// then each provider's offers and services. The files are checked in parallel: each check reads its own
// file and the provider's books, and changes nothing.
func (c *Catalog) cacheWriteViews() []error {
	// each provider's books, expanded once for all its models, offers and services
	provBooks := map[*Provider]expanded{}
	for _, p := range c.Providers {
		b, err := writeBooks(p.Prices)
		provBooks[p] = expanded{b, err}
	}
	checkCacheWrites := func(where string, m *Model) []error {
		var pb expanded
		if m.Provider != nil {
			pb = provBooks[m.Provider]
		}
		if pb.err != nil {
			return []error{fmt.Errorf("%s: %w", where, pb.err)}
		}
		return checkCacheWrites(where, m, pb.books)
	}
	var jobs []func() []error
	for _, m := range c.Models() {
		if bytes.Contains(m.raw, []byte(`"lifetimes"`)) {
			jobs = append(jobs, func() []error { return checkCacheWrites(m.ID, m) })
		}
	}
	for _, p := range sortedProviders(c) {
		for _, o := range p.offers {
			if !bytes.Contains(o.raw, []byte(`"lifetimes"`)) {
				continue
			}
			jobs = append(jobs, func() []error {
				where := p.Key + " offer " + o.IDs[0].ID
				v, err := offerFacts(o)
				if err != nil {
					return []error{fmt.Errorf("%s: %w", where, err)}
				}
				return checkCacheWrites(where, v)
			})
		}
		for _, s := range p.Services {
			if !bytes.Contains(s.raw, []byte(`"lifetimes"`)) {
				continue
			}
			jobs = append(jobs, func() []error {
				where := p.Key + " service " + s.Key
				v, err := s.Target()
				if err != nil {
					return []error{fmt.Errorf("%s: %w", where, err)}
				}
				return checkCacheWrites(where, v)
			})
		}
	}
	results := make([][]error, len(jobs))
	var wg sync.WaitGroup
	next := atomic.Int64{}
	for range min(runtime.GOMAXPROCS(0), len(jobs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := int(next.Add(1) - 1); i < len(jobs); i = int(next.Add(1) - 1) {
				results[i] = jobs[i]()
			}
		}()
	}
	wg.Wait()
	return slices.Concat(results...)
}

// offerFacts is an offer's view as far as cache writes go: its own facts (an offer's view takes no cache,
// price or listing of its model's: Offer.Model, ModelFields), read from the offer alone; the whole view
// where its unknown paths remove a part of the cache.
func offerFacts(o *Offer) (*Model, error) {
	if touchesCache(o.Unknown) {
		return o.Model()
	}
	var f struct {
		Dialects   []string      `json:"dialects"`
		Sites      []SiteListing `json:"sites"`
		Cache      *Cache        `json:"cache"`
		APIs       []API         `json:"apis"`
		Prices     []PriceBook   `json:"prices"`
		Parameters []Parameter   `json:"parameters"`
	}
	if err := json.Unmarshal(o.raw, &f); err != nil {
		return nil, err
	}
	return &Model{ID: o.IDs[0].ID, Dialects: f.Dialects, Sites: f.Sites, Cache: f.Cache, APIs: f.APIs, Prices: f.Prices,
		Parameters: f.Parameters, Provider: o.Provider, Offer: o}, nil
}

// checkCacheWrites checks a model (an offer's view, a service's) at no site and at each site that serves
// it: every request there is resolved to the view that serves it, as Price's callers resolve it (ServedOn,
// At, For), and checked against that view's lifetimes (probeSite).
func checkCacheWrites(where string, m *Model, prov []PriceBook) []error {
	own, err := writeBooks(m.Prices)
	if err != nil {
		return []error{fmt.Errorf("%s: %w", where, err)}
	}
	r := newResolver(m)
	var errs []error
	seen := map[string]bool{}
	for _, site := range servingSites(m, own, prov) {
		problems, n, err := probeSite(r, own, prov, site)
		if err != nil {
			problems = append(problems, err.Error())
		}
		maxProbes.update(n)
		for _, e := range problems {
			at := where
			if site != "" {
				at += " at " + site
			}
			if msg := at + ": " + e; !seen[msg] {
				seen[msg] = true
				errs = append(errs, fmt.Errorf("%s", msg))
			}
		}
	}
	return errs
}

// writeBooks are the books that name a cache write meter, in their order, with their tables' rules
// (expandBooks). A book that names none bills no write: billingBooks never picks it for one, so leaving it
// out changes no meter's resolution, and its tables are not expanded.
func writeBooks(books []PriceBook) ([]PriceBook, error) {
	var out []PriceBook
	for _, b := range books {
		if namesWrites(b) {
			out = append(out, b)
		}
	}
	return expandBooks(out)
}

func namesWrites(b PriceBook) bool {
	write := func(ms Meters) bool {
		return slices.ContainsFunc(ms, func(m string) bool { return m == "cache_write" || strings.HasPrefix(m, "cache_write_") })
	}
	for _, r := range b.Rules {
		if write(r.Meter) {
			return true
		}
	}
	for _, t := range b.Tables {
		for _, c := range t.Columns {
			if write(c.Meter) {
				return true
			}
		}
	}
	return false
}

// expanded are a provider's books with their tables' rules (expandBooks).
type expanded struct {
	books []PriceBook
	err   error
}

// viewKey is what decides the view that serves a request: its site, region, scope, endpoint and dialect
// (Model.At, Model.For).
type viewKey struct{ site, region, scope, endpoint, dialect string }

// viewMemo is what the view depends on once the site serves the model: the listing that applies (its
// index; -1: none, the file's own facts) and the dialect.
type viewMemo struct {
	listing int
	dialect string
}

// served is what the check reads of the view that serves a request: its lifetimes and its parameters
// (whose defaults the request takes).
type served struct {
	lifetimes []CacheLifetime
	params    []Parameter
}

// resolver finds the view that serves a request, as Price's callers do: the site must serve the model
// (ServedOn) and the dialect be one of its own, then the site listing that holds the request's region,
// scope and endpoint merges in (At), then the dialect's apis blocks (For). A model whose listings and apis
// blocks change no lifetime and no parameter has one view for every request.
type resolver struct {
	m      *Model
	varies bool
	base   *served
	slim   *Model // the facts views are made of (cacheFacts), made on first need
	memo   map[viewMemo]*served
	// instants are the effective edges read so far (ParseInstant), by text, zone and end
	instants map[instantKey]time.Time
}

type instantKey struct {
	s, zone string
	end     bool
}

// instant is ParseInstant, remembered.
func (r *resolver) instant(s, zone string, end bool) (time.Time, error) {
	k := instantKey{s, zone, end}
	if t, ok := r.instants[k]; ok {
		return t, nil
	}
	t, err := ParseInstant(s, zone, end)
	if err == nil {
		r.instants[k] = t
	}
	return t, err
}

func newResolver(m *Model) *resolver {
	r := &resolver{m: m, memo: map[viewMemo]*served{}, instants: map[instantKey]time.Time{}}
	if m.Cache != nil {
		r.base = &served{lifetimes: m.Cache.Lifetimes, params: m.Parameters}
	} else {
		r.base = &served{params: m.Parameters}
	}
	r.varies = slices.ContainsFunc(m.APIs, apiTouchesCache) || slices.ContainsFunc(m.Sites, listingTouchesCache)
	return r
}

// view is the view that serves a request; nil where none does (a site or a dialect that does not serve
// the model).
func (r *resolver) view(k viewKey) (*served, error) {
	if k.site != "" {
		if ok, _ := r.m.ServedOn(k.site); !ok {
			return nil, nil
		}
	}
	if k.dialect != "" && !r.m.Serves(k.dialect) {
		return nil, nil
	}
	if !r.varies {
		return r.base, nil
	}
	loc := Location{Site: k.site, Region: k.region, Scope: k.scope, Endpoint: k.endpoint}
	mk := viewMemo{listing: -1, dialect: k.dialect}
	if k.site != "" {
		mk.listing = r.m.listingIndex(loc)
	}
	if s, ok := r.memo[mk]; ok {
		return s, nil
	}
	if r.slim == nil {
		var err error
		if r.slim, err = cacheFacts(r.m); err != nil {
			return nil, err
		}
	}
	v := r.slim
	var err error
	if mk.listing >= 0 {
		if v, err = v.At(loc); err != nil {
			return nil, err
		}
	}
	if k.dialect != "" {
		if v, err = v.For(k.dialect); err != nil {
			return nil, err
		}
	}
	s := &served{params: v.Parameters}
	if v.Cache != nil {
		s.lifetimes = v.Cache.Lifetimes
	}
	r.memo[mk] = s
	return s, nil
}

// lifetimeNames are the names of every lifetime a view of the model may have: its file's, its apis
// blocks', its listings' and theirs.
func (r *resolver) lifetimeNames() []string {
	var out []string
	add := func(c *Cache) {
		if c != nil {
			for _, l := range c.Lifetimes {
				out = append(out, l.Name)
			}
		}
	}
	add(r.m.Cache)
	for _, a := range r.m.APIs {
		add(a.Cache)
	}
	for _, l := range r.m.Sites {
		add(l.Cache)
		for _, a := range l.APIs {
			add(a.Cache)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// params are every parameter a view of the model may have, and its provider's.
func (r *resolver) params() []Parameter {
	out := slices.Clone(r.m.Parameters)
	for _, a := range r.m.APIs {
		out = append(out, a.Parameters...)
	}
	for _, l := range r.m.Sites {
		out = append(out, l.Parameters...)
		for _, a := range l.APIs {
			out = append(out, a.Parameters...)
		}
	}
	if r.m.Provider != nil {
		out = append(out, r.m.Provider.Parameters...)
	}
	return out
}

// touchesCache, apiTouchesCache, listingTouchesCache: whether a block changes what the check reads of the
// view it merges into: it sets the lifetimes (an array replaces the view's: For, At) or parameters (whose
// defaults a request takes), or its unknown paths remove the lifetimes or the whole cache. Any other
// member merges without changing them.
func touchesCache(unknown []string) bool {
	return slices.ContainsFunc(unknown, func(p string) bool {
		return p == "cache" || p == "cache.lifetimes" || p == "parameters"
	})
}

func apiTouchesCache(a API) bool {
	return a.Cache != nil && a.Cache.Lifetimes != nil || len(a.Parameters) > 0 || touchesCache(a.Unknown)
}

func listingTouchesCache(l SiteListing) bool {
	return l.Cache != nil && l.Cache.Lifetimes != nil || len(l.Parameters) > 0 || touchesCache(l.Unknown) ||
		slices.ContainsFunc(l.APIs, apiTouchesCache)
}

// cacheFacts is a model with only the facts its views' cache lifetimes come from, written from its parsed
// fields: its dialects, its cache, and its apis blocks' and site listings' cache, unknown paths and where
// they apply. Its views (At, For) merge them as they merge the whole file's, at a fraction of the cost.
func cacheFacts(m *Model) (*Model, error) {
	apis := func(as []API) []any {
		out := make([]any, 0, len(as))
		for _, a := range as {
			x := map[string]any{"dialect": a.Dialect}
			if a.Cache != nil {
				x["cache"] = a.Cache
			}
			if a.Parameters != nil {
				x["parameters"] = a.Parameters
			}
			if len(a.Unknown) > 0 {
				x["unknown"] = a.Unknown
			}
			out = append(out, x)
		}
		return out
	}
	slim := map[string]any{"id": m.ID, "dialects": m.Dialects}
	if m.Cache != nil {
		slim["cache"] = m.Cache
	}
	if m.Parameters != nil {
		slim["parameters"] = m.Parameters
	}
	if len(m.APIs) > 0 {
		slim["apis"] = apis(m.APIs)
	}
	if m.Sites != nil {
		sites := make([]any, 0, len(m.Sites))
		for _, l := range m.Sites {
			x := map[string]any{"site": l.Site}
			for k, v := range map[string][]string{"regions": l.Regions, "scopes": l.Scopes, "endpoints": l.Endpoints, "unknown": l.Unknown} {
				if len(v) > 0 {
					x[k] = v
				}
			}
			if l.Cache != nil {
				x["cache"] = l.Cache
			}
			if l.Parameters != nil {
				x["parameters"] = l.Parameters
			}
			if len(l.APIs) > 0 {
				x["apis"] = apis(l.APIs)
			}
			sites = append(sites, x)
		}
		slim["sites"] = sites
	}
	b, err := json.Marshal(slim)
	if err != nil {
		return nil, err
	}
	v, err := parseModel(b)
	if err != nil {
		return nil, err
	}
	v.Publisher, v.Provider, v.Offer = m.Publisher, m.Provider, m.Offer
	return v, nil
}

// servingSites are the sites the check asks Price at: no site, and each site that serves the model
// (ServedOn) among those a book names, a write rule's or an unbilled entry's site condition names, the
// provider has, or a listing names.
func servingSites(m *Model, own, prov []PriceBook) []string {
	out := []string{""}
	add := func(s string) {
		if s != "" && !slices.Contains(out, s) {
			if ok, _ := m.ServedOn(s); ok {
				out = append(out, s)
			}
		}
	}
	for _, books := range [][]PriceBook{own, prov} {
		for _, b := range books {
			add(b.Site)
			for _, cs := range siteConditions(b) {
				for _, c := range cs {
					if c.Attr == "site" {
						add(c.String)
						for _, x := range c.Strings {
							add(x)
						}
					}
				}
			}
		}
	}
	if m.Provider != nil {
		for _, s := range m.Provider.Sites {
			add(s.Key)
		}
	}
	for _, l := range m.Sites {
		add(l.Site)
	}
	return out
}

// siteConditions are the conditions of a book's write rules and unbilled entries.
func siteConditions(b PriceBook) [][]Condition {
	var out [][]Condition
	for _, r := range b.Rules {
		if slices.ContainsFunc(r.Meter, func(m string) bool { return m == "cache_write" || strings.HasPrefix(m, "cache_write_") }) {
			out = append(out, r.When)
		}
	}
	for _, u := range b.Unbilled {
		out = append(out, u.When)
	}
	return out
}

func bookName(p *PriceBook) string {
	if p.Site != "" {
		return p.Site + " " + p.Currency
	}
	return p.Currency
}

func lifetimeNames(ls []CacheLifetime) string {
	var n []string
	for _, l := range ls {
		n = append(n, l.Name)
	}
	return strings.Join(n, ", ")
}

func sortedProviders(c *Catalog) []*Provider {
	var out []*Provider
	for _, p := range c.Providers {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b *Provider) int { return strings.Compare(a.Key, b.Key) })
	return out
}
