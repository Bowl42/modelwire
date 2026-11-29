package upstream

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
)

// spoken is a dialect the module speaks: its registry entry, its API and the paths it is served at.
type spoken struct {
	name  string
	entry catalog.DialectEntry
	api   dialect.Dialect
	paths []string
}

// lookup finds a dialect in the registry and among the registered APIs.
func lookup(name string) (spoken, error) {
	entry, ok := catalog.Vocabulary().Dialects[name]
	if !ok {
		return spoken{}, &Error{Err: ErrUnknownDialect, Dialect: name, Detail: "the registry defines no such dialect"}
	}
	if entry.NoCodec != nil {
		return spoken{}, &Error{Err: ErrUnknownDialect, Dialect: name,
			Detail: "catalogued without a codec (" + entry.NoCodec.Reason + ")"}
	}
	api, err := dialect.Lookup[dialect.Dialect](name)
	if err != nil {
		return spoken{}, &Error{Err: ErrUnknownDialect, Dialect: name,
			Detail: "no codec registered for it (import dialect/all or its package)"}
	}
	return spoken{name: name, entry: entry, api: api, paths: api.Paths()}, nil
}

// seg is one segment of a base URL's path: as the URL escapes it, and unescaped. Segments are compared
// unescaped and written back escaped, so tenant%2Fblue stays one segment and a%3Fb never becomes a query.
type seg struct{ raw, val string }

// splitPath splits an escaped path into its segments, trailing slashes aside: an empty segment inside it
// (team//blue) is kept, as a server may mount distinct paths there.
func splitPath(escaped string) ([]seg, bool) {
	escaped = strings.TrimRight(escaped, "/")
	if escaped == "" {
		return nil, true
	}
	var out []seg
	for _, r := range strings.Split(strings.TrimPrefix(escaped, "/"), "/") {
		v, err := url.PathUnescape(r)
		if err != nil {
			return nil, false
		}
		out = append(out, seg{r, v})
	}
	return out, true
}

// build writes a base URL from u's scheme and host and the segments, Path and RawPath agreeing, without a
// trailing slash.
func build(u *url.URL, segs []seg) string {
	out := url.URL{Scheme: u.Scheme, Host: u.Host}
	for _, s := range segs {
		out.Path += "/" + s.val
		out.RawPath += "/" + s.raw
	}
	return out.String()
}

func vals(segs []seg) string {
	var b []string
	for _, s := range segs {
		b = append(b, s.val)
	}
	return strings.Join(b, "/")
}

// codecSegments splits a codec path (unescaped, parameters in braces) into its segments.
func codecSegments(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// matchSegment reports whether a base segment fits a codec path segment: equal to a literal one; for one
// with a parameter ({model}:generateContent), the text around the parameter with something in its place.
func matchSegment(pattern, v string) bool {
	i, j := strings.IndexByte(pattern, '{'), strings.IndexByte(pattern, '}')
	if i < 0 || j < i {
		return pattern == v
	}
	pre, suf := pattern[:i], pattern[j+1:]
	return len(v) > len(pre)+len(suf) && strings.HasPrefix(v, pre) && strings.HasSuffix(v, suf)
}

// operation reports whether a codec path can be recognised at the end of a base: it has a segment other
// than a bare parameter ({model} alone fits any segment, so fal's queue paths say nothing).
func operation(ps []string) bool {
	return slices.ContainsFunc(ps, func(s string) bool { return !(strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}")) })
}

// tail returns how many segments of the longest of paths segs ends with: the URL of one of the
// operations, parameters filled in (v1beta/models/gemini-x:generateContent).
func tail(segs []seg, paths []string) int {
	best := 0
	for _, p := range paths {
		ps := codecSegments(p)
		if len(ps) == 0 || len(ps) > len(segs) || len(ps) <= best || !operation(ps) {
			continue
		}
		at := segs[len(segs)-len(ps):]
		ok := true
		for i := range ps {
			ok = ok && matchSegment(ps[i], at[i].val)
		}
		if ok {
			best = len(ps)
		}
	}
	return best
}

// othersAtTail lists the registered dialects of the same kind as sp, other than it, the URL of one of
// whose operations segs ends with, where none of sp's own does.
func othersAtTail(segs []seg, sp spoken) []string {
	if tail(segs, sp.paths) > 0 {
		return nil
	}
	var out []string
	for _, n := range dialect.Names() {
		if n == sp.name || catalog.Vocabulary().Kind(n) != sp.entry.Kind {
			continue
		}
		d, err := dialect.Lookup[dialect.Dialect](n)
		if err == nil && tail(segs, d.Paths()) > 0 {
			out = append(out, n)
		}
	}
	return out
}

// empty reports whether a base path has an empty segment inside it (team//blue).
func empty(segs []seg) bool {
	return slices.ContainsFunc(segs, func(s seg) bool { return s.raw == "" })
}

// repeated returns the first segment of segs that its predecessor repeats.
func repeated(segs []seg) (int, bool) {
	for i := 1; i < len(segs); i++ {
		if segs[i].val == segs[i-1].val {
			return i, true
		}
	}
	return 0, false
}

// overlap is how many segments the base ends with that some of the dialect's paths start with
// (dialect.DoubledSegment); agree is false where two paths overlap it differently.
func overlap(base string, paths []string) (n int, agree bool) {
	agree = true
	for _, p := range paths {
		s, ok := dialect.DoubledSegment(base, p)
		switch {
		case !ok:
		case n == 0:
			n = len(s)
		case len(s) != n:
			agree = false
		}
	}
	return n, agree
}

// version matches a path segment that names an API version: v1, v4, v1beta, v1.3, v1beta1.
var version = regexp.MustCompile(`^v[0-9]+(\.[0-9]+)*[a-z]*[0-9]*$`)

func hasVersion(segs []string) bool {
	return slices.ContainsFunc(segs, version.MatchString)
}

// versionConflict returns the version a base ends with and the other one the dialect's paths start with
// (a Gemini base at /v1, whose paths name v1beta themselves).
func versionConflict(segs []seg, paths []string) (string, string, bool) {
	if len(segs) == 0 || !version.MatchString(segs[len(segs)-1].val) {
		return "", "", false
	}
	last := segs[len(segs)-1].val
	for _, p := range paths {
		if ps := codecSegments(p); len(ps) > 0 && version.MatchString(ps[0]) && ps[0] != last {
			return last, ps[0], true
		}
	}
	return "", "", false
}

// checkBase finds what is wrong with a catalog base URL for a dialect: an empty or a repeated segment, the
// URL of an operation of the dialect's at its end, the URL of another same-kind dialect's operation, a
// version other than the one the dialect's paths name, or segments the dialect's paths start with again.
// The version rules of manual bases are not applied: the catalog's base is the publisher's fact.
func checkBase(base string, sp spoken) error {
	fail := func(err error, reason Reason, name string, candidates []string, detail string) error {
		return &Error{Err: err, Reason: reason, Dialect: sp.name, BaseURL: redact(base), Name: name, Candidates: candidates, Detail: detail}
	}
	u, err := url.Parse(base)
	if err != nil {
		return fail(ErrInvalidBase, "", "", nil, "it does not parse as a URL")
	}
	segs, ok := splitPath(u.EscapedPath())
	if !ok {
		return fail(ErrInvalidBase, "", "", nil, "a path segment does not unescape")
	}
	if empty(segs) {
		return fail(ErrInvalidBase, "", "", nil, "the base has an empty path segment (//)")
	}
	if i, ok := repeated(segs); ok {
		return fail(ErrDoubledSegment, "", segs[i].val, nil, "the base repeats it")
	}
	if n := tail(segs, sp.paths); n > 0 {
		return fail(ErrDoubledSegment, "", vals(segs[len(segs)-n:]), nil, "the base ends with an operation of the dialect")
	}
	if others := othersAtTail(segs, sp); len(others) > 0 {
		return fail(ErrDialectNotServed, "", "", others, "the base URL ends with an operation of another dialect of kind "+sp.entry.Kind)
	}
	if have, want, ok := versionConflict(segs, sp.paths); ok {
		return fail(ErrAmbiguousBase, ReasonVersionConflict, have, nil, "the base names version "+have+"; the dialect's paths name "+want+" themselves")
	}
	if n, _ := overlap(base, sp.paths); n > 0 {
		return fail(ErrDoubledSegment, "", vals(segs[len(segs)-n:]), nil, "the dialect's paths start with it")
	}
	return nil
}

// parseURL reads an absolute http or https URL with a host and no user information or placeholder, every
// path segment unescaping; its query and fragment are left out. Its errors name the URL redacted.
func parseURL(raw string) (*url.URL, []seg, error) {
	bad := func(detail string) error { return &Error{Err: ErrInvalidBase, BaseURL: redact(raw), Detail: detail} }
	s := strings.TrimSpace(raw)
	if strings.ContainsAny(s, "{}") {
		return nil, nil, bad("a manual base URL has no placeholders")
	}
	u, err := url.Parse(s)
	switch {
	case err != nil:
		return nil, nil, bad("it does not parse as a URL")
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, nil, bad("the scheme is http or https")
	case u.Host == "" || u.Opaque != "":
		return nil, nil, bad("no host")
	case u.User != nil:
		return nil, nil, bad("credentials do not go in the base URL")
	}
	segs, ok := splitPath(u.EscapedPath())
	if !ok {
		return nil, nil, bad("a path segment does not unescape")
	}
	return u, segs, nil
}

// parseBase reads a manual base URL: what parseURL reads, without a query or fragment.
func parseBase(raw string) (*url.URL, []seg, error) {
	u, segs, err := parseURL(raw)
	if err == nil && (u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "") {
		err = &Error{Err: ErrInvalidBase, BaseURL: redact(raw), Detail: "a base URL has no query or fragment"}
	}
	return u, segs, err
}

// redact hides what may be a secret in a URL as written, parsed or not: the user information before the
// host, and the values of the query and the fragment.
func redact(raw string) string {
	s := raw
	start := 0
	if i := strings.Index(s, "://"); i >= 0 {
		start = i + 3
	}
	end := len(s)
	if i := strings.IndexAny(s[start:], "/?#"); i >= 0 {
		end = start + i
	}
	if at := strings.LastIndexByte(s[start:end], '@'); at >= 0 {
		s = s[:start] + "REDACTED@" + s[start+at+1:]
	}
	q := strings.IndexAny(s, "?#")
	if q < 0 {
		return s
	}
	rest, frag, hasFrag := strings.Cut(s[q:], "#")
	out := s[:q]
	if strings.HasPrefix(rest, "?") {
		var parts []string
		for _, kv := range strings.Split(rest[1:], "&") {
			if k, _, ok := strings.Cut(kv, "="); ok {
				parts = append(parts, k+"=REDACTED")
			} else if kv != "" {
				parts = append(parts, "REDACTED")
			}
		}
		out += "?" + strings.Join(parts, "&")
	}
	if hasFrag && frag != "" {
		out += "#REDACTED"
	}
	return out
}

// documented are the base paths a dialect's definition puts its paths under: those of its publisher's
// endpoints serving it (placeholders kept), else the registry's base_path; none where neither says.
func documented(cat *catalog.Catalog, sp spoken) []string {
	var out []string
	if p, ok := cat.Provider(sp.entry.Publisher); ok {
		for _, s := range p.Sites {
			for _, e := range s.Endpoints {
				if rp := strings.TrimSuffix(rawPath(e.BaseURL), "/"); slices.Contains(e.Dialects, sp.name) && !slices.Contains(out, rp) {
					out = append(out, rp)
				}
			}
		}
	}
	if len(out) == 0 && sp.entry.BasePath != nil {
		out = append(out, sp.entry.BasePath.Path)
	}
	return out
}

// versionTail is a documented base path from its last version segment on (/api/paas/v4: v4;
// /api/v3/auc/bigmodel: v3/auc/bigmodel); nil where it has none.
func versionTail(doc []string) []string {
	for i := len(doc) - 1; i >= 0; i-- {
		if version.MatchString(doc[i]) {
			return doc[i:]
		}
	}
	return nil
}

// endsWith reports whether segs end with the codec-style segments t (placeholders fit any value).
func endsWith(segs []seg, t []string) bool {
	if len(t) > len(segs) {
		return false
	}
	at := segs[len(segs)-len(t):]
	for i := range t {
		if !matchSegment(t[i], at[i].val) {
			return false
		}
	}
	return true
}

// merge appends a documented base path to segs, the segments segs ends with and the path starts with
// counted once (/api + /api/v1: /api/v1); added is what it appended.
func merge(segs []seg, doc []string) (out []seg, added []string) {
	k := 0
	for n := min(len(segs), len(doc)); n >= 1; n-- {
		if slices.Equal(segVals(segs[len(segs)-n:]), doc[:n]) {
			k = n
			break
		}
	}
	out = slices.Clone(segs)
	for _, d := range doc[k:] {
		out = append(out, seg{raw: url.PathEscape(d), val: d})
	}
	return out, doc[k:]
}

// pathsVersioned reports whether every path of the dialect starts with a version segment (v1/messages,
// v1beta/models/...): its base then carries none.
func pathsVersioned(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		if ps := codecSegments(p); len(ps) == 0 || !version.MatchString(ps[0]) {
			return false
		}
	}
	return true
}

// normalise reads a manual base URL for a dialect; docs are the base paths the dialect's definition puts
// its paths under (documented).
//
// BaseExact keeps the base as typed, trailing slashes aside. Otherwise the base is read with the dialect's
// paths, and what that infers is a correction: an empty segment (team//blue), a segment the base repeats
// (/v1/v1), the URL of one of the dialect's operations it ends with (a pasted .../chat/completions,
// .../models/x:generateContent), or a run of segments it ends with and the dialect's paths start with (/v1
// before v1/messages; every path that overlaps it overlapping the same, else ReasonUnevenOverlap).
// BaseChecked and BaseRoot report corrections as ErrAmbiguousBase (ReasonCorrection), the corrected and
// the typed base the candidates; BaseCorrected makes them and lists them in Dialect.Changes. The URL of
// another same-kind dialect's operation at the end is ErrDialectNotServed.
//
// BaseRoot then appends the dialect's documented base path (merging what the base already ends with) and
// lists it in Changes; a dialect with none, several, or one with account placeholders is ErrAmbiguousBase
// (ReasonNoDocumentedBase, ReasonSeveralBases), and a root with a version segment the documented path does
// not account for (a root at /v1 for Ark's /api/v3) is ReasonVersionConflict.
//
// Then the mount: the base must be mounted where the dialect is documented (mountedAt: a catalog
// endpoint's full base path, the version segment ending the dialect's own documented base, or no version
// for a dialect documented at the root).
// A base not mounted so is ReasonVersionMissing (no version segment: /openai for the OpenAI shape) or
// ReasonVersionConflict (/foo/v4, Ark's at /v1, /v1beta/openai for Gemini). The error suggests no URL (a
// documented mount grafted onto the caller's prefix is a guess): it lists the documented mounts
// (Error.Mounts) and points at BaseExact. A version is never swapped.
func normalise(u *url.URL, segs []seg, sp spoken, docs, valid []string, mode BaseMode) (string, []Change, error) {
	typed := build(u, segs)
	if mode == BaseExact {
		return typed, nil, nil
	}
	fail := func(err error, reason Reason, name string, candidates []string, detail string) (string, []Change, error) {
		return "", nil, &Error{Err: err, Reason: reason, Dialect: sp.name, BaseURL: typed, Name: name, Candidates: candidates, Detail: detail}
	}
	// unmounted refuses a base mounted where the dialect is documented nowhere. It suggests no URL: a
	// documented mount grafted onto the caller's prefix is a guess the resolver cannot vouch for (a
	// self-hosted service at /h3/v1 serves no /h3/api/v1). It names the mounts instead.
	unmounted := func(reason Reason, name, detail string) (string, []Change, error) {
		return "", nil, &Error{Err: ErrAmbiguousBase, Reason: reason, Dialect: sp.name, BaseURL: typed, Name: name,
			Mounts: mountsShown(valid, rootOnly(docs)), Detail: detail + "; give the base the server documents for the dialect, or take it as it is (BaseExact, per dialect in Bases)"}
	}
	var changes []Change
	if empty(segs) {
		changes = append(changes, Change{Removed: "/", Reason: "the base had an empty segment (//)"})
		segs = slices.DeleteFunc(slices.Clone(segs), func(s seg) bool { return s.raw == "" })
	}
	for {
		i, ok := repeated(segs)
		if !ok {
			break
		}
		changes = append(changes, Change{Removed: segs[i].raw, Reason: "the base repeated it"})
		segs = slices.Delete(slices.Clone(segs), i, i+1)
	}
	if n := tail(segs, sp.paths); n > 0 {
		changes = append(changes, Change{Removed: rawJoin(segs[len(segs)-n:]), Reason: "the base ended with an operation of the dialect"})
		segs = segs[:len(segs)-n]
	}
	if others := othersAtTail(segs, sp); len(others) > 0 {
		return fail(ErrDialectNotServed, "", "", others, "the base URL ends with an operation of another dialect of kind "+sp.entry.Kind)
	}
	n, agree := overlap(build(u, segs), sp.paths)
	if !agree {
		return fail(ErrAmbiguousBase, ReasonUnevenOverlap, "", nil, "the base overlaps the dialect's paths in more than one way")
	}
	if n > 0 {
		changes = append(changes, Change{Removed: rawJoin(segs[len(segs)-n:]), Reason: "the dialect's paths start with it"})
		segs = segs[:len(segs)-n]
	}
	if len(changes) > 0 && mode != BaseCorrected {
		var what []string
		for _, c := range changes {
			what = append(what, c.Removed+" ("+c.Reason+")")
		}
		return fail(ErrAmbiguousBase, ReasonCorrection, "", []string{build(u, segs), typed}, "reading it for the dialect removes "+
			strings.Join(what, ", ")+"; give the base wanted, or accept corrections (BaseCorrected)")
	}
	var literals [][]string
	for _, d := range docs {
		if !strings.ContainsAny(d, "{}") {
			literals = append(literals, codecSegments(d))
		}
	}
	if mode == BaseRoot {
		switch {
		case len(docs) == 0:
			return fail(ErrAmbiguousBase, ReasonNoDocumentedBase, "", nil, "the dialect's documented base path is unknown; give its base URL (BaseURLs)")
		case len(literals) < len(docs):
			return fail(ErrAmbiguousBase, ReasonNoDocumentedBase, "", nil, "the dialect's documented base path holds account values; give its base URL (BaseURLs)")
		}
		var cands []string
		for _, d := range literals {
			m, _ := merge(segs, d)
			if c := build(u, m); !slices.Contains(cands, c) {
				cands = append(cands, c)
			}
		}
		if len(cands) > 1 {
			return fail(ErrAmbiguousBase, ReasonSeveralBases, "", cands, "the dialect documents several base paths; give its base URL (BaseURLs)")
		}
		merged, added := merge(segs, literals[0])
		if own := segVals(segs[:len(merged)-len(literals[0])]); hasVersion(own) {
			first := slices.IndexFunc(own, func(v string) bool { return version.MatchString(v) })
			return unmounted(ReasonVersionConflict, own[first],
				"the root names version "+own[first]+", which the dialect's documented base path "+docs[0]+" does not")
		}
		segs = merged
		if len(added) > 0 {
			changes = append(changes, Change{Added: "/" + rawJoin(segs[len(segs)-len(added):]), Reason: "the dialect's documented base path"})
		}
	}
	if mountedAt(segs, docs, valid) {
		return build(u, segs), changes, nil
	}
	vs := segVals(segs)
	if !hasVersion(vs) {
		return unmounted(ReasonVersionMissing, "", "the base ends with no base path the dialect is documented at")
	}
	// where the dialect's paths carry the version (its documented base is the root), the base's first
	// version segment is another dialect's base; else its last one is the mismatch
	at := len(vs) - 1
	for !version.MatchString(vs[at]) {
		at--
	}
	if rootOnly(docs) {
		at = slices.IndexFunc(vs, func(v string) bool { return version.MatchString(v) })
	}
	return unmounted(ReasonVersionConflict, vs[at], "the base names version "+vs[at]+" at a mount the dialect is documented at nowhere")
}

// mountedAt reports whether a manual base is mounted where the dialect is documented:
//   - ending with the full base path of some catalog endpoint serving the dialect, on any site, or with
//     its registry base_path (valid's non-root paths: /v1, /api/v3, /api/paas/v4, /v1beta/openai, ...;
//     a placeholder fits any segment), with no version segment before it where the dialect's publisher
//     documents it at the root;
//   - ending with the version segment that ends the dialect's own documented base path (docs: /api/v1
//     ends with v1, so a relay that drops /api serves OpenRouter's shape at /v1 or /x/v1; /api/paas/v4
//     with v4): the version is what the paths need, the leading segments are the server's own;
//   - or, where its publisher documents it at a server's root (docs all root: Anthropic, Gemini,
//     DashScope, MiniMax's native APIs), carrying no version segment, which its paths name themselves.
//
// Any other version-like ending is no mount (/foo/v4 for the OpenAI shape, whose documented base ends
// with v1). A catalog endpoint at a server's root (DeepSeek's OpenAI-shaped base) is a fact about that
// host, which a manual target never is (Lookup refuses it as official): on a host the catalog does not
// know, a bare base is no mount for a dialect whose documented mounts are not all root (relays serve the
// OpenAI shape at /v1/...).
func mountedAt(segs []seg, docs, valid []string) bool {
	for _, v := range valid {
		vs := codecSegments(v)
		if len(vs) == 0 || !endsWith(segs, vs) {
			continue
		}
		// for a dialect whose paths carry the version, a version before the mount is another dialect's
		// base (/v1/anthropic would send /v1/anthropic/v1/messages)
		if rootOnly(docs) && hasVersion(segVals(segs[:len(segs)-len(vs)])) {
			continue
		}
		return true
	}
	if n := len(segs); n > 0 && version.MatchString(segs[n-1].val) {
		for _, d := range docs {
			if ds := codecSegments(d); len(ds) > 0 && ds[len(ds)-1] == segs[n-1].val {
				return true
			}
		}
	}
	return rootOnly(docs) && !hasVersion(segVals(segs))
}

// rootOnly reports whether the dialect's publisher documents it at a server's root only.
func rootOnly(docs []string) bool {
	for _, d := range docs {
		if len(codecSegments(d)) > 0 {
			return false
		}
	}
	return len(docs) > 0
}

// mountsShown lists the base paths a manual base may be mounted at, for an error: a server's root as "/"
// (an empty base path) only where the dialect is documented at the root alone (root), for a catalog
// endpoint at a server's root is a fact about its host, no mount for a manual base (mountedAt).
func mountsShown(paths []string, root bool) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		switch {
		case p != "":
			out = append(out, p)
		case root:
			out = append(out, "/")
		}
	}
	return out
}

// valid are the base paths a manual base of the dialect may end with: those of every catalog endpoint
// serving it (OpenAI's /v1, Zhipu's /api/paas/v4, Ark's /api/v3, Gemini's /v1beta/openai, ...) and the
// documented ones.
func valid(cat *catalog.Catalog, sp spoken) []string {
	out := documented(cat, sp)
	for _, p := range providers(cat) {
		for _, s := range p.Sites {
			for _, e := range s.Endpoints {
				if rp := strings.TrimSuffix(rawPath(e.BaseURL), "/"); slices.Contains(e.Dialects, sp.name) && !slices.Contains(out, rp) {
					out = append(out, rp)
				}
			}
		}
	}
	return out
}

func rawJoin(segs []seg) string {
	var b []string
	for _, s := range segs {
		b = append(b, s.raw)
	}
	return strings.Join(b, "/")
}

func segVals(segs []seg) []string {
	var out []string
	for _, s := range segs {
		out = append(out, s.val)
	}
	return out
}

// rawPath is the path of a base URL as the catalog writes it, placeholders and all (a host placeholder
// keeps url.Parse from reading it).
func rawPath(base string) string {
	_, rest, ok := strings.Cut(base, "://")
	if !ok {
		return ""
	}
	i := strings.IndexByte(rest, '/')
	if i < 0 {
		return ""
	}
	p, _, _ := strings.Cut(rest[i:], "?")
	return p
}
