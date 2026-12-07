package catalog

import (
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

// The catalog's rules that JSON Schema cannot state (references, names, sites, offers, constraint targets,
// price rules), as tools/lint.py states them, run over documents the schemas take. Each check is
// lint.py's function of the same name, with its messages, so a problem reads alike from either; the two are
// held equal by the cases in tools/testdata/lint, which both run.

// obj is a JSON object as parseValue gives it.
type obj = map[string]any

func asObj(v any) obj    { m, _ := v.(map[string]any); return m }
func asArr(v any) []any  { a, _ := v.([]any); return a }
func asStr(v any) string { s, _ := v.(string); return s }
func has(m obj, k string) bool {
	_, ok := m[k]
	return ok
}

// objs are the objects of a JSON array.
func objs(v any) []obj {
	a := asArr(v)
	out := make([]obj, 0, len(a))
	for _, x := range a {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// strs are the strings of a JSON array.
func strs(v any) []string {
	a := asArr(v)
	out := make([]string, 0, len(a))
	for _, x := range a {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// keys are an object's member names, sorted.
func keys(m obj) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func in(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// truthy is Python's truth of a JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		r := dec(x)
		return r == nil || r.Sign() != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// sameObj reports whether two objects are one object (Python's is).
func sameObj(a, b obj) bool {
	return a != nil && b != nil && reflect.ValueOf(a).UnsafePointer() == reflect.ValueOf(b).UnsafePointer()
}

// dec is a number (a JSON number or a decimal string) exactly; nil when it is neither.
func dec(v any) *big.Rat {
	var s string
	switch x := v.(type) {
	case json.Number:
		s = string(x)
	case string:
		s = x
	default:
		return nil
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil
	}
	return r
}

// valueIn reports whether a JSON value is in a JSON array (Python's in: deep equality, numbers by value).
func valueIn(l []any, v any) bool {
	for _, e := range l {
		if jsonEqual(e, v) {
			return true
		}
	}
	return false
}

// pyStr is a value as Python's str() prints it: a string as it is, anything else as its repr.
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyRepr(v)
}

// pyRepr is a JSON value as Python's repr() prints it (an object's members sorted: Go keeps no order).
func pyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		if strings.Contains(x, "'") && !strings.Contains(x, `"`) {
			return `"` + x + `"`
		}
		return "'" + strings.ReplaceAll(strings.ReplaceAll(x, `\`, `\\`), "'", `\'`) + "'"
	case json.Number:
		return string(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = pyRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		parts := make([]string, 0, len(x))
		for _, k := range keys(x) {
			parts = append(parts, pyRepr(k)+": "+pyRepr(x[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return fmt.Sprint(v)
}

// canonical is a value as a key: equal for equal values, members in name order (Python's json.dumps(v,
// sort_keys=True) as lint.py uses it).
func canonical(v any) string { return string(appendCanonical(nil, v)) }

func appendCanonical(b []byte, v any) []byte {
	switch x := v.(type) {
	case nil:
		return append(b, "null"...)
	case bool:
		return strconv.AppendBool(b, x)
	case string:
		return strconv.AppendQuote(b, x)
	case json.Number:
		return append(b, x...)
	case []any:
		b = append(b, '[')
		for i, e := range x {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendCanonical(b, e)
		}
		return append(b, ']')
	case map[string]any:
		b = append(b, '{')
		for i, k := range keys(x) {
			if i > 0 {
				b = append(b, ',')
			}
			b = strconv.AppendQuote(b, k)
			b = append(b, ':')
			b = appendCanonical(b, x[k])
		}
		return append(b, '}')
	}
	return fmt.Append(b, v)
}

// dups are the strings that occur more than once in a list, sorted.
func dups(l []string) []string {
	seen, twice := map[string]int{}, []string{}
	for _, x := range l {
		if seen[x]++; seen[x] == 2 {
			twice = append(twice, x)
		}
	}
	sort.Strings(twice)
	return twice
}

// meterList is a rule's meter: one name or a list.
func meterList(v any) []string {
	if s, ok := v.(string); ok {
		return []string{s}
	}
	return strs(v)
}

// with is a copy of an object with members set (Python's dict(r, **{...})).
func with(m obj, kv ...any) obj {
	out := make(obj, len(m)+len(kv)/2)
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

// ---------------------------------------------------------------- contexts

// lctx is what a condition's values may be checked against (lint.py's ctx): declared values by the registry's
// values key (model.regions, provider.sites, ...; absent: not checked), the parameters conditions may name
// (nil: not checked), the file's own facts (model.doc) and, in a model file, the endpoints its thinking-level
// aliases may name.
type lctx struct {
	vals         map[string][]string
	params       map[string]obj
	doc          obj
	ownEndpoints []string
	hasOwnEps    bool
}

func (c *lctx) clone() *lctx {
	out := *c
	out.vals = make(map[string][]string, len(c.vals)+8)
	for k, v := range c.vals {
		out.vals[k] = v
	}
	return &out
}

func (c *lctx) set(k string, v []string) *lctx {
	c.vals[k] = v
	return c
}

// known returns the values declared under a registry values key, and whether the context declares them.
func (c *lctx) known(k string) ([]string, bool) {
	if c == nil {
		return nil, false
	}
	if k == "model.parameters" {
		if c.params == nil {
			return nil, false
		}
		out := make([]string, 0, len(c.params))
		for k := range c.params {
			out = append(out, k)
		}
		return out, true
	}
	v, ok := c.vals[k]
	return v, ok
}

// ---------------------------------------------------------------- conditions

var condOps = map[string][]string{"number": {">", ">=", "<", "<=", "=="}, "string": {"is", "is_not", "in", "not_in"},
	"set": {"has", "lacks"}, "time": {"within"}}

// condValues is the set of strings a string condition admits, and whether it is the complement.
func condValues(c obj) (map[string]bool, bool, bool) {
	set := func(l []string) map[string]bool {
		m := map[string]bool{}
		for _, x := range l {
			m[x] = true
		}
		return m
	}
	switch asStr(c["op"]) {
	case "is":
		return set([]string{asStr(c["string"])}), false, true
	case "in":
		return set(strs(c["strings"])), false, true
	case "is_not":
		return set([]string{asStr(c["string"])}), true, true
	case "not_in":
		return set(strs(c["strings"])), true, true
	}
	return nil, false, false
}

// bound is an end of an interval: a number, or -inf (inf -1), +inf (inf 1).
type bound struct {
	inf int
	v   *big.Rat
}

func (a bound) cmp(b bound) int {
	if a.inf != 0 || b.inf != 0 {
		switch {
		case a.inf < b.inf:
			return -1
		case a.inf > b.inf:
			return 1
		}
		return 0
	}
	return a.v.Cmp(b.v)
}

type interval struct {
	lo     bound
	loIn   bool
	hi     bound
	hiIn   bool
	broken bool // a number that is none
}

// condInterval is a numeric condition's interval; number overrides the condition's number when not nil.
func condInterval(c obj, number any) interval {
	if number == nil {
		number = c["number"]
	}
	n := dec(number)
	if truthy(c["number_max"]) && asStr(c["op"]) == ">" {
		n = dec(c["number_max"]) // an open boundary: the condition holds only above its whole range
	}
	if n == nil {
		return interval{broken: true}
	}
	x, lo, hi := bound{v: n}, bound{inf: -1}, bound{inf: 1}
	switch asStr(c["op"]) {
	case ">":
		return interval{x, false, hi, false, false}
	case ">=":
		return interval{x, true, hi, false, false}
	case "<":
		return interval{lo, false, x, false, false}
	case "<=":
		return interval{lo, false, x, true, false}
	case "==":
		return interval{x, true, x, true, false}
	}
	return interval{broken: true}
}

func overlap(x, y interval) bool {
	if x.broken || y.broken {
		return true
	}
	lo, loIn := x.lo, x.loIn
	if c := y.lo.cmp(lo); c > 0 || c == 0 && !y.loIn && loIn {
		lo, loIn = y.lo, y.loIn
	}
	hi, hiIn := x.hi, x.hiIn
	if c := y.hi.cmp(hi); c < 0 || c == 0 && !y.hiIn && hiIn {
		hi, hiIn = y.hi, y.hiIn
	}
	c := lo.cmp(hi)
	return c < 0 || c == 0 && loIn && hiIn
}

// pcond is a condition with what exclusive compares read once.
type pcond struct {
	c         obj
	attr, op  string
	number    bool
	iv, ivAV  interval // its interval; with number 0 (an attr_value condition)
	attrValue any
	hasAV     bool
	vals      map[string]bool
	neg, isV  bool
	key       string // canonical(c)
}

func parseCond(c obj) *pcond {
	p := &pcond{c: c, attr: asStr(c["attr"]), op: asStr(c["op"]), number: has(c, "number")}
	if p.number {
		p.iv = condInterval(c, nil)
	}
	if p.attrValue, p.hasAV = c["attr_value"]; p.hasAV {
		p.ivAV = condInterval(c, "0")
	}
	p.vals, p.neg, p.isV = condValues(c)
	return p
}

// exclusive reports two conditions that cannot both hold.
func exclusive(a, b obj) bool { return exclusiveP(parseCond(a), parseCond(b)) }

func exclusiveP(a, b *pcond) bool {
	if a.attr != b.attr {
		return false
	}
	if a.op == "has" && b.op == "lacks" || a.op == "lacks" && b.op == "has" {
		return jsonEqual(a.c["string"], b.c["string"])
	}
	if a.number && b.number {
		return !overlap(a.iv, b.iv)
	}
	if a.hasAV && jsonEqual(a.attrValue, b.c["attr_value"]) {
		// both compare attr with the same other attribute: compare attr - attr_value with 0
		if !b.hasAV {
			return !overlap(a.ivAV, condInterval(b.c, "0"))
		}
		return !overlap(a.ivAV, b.ivAV)
	}
	sa, na, oka := a.vals, a.neg, a.isV
	sb, nb, okb := b.vals, b.neg, b.isV
	if !oka || !okb {
		return false
	}
	subset := func(x, y map[string]bool) bool {
		for k := range x {
			if !y[k] {
				return false
			}
		}
		return true
	}
	switch {
	case !na && !nb:
		for k := range sa {
			if sb[k] {
				return false
			}
		}
		return true
	case !na && nb:
		return subset(sa, sb)
	case na && !nb:
		return subset(sb, sa)
	}
	return false
}

// ---------------------------------------------------------------- times

var (
	never   = time.Date(-100000, 1, 1, 0, 0, 0, 0, time.UTC)
	forever = time.Date(100000, 1, 1, 0, 0, 0, 0, time.UTC)
)

func dateOnly(s string) bool { return !strings.Contains(s, "T") }

// span is the interval [from, until) a rule (or book) is in effect; its zone is its time_zone.
func (r *ruleRun) span(where string, x obj) (time.Time, time.Time) {
	tz := asStr(x["time_zone"])
	lo, hi := never, forever
	if s, ok := x["effective_from"].(string); ok {
		t, err := ParseInstant(s, tz, false)
		if err != nil {
			r.add("%s: %v", where, err)
		} else {
			lo = t
		}
	}
	if s, ok := x["effective_until"].(string); ok {
		t, err := ParseInstant(s, tz, true)
		if err != nil {
			r.add("%s: %v", where, err)
		} else {
			hi = t
		}
	}
	return lo, hi
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// ---------------------------------------------------------------- prices

// pricedRule is a price rule for one meter, with what the pairwise check compares precomputed.
type pricedRule struct {
	r        obj
	meter    string
	when     []*pcond
	whenKeys map[string]bool // canonical forms of its conditions
	tariff   string          // what the rule charges
	lo, hi   time.Time
}

var tariffFields = []string{"price", "factor", "of", "of_units", "unpriced", "per", "minimum", "increment", "list_price",
	"max_billable", "minimum_unknown", "precision"}

// checkPrices: rules for one meter with equally many conditions that can hold together must agree.
func (r *ruleRun) checkPrices(where string, prices obj, ctx *lctx) {
	if len(prices) == 0 {
		return
	}
	bookTZ := asStr(prices["time_zone"])
	own := objs(prices["rules"])
	var rules []obj
	for _, x := range own {
		for _, m := range meterList(x["meter"]) {
			if bookTZ != "" && !has(x, "time_zone") {
				rules = append(rules, with(x, "meter", m, "time_zone", bookTZ))
			} else {
				rules = append(rules, with(x, "meter", m))
			}
		}
	}
	dated := func(x obj) []string {
		var out []string
		for _, k := range []string{"effective_from", "effective_until"} {
			if s, ok := x[k].(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	anyDateOnly := func(xs ...obj) bool {
		for _, x := range xs {
			for _, v := range dated(x) {
				if dateOnly(v) {
					return true
				}
			}
		}
		return false
	}
	if bookTZ != "" {
		zoned := []obj{prices}
		for _, x := range own {
			if !has(x, "time_zone") {
				zoned = append(zoned, x)
			}
		}
		if !anyDateOnly(zoned...) {
			r.add("%s: book has a time zone but no date-only instants", where)
		}
	}
	if lo, hi := r.span(where, prices); !lo.Before(hi) {
		r.add("%s: book ends before it starts", where)
	}
	for _, x := range own {
		if has(x, "time_zone") && !anyDateOnly(x) {
			r.add("%s: %s rule has a time zone but no date-only dates", where, pyStr(x["meter"]))
		}
	}
	prs := make([]*pricedRule, 0, len(rules))
	conds := map[unsafe.Pointer]*pcond{}
	for _, x := range rules {
		r.checkConditions(where, objs(x["when"]), ctx)
		p := &pricedRule{r: x, meter: asStr(x["meter"])}
		p.lo, p.hi = r.span(where, x)
		if !p.lo.Before(p.hi) {
			r.add("%s: %s rule ends before it starts", where, p.meter)
		}
		p.whenKeys = map[string]bool{}
		for _, c := range objs(x["when"]) {
			// a table's key conditions are one object for each of its columns' rules: read each once
			id := reflect.ValueOf(c).UnsafePointer()
			pc, ok := conds[id]
			if !ok {
				pc = parseCond(c)
				pc.key = canonical(c)
				conds[id] = pc
			}
			p.when = append(p.when, pc)
			p.whenKeys[pc.key] = true
		}
		var t strings.Builder
		for _, k := range tariffFields {
			v, ok := x[k]
			if !ok {
				t.WriteString("None")
			} else {
				t.WriteString(canonical(v))
			}
			t.WriteByte(0)
		}
		p.tariff = t.String()
		prs = append(prs, p)
	}
	for _, k := range []string{"adjustments", "allowances", "unbilled"} {
		for _, a := range objs(prices[k]) {
			r.checkConditions(where, objs(a["when"]), ctx)
		}
	}
	for _, p := range prs {
		for _, x := range strs(p.r["minimum_varies_by"]) {
			if !strings.HasPrefix(x, "parameters.") && r.registeredAttr(x) == nil {
				r.add("%s: %s minimum varies by unknown attr %s", where, p.meter, x)
			}
		}
	}
	// pairs of rules, by meter
	byMeter := map[string][]*pricedRule{}
	var order []string
	for _, p := range prs {
		if _, ok := byMeter[p.meter]; !ok {
			order = append(order, p.meter)
		}
		byMeter[p.meter] = append(byMeter[p.meter], p)
	}
	sameSet := func(a, b map[string]bool) bool {
		if len(a) != len(b) {
			return false
		}
		for k := range a {
			if !b[k] {
				return false
			}
		}
		return true
	}
	for _, m := range order {
		group := byMeter[m]
		for i, a := range group {
			for _, b := range group[i+1:] {
				if len(a.when) != len(b.when) || !jsonEqual(a.r["above"], b.r["above"]) {
					continue
				}
				excl := false
				for _, x := range a.when {
					for _, y := range b.when {
						if exclusiveP(x, y) {
							excl = true
						}
					}
				}
				if excl {
					continue
				}
				if !maxTime(a.lo, b.lo).Before(minTime(a.hi, b.hi)) {
					continue
				}
				union := map[string]bool{}
				extra := 0
				for k := range a.whenKeys {
					union[k] = true
				}
				for k := range b.whenKeys {
					if !a.whenKeys[k] {
						extra++
					}
					union[k] = true
				}
				if extra > 0 {
					lo, hi := maxTime(a.lo, b.lo), minTime(a.hi, b.hi)
					var cover []*pricedRule
					for _, x := range group {
						if jsonEqual(x.r["above"], a.r["above"]) && sameSet(x.whenKeys, union) {
							cover = append(cover, x)
						}
					}
					if covered(lo, hi, cover) {
						continue // rules on exactly both sets of conditions decide where both hold, at every shared moment
					}
				}
				if a.tariff != b.tariff {
					r.add("%s: %s has two rules that can both apply: %s / %s", where, m, pyRepr(a.r["when"]), pyRepr(b.r["when"]))
				}
			}
		}
	}
}

// covered reports whether the rules' times in effect together cover every moment from lo to hi.
func covered(lo, hi time.Time, rs []*pricedRule) bool {
	spans := make([][2]time.Time, len(rs))
	for i, x := range rs {
		spans[i] = [2]time.Time{x.lo, x.hi}
	}
	sort.Slice(spans, func(i, j int) bool {
		if !spans[i][0].Equal(spans[j][0]) {
			return spans[i][0].Before(spans[j][0])
		}
		return spans[i][1].Before(spans[j][1])
	})
	at := lo
	for _, s := range spans {
		if s[0].After(at) {
			break
		}
		at = maxTime(at, s[1])
		if !at.Before(hi) {
			return true
		}
	}
	return false
}

// registeredAttr is the registry attr a condition names: by its name, or a family (tool_options.*) by its prefix.
func (r *ruleRun) registeredAttr(name string) obj {
	attrs := asObj(r.reg["attrs"])
	if a, ok := attrs[name].(map[string]any); ok {
		return a
	}
	for _, k := range keys(attrs) {
		if strings.HasSuffix(k, ".*") && k != "parameters.*" && strings.HasPrefix(name, k[:len(k)-1]) && len(name) > len(k)-1 {
			return asObj(attrs[k])
		}
	}
	return nil
}

// checkConditions: every attribute is in the registry, its op fits the attribute's type, and its values are
// declared where the registry says (in ctx; a place the file cannot see is not checked).
func (r *ruleRun) checkConditions(where string, conds []obj, ctx *lctx) {
	for _, c := range conds {
		op := asStr(c["op"])
		if has(c, "boundary") && (op != ">" && op != "<" || !has(c, "number")) {
			r.add("%s: an unstated boundary needs op > or < against a number", where)
		}
		if has(c, "number_max") {
			mx, n := dec(c["number_max"]), dec(c["number"])
			if !has(c, "boundary") || mx == nil || n == nil || mx.Cmp(n) <= 0 {
				r.add("%s: number_max needs an unstated boundary and a value above number", where)
			}
		}
		if w, ok := c["window"].(string); ok {
			if tw, ok := ctx.known("provider.time_windows"); ok && !in(tw, w) {
				r.add("%s: condition on unknown time window %s", where, w)
			}
		}
		for _, k := range strs(asObj(c["time"])["except_calendars"]) {
			if cals, ok := ctx.known("provider.calendars"); ok && !in(cals, k) {
				r.add("%s: time window excepts unknown calendar %s", where, k)
			}
		}
		attr := asStr(c["attr"])
		names := strs(c["strings"])
		if s, ok := c["string"].(string); ok {
			names = []string{s}
		}
		if name, ok := strings.CutPrefix(attr, "parameters."); ok {
			if ctx == nil || ctx.params == nil {
				continue
			}
			prm, ok := ctx.params[name]
			if !ok {
				r.add("%s: condition on unknown parameter %s", where, name)
				continue
			}
			kind := ""
			if has(prm, "values") {
				kind = "string"
			} else if has(prm, "min") || has(prm, "max") {
				kind = "number"
			}
			if kind != "" && !in(condOps[kind], op) {
				r.add("%s: op %s does not fit parameter %s", where, op, name)
			}
			if has(prm, "values") {
				for _, n := range sortedSet(names) {
					if !valueIn(asArr(prm["values"]), n) {
						r.add("%s: condition on unknown value %s of parameter %s", where, n, name)
					}
				}
			}
			continue
		}
		if av, ok := c["attr_value"].(string); ok {
			for _, name := range []string{attr, av} {
				if other := r.registeredAttr(name); other == nil || asStr(other["type"]) != "number" {
					r.add("%s: attr_value condition on %s, which is no number attr", where, name)
				}
			}
		}
		a := r.registeredAttr(attr)
		if a == nil {
			r.add("%s: condition on unknown attr %s", where, attr)
			continue
		}
		if !in(condOps[asStr(a["type"])], op) {
			r.add("%s: op %s does not fit %s attr %s", where, op, asStr(a["type"]), attr)
		}
		if vk := asStr(a["values"]); vk != "" {
			if known, ok := ctx.known(vk); ok {
				for _, n := range sortedSet(names) {
					if !in(known, n) {
						r.add("%s: condition on unknown %s %s", where, attr, n)
					}
				}
			}
		}
	}
}

// sortedSet is a list's distinct strings, sorted.
func sortedSet(l []string) []string {
	m := map[string]bool{}
	var out []string
	for _, x := range l {
		if !m[x] {
			m[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

// checkMeters: meters are in the registry; a factor's meter is priced and no factor chain loops.
func (r *ruleRun) checkMeters(where string, prices obj) {
	if len(prices) == 0 {
		return
	}
	meters := asObj(r.reg["meters"])
	var rules []obj
	for _, x := range objs(prices["rules"]) {
		for _, m := range meterList(x["meter"]) {
			rules = append(rules, with(x, "meter", m))
		}
	}
	var named []string
	for _, x := range rules {
		named = append(named, asStr(x["meter"]))
	}
	for _, a := range objs(prices["adjustments"]) {
		named = append(named, strs(a["meters"])...)
	}
	for _, a := range objs(prices["allowances"]) {
		if has(a, "meters") {
			named = append(named, strs(a["meters"])...)
		} else if m := asStr(a["meter"]); m != "" {
			named = append(named, m)
		}
	}
	for _, k := range []string{"caps", "storage_billing", "equivalents"} {
		for _, a := range objs(prices[k]) {
			if m, ok := a["meter"].(string); ok {
				named = append(named, m)
			}
		}
	}
	for _, m := range sortedSet(named) {
		if !has(meters, m) {
			r.add("%s: unknown meter %s", where, m)
		}
	}
	for _, e := range objs(prices["equivalents"]) {
		if has(e, "effective_from") && has(e, "effective_until") {
			if lo, hi := r.span(where, e); !lo.Before(hi) {
				r.add("%s: equivalent %s ends before it starts", where, pyStr(e["label"]))
			}
		}
	}
	for _, x := range rules {
		m := asStr(x["meter"])
		unit := asStr(asObj(meters[m])["unit"])
		per, hasPer := x["per"]
		_, perStr := per.(string)
		if hasPer && unit == "duration" && !perStr {
			r.add("%s: %s per %s: a duration meter is priced per an ISO 8601 duration", where, m, pyStr(per))
		}
		if hasPer && unit == "character" && perStr {
			r.add("%s: %s per %s: a character meter is priced per a number", where, m, pyStr(per))
		}
		if hasPer && unit == "concurrency" && !perStr {
			r.add("%s: %s per %s: a concurrency meter is priced per an ISO 8601 duration (P1M)", where, m, pyStr(per))
		}
		if has(x, "precision") && unit != "duration" {
			r.add("%s: %s has a precision, which only a duration meter takes", where, m)
		}
		if (has(x, "billed_at") || has(x, "billed_with")) && m != "voices_created" {
			r.add("%s: %s says when it is billed (billed_at, billed_with), which only voices_created does", where, m)
		}
		for _, dl := range strs(x["billed_with"]) {
			if !r.dialect(dl) {
				r.add("%s: %s billed with unknown dialect %s", where, m, dl)
			}
		}
	}
	priced := map[string]bool{}
	for _, x := range rules {
		if has(x, "price") || has(x, "factor") || has(x, "of_units") {
			priced[asStr(x["meter"])] = true
		}
	}
	edges := map[string][]string{}
	var from []string
	for _, x := range rules {
		of, ok := x["of"].(string)
		if !ok {
			continue
		}
		m := asStr(x["meter"])
		if _, seen := edges[m]; !seen {
			from = append(from, m)
		}
		if !in(edges[m], of) {
			edges[m] = append(edges[m], of)
		}
		if !priced[of] {
			r.add("%s: %s is a factor of %s, which no rule prices", where, m, of)
		}
		if above, ok := x["above"]; ok && above != nil {
			found := false
			for _, y := range rules {
				if asStr(y["meter"]) == of && jsonEqual(y["above"], above) {
					found = true
					break
				}
			}
			if !found {
				r.add("%s: %s above %s is a factor of %s, which has no such tier", where, m, pyStr(above), of)
			}
		}
	}
	var loops func(m string, seen map[string]bool) bool
	loops = func(m string, seen map[string]bool) bool {
		for _, n := range edges[m] {
			if seen[n] {
				return true
			}
			seen[n] = true
			l := loops(n, seen)
			delete(seen, n)
			if l {
				return true
			}
		}
		return false
	}
	for _, m := range from {
		if loops(m, map[string]bool{m: true}) {
			r.add("%s: factor rules of %s loop", where, m)
		}
	}
}

// checkNames: names unique, at most one default, anchors strictly rising.
func (r *ruleRun) checkNames(where, label string, items any, key string, anchors bool) {
	var names []string
	defaults := 0
	var seq []int
	order := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	for _, x := range objs(items) {
		names = append(names, pyStr(x[key]))
		if truthy(x["default"]) {
			defaults++
		}
		if a, ok := x["anchor"]; ok {
			for i, o := range order {
				if o == asStr(a) {
					seq = append(seq, i)
				}
			}
		}
	}
	for _, n := range dups(names) {
		r.add("%s: %s %s twice", where, label, n)
	}
	if defaults > 1 {
		r.add("%s: %s has more than one default", where, label)
	}
	if anchors {
		for i := 1; i < len(seq); i++ {
			if seq[i] <= seq[i-1] {
				r.add("%s: %s anchors do not rise strictly", where, label)
				break
			}
		}
	}
}

// checkThinkingOff: can_turn_off agrees with the modes and levels; unsupported words are not listed ones.
func (r *ruleRun) checkThinkingOff(where string, th obj) {
	if len(th) == 0 {
		return
	}
	var off []string
	named := map[string]bool{}
	for _, x := range append(objs(th["modes"]), objs(th["levels"])...) {
		if asStr(x["thinks"]) == "no" {
			off = append(off, asStr(x["name"]))
		}
		named[asStr(x["name"])] = true
	}
	if len(off) > 0 && th["can_turn_off"] != true {
		r.add("%s: %s thinks no, so can_turn_off must be true", where, strings.Join(off, ", "))
	}
	for _, u := range objs(th["unsupported"]) {
		if named[asStr(u["word"])] && !truthy(u["endpoints"]) && !truthy(u["dialects"]) {
			r.add("%s: thinking word %s is both listed and unsupported", where, asStr(u["word"]))
		}
	}
}

// blocks are a file's capability blocks: itself, its apis blocks, its site listings and their apis blocks.
func blocks(m obj) []obj {
	out := []obj{m}
	out = append(out, objs(m["apis"])...)
	sites := objs(m["sites"])
	out = append(out, sites...)
	for _, x := range sites {
		out = append(out, objs(x["apis"])...)
	}
	return out
}

// checkHeaderlessDisplays: a thinking display with no wire value is turned on by a header alone.
func (r *ruleRun) checkHeaderlessDisplays(where string, m obj) {
	bs := blocks(m)
	headered := map[string]bool{}
	for _, b := range bs {
		for _, c := range objs(b["constraints"]) {
			if asStr(c["effect"]) == "needs_header" {
				headered[asStr(c["target"])] = true
			}
		}
	}
	for _, b := range bs {
		for _, d := range objs(asObj(b["thinking"])["display"]) {
			if d["wire_value"] == false && !headered["thinking.display."+asStr(d["name"])] {
				r.add("%s: thinking display %s has no wire value but no needs_header constraint turns it on", where, asStr(d["name"]))
			}
		}
	}
}

func (r *ruleRun) dialect(d string) bool        { return has(asObj(r.reg["dialects"]), d) }
func (r *ruleRun) registry(k, name string) bool { return has(asObj(r.reg[k]), name) }

// checkCapabilities: the vocabularies and name rules of one model file or apis block.
func (r *ruleRun) checkCapabilities(where string, d obj, ctx *lctx) {
	th := asObj(d["thinking"])
	r.checkNames(where, "mode", d["modes"], "name", false)
	r.checkNames(where, "thinking level", th["levels"], "name", true)
	r.checkNames(where, "thinking mode", th["modes"], "name", false)
	r.checkNames(where, "thinking display", th["display"], "name", false)
	r.checkNames(where, "cache lifetime", asObj(d["cache"])["lifetimes"], "name", false)
	r.checkNames(where, "image detail level", asObj(d["image"])["detail_levels"], "name", false)
	if c := asStr(th["control"]); c != "" && !r.registry("controls", c) {
		r.add("%s: unknown thinking control %s", where, c)
	}
	for _, l := range objs(th["levels"]) {
		for _, al := range objs(l["aliases"]) {
			for _, dl := range strs(al["dialects"]) {
				if !r.dialect(dl) {
					r.add("%s: level %s alias %s on unknown dialect %s", where, asStr(l["name"]), asStr(al["word"]), dl)
				}
			}
			for _, e := range strs(al["endpoints"]) {
				if ctx != nil && ctx.hasOwnEps && !in(ctx.ownEndpoints, e) {
					r.add("%s: level %s alias %s on unknown endpoint %s", where, asStr(l["name"]), asStr(al["word"]), e)
				}
			}
		}
	}
	if b := asStr(asObj(th["replay"])["billed_as"]); b != "" && !r.registry("meters", b) {
		r.add("%s: replay billed as unknown meter %s", where, b)
	}
	modes := objs(d["modes"])
	for _, md := range modes {
		for _, f := range strs(md["requires"]) {
			if !r.registry("account_features", f) {
				r.add("%s: mode %s requires unknown account feature %s", where, asStr(md["name"]), f)
			}
		}
		if fb := asStr(md["fallback_to"]); fb != "" && fb != "standard" {
			found := false
			for _, x := range modes {
				if asStr(x["name"]) == fb {
					found = true
				}
			}
			if !found {
				r.add("%s: mode %s falls back to unknown mode %s", where, asStr(md["name"]), fb)
			}
		}
	}
	r.checkMedia(where, d, ctx)
	tools := asObj(d["tools"])
	for _, side := range []string{"server", "client"} {
		r.checkNames(where, side+" tool", tools[side], "name", false)
		for _, b := range objs(tools[side]) {
			name := asStr(b["name"])
			if !r.registry("tools", name) {
				r.add("%s: unknown tool %s", where, name)
			}
			if rb := asStr(b["results_billed_as"]); rb != "" && !r.registry("meters", rb) {
				r.add("%s: tool %s results billed as unknown meter %s", where, name, rb)
			}
			for _, f := range strs(b["requires"]) {
				if !r.registry("account_features", f) {
					r.add("%s: tool %s requires unknown account feature %s", where, name, f)
				}
			}
			options := strs(b["options"])
			for _, o := range keys(asObj(b["option_limits"])) {
				if len(options) > 0 && !in(options, o) {
					r.add("%s: tool %s limits option %s, which is not one of its options", where, name, o)
				}
			}
		}
	}
	for _, x := range objs(asObj(d["cache"])["by_mode"]) {
		for _, f := range strs(x["requires"]) {
			if !r.registry("account_features", f) {
				r.add("%s: cache mode %s requires unknown account feature %s", where, asStr(x["mode"]), f)
			}
		}
	}
	for _, x := range objs(asObj(asObj(d["video"])["reference_video"])["encodings"]) {
		if has(x, "when") {
			r.add("%s: a reference video encoding has conditions (only output encodings do)", where)
			break
		}
	}
}

// ISO 15924 script codes (https://www.unicode.org/iso15924/iso15924-codes.html), Qaaa-Qabx private use included.
var iso15924 = func() map[string]bool {
	m := map[string]bool{}
	for _, s := range strings.Fields(`Adlm Afak Aghb Ahom Arab Aran Armi Armn Avst Bali Bamu Bass Batk Beng Bhks Blis Bopo Brah Brai Bugi Buhd
Cakm Cans Cari Cham Cher Chis Chrs Cirt Copt Cpmn Cprt Cyrl Cyrs Deva Diak Dogr Dsrt Dupl Egyd Egyh Egyp Elba Elym Ethi
Gara Geok Geor Glag Gong Gonm Goth Gran Grek Gujr Gukh Guru Hanb Hang Hani Hano Hans Hant Hatr Hebr Hira Hluw Hmng Hmnp
Hrkt Hung Inds Ital Jamo Java Jpan Jurc Kali Kana Kawi Khar Khmr Khoj Kitl Kits Knda Kore Kpel Krai Kthi Lana Laoo Latf
Latg Latn Leke Lepc Limb Lina Linb Lisu Loma Lyci Lydi Mahj Maka Mand Mani Marc Maya Medf Mend Merc Mero Mlym Modi Mong
Moon Mroo Mtei Mult Mymr Nagm Nand Narb Nbat Newa Nkdb Nkgb Nkoo Nshu Ogam Olck Onao Orkh Orya Osge Osma Ougr Palm Pauc
Pcun Pelm Perm Phag Phli Phlp Phlv Phnx Piqd Plrd Prti Psin Ranj Rjng Rohg Roro Runr Samr Sara Sarb Saur Sgnw Shaw Shrd
Shui Sidd Sidt Sind Sinh Sogd Sogo Sora Soyo Sund Sunu Sylo Syrc Syre Syrj Syrn Tagb Takr Tale Talu Taml Tang Tavt Tayo
Telu Teng Tfng Tglg Thaa Thai Tibt Tirh Tnsa Todr Tols Toto Tutg Ugar Vaii Visp Vith Wara Wcho Wole Xpeo Xsux Yezi Yiii
Zanb Zinh Zmth Zsye Zsym Zxxx Zyyy Zzzz`) {
		m[s] = true
	}
	for _, a := range "ab" {
		for b := 'a'; b <= 'z'; b++ {
			if a == 'a' || b <= 'x' {
				m["Qa"+string(a)+string(b)] = true
			}
		}
	}
	return m
}()

// inRange reports whether x is within a {min, max} object's bounds (absent bounds open).
func inRange(rng obj, x *big.Rat) bool {
	if lo := dec(rng["min"]); has(rng, "min") && (lo == nil || lo.Cmp(x) > 0) {
		return false
	}
	if hi := dec(rng["max"]); has(rng, "max") && (hi == nil || x.Cmp(hi) > 0) {
		return false
	}
	return true
}

// checkMedia: the audio, speech, transcription and embedding facts of one block. In an apis block or site
// listing (ctx's doc is the file's own facts) a voice or a dimension is checked against the block merged into
// the file.
func (r *ruleRun) checkMedia(where string, d obj, ctx *lctx) {
	var base obj
	if ctx != nil && !sameObj(ctx.doc, d) {
		base = ctx.doc
	}
	if ctx == nil {
		ctx = &lctx{}
	}
	view := func(k string, own obj) obj {
		if len(base) > 0 {
			return asObj(merge(base[k], own))
		}
		return own
	}
	au := asObj(d["audio"])
	for _, side := range []struct{ label, key string }{{"audio input format", "input_formats"}, {"audio output format", "output_formats"}} {
		var values []string
		for _, x := range objs(au[side.key]) {
			v := pyStr(x["value"])
			values = append(values, v)
			if !has(x, "format") && !has(x, "container") && !has(x, "codec") {
				r.add("%s: %s %s has neither a format nor a container or codec", where, side.label, v)
			}
			if f, ok := x["format"].(string); ok && !r.registry("audio_formats", f) {
				r.add("%s: %s %s is unknown format %s", where, side.label, v, f)
			}
			if c, ok := x["container"].(string); ok && !r.registry("audio_containers", c) {
				r.add("%s: %s %s has unknown container %s", where, side.label, v, c)
			}
			if c, ok := x["codec"].(string); ok && !r.registry("audio_codecs", c) {
				r.add("%s: %s %s has unknown codec %s", where, side.label, v, c)
			}
		}
		for _, v := range dups(values) {
			r.add("%s: %s %s twice", where, side.label, v)
		}
	}
	for _, b := range objs(au["when"]) {
		r.checkConditions(where, objs(b["when"]), ctx)
	}
	var methods []string
	for _, x := range objs(asObj(au["custom_voices"])["limits_by_method"]) {
		methods = append(methods, asStr(x["method"]))
	}
	for _, x := range dups(methods) {
		r.add("%s: custom voice limit for method %s twice", where, x)
	}
	va := view("audio", au)
	voices := strs(va["voices"])
	cv := asObj(va["custom_voices"])
	for _, x := range strs(asObj(au["custom_voices"])["id_patterns"]) {
		if _, err := regexp.Compile(x); err != nil {
			r.add("%s: custom voice id pattern %s does not compile: %v", where, x, err)
		}
	}
	var patterns []*regexp.Regexp
	for _, x := range strs(cv["id_patterns"]) {
		if re, err := regexp.Compile(x); err == nil {
			patterns = append(patterns, re)
		}
	}
	if truthy(au["no_preset_voices"]) && truthy(au["voices"]) {
		r.add("%s: no_preset_voices beside a list of voices", where)
	}
	// presets counted but not named: a default voice that is no custom id can be any of them
	unnamed := has(va, "preset_voice_count") && len(voices) == 0
	if dv := asStr(va["default_voice"]); dv != "" && (has(au, "default_voice") || has(au, "voices") || has(au, "custom_voices")) && !in(voices, dv) && !unnamed {
		matched := false
		for _, p := range patterns {
			if p.MatchString(dv) {
				matched = true
			}
		}
		if !matched {
			r.add("%s: default voice %s is neither one of its voices nor matched by a custom voice id pattern", where, dv)
		}
	}
	if has(au, "voice_languages") || has(au, "voices") {
		for _, v := range keys(asObj(va["voice_languages"])) {
			if !in(voices, v) {
				r.add("%s: voice languages for %s, which is not one of its voices", where, v)
			}
		}
	}
	sp := asObj(d["speech"])
	for _, b := range append([]obj{sp}, objs(sp["when"])...) {
		var scripts []string
		for _, w := range objs(asObj(b["billed_characters"])["weights"]) {
			scripts = append(scripts, asStr(w["script"]))
		}
		for _, x := range scripts {
			if !iso15924[x] {
				r.add("%s: billed character weight for %s, which is not an ISO 15924 script code", where, x)
			}
		}
		for _, x := range dups(scripts) {
			r.add("%s: billed character weight for %s twice", where, x)
		}
	}
	tr := asObj(d["transcription"])
	for _, b := range append(objs(sp["when"]), objs(tr["when"])...) {
		r.checkConditions(where, objs(b["when"]), ctx)
	}
	vt := view("transcription", tr)
	for _, b := range append([]obj{vt}, objs(vt["when"])...) {
		kw := asObj(b["keywords"])
		rng := asObj(kw["weights"])
		var extras []*big.Rat
		var spelled []string
		for _, x := range objs(kw["extra_weights"]) {
			if v := dec(x["value"]); v != nil {
				extras = append(extras, v)
				spelled = append(spelled, pyStr(x["value"]))
			}
		}
		for i, x := range extras {
			if len(rng) > 0 && inRange(rng, x) {
				r.add("%s: keyword extra weight %s is inside the weights range", where, spelled[i])
			}
		}
		var twice []string
		for i, x := range extras {
			n := 0
			for _, y := range extras {
				if x.Cmp(y) == 0 {
					n++
				}
			}
			if n > 1 && !in(twice, extras[i].RatString()) {
				twice = append(twice, extras[i].RatString())
				r.add("%s: keyword extra weight %s twice", where, spelled[i])
			}
		}
	}
	em := asObj(d["embedding"])
	if len(em) > 0 {
		for _, k := range keys(asObj(em["as_published"])) {
			if has(em, k) {
				r.add("%s: embedding.%s both as a count and as published", where, k)
			}
		}
		ve := view("embedding", em)
		dims, rng := asObj(ve["dimensions"]), asObj(ve["dimensions_range"])
		if len(dims) > 0 && len(rng) > 0 {
			r.add("%s: embedding dimensions both as a list and as a range", where)
		}
		if len(dims) > 0 && has(dims, "default") && !valueIn(asArr(dims["values"]), dims["default"]) {
			r.add("%s: embedding dimensions default %s is not one of its values", where, pyStr(dims["default"]))
		}
		for _, x := range asArr(ve["recommended_dimensions"]) {
			v := dec(x)
			if len(dims) > 0 && !valueIn(asArr(dims["values"]), x) || len(rng) > 0 && (v == nil || !inRange(rng, v)) {
				r.add("%s: recommended embedding dimensions %s outside its dimensions", where, pyStr(x))
			}
		}
		var words []string
		for _, x := range objs(ve["purposes"]) {
			words = append(words, asStr(x["word"]))
		}
		for _, w := range dups(words) {
			r.add("%s: embedding purpose %s twice", where, w)
		}
		for _, x := range objs(ve["purpose_prefixes"]) {
			if w := asStr(x["word"]); !in(words, w) && !r.registry("embedding_purposes", w) {
				r.add("%s: purpose prefix for %s, which is neither one of its purposes nor a registry purpose", where, w)
			}
		}
	}
}

// chatAudio reports whether a chat dialect's view of the model takes (side input) or gives (side output) audio.
func chatAudio(m obj, dialect, side string) bool {
	mods := m["modalities"]
	for _, a := range objs(m["apis"]) {
		if asStr(a["dialect"]) == dialect && truthy(a["modalities"]) {
			mods = merge(mods, a["modalities"])
		}
	}
	return in(strs(asObj(mods)[side]), "audio")
}

// the kinds of dialect that serve a model's task (the others serve its files, batches, listings or token counts)
var generationKinds = map[string]bool{"chat": true, "images": true, "image_prompts": true, "videos": true, "speech": true,
	"transcriptions": true, "embeddings": true}

// a task only a dialect of this kind, or a chat dialect with audio in or out, serves
var taskKinds = map[string]string{"text_to_speech": "speech", "speech_to_text": "transcriptions",
	"speech_translation": "transcriptions", "embedding": "embeddings"}

func (r *ruleRun) kind(d string) string { return asStr(asObj(asObj(r.reg["dialects"])[d])["kind"]) }

// checkKinds: tasks and blocks agree with the kinds of the dialects that serve them.
func (r *ruleRun) checkKinds(where string, m obj, dialects []string) {
	serves := []struct {
		block string
		ok    func(d string) bool
	}{
		{"speech", func(d string) bool { return r.kind(d) == "speech" || r.kind(d) == "chat" && chatAudio(m, d, "output") }},
		{"transcription", func(d string) bool {
			return r.kind(d) == "transcriptions" || r.kind(d) == "chat" && chatAudio(m, d, "input")
		}},
		{"embedding", func(d string) bool { return r.kind(d) == "embeddings" }},
	}
	tasks := strs(m["tasks"])
	var special []string
	for _, t := range tasks {
		if _, ok := taskKinds[t]; ok {
			special = append(special, t)
		}
	}
	if len(special) > 0 {
		for _, d := range dialects {
			k := r.kind(d)
			if !generationKinds[k] {
				continue
			}
			ok := false
			for _, t := range special {
				side := "input"
				if t == "text_to_speech" {
					side = "output"
				}
				if k == taskKinds[t] || k == "chat" && t != "embedding" && chatAudio(m, d, side) {
					ok = true
				}
			}
			if ok {
				continue
			}
			if k == "chat" && in(tasks, "chat") || (k == "images" || k == "image_prompts") &&
				(in(tasks, "image_generation") || in(tasks, "image_edit") || in(tasks, "layer_decomposition")) ||
				k == "videos" && (in(tasks, "video_generation") || in(tasks, "video_edit")) {
				continue
			}
			sorted := append([]string(nil), tasks...)
			sort.Strings(sorted)
			r.add("%s: dialect %s (%s) serves none of its tasks %s", where, d, k, strings.Join(sorted, ", "))
		}
	}
	type blk struct {
		dialect string
		b       obj
	}
	bs := []blk{{"", m}}
	for _, a := range objs(m["apis"]) {
		bs = append(bs, blk{asStr(a["dialect"]), a})
	}
	for _, x := range objs(m["sites"]) {
		bs = append(bs, blk{"", x})
	}
	for _, x := range objs(m["sites"]) {
		for _, a := range objs(x["apis"]) {
			bs = append(bs, blk{asStr(a["dialect"]), a})
		}
	}
	for _, b := range bs {
		ds := dialects
		if b.dialect != "" {
			ds = []string{b.dialect}
		}
		for _, s := range serves {
			if !has(b.b, s.block) || len(ds) == 0 {
				continue
			}
			ok := false
			for _, d := range ds {
				if s.ok(d) {
					ok = true
				}
			}
			if !ok {
				article := "a"
				if strings.ContainsRune("aeiou", rune(s.block[0])) {
					article = "an"
				}
				suffix := ""
				if b.dialect != "" {
					suffix = " (" + b.dialect + ")"
				}
				r.add("%s: %s %s block, but no dialect that serves it%s", where, article, s.block, suffix)
			}
		}
	}
}

// checkConstraints: constraint targets are model fields or names the file declares.
func (r *ruleRun) checkConstraints(where string, cs any, ctx *lctx) {
	for _, c := range objs(cs) {
		paths := []string{asStr(c["target"])}
		if w, ok := c["with"].(string); ok {
			paths = append(paths, w)
		}
		for _, path := range paths {
			head, rest, _ := strings.Cut(path, ".")
			switch {
			case head == "modes":
				if !in(ctx.vals["modes"], rest) {
					r.add("%s: constraint on unknown mode %s", where, rest)
				}
			case head == "parameters" && rest != "":
				if _, ok := ctx.params[rest]; ctx.params != nil && !ok {
					r.add("%s: constraint on unknown parameter %s", where, rest)
				}
			case head == "text_modes" && rest != "":
				if !in(ctx.vals["model.text_modes"], rest) {
					r.add("%s: constraint on unknown text mode %s", where, rest)
				}
			case head == "regions" && rest != "":
				if !in(ctx.vals["model.regions"], rest) {
					r.add("%s: constraint on unknown region %s", where, rest)
				}
			case head == "request_content":
				role, modality, _ := strings.Cut(rest, ".")
				if !(rest == "text" || r.registry("media_roles", role) && in([]string{"", "image", "video", "audio"}, modality)) {
					r.add("%s: constraint on unknown request content %s", where, rest)
				}
			case strings.HasPrefix(path, "structured_output.keyword_classes."):
				if k := strings.SplitN(path, ".", 3)[2]; !r.registry("keyword_classes", k) {
					r.add("%s: constraint on unknown keyword class %s", where, k)
				}
			default:
				if !r.c.pathOK(path) {
					r.add("%s: constraint target %s is not a model field", where, path)
				}
			}
		}
		if has(c, "min") && has(c, "max") {
			if lo, hi := dec(c["min"]), dec(c["max"]); lo != nil && hi != nil && lo.Cmp(hi) > 0 {
				r.add("%s: constraint min > max", where)
			}
		}
		r.checkConditions(where, objs(c["when"]), ctx)
	}
}

// checkAccess: access_conditions: any_of groups; the packs pack conditions name are the provider's; their conditions.
func (r *ruleRun) checkAccess(where string, acs any, prov obj, ctx *lctx) {
	packs := map[string]string{}
	for _, x := range objs(prov["packs"]) {
		packs[asStr(x["key"])] = asStr(x["kind"])
	}
	if ctx == nil {
		ctx = r.pctx[asStr(prov["key"])]
	}
	for _, a := range objs(acs) {
		group := []obj{a}
		if has(a, "any_of") {
			group = objs(a["any_of"])
		}
		for _, c := range group {
			r.checkConditions(where, objs(c["when"]), ctx)
			for _, k := range strs(c["packs"]) {
				kind, ok := packs[k]
				if !ok {
					r.add("%s: access condition names unknown pack %s", where, k)
				} else if kind != strings.TrimSuffix(asStr(c["kind"]), "_at_least") {
					r.add("%s: %s names pack %s of kind %s", where, asStr(c["kind"]), k, kind)
				}
			}
		}
	}
}

// ---------------------------------------------------------------- price books

// checkBooks: books are unique per site and currency, name declared sites, and name one wherever the provider
// has several. A price condition may name any region of the book's site (every site's, for a book of no site).
func (r *ruleRun) checkBooks(where string, books any, ctx *lctx, prov obj) {
	pk := asStr(prov["key"])
	var sites []string
	for _, s := range objs(prov["sites"]) {
		sites = append(sites, asStr(s["key"]))
	}
	seen := map[[2]string]bool{}
	for _, b := range objs(books) {
		bctx := ctx
		if _, ok := ctx.vals["model.regions"]; ok && len(sites) > 0 {
			regions := map[string]bool{}
			if s, ok := b["site"].(string); ok {
				for x := range r.siteRegions[[2]string{pk, s}] {
					regions[x] = true
				}
			} else {
				for _, s := range sites {
					for x := range r.siteRegions[[2]string{pk, s}] {
						regions[x] = true
					}
				}
			}
			bctx = ctx.clone().set("model.regions", keys(boolObj(regions)))
		}
		site, hasSite := b["site"].(string)
		if hasSite && !in(sites, site) {
			r.add("%s: prices for unknown site %s", where, site)
		}
		if !hasSite && len(sites) > 1 {
			r.add("%s: prices name no site though %s has several", where, pk)
		}
		k := [2]string{site, asStr(b["currency"])}
		if !hasSite {
			k[0] = "\x00"
		}
		if seen[k] {
			s := site
			if !hasSite {
				s = "None"
			}
			r.add("%s: two price books for site %s in %s", where, s, k[1])
		}
		seen[k] = true
		rules := append(append([]any{}, asArr(b["rules"])...), r.expandTables(where, b["tables"], true)...)
		full := with(b, "rules", rules)
		r.checkPrices(where, full, bctx)
		r.checkMeters(where, full)
	}
}

func boolObj(m map[string]bool) obj {
	out := make(obj, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

// checkTariffs: tariff semantics of the books' rules (tables expanded): applies_per channel only where owner
// states transcription.channels.billed each; max_billable_per wherever applies_per and max_billable both are;
// minimum, increment and max_billable of a duration meter written as ISO 8601 durations.
func (r *ruleRun) checkTariffs(where string, books any, owner obj) {
	each := asStr(asObj(asObj(owner["transcription"])["channels"])["billed"]) == "each"
	meters := asObj(r.reg["meters"])
	for _, b := range objs(books) {
		rules := append(append([]any{}, asArr(b["rules"])...), r.expandTables(where, b["tables"], false)...)
		for _, x := range objs(rules) {
			for _, m := range meterList(x["meter"]) {
				if asStr(x["applies_per"]) == "channel" && !each {
					r.add("%s: %s applies per channel, but transcription.channels.billed is not each", where, m)
				}
				if has(x, "applies_per") && has(x, "max_billable") && !has(x, "max_billable_per") {
					r.add("%s: %s applies per channel with max_billable but no max_billable_per", where, m)
				}
				if asStr(asObj(meters[m])["unit"]) == "duration" {
					for _, k := range []string{"minimum", "increment", "max_billable"} {
						if v, ok := x[k]; ok && !strings.HasPrefix(pyStr(v), "P") {
							r.add("%s: %s %s %s is not an ISO 8601 duration", where, m, k, pyStr(v))
						}
					}
				}
			}
		}
	}
}

// keyCondition is a table row's key value as conditions: a string is `is`, an array of strings `in`, an
// object any other op, an array of objects conditions that all hold.
func keyCondition(attr string, v any) []any {
	switch x := v.(type) {
	case string:
		return []any{obj{"attr": attr, "op": "is", "string": x}}
	case []any:
		if len(x) > 0 {
			if _, ok := x[0].(map[string]any); ok {
				out := make([]any, 0, len(x))
				for _, c := range objs(x) {
					out = append(out, with(c, "attr", attr))
				}
				return out
			}
		}
		if len(x) > 1 {
			return []any{obj{"attr": attr, "op": "in", "strings": x}}
		}
		if len(x) == 1 {
			return []any{obj{"attr": attr, "op": "is", "string": x[0]}}
		}
		return []any{obj{"attr": attr, "op": "in", "strings": x}}
	}
	return []any{with(asObj(v), "attr", attr)}
}

// expandTables is the rules price tables stand for (schema $defs.priceTable): one per row and column. With
// report false it leaves malformed rows unreported (another check reports them).
func (r *ruleRun) expandTables(where string, tables any, report bool) []any {
	var rules []any
	for _, t := range objs(tables) {
		columns := objs(t["columns"])
		tkeys := strs(t["keys"])
		for _, row := range objs(t["rows"]) {
			cells := asArr(row["cells"])
			if len(cells) != len(columns) {
				if report {
					r.add("%s: a price table row has %d cells for %d columns", where, len(cells), len(columns))
				}
				continue
			}
			var rowKeys []string
			for k := range row {
				if k != "cells" {
					rowKeys = append(rowKeys, k)
				}
			}
			sort.Strings(rowKeys)
			if !sameStrings(rowKeys, sortedSet(tkeys)) {
				if report {
					keyList := make([]any, len(rowKeys))
					for i, k := range rowKeys {
						keyList[i] = k
					}
					r.add("%s: a price table row keys %s, not %s", where, pyRepr(keyList), pyRepr(t["keys"]))
				}
				continue
			}
			var conds []any
			for _, k := range tkeys {
				if row[k] != nil {
					conds = append(conds, keyCondition(k, row[k])...)
				}
			}
			for i, c := range columns {
				rule := obj{}
				for _, k := range []string{"meter", "per", "above", "minimum", "increment", "precision"} {
					if v, ok := c[k]; ok {
						rule[k] = v
					}
				}
				for _, k := range []string{"effective_from", "effective_until", "time_zone"} {
					if v, ok := t[k]; ok {
						rule[k] = v
					}
				}
				for _, k := range []string{"promotional", "max_billable", "applies_per", "max_billable_per", "note"} {
					if v, ok := c[k]; ok {
						rule[k] = v
					}
				}
				switch cell := cells[i].(type) {
				case nil:
					rule["unpriced"] = true
					delete(rule, "minimum")
					delete(rule, "increment")
					delete(rule, "precision")
				case map[string]any:
					for k, v := range cell {
						rule[k] = v
					}
				default:
					rule["price"] = cell
				}
				when := append(append(append([]any{}, asArr(t["when"])...), asArr(c["when"])...), conds...)
				if len(when) > 0 {
					rule["when"] = when
				}
				rules = append(rules, rule)
			}
		}
	}
	return rules
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
