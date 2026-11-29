package upstream

import (
	"errors"
	"net/http"
	"slices"
	"sort"

	"github.com/Bowl42/modelwire/catalog"
)

// AuthPreset says how a manual target's dialects authenticate where its Auth names none.
type AuthPreset int

const (
	// NoPreset: every dialect needs its own entry in Auth.
	NoPreset AuthPreset = iota
	// NativeAuth: each dialect authenticates as its publisher defines it (registry publisher): the auth
	// of the publisher's endpoints serving the dialect, else of its sites (OpenAI-shaped dialects take
	// a bearer token, Gemini's x-goog-api-key, ...), in the order the publisher's pages give them
	// (Anthropic Messages: Authorization Bearer, then x-api-key). Every one is a candidate. The order is
	// the publisher's, a fact, and no recommendation for a relay: pick by kind (Dialect.AuthOfKind),
	// never by index, and give a relay that takes only x-api-key its own entry in Auth.
	NativeAuth
)

// BaseMode says how a manual base URL is read for each dialect (see ManualTarget).
type BaseMode int

const (
	// BaseChecked reads the base with the dialect's paths and corrects nothing: a base that would need
	// a correction (a segment removed) is ErrAmbiguousBase (ReasonCorrection), the corrected and the
	// typed base the candidates.
	BaseChecked BaseMode = iota
	// BaseCorrected makes the corrections and lists them in Dialect.Changes.
	BaseCorrected
	// BaseExact takes the base as typed, trailing slashes aside: any mount path that is a valid URL
	// path is kept, even one with an empty segment (/team//blue/v1), one that repeats a segment
	// (/team/team/v1) or one that ends with a segment the dialect's paths start with (a Chat relay
	// mounted at /v1/chat). No version is checked.
	BaseExact
	// BaseRoot takes the base as the server's root (https://relay.example.com, or a sub-path under which
	// the server mounts every dialect at its documented base path: /team for /team/v1 and /team/api/v3):
	// each dialect appends its documented base path (/v1 for the OpenAI shape, /api/v3 for Ark's,
	// nothing for Gemini's or Anthropic's, whose paths carry the version), listed in Dialect.Changes, so
	// one root serves dialects of several versions at once. Corrections are refused as in BaseChecked.
	// It is not for a relay that mounts a dialect at a path of its own choosing (an OpenAI face at
	// /h3/v1 beside others elsewhere): give that dialect's base in Bases, read exactly (BaseExact).
	BaseRoot
)

// ManualTarget is an upstream the catalog does not describe: a relay or a self-hosted server, with the
// base URL a user typed, the dialects to use there and how each authenticates. A host the catalog
// describes is refused (ErrOfficialEndpoint): resolve the catalog target Lookup gives instead.
type ManualTarget struct {
	// BaseURL is the base URL as typed: with or without the dialect's version segment, with or without
	// trailing slashes, even the full URL of an operation; see Mode. Its escapes are kept as typed.
	BaseURL string
	// Mode is how BaseURL is read for the dialects without an entry in Bases: BaseChecked (the zero
	// value), BaseCorrected, BaseExact or BaseRoot.
	Mode BaseMode
	// Bases gives, by dialect, a base of its own: its URL (empty: BaseURL) and the mode it is read in
	// (the zero value BaseChecked: a complete base, as for an account-specific Agent Platform base or a
	// relay serving one dialect under another path). One dialect may so be read exactly, or as a root,
	// while the others follow Mode.
	Bases map[string]DialectBase
	// Dialects are the dialects the server speaks there. Required.
	Dialects []string
	// Auth gives, by dialect, the ways requests authenticate (any one will do). A server that takes
	// requests unauthenticated (a local server) is given catalog.AuthNone alone; an empty list is an
	// error, as unknown is no answer. A dialect without an entry takes Preset's.
	Auth   map[string][]catalog.Auth
	Preset AuthPreset
	// RelayConventions opts in to a convention relays follow that no page of theirs states as a fact for
	// this server: where the target opens no models dialect, each dialect's models are listed by its
	// publisher's models dialect at the dialect's base (Anthropic's /v1/models, Gemini's
	// /v1beta/models, OpenAI's <base>/models), and a dialect whose publisher has none by openai.models at
	// the base of the target's first OpenAI-shaped dialect. The listing says so (ModelsByConvention).
	// Off by default.
	RelayConventions bool
	// Region is the region a signature names (aws_sigv4).
	Region string
	// Headers are the caller's own fixed headers, sent on every request (Dialect.CallerHeaders).
	Headers http.Header
}

// DialectBase is a dialect's own base in a ManualTarget: its URL (empty: the target's BaseURL) and the
// mode it is read in.
type DialectBase struct {
	URL  string
	Mode BaseMode
}

// The conventions RelayConventions applies, as Convention names them.
const (
	conventionOwnFace = "relays list a face's models with its publisher's models dialect at the face's base"
	conventionOpenAI  = "OpenAI-compatible relays list their models at GET <base>/models (openai.models) beside the OpenAI-shaped dialects"
)

func (t ManualTarget) resolve(cat *catalog.Catalog) (*Upstream, error) {
	if len(t.Dialects) == 0 {
		return nil, &Error{Err: ErrInvalidTarget, BaseURL: redact(t.BaseURL), Detail: "a manual target names its dialects"}
	}
	var errs []error
	for _, k := range sortedKeysOf(t.Auth) {
		if !slices.Contains(t.Dialects, k) {
			errs = append(errs, &Error{Err: ErrInvalidTarget, Dialect: k, Detail: "auth given for a dialect the target does not use"})
		}
	}
	for _, k := range sortedKeysOf(t.Bases) {
		if !slices.Contains(t.Dialects, k) {
			errs = append(errs, &Error{Err: ErrInvalidTarget, Dialect: k, Detail: "a base URL given for a dialect the target does not use"})
		}
	}
	up := &Upstream{Region: t.Region}
	for _, name := range t.Dialects {
		if slices.ContainsFunc(up.Dialects, func(d *Dialect) bool { return d.Name == name }) {
			continue
		}
		d, err := t.dialect(cat, name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		up.Dialects = append(up.Dialects, d)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	t.models(up)
	return up, nil
}

func (t ManualTarget) dialect(cat *catalog.Catalog, name string) (*Dialect, error) {
	own, ok := t.Bases[name]
	raw, mode := own.URL, own.Mode
	if raw == "" {
		raw = t.BaseURL
	}
	if !ok {
		mode = t.Mode
	}
	if raw == "" {
		return nil, &Error{Err: ErrInvalidBase, Dialect: name, Detail: "no base URL"}
	}
	u, segs, err := parseBase(raw)
	if err != nil {
		err.(*Error).Dialect = name
		return nil, err
	}
	if ms := matches(cat, u, segs); len(ms) > 0 {
		e := &Error{Err: ErrOfficialEndpoint, Dialect: name, BaseURL: build(u, segs), Matches: ms}
		for _, x := range ms {
			if r := x.Target.Region; t.Region != "" && r != "" && r != t.Region {
				e.Region, e.Detail = t.Region, "the host is in region "+r+", not the target's "+t.Region
			}
		}
		return nil, e
	}
	sp, err := lookup(name)
	if err != nil {
		return nil, err
	}
	auths, given := t.Auth[name]
	switch {
	case given:
		if len(auths) == 0 {
			return nil, &Error{Err: ErrNoAuth, Dialect: name,
				Detail: "an empty list; give catalog.AuthNone alone for a server that takes no credentials"}
		}
		for _, a := range auths {
			if err := validAuth(a); err != nil {
				err.(*Error).Dialect = name
				return nil, err
			}
			if a.Kind == catalog.AuthNone && len(auths) > 1 {
				return nil, &Error{Err: ErrInvalidAuth, Dialect: name, Auth: a.Kind, Detail: "none is its list's only way"}
			}
		}
	case t.Preset == NativeAuth:
		auths = nativeAuth(cat, sp)
	}
	if len(auths) == 0 {
		detail := "the target gives none for it (catalog.AuthNone alone says it takes none)"
		if t.Preset == NativeAuth {
			detail = "its publisher's definition gives none"
		}
		return nil, &Error{Err: ErrNoAuth, Dialect: name, Detail: detail}
	}
	base, changes, err := normalise(u, segs, sp, documented(cat, sp), valid(cat, sp), mode)
	if err != nil {
		return nil, err
	}
	return &Dialect{Name: name, Kind: sp.entry.Kind, BaseURL: base, Region: t.Region, Typed: build(u, segs), Changes: changes,
		Auth: slices.Clone(auths), Headers: sp.api.RequestHeaders(), CallerHeaders: canonical(t.Headers)}, nil
}

// models sets where a manual target's dialects' models are listed: by the models dialect the target
// opens; else, with RelayConventions, by each dialect's publisher's models dialect at its base, or by
// openai.models beside the target's first OpenAI-shaped dialect; else unknown.
func (t ManualTarget) models(up *Upstream) {
	for _, d := range up.Dialects {
		if d.Kind == catalog.KindModels {
			for _, x := range up.Dialects {
				x.Models = ModelList{How: ModelsByDialect, Dialect: d.Name, BaseURL: d.BaseURL, Auth: d.Auth, Region: t.Region}
			}
			return
		}
	}
	if !t.RelayConventions {
		return
	}
	var openai *Dialect
	for _, d := range up.Dialects {
		if catalog.Vocabulary().Dialects[d.Name].Publisher == "openai" {
			openai = d
			break
		}
	}
	for _, d := range up.Dialects {
		if m := modelsDialect(catalog.Vocabulary().Dialects[d.Name].Publisher); m != "" {
			d.Models = ModelList{How: ModelsByConvention, Dialect: m, BaseURL: d.BaseURL, Auth: d.Auth, Region: t.Region,
				Convention: conventionOwnFace}
			if m == "openai.models" {
				d.Models.Convention = conventionOpenAI
			}
		} else if openai != nil && modelsDialect("openai") != "" {
			d.Models = ModelList{How: ModelsByConvention, Dialect: "openai.models", BaseURL: openai.BaseURL, Auth: openai.Auth,
				Region: t.Region, Convention: conventionOpenAI}
		}
	}
}

// modelsDialect is the registered models dialect a publisher defines (anthropic.models, google.models,
// openai.models, openrouter.models); empty where it defines none or none is registered.
func modelsDialect(publisher string) string {
	if publisher == "" {
		return ""
	}
	var names []string
	for n, e := range catalog.Vocabulary().Dialects {
		if e.Kind == catalog.KindModels && e.Publisher == publisher {
			if _, err := lookup(n); err == nil {
				names = append(names, n)
			}
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// nativeAuth reads a dialect's publisher definition: the ways its endpoints serving the dialect
// authenticate (else its sites'), each once.
func nativeAuth(cat *catalog.Catalog, sp spoken) []catalog.Auth {
	p, ok := cat.Provider(sp.entry.Publisher)
	if !ok {
		return nil
	}
	var auths []catalog.Auth
	add := func(as []catalog.Auth) {
		for _, a := range as {
			if !accepts(auths, a) {
				auths = append(auths, a)
			}
		}
	}
	for i := range p.Sites {
		s := &p.Sites[i]
		for _, e := range s.Endpoints {
			if slices.Contains(e.Dialects, sp.name) {
				add(s.AuthFor(e, sp.name))
			}
		}
	}
	if len(auths) == 0 {
		for i := range p.Sites {
			add(p.Sites[i].Auth)
		}
	}
	return auths
}

func sortedKeysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
