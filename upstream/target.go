package upstream

import (
	"errors"
	"net/http"
	"slices"

	"github.com/Bowl42/modelwire/catalog"
)

// CatalogTarget is an upstream the catalog describes: a provider's site, the region requests go to, the
// account's values of the endpoints' variables, and optionally one endpoint and some of the dialects.
type CatalogTarget struct {
	Provider string
	// Site is the site's key; empty: the provider's only site, or the only one serving the region, the
	// endpoint and the dialects named (ErrAmbiguousTarget, ReasonSiteChoice, where several do).
	Site string
	// Region is a region of the site; empty for requests that name none.
	Region string
	// Endpoints names, by dialect, the endpoint (its key) a dialect's requests go to; Endpoint names the
	// one for every dialect without an entry. A dialect with neither goes to the site's endpoint serving
	// it for the region (catalog.Site.Endpoint) among those with no stated purpose; where several do
	// (Alibaba's workspace and shared domains), or only endpoints with a purpose do, it goes to none: ErrAmbiguousTarget
	// (ReasonEndpointChoice) lists their keys. Lookup fills Endpoints with the endpoint a URL matched,
	// for that endpoint's dialects only: the target's other dialects resolve on their own. Its keys are
	// registry dialect names (one the target does not use is allowed; one the registry lacks is
	// ErrUnknownDialect).
	Endpoints map[string]string
	Endpoint  string
	// Variables are the values of the endpoints' variables ({workspace_id}, {project}).
	Variables map[string]string
	// Dialects are the dialects used; empty: every dialect served (by the endpoint, else by the site for
	// the region) that a registered codec speaks.
	Dialects []string
	// Headers are the caller's own fixed headers, sent on every request (Dialect.CallerHeaders).
	Headers http.Header
}

func (t CatalogTarget) resolve(cat *catalog.Catalog) (*Upstream, error) {
	p, ok := cat.Provider(t.Provider)
	if !ok {
		return nil, &Error{Err: ErrInvalidTarget, Provider: t.Provider, Detail: "no such provider"}
	}
	s, err := t.site(p)
	if err != nil {
		return nil, err
	}
	at := &Error{Provider: p.Key, Site: s.Key, Region: t.Region}
	if t.Region != "" && !slices.Contains(s.Regions, t.Region) {
		e := *at
		e.Err, e.Candidates = ErrRegionNotServed, s.Regions
		return nil, &e
	}
	var keys []string
	for _, e := range s.Endpoints {
		keys = append(keys, e.Key)
	}
	for _, d := range sortedKeysOf(t.Endpoints) {
		if _, ok := catalog.Vocabulary().Dialects[d]; !ok {
			e := *at
			e.Err, e.Dialect, e.Detail = ErrUnknownDialect, d, "Endpoints names an endpoint for it, but the registry defines no such dialect"
			return nil, &e
		}
	}
	for _, k := range t.named() {
		if endpointByKey(s, k) == nil {
			e := *at
			e.Err, e.Endpoint, e.Candidates, e.Detail = ErrInvalidTarget, k, keys, "no such endpoint"
			return nil, &e
		}
	}
	names, listed := t.Dialects, len(t.Dialects) == 0
	if listed {
		names = t.served(s)
	}
	u := &Upstream{Provider: p.Key, Site: s.Key, Region: t.Region}
	var errs []error
	for _, name := range names {
		sp, err := lookup(name)
		if err != nil {
			if !listed { // a catalogued dialect no registered codec speaks is left out of the list
				errs = append(errs, at.with(err))
			}
			continue
		}
		d, err := t.dialect(s, t.pinned(s, name), sp)
		if err != nil {
			errs = append(errs, at.with(err))
			continue
		}
		u.Dialects = append(u.Dialects, d)
	}
	if len(errs) == 0 && len(u.Dialects) == 0 {
		e := *at
		e.Err, e.Endpoint, e.Detail = ErrDialectNotServed, t.Endpoint, "no dialect served there has a registered codec, or only endpoints with a stated purpose serve them"
		errs = append(errs, &e)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return u, nil
}

// site is the target's site: the one named; else the provider's only one; else the only site that serves
// the region, the endpoint and every dialect named (ErrAmbiguousTarget where several do).
func (t CatalogTarget) site(p *catalog.Provider) (*catalog.Site, error) {
	var keys []string
	for _, x := range p.Sites {
		keys = append(keys, x.Key)
	}
	if t.Site != "" || len(p.Sites) == 1 {
		if s, ok := p.Site(t.Site); ok {
			return s, nil
		}
		return nil, &Error{Err: ErrInvalidTarget, Provider: p.Key, Site: t.Site, Candidates: keys, Detail: "no such site"}
	}
	var fit []*catalog.Site
	for i := range p.Sites {
		s := &p.Sites[i]
		ok := t.Region == "" || slices.Contains(s.Regions, t.Region)
		for _, k := range t.named() {
			ok = ok && endpointByKey(s, k) != nil
		}
		for _, d := range t.Dialects {
			ok = ok && slices.ContainsFunc(s.Endpoints, func(e catalog.Endpoint) bool { return slices.Contains(e.Dialects, d) })
		}
		if ok {
			fit = append(fit, s)
		}
	}
	switch len(fit) {
	case 1:
		return fit[0], nil
	case 0:
		return nil, &Error{Err: ErrInvalidTarget, Provider: p.Key, Region: t.Region, Endpoint: t.Endpoint, Candidates: keys,
			Detail: "no site serves the region, endpoint and dialects named"}
	}
	var cands []string
	for _, s := range fit {
		cands = append(cands, s.Key)
	}
	return nil, &Error{Err: ErrAmbiguousTarget, Reason: ReasonSiteChoice, Provider: p.Key, Candidates: cands,
		Detail: "several sites serve what the target names; name one"}
}

// with fills in where err (or each error it joins) was found, from at, where it does not say.
func (at *Error) with(err error) error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, x := range j.Unwrap() {
			at.with(x)
		}
		return err
	}
	e, ok := err.(*Error)
	if !ok {
		return err
	}
	for _, f := range [][2]*string{{&e.Provider, &at.Provider}, {&e.Site, &at.Site}, {&e.Endpoint, &at.Endpoint},
		{&e.Region, &at.Region}, {&e.Dialect, &at.Dialect}} {
		if *f[0] == "" {
			*f[0] = *f[1]
		}
	}
	return e
}

// named lists the endpoint keys the target names, Endpoint first, each once.
func (t CatalogTarget) named() []string {
	var out []string
	if t.Endpoint != "" {
		out = append(out, t.Endpoint)
	}
	for _, d := range sortedKeysOf(t.Endpoints) {
		if k := t.Endpoints[d]; k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

func endpointByKey(s *catalog.Site, key string) *catalog.Endpoint {
	for i := range s.Endpoints {
		if s.Endpoints[i].Key == key {
			return &s.Endpoints[i]
		}
	}
	return nil
}

// pinned is the endpoint the target names for a dialect: its entry in Endpoints, else Endpoint; nil for
// none.
func (t CatalogTarget) pinned(s *catalog.Site, dialect string) *catalog.Endpoint {
	k := t.Endpoints[dialect]
	if k == "" {
		k = t.Endpoint
	}
	if k == "" {
		return nil
	}
	return endpointByKey(s, k)
}

// served lists the dialects a target without Dialects uses, in the catalog's order: Endpoint's, else
// those the site serves for the region by default (some endpoint with no stated purpose), and those
// Endpoints names an endpoint for that serves them.
func (t CatalogTarget) served(s *catalog.Site) []string {
	var out []string
	if e := endpointByKey(s, t.Endpoint); t.Endpoint != "" && e != nil {
		out = slices.Clone(e.Dialects)
	} else {
		for _, e := range s.Endpoints {
			for _, d := range e.Dialects {
				if c := choices(s, d, t.Region); !slices.Contains(out, d) && len(c) > 0 && !(len(c) == 1 && billing(c[0])) {
					out = append(out, d)
				}
			}
		}
	}
	for _, d := range sortedKeysOf(t.Endpoints) {
		if e := endpointByKey(s, t.Endpoints[d]); e != nil && slices.Contains(e.Dialects, d) && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// endpointFor is the endpoint serving a dialect for the target's region: the one the target names for it,
// else the site's that has no stated purpose (see choices).
func (t CatalogTarget) endpointFor(s *catalog.Site, fixed *catalog.Endpoint, sp spoken) (catalog.Endpoint, error) {
	at := &Error{Dialect: sp.name}
	if fixed != nil {
		at.Endpoint = fixed.Key
	}
	var regions []string // the regions an endpoint serving the dialect lists
	serving := false
	for _, e := range s.Endpoints {
		if slices.Contains(e.Dialects, sp.name) {
			serving = true
			regions = append(regions, e.Regions...)
		}
	}
	notServed := func(fixed *catalog.Endpoint) error {
		e := *at
		e.Err = ErrDialectNotServed
		for _, x := range s.Endpoints {
			if fixed != nil && x.Key != fixed.Key {
				continue
			}
			for _, d := range x.Dialects {
				if catalog.Vocabulary().Kind(d) == sp.entry.Kind && !slices.Contains(e.Candidates, d) {
					e.Candidates = append(e.Candidates, d)
				}
			}
		}
		return &e
	}
	regionErr := func(listed []string) error {
		e := *at
		if t.Region == "" {
			e.Err, e.Name, e.Candidates, e.Detail = ErrMissingVariable, "region", listed,
				"the endpoints serving the dialect serve only the regions they list"
		} else {
			e.Err, e.Candidates = ErrRegionNotServed, listed
		}
		return &e
	}
	if fixed != nil {
		switch {
		case !slices.Contains(fixed.Dialects, sp.name):
			return catalog.Endpoint{}, notServed(fixed)
		case len(fixed.Regions) == 1 && t.Region == "":
			// an endpoint serving one region serves that one (CatalogTarget.dialect uses it)
		case len(fixed.Regions) > 0 && !slices.Contains(fixed.Regions, t.Region):
			return catalog.Endpoint{}, regionErr(fixed.Regions)
		case len(fixed.Regions) == 0 && t.Region != "" && slices.Contains(regions, t.Region):
			e := *at
			e.Err, e.Detail = ErrRegionNotServed, "another endpoint of the site serves the dialect for the region"
			return catalog.Endpoint{}, &e
		}
		return *fixed, nil
	}
	c := choices(s, sp.name, t.Region)
	choice := func(c []catalog.Endpoint, detail string) error {
		e := *at
		e.Err, e.Reason, e.Detail = ErrAmbiguousTarget, ReasonEndpointChoice, detail+` (Endpoints["`+sp.name+`"])`
		for _, x := range c {
			e.Candidates = append(e.Candidates, x.Key)
		}
		return &e
	}
	switch {
	case len(c) == 1 && billing(c[0]):
		e := *at
		e.Err, e.Endpoint = ErrDialectNotServed, c[0].Key
		e.Detail = `served only at the plan's base ` + c[0].Key + `, which bills apart: name it to use it (Endpoints["` + sp.name + `"])`
		return catalog.Endpoint{}, &e
	case len(c) == 1:
		return c[0], nil
	case len(c) > 1:
		return catalog.Endpoint{}, choice(c, "several endpoints of the site serve the dialect for the region; name one")
	case len(regional(s, sp.name, t.Region)) > 0:
		return catalog.Endpoint{}, choice(regional(s, sp.name, t.Region), "only endpoints with a stated purpose (a plan, beta features, ...) serve the dialect for the region; name one")
	case !serving:
		return catalog.Endpoint{}, notServed(nil)
	default:
		return catalog.Endpoint{}, regionErr(regions)
	}
}

// choices are the endpoints a dialect resolves to by default for a region: those regional gives, without
// those whose pages state a purpose that does not change billing. This is the resolver's policy, not a
// catalog fact (the catalog states only each endpoint's purpose):
//   - an endpoint for beta features, a trial, a regional latency path, batch inference, another edition
//     or a specialised surface (catalog purpose beta, trial, regional, batch, edition, specialised)
//     serves the same account the same way otherwise; it is for callers who mean it, so it is used
//     only where the target names it (CatalogTarget.Endpoints, Endpoint, or a Lookup hint);
//   - a plan's base (purpose plan) bills apart: requests there draw on a subscription's quota, often
//     with the plan's own key. Leaving it out silently would send a plan's key to the pay-as-you-go
//     base, and picking it silently the reverse; so it stays a choice, and where it and a standard
//     endpoint both serve the dialect, a target that names neither is ErrAmbiguousTarget
//     (ReasonEndpointChoice) listing both. Name the one meant.
//
// A trial domain bills as the account does (its pages state lower limits, not other billing), so it is
// not a plan.
func choices(s *catalog.Site, dialect, region string) []catalog.Endpoint {
	return slices.DeleteFunc(regional(s, dialect, region), func(e catalog.Endpoint) bool { return e.Purpose != nil && !billing(e) })
}

// billing reports whether an endpoint's purpose changes how its requests are billed (a plan's base).
func billing(e catalog.Endpoint) bool { return e.Purpose != nil && e.Purpose.Kind == "plan" }

// regional are the endpoints that serve a dialect for a region as catalog.Site.Endpoint chooses: those
// that list the region, else those that list none.
func regional(s *catalog.Site, dialect, region string) []catalog.Endpoint {
	var listing, open []catalog.Endpoint
	for _, e := range s.Endpoints {
		switch {
		case !slices.Contains(e.Dialects, dialect):
		case region != "" && slices.Contains(e.Regions, region):
			listing = append(listing, e)
		case len(e.Regions) == 0:
			open = append(open, e)
		}
	}
	if len(listing) > 0 {
		return listing
	}
	return open
}

func (t CatalogTarget) dialect(s *catalog.Site, fixed *catalog.Endpoint, sp spoken) (*Dialect, error) {
	e, err := t.endpointFor(s, fixed, sp)
	if err != nil {
		return nil, err
	}
	region := t.Region
	if region == "" && len(e.Regions) == 1 {
		region = e.Regions[0] // the one region the endpoint serves
	}
	base, err := e.URL(region, t.Variables)
	if err != nil {
		return nil, missing(err, sp.name, e.Key)
	}
	if err := checkBase(base, sp); err != nil {
		return nil, (&Error{Endpoint: e.Key}).with(err)
	}
	d := &Dialect{Name: sp.name, Kind: sp.entry.Kind, Endpoint: e.Key, BaseURL: base, Region: region,
		Auth: slices.Clone(s.AuthFor(e, sp.name)), Headers: sp.api.RequestHeaders(), CallerHeaders: canonical(t.Headers),
		site: s.Key, required: http.Header{}}
	for _, h := range e.RequiredHeaders {
		if slices.Contains(h.Dialects, sp.name) {
			d.Headers.Add(h.Name, h.Value)
			d.required.Add(h.Name, h.Value)
		}
	}
	if d.Models, err = t.withRegion(region).models(s, e, sp); err != nil {
		return nil, err
	}
	return d, nil
}

func (t CatalogTarget) withRegion(r string) CatalogTarget {
	t.Region = r
	return t
}

// missing turns a catalog.PlaceholderError into one ErrMissingVariable per placeholder (joined).
func missing(err error, dialect, endpoint string) error {
	var pe *catalog.PlaceholderError
	if !errors.As(err, &pe) {
		return err
	}
	var errs []error
	for _, n := range pe.Missing {
		errs = append(errs, &Error{Err: ErrMissingVariable, Dialect: dialect, Endpoint: endpoint, BaseURL: pe.URL, Name: n})
	}
	return errors.Join(errs...)
}

// models is where an endpoint's models are listed for the dialect (catalog.Site.Listing), with whether
// the provider's pages say the listing verifies credentials.
func (t CatalogTarget) models(s *catalog.Site, e catalog.Endpoint, sp spoken) (ModelList, error) {
	l := s.Listing(e, sp.name, t.Region)
	var out ModelList
	switch {
	case l.Dialect != "":
		if l.At == nil {
			endpoint := ""
			if l.List != nil {
				endpoint = l.List.Endpoint
			}
			return ModelList{}, &Error{Err: ErrRegionNotServed, Dialect: l.Dialect, Endpoint: endpoint,
				Detail: "the endpoint that lists the models does not serve the region"}
		}
		at := *l.At
		if l.List != nil && len(at.Regions) > 0 && !slices.Contains(at.Regions, t.Region) { // another endpoint
			return ModelList{}, &Error{Err: ErrRegionNotServed, Dialect: l.Dialect, Endpoint: at.Key, Candidates: at.Regions,
				Detail: "the endpoint that lists the models does not serve the region"}
		}
		base, err := at.URL(t.Region, t.Variables)
		if err != nil {
			return ModelList{}, missing(err, sp.name, at.Key)
		}
		out = ModelList{How: ModelsByDialect, Dialect: l.Dialect, Endpoint: at.Key, BaseURL: base,
			Auth: slices.Clone(s.AuthFor(at, l.Dialect)), Region: t.Region}
	case l.List == nil:
		return ModelList{}, nil
	case l.List.Available != nil && !*l.List.Available:
		out = ModelList{How: ModelsNone}
	case l.List.URL != "":
		u, err := e.Fill(l.List.URL, t.Region, t.Variables)
		if err != nil {
			return ModelList{}, missing(err, sp.name, e.Key)
		}
		out = ModelList{How: ModelsByURL, URL: u, Auth: slices.Clone(l.List.Auth), Region: t.Region}
	}
	if l.List != nil {
		out.Note, out.Source = l.List.Note, l.List.Source
	}
	if v, stated := l.VerifiesCredentials(); stated {
		out.VerifiesCredentials = &v
	}
	return out, nil
}
