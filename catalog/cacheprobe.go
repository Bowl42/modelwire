package catalog

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// Probing (the cache-write check's "wherever", cachewrite.go). At a site (or none) and in a currency, two
// things decide whether a request is billed each lifetime's write. The view that serves it, which says
// its lifetimes and parameters, is decided by its region, scope, endpoint and dialect alone (At matches a
// listing on all its parts, For takes the dialect's blocks). The books that bill the lifetimes' meters
// (billingBooks: by site and currency only) then decide by the conditions of their rules of those meters
// and of their unbilled entries, and by those rules' and books' effective windows: nothing else of the
// request is read (PriceBook.bills). Every attribute those name splits its values into cells within which
// every condition, and every listing's match on that attribute, is true throughout or false throughout:
//
//   - a string attribute (is, is_not, in, not_in): each value any condition names is a cell of its own,
//     every other value one cell, and the attribute absent one more; a parameter that lists its values
//     takes no other, so each of its values is a cell and there is no other one;
//   - a number attribute (>, >=, <, <=, ==; a boundary left unstated, at its number and its number_max):
//     each bound b_1 < ... < b_k is a cell, so is each open interval between neighbours, below b_1 and
//     above b_k, and absence; a point of each (b_i, the exact midpoint of a gap, b_1 - 1, b_k + 1) stands
//     for it;
//   - a set attribute (has, lacks): a condition reads only whether each named value is in the set, so each
//     subset of the named values is a cell (every one of them: more values than probeLimit allows subsets
//     of are refused as too many cases), and absence;
//   - what decides the view: where any listing or apis block changes the lifetimes or parameters, each
//     region, scope and endpoint a listing of the site names, and each of the model's dialects, are
//     cells of their own (with every other value and absence), so every combination of a listing's parts
//     is a cell and the view is one view throughout a cell; the site is the one asked at, never another;
//   - time: a rule's or book's window [from, until) is constant between its edges, so each edge, and an
//     instant before the first, stands for its stretch; a time-of-week window (within, its weekdays, hours
//     and the days of calendars it excepts) is constant between its zone's hour edges within a day, so
//     within each such stretch every hour edge of every window's zone on each of the stretch's first eight
//     days (every weekday; for the stretch before the first edge, the eight days before it) and on each
//     excepted calendar day in the stretch, whenever it is, stands for the rest (the week repeats).
//
// A request is fixed, as far as its view and the books go, by the cell of each attribute and of time: the
// probes are one point of each combination (the cross product), each resolved to the view that serves it
// (memoized by site, region, scope, endpoint and dialect), completed as Price completes a request (that
// view's and its provider's parameter defaults, withDefaults, whose own conditions on a parameter the
// conditions name are taken into the partition too) and evaluated by Price's own matching. So whatever
// request one lifetime's write is billed for, a probe in its cell has the same view and is billed for it
// too, and must be for every lifetime of that view. A product over probeLimit is refused as too many cases to check, never sampled.
// A condition comparing two attributes (attr_value) on a write rule is refused: the check does not
// partition such comparisons. Daylight-saving shifts within a stretch are not partitioned.

// probeLimit bounds the probes at one site in one currency.
const probeLimit = 50000

// maxProbes is the largest product of probes the catalog's views have reached (for the check's report).
var maxProbes probeCount

type probeCount struct{ n atomic.Int64 }

func (p *probeCount) update(n int) {
	for {
		cur := p.n.Load()
		if int64(n) <= cur || p.n.CompareAndSwap(cur, int64(n)) {
			return
		}
	}
}

// probeSite is what is wrong with how requests at a site ("": none) are billed for cache writes, and the
// largest number of probes one of its currencies took.
func probeSite(r *resolver, own, prov []PriceBook, site string) ([]string, int, error) {
	books := map[string]map[string]*PriceBook{} // currency: lifetime meter: the book that bills it
	plain := map[string]*PriceBook{}            // currency: the book that bills a plain cache_write
	for _, name := range r.lifetimeNames() {
		meter := "cache_write_" + name
		for p := range billingBooks(own, prov, site, meter) {
			if books[p.Currency] == nil {
				books[p.Currency] = map[string]*PriceBook{}
			}
			books[p.Currency][meter] = p
		}
	}
	for p := range billingBooks(own, prov, site, "cache_write") {
		plain[p.Currency] = p
		if books[p.Currency] == nil {
			books[p.Currency] = map[string]*PriceBook{}
		}
	}
	var out []string
	most := 0
	for _, cur := range slices.Sorted(maps.Keys(books)) {
		problems, n, err := probeCurrency(r, site, cur, books[cur], plain[cur])
		most = max(most, n)
		if err != nil {
			return out, most, err
		}
		out = append(out, problems...)
	}
	return out, most, nil
}

// partition is what the conditions of a currency's books name: the cells of each attribute and of time.
type partition struct {
	strs    map[string][]string // attribute: the values named
	nums    map[string][]*big.Rat
	sets    map[string][]string
	windows []*TimeWindows
	edges   []time.Time // the effective windows' edges
	cals    []Calendar  // the calendars windows except, with their days
	// closed are the values a parameter attribute takes, where its parameter lists them
	closed map[string][]string
	// fixed are the attributes every request asked has one value of (the site asked at)
	fixed map[string]point
	parse func(s, zone string, end bool) (time.Time, error) // ParseInstant

}

func probeCurrency(r *resolver, site, cur string, books map[string]*PriceBook, plain *PriceBook) ([]string, int, error) {
	pt := partition{strs: map[string][]string{}, nums: map[string][]*big.Rat{}, sets: map[string][]string{},
		fixed: map[string]point{}, parse: r.instant}
	prov := r.m.Provider
	var conds [][]Condition
	seenBook := map[*PriceBook]bool{}
	for _, meter := range slices.Sorted(maps.Keys(books)) {
		p := books[meter]
		if !seenBook[p] {
			seenBook[p] = true
			if err := pt.window(p.EffectiveFrom, p.EffectiveUntil, p.TimeZone); err != nil {
				return nil, 0, err
			}
			for _, u := range p.Unbilled {
				conds = append(conds, u.When)
			}
		}
		for j := range p.Rules {
			x := &p.Rules[j]
			if !slices.Contains(x.Meter, meter) {
				continue
			}
			conds = append(conds, x.When)
			zone := x.TimeZone
			if zone == "" {
				zone = p.TimeZone
			}
			if err := pt.window(x.EffectiveFrom, x.EffectiveUntil, zone); err != nil {
				return nil, 0, err
			}
		}
	}
	for _, cs := range conds {
		for _, c := range cs {
			if err := pt.add(c, prov); err != nil {
				return []string{fmt.Sprintf("in %s, %v", cur, err)}, 0, nil
			}
		}
	}
	// a parameter the conditions name takes its default by conditions of its own (withDefaults): theirs
	// divide requests too, until no parameter is added
	params := r.params()
	taken := make([]bool, len(params))
	for added := true; added; {
		added = false
		for i, p := range params {
			if taken[i] || !pt.names("parameters."+p.Name) && (p.Key == "" || !pt.names("parameters."+p.Key)) {
				continue
			}
			taken[i], added = true, true
			for _, d := range p.Defaults {
				for _, c := range d.When {
					if err := pt.add(c, prov); err != nil {
						return []string{fmt.Sprintf("in %s, %v", cur, err)}, 0, nil
					}
				}
			}
		}
	}
	// a parameter that lists its values takes no other: its values are its cells, with absence
	pt.closed = map[string][]string{}
	for _, p := range params {
		if len(p.Values) == 0 {
			continue
		}
		for _, n := range []string{p.Name, p.Key} {
			if n != "" {
				pt.closed["parameters."+n] = p.Values
			}
		}
	}
	// what decides the view: its listings' parts at the site and the dialects, each a cell of its own
	if r.varies {
		pt.strs["dialect"] = append(pt.strs["dialect"], r.m.Dialects...)
		if site != "" {
			for _, l := range r.m.Sites {
				if l.Site == site {
					pt.strs["region"] = append(pt.strs["region"], l.Regions...)
					pt.strs["scope"] = append(pt.strs["scope"], l.Scopes...)
					pt.strs["endpoint"] = append(pt.strs["endpoint"], l.Endpoints...)
				}
			}
		}
	}
	// the site is the one asked at: Price picks the books by it
	if site != "" {
		pt.fixed["site"] = point{kind: 's', str: site}
	} else {
		pt.fixed["site"] = point{}
	}
	axes, err := pt.axes()
	if err != nil {
		return []string{fmt.Sprintf("in %s, %v", cur, err)}, 0, nil
	}
	times, err := pt.times()
	if err != nil {
		return nil, 0, err
	}
	n := len(times)
	for _, ax := range axes {
		n *= len(ax.points)
		if n > probeLimit {
			return []string{fmt.Sprintf("in %s, too many cases to check: the write rules' conditions make more than %d requests to try", cur, probeLimit)}, n, nil
		}
	}
	var out []string
	reported := map[string]bool{}
	a := Attrs{Strings: map[string]string{}, Sets: map[string][]string{}, Numbers: map[string]*big.Rat{}}
	idx := make([]int, len(axes))
	var provParams []Parameter
	if prov != nil {
		provParams = prov.Parameters
	}
	for {
		for k, ax := range axes {
			ax.points[idx[k]].apply(&a, ax.attr)
		}
		sv, err := r.view(viewKey{site: site, region: a.Strings["region"], scope: a.Strings["scope"],
			endpoint: a.Strings["endpoint"], dialect: a.Strings["dialect"]})
		if err != nil {
			return out, n, err
		}
		if sv != nil && len(sv.lifetimes) >= 2 {
			if plain != nil && !reported["plain"] {
				reported["plain"] = true
				out = append(out, fmt.Sprintf("the %s book bills cache_write, which covers every lifetime, for lifetimes %s",
					bookName(plain), lifetimeNames(sv.lifetimes)))
			}
			ps := append(slices.Clip(sv.params), provParams...)
			for _, t := range times {
				a.Time, a.Completed = t, t
				req := withDefaults(ps, a)
				var billed, unbilled []string
				for _, l := range sv.lifetimes {
					meter := "cache_write_" + l.Name
					ok := false
					if p := books[meter]; p != nil {
						if ok, err = p.bills(meter, req, &env{prov: prov}); err != nil {
							return out, n, err
						}
					}
					if ok {
						billed = append(billed, meter)
					} else {
						unbilled = append(unbilled, meter)
					}
				}
				if len(billed) == 0 || len(unbilled) == 0 {
					continue
				}
				k := strings.Join(billed, ",") + "/" + strings.Join(unbilled, ",") + "/" + lifetimeNames(sv.lifetimes)
				if !reported[k] {
					reported[k] = true
					out = append(out, fmt.Sprintf("in %s, %s is billed and %s is not for a request %s (lifetimes %s)", cur,
						strings.Join(billed, ", "), strings.Join(unbilled, ", "),
						requestText(req, len(pt.edges) > 0 || len(pt.windows) > 0), lifetimeNames(sv.lifetimes)))
				}
			}
		}
		k := 0
		for ; k < len(axes); k++ {
			if idx[k]++; idx[k] < len(axes[k].points) {
				break
			}
			idx[k] = 0
		}
		if k == len(axes) {
			break
		}
	}
	return out, n, nil
}

// add takes a condition's names into the partition; an error for a condition the check does not take.
func (pt *partition) add(c Condition, prov *Provider) error {
	if c.AttrValue != "" {
		return fmt.Errorf("a write rule compares %s with %s, which the check does not take", c.Attr, c.AttrValue)
	}
	switch c.Op {
	case "within":
		w := c.Time
		if c.Window != "" && prov != nil {
			if nw, ok := prov.TimeWindows[c.Window]; ok {
				w = &nw
			}
		}
		if w != nil {
			pt.windows = append(pt.windows, w)
			for _, k := range w.ExceptCalendars {
				if prov != nil {
					for _, cal := range prov.Calendars {
						if cal.Key == k && len(cal.Dates) > 0 {
							pt.cals = append(pt.cals, cal)
						}
					}
				}
			}
		}
	case "is", "is_not":
		pt.strs[c.Attr] = append(pt.strs[c.Attr], c.String)
	case "in", "not_in":
		pt.strs[c.Attr] = append(pt.strs[c.Attr], c.Strings...)
	case "has", "lacks":
		pt.sets[c.Attr] = append(pt.sets[c.Attr], c.String)
	default:
		if c.Number == nil {
			return fmt.Errorf("%s %s: no number", c.Attr, c.Op)
		}
		for _, x := range []*json.Number{c.Number, c.NumberMax} {
			if x == nil {
				continue
			}
			n, ok := new(big.Rat).SetString(string(*x))
			if !ok {
				return fmt.Errorf("%s: %s is not a number", c.Attr, *x)
			}
			pt.nums[c.Attr] = append(pt.nums[c.Attr], n)
		}
	}
	return nil
}

// names reports whether a condition of the partition names the attribute.
func (pt *partition) names(attr string) bool {
	_, s := pt.strs[attr]
	_, n := pt.nums[attr]
	_, S := pt.sets[attr]
	return s || n || S
}

// window takes an effective window's edges into the partition.
func (pt *partition) window(from, until, zone string) error {
	for _, x := range []struct {
		s   string
		end bool
	}{{from, false}, {until, true}} {
		if x.s == "" {
			continue
		}
		t, err := pt.parse(x.s, zone, x.end)
		if err != nil {
			return err
		}
		pt.edges = append(pt.edges, t)
	}
	return nil
}

// axis is an attribute and a point of each of its cells.
type axis struct {
	attr   string
	points []point
}

// point is a value of one attribute's cell: a string, a set or a number, or the attribute absent.
type point struct {
	kind byte // 's', 'S' (set), 'n', 0: absent
	str  string
	set  []string
	num  *big.Rat
}

// apply gives the attribute this point's value in a, removing any other kind's.
func (p point) apply(a *Attrs, attr string) {
	delete(a.Strings, attr)
	delete(a.Sets, attr)
	delete(a.Numbers, attr)
	switch p.kind {
	case 's':
		a.Strings[attr] = p.str
	case 'S':
		a.Sets[attr] = p.set
	case 'n':
		a.Numbers[attr] = p.num
	}
}

// unnamed is the value of a string attribute's cell of the values no condition names.
const unnamed = "\x00unnamed"

func (pt *partition) axes() ([]axis, error) {
	attrs := map[string]bool{}
	for _, m := range []map[string][]string{pt.strs, pt.sets} {
		for k := range m {
			attrs[k] = true
		}
	}
	for k := range pt.nums {
		attrs[k] = true
	}
	var out []axis
	for _, attr := range slices.Sorted(maps.Keys(attrs)) {
		if p, ok := pt.fixed[attr]; ok {
			out = append(out, axis{attr: attr, points: []point{p}})
			continue
		}
		ax := axis{attr: attr, points: []point{{}}} // absent
		if vs, ok := pt.strs[attr]; ok {
			if values, ok := pt.closed[attr]; ok {
				vs = append(slices.Clone(values), vs...) // a value no condition names is one of these
			}
			slices.Sort(vs)
			for _, v := range slices.Compact(vs) {
				ax.points = append(ax.points, point{kind: 's', str: v})
			}
			if _, ok := pt.closed[attr]; !ok {
				ax.points = append(ax.points, point{kind: 's', str: unnamed})
			}
		}
		if vs, ok := pt.sets[attr]; ok {
			slices.Sort(vs)
			vs = slices.Compact(vs)
			if len(vs) > maxSetValues {
				return nil, fmt.Errorf("too many cases to check: the write rules' conditions name %d values of %s, whose every subset is a case", len(vs), attr)
			}
			for _, s := range subsets(vs) {
				ax.points = append(ax.points, point{kind: 'S', set: s})
			}
		}
		if ns, ok := pt.nums[attr]; ok {
			ns = slices.DeleteFunc(ns, func(x *big.Rat) bool { return x == nil })
			slices.SortFunc(ns, func(x, y *big.Rat) int { return x.Cmp(y) })
			ns = slices.CompactFunc(ns, func(x, y *big.Rat) bool { return x.Cmp(y) == 0 })
			if len(ns) > 0 {
				one := big.NewRat(1, 1)
				ax.points = append(ax.points, point{kind: 'n', num: new(big.Rat).Sub(ns[0], one)})
				for i, b := range ns {
					ax.points = append(ax.points, point{kind: 'n', num: b})
					if i+1 < len(ns) {
						mid := new(big.Rat).Add(b, ns[i+1])
						ax.points = append(ax.points, point{kind: 'n', num: mid.Quo(mid, big.NewRat(2, 1))})
					}
				}
				ax.points = append(ax.points, point{kind: 'n', num: new(big.Rat).Add(ns[len(ns)-1], one)})
			}
		}
		out = append(out, ax)
	}
	return out, nil
}

// maxSetValues is the most values of one set attribute the check partitions: their subsets, 2^n, would
// exceed probeLimit beyond it.
const maxSetValues = 15

// subsets are the sets that stand for the cells of a set attribute naming these values: every subset.
func subsets(vs []string) [][]string {
	out := make([][]string, 0, 1<<len(vs))
	for m := 0; m < 1<<len(vs); m++ {
		s := []string{}
		for i, v := range vs {
			if m&(1<<i) != 0 {
				s = append(s, v)
			}
		}
		out = append(out, s)
	}
	return out
}

// times are an instant of each stretch of time the windows hold constant on.
func (pt *partition) times() ([]time.Time, error) {
	edges := slices.Clone(pt.edges)
	slices.SortFunc(edges, func(a, b time.Time) int { return a.Compare(b) })
	edges = slices.CompactFunc(edges, time.Time.Equal)
	// the effective stretches: before the first edge, and from each edge to the next
	// from is where the stretch's days are walked from; open: the stretch has no start (before the first
	// edge, or no edge at all); until zero: no end
	type stretch struct {
		from, until time.Time
		open        bool
	}
	var stretches []stretch
	if len(edges) == 0 {
		stretches = []stretch{{from: reference, open: true}}
	} else {
		stretches = append(stretches, stretch{edges[0].Add(-8 * 24 * time.Hour), edges[0], true})
		for i, e := range edges {
			s := stretch{from: e}
			if i+1 < len(edges) {
				s.until = edges[i+1]
			}
			stretches = append(stretches, s)
		}
	}
	var out []time.Time
	add := func(t time.Time, s stretch) {
		if (s.open || !t.Before(s.from)) && (s.until.IsZero() || t.Before(s.until)) && !slices.ContainsFunc(out, t.Equal) {
			out = append(out, t)
		}
	}
	for _, s := range stretches {
		add(s.from, s)
		for _, w := range pt.windows {
			loc, err := time.LoadLocation(w.TimeZone)
			if err != nil {
				return nil, fmt.Errorf("time zone %s: %w", w.TimeZone, err)
			}
			minutes := hourEdges(pt.windows, w.TimeZone)
			start := s.from.In(loc)
			day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, loc)
			days := []time.Time{}
			for d := 0; d < 9; d++ {
				days = append(days, day.AddDate(0, 0, d))
			}
			for _, cal := range pt.cals {
				for _, ds := range cal.Dates {
					if d, err := time.ParseInLocation("2006-01-02", ds, loc); err == nil {
						days = append(days, d)
					}
				}
			}
			for _, d := range days {
				for _, m := range minutes {
					add(d.Add(time.Duration(m)*time.Minute), s)
				}
			}
		}
	}
	return out, nil
}

// hourEdges are the minutes of the day the windows of one zone start or end at, with midnight.
func hourEdges(ws []*TimeWindows, zone string) []int {
	out := []int{0}
	for _, w := range ws {
		if w.TimeZone != zone {
			continue
		}
		for _, x := range w.Windows {
			for _, h := range x.Hours {
				var h1, m1, h2, m2 int
				if n, _ := fmt.Sscanf(h, "%d:%d-%d:%d", &h1, &m1, &h2, &m2); n == 4 {
					out = append(out, h1*60+m1, h2*60+m2)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// reference stands for every instant where no window divides time.
var reference = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// requestText says a probe in an error.
func requestText(a Attrs, timed bool) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(a.Strings)) {
		v := a.Strings[k]
		if v == unnamed {
			v = "(a value no rule names)"
		}
		parts = append(parts, k+" "+v)
	}
	for _, k := range slices.Sorted(maps.Keys(a.Sets)) {
		parts = append(parts, k+" ["+strings.Join(a.Sets[k], ", ")+"]")
	}
	for _, k := range slices.Sorted(maps.Keys(a.Numbers)) {
		parts = append(parts, k+" "+a.Numbers[k].RatString())
	}
	s := "with no attribute"
	if len(parts) > 0 {
		s = "with " + strings.Join(parts, ", ")
	}
	if timed {
		s += " at " + a.Time.UTC().Format(time.RFC3339)
	}
	return s
}
