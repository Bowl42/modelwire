package upstream

import (
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Bowl42/modelwire/catalog"
)

// MatchKind says how a URL matched an endpoint's base URL, best first.
type MatchKind int

const (
	// MatchExact: the URL's path is the base's.
	MatchExact MatchKind = iota
	// MatchUnversioned: the URL's path is the base's without its version suffix (open.bigmodel.cn/api/
	// coding/paas for .../api/coding/paas/v4; api.openai.com for .../v1).
	MatchUnversioned
	// MatchOperation: the URL's path extends the base's (a pasted operation URL).
	MatchOperation
	// MatchPrefix: the URL's path is the start of the base's (a host stored without the base's path).
	MatchPrefix
	// MatchHost: only the scheme and host match; the paths part.
	MatchHost
)

func (k MatchKind) String() string {
	return [...]string{"exact", "unversioned", "operation", "prefix", "host"}[k]
}

// Match is one catalog endpoint a URL belongs to. Target names the provider, the site, the region (from
// {region}, else the endpoint's only region) and the variables the URL gives, and the endpoint as a hint
// for its own dialects only (Target.Endpoints; none for an endpoint without a key, which the dialects
// resolve to by default): resolved for other dialects, the target picks each one's endpoint as it would
// with none named. Missing names the placeholders of the base the URL does not give (the path's where
// only the host or a prefix matched; fill them before resolving). Kind and Matched say how much of the
// URL matched: the base as matched (Base), its unversioned form, or the URL's own prefix.
type Match struct {
	Target  CatalogTarget
	Missing []string
	// Conflicts say what of the URL contradicts the endpoint: {region} read as two values, or as a region
	// the endpoint does not serve. Such a match is MatchHost, its region unknown: the URL is on the
	// provider's host, but no target of it can be read.
	Conflicts []string
	Kind      MatchKind
	// Endpoint is the endpoint's key ("" for one without a key); Base its base URL as the catalog writes
	// it; Matched the part of the URL's path that matched.
	Endpoint, Base, Matched string
}

// Lookup finds the catalog endpoints a URL belongs to, ranked: exact matches, then unversioned ones,
// then the bases the URL extends (longest first), then the bases the URL's path starts (the longest
// matched path first), then the endpoints on the URL's host alone. The scheme and host are compared in
// any case, the path exactly; the query and fragment are left out. None where the host is not
// catalogued; an *Error wrapping ErrInvalidBase where the URL does not parse.
func Lookup(cat *catalog.Catalog, rawURL string) ([]Match, error) {
	u, segs, err := parseURL(rawURL)
	if err != nil {
		return nil, err
	}
	return matches(cat, u, segs), nil
}

// matches is Lookup of a parsed URL.
func matches(cat *catalog.Catalog, u *url.URL, segs []seg) []Match {
	origin := u.Scheme + "://" + u.Host
	type ranked struct {
		m     Match
		score int
	}
	// A host some endpoint writes literally is that endpoint's: a template whose placeholder would
	// capture one of its labels (Alibaba's {workspace_id} host and its trial and plan hosts) does not
	// match it.
	literal := false
	for _, p := range providers(cat) {
		for _, s := range p.Sites {
			for _, e := range s.Endpoints {
				if t := templateOf(e.BaseURL); len(t.origin.names) == 0 {
					_, ok := t.origin.match(origin)
					literal = literal || ok
				}
			}
		}
	}
	var out []ranked
	for _, p := range providers(cat) {
		for si := range p.Sites {
			s := &p.Sites[si]
			for _, e := range s.Endpoints {
				t := templateOf(e.BaseURL)
				if literal && len(t.origin.names) > 0 {
					continue
				}
				ov, ok := t.origin.match(origin)
				if !ok {
					continue
				}
				kind, k, pv := t.matchPath(segs)
				m := matchOf(p, s, e, append(ov, pv...), t.allNames())
				if len(m.Conflicts) > 0 { // still on an official host, whatever the captures say
					kind, k = MatchHost, 0
				}
				m.Kind, m.Endpoint, m.Base = kind, e.Key, e.BaseURL
				m.Matched = "/" + strings.Join(segVals(segs[:min(k, len(segs))]), "/")
				score := k
				if kind <= MatchOperation {
					score = len(literalOf(e.BaseURL))
				}
				out = append(out, ranked{m, score})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].m.Kind != out[j].m.Kind {
			return out[i].m.Kind < out[j].m.Kind
		}
		return out[i].score > out[j].score
	})
	ms := make([]Match, len(out))
	for i, r := range out {
		ms[i] = r.m
	}
	return ms
}

func providers(cat *catalog.Catalog) []*catalog.Provider {
	keys := make([]string, 0, len(cat.Providers))
	for k := range cat.Providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*catalog.Provider, len(keys))
	for i, k := range keys {
		out[i] = cat.Providers[k]
	}
	return out
}

var placeholder = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)

// literalOf is a base URL without its placeholders: what a match of it shares with the URL for sure.
func literalOf(base string) string { return placeholder.ReplaceAllString(base, "") }

// value is a placeholder's value a match read.
type value struct{ name, v string }

// origin is a base URL template's scheme and host, compared in any case.
type origin struct {
	text  string
	names []string
}

// patterns caches the patterns origins compile to: the catalog's base URLs are few and fixed.
var patterns sync.Map

func (o origin) match(s string) ([]value, bool) {
	var re *regexp.Regexp
	if x, ok := patterns.Load(o.text); ok {
		re = x.(*regexp.Regexp)
	} else {
		var b strings.Builder
		b.WriteString("^(?i)")
		last := 0
		for _, m := range placeholder.FindAllStringIndex(o.text, -1) {
			b.WriteString(regexp.QuoteMeta(o.text[last:m[0]]))
			b.WriteString(`([A-Za-z0-9_-]+)`)
			last = m[1]
		}
		b.WriteString(regexp.QuoteMeta(o.text[last:]) + "$")
		re = regexp.MustCompile(b.String())
		patterns.Store(o.text, re)
	}
	sub := re.FindStringSubmatch(s)
	if sub == nil {
		return nil, false
	}
	out := make([]value, len(o.names))
	for i, n := range o.names {
		out[i] = value{n, sub[i+1]}
	}
	return out, true
}

// template is a base URL template: its origin, and its path's segments (a placeholder may stand for a
// whole segment or a part of one).
type template struct {
	origin origin
	path   []string
}

func templateOf(base string) template {
	base = strings.TrimSuffix(base, "/")
	o, path := base, ""
	if i := strings.Index(base, "://"); i >= 0 {
		if j := strings.IndexByte(base[i+3:], '/'); j >= 0 {
			o, path = base[:i+3+j], base[i+3+j:]
		}
	}
	var names []string
	for _, m := range placeholder.FindAllStringSubmatch(o, -1) {
		names = append(names, m[1])
	}
	return template{origin: origin{o, names}, path: codecSegments(path)}
}

// allNames are the template's placeholders, the origin's then the path's.
func (t template) allNames() []string {
	out := slices.Clone(t.origin.names)
	for _, s := range t.path {
		if m := placeholder.FindStringSubmatch(s); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

// matchPath matches a URL's path segments against the template's, segment by segment (literals exactly,
// a placeholder's segment by its text around it), and says how: the kind, how many segments matched,
// and the placeholders' values read.
func (t template) matchPath(segs []seg) (MatchKind, int, []value) {
	var vals []value
	k := 0
	for k < len(t.path) && k < len(segs) {
		v, ok := segmentValue(t.path[k], segs[k].val)
		if !ok {
			break
		}
		if v != nil {
			vals = append(vals, *v)
		}
		k++
	}
	switch {
	case k == len(t.path) && k == len(segs):
		return MatchExact, k, vals
	case k == len(t.path):
		return MatchOperation, k, vals
	case k == len(segs):
		if tail := versionTail(t.path); len(tail) > 0 && len(tail) == len(t.path)-k && !strings.ContainsAny(strings.Join(tail, ""), "{}") {
			return MatchUnversioned, k, vals
		}
		return MatchPrefix, k, vals
	}
	return MatchHost, 0, nil
}

// segmentValue matches a URL path segment against a template segment: equal to a literal one; for one
// with a placeholder, the text around it with a value in its place, which it returns.
func segmentValue(pattern, v string) (*value, bool) {
	m := placeholder.FindStringSubmatchIndex(pattern)
	if m == nil {
		return nil, pattern == v
	}
	pre, suf := pattern[:m[0]], pattern[m[1]:]
	if len(v) <= len(pre)+len(suf) || !strings.HasPrefix(v, pre) || !strings.HasSuffix(v, suf) {
		return nil, false
	}
	x := v[len(pre) : len(v)-len(suf)]
	if strings.ContainsAny(x, "/?#") {
		return nil, false
	}
	return &value{pattern[m[2]:m[3]], x}, true
}

// matchOf makes the match of an endpoint from the values read and the names of all its placeholders:
// the region and the variables, the rest Missing, and the endpoint as a hint for its dialects. A region
// read twice with two values, or one the endpoint does not serve, is a Conflict: the region is left
// unknown.
func matchOf(p *catalog.Provider, s *catalog.Site, e catalog.Endpoint, vals []value, names []string) Match {
	m := Match{Target: CatalogTarget{Provider: p.Key, Site: s.Key}}
	for _, v := range vals {
		if v.name == "region" {
			r := strings.ToLower(v.v)
			if m.Target.Region != "" && m.Target.Region != r {
				m.Conflicts = append(m.Conflicts, "region read as "+m.Target.Region+" and "+r)
			}
			m.Target.Region = r
			continue
		}
		if m.Target.Variables == nil {
			m.Target.Variables = map[string]string{}
		}
		m.Target.Variables[v.name] = v.v
	}
	switch {
	case len(m.Conflicts) > 0:
		m.Target.Region = ""
	case m.Target.Region != "" && !slices.Contains(e.Regions, m.Target.Region):
		m.Conflicts = append(m.Conflicts, "region "+m.Target.Region+" is not one the endpoint serves")
		m.Target.Region = ""
	case m.Target.Region == "" && len(e.Regions) == 1:
		m.Target.Region = e.Regions[0]
	}
	for _, n := range names {
		if n == "region" && m.Target.Region != "" || slices.Contains(m.Missing, n) {
			continue
		}
		if _, ok := m.Target.Variables[n]; !ok {
			m.Missing = append(m.Missing, n)
		}
	}
	m.Target.Endpoints = map[string]string{}
	for _, d := range e.Dialects {
		m.Target.Endpoints[d] = e.Key
	}
	return m
}

// String names a match: the target, the endpoint, how it matched and what.
func (m Match) String() string {
	s := m.Target.Provider + "/" + m.Target.Site + "/" + m.Endpoint
	if m.Target.Region != "" {
		s += " (" + m.Target.Region + ")"
	}
	s += " " + m.Kind.String() + " " + m.Matched + " of " + m.Base
	if len(m.Missing) > 0 {
		s += ", missing " + strings.Join(m.Missing, ", ")
	}
	if len(m.Conflicts) > 0 {
		s += ", " + strings.Join(m.Conflicts, "; ")
	}
	return s
}
