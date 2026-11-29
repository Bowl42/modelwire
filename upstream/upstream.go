// Package upstream resolves a description of an upstream into what a caller needs to send it requests:
// for each dialect the upstream is used in, the base URL the dialect's paths follow, the ways a request
// authenticates there, the headers the vendor requires, and where the upstream's models are listed. It
// checks the description up front, so a wrong base URL, region, variable, dialect or auth kind is a
// typed error at configuration time rather than failing requests.
//
// An upstream is a catalog target (a provider's site, region, account variables, optionally one
// endpoint and some of its dialects: CatalogTarget) or a manual one (a relay or a self-hosted server: a
// base URL as a user typed it, the dialects it speaks and how each authenticates: ManualTarget). A
// manual base URL is normalised with each dialect's own path knowledge (the paths its codec renders,
// dialect.API.Paths) and its publisher's documented base. Nothing is corrected silently: a base that
// would repeat a segment (/v1/v1) or ends with an operation's URL is ErrAmbiguousBase with the corrected
// base as a candidate, unless the target accepts corrections (BaseCorrected) or takes the base as typed
// (BaseExact).
//
// It is not an HTTP client: it sends nothing, retries nothing and holds no secrets; a base URL in an error
// has its user information and query and fragment values redacted. An Upstream is
// plain data, safe to cache and share; secrets are given only when a signer is built (Dialect.Signer,
// NewSigner), and the signer is the auth package's own, so signing adds nothing per request. The
// dialects must be registered (import dialect/all, or the dialect packages used).
package upstream

import (
	"net/http"
	"slices"
	"sort"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
)

// Target describes an upstream: CatalogTarget or ManualTarget.
type Target interface {
	resolve(cat *catalog.Catalog) (*Upstream, error)
}

// Resolve resolves a target against a catalog (the registry's dialects, the providers' sites; for a
// manual target, the publishers' definitions of its dialects). Every problem found is reported, each as
// an *Error, joined (errors.Is and errors.As find them); the Upstream is nil then.
func Resolve(cat *catalog.Catalog, t Target) (*Upstream, error) {
	if cat == nil || t == nil {
		return nil, &Error{Err: ErrInvalidTarget, Detail: "no catalog or no target"}
	}
	return t.resolve(cat)
}

// Upstream is a resolved target: one entry per dialect it is used in, in the order the target names
// them (else the catalog's order).
type Upstream struct {
	// Provider and Site are the catalog keys of a catalog target; empty for a manual one.
	Provider, Site string
	// Region is the target's region (a catalog region of the site; for a manual target, the region a
	// signature names).
	Region   string
	Dialects []*Dialect
}

// Dialect returns the entry of a dialect; an *Error wrapping ErrDialectNotServed, naming the dialects of
// the same kind the upstream serves, when it has none.
func (u *Upstream) Dialect(name string) (*Dialect, error) {
	for _, d := range u.Dialects {
		if d.Name == name {
			return d, nil
		}
	}
	return nil, &Error{Err: ErrDialectNotServed, Provider: u.Provider, Site: u.Site, Dialect: name,
		Candidates: u.sameKind(catalog.Vocabulary().Kind(name))}
}

func (u *Upstream) sameKind(kind string) []string {
	var out []string
	for _, d := range u.Dialects {
		if d.Kind == kind {
			out = append(out, d.Name)
		}
	}
	return out
}

// Dialect is how requests of one dialect reach the upstream.
type Dialect struct {
	// Name is the catalog dialect name; Kind its registry kind (chat, images, ...).
	Name, Kind string
	// Endpoint is the catalog endpoint's key (empty for an endpoint without one, and for a manual
	// target).
	Endpoint string
	// BaseURL is the base the dialect's paths follow: the catalog endpoint's with its region and
	// variables filled in, or a manual target's as normalised. Give it to dialect.WithBaseURL (Options).
	BaseURL string
	// Region is the target's region: the one a SigV4 signature names.
	Region string
	// Typed is a manual target's base URL as given, without trailing slashes; Changes the corrections
	// made to it (BaseCorrected), in order.
	Typed   string
	Changes []Change
	// Auth lists the ways a request may authenticate, any one of which will do: the catalog's for the
	// endpoint (catalog.Site.AuthFor), or a manual target's, in the publisher's order. Pick by kind (and
	// DeploymentIDsOnly), with AuthOfKind, never by index: the order is the publisher's, not a
	// preference. Two ways of one kind differ in what they allow: Ark's second bearer token
	// (DeploymentIDsOnly) is a temporary key from access-key signing, with which the model field takes
	// only the account's endpoint ids. Signer builds one of them. A server that takes no credentials (a
	// catalog site whose pages say so, a local server given so) has catalog.AuthNone alone: its signer sends
	// nothing. Never empty.
	Auth []catalog.Auth
	// Headers are the headers the vendor requires on every request of the dialect there: the dialect's
	// own protocol headers (dialect.API.RequestHeaders: anthropic-version with its default), which
	// NewRequest writes itself, and the catalog endpoint's required headers, which Options adds.
	// CallerHeaders are the target's own fixed headers, kept apart. Canonical keys; never nil.
	Headers, CallerHeaders http.Header
	// Models is where the upstream's models are listed, as far as the catalog knows.
	Models ModelList

	site     string      // the catalog site, for dialect.WithSite
	required http.Header // the catalog's required headers, which no codec writes
}

// AuthOfKind lists the dialect's ways to authenticate of one kind (bearer, header, aws_sigv4, ...), in
// Auth's order: pick the one to sign with by its kind and, where several share it, DeploymentIDsOnly.
func (d *Dialect) AuthOfKind(kind string) []catalog.Auth {
	var out []catalog.Auth
	for _, a := range d.Auth {
		if a.Kind == kind {
			out = append(out, a)
		}
	}
	return out
}

// Change is one change made to a manual base URL: the segments it removed (a correction, BaseCorrected)
// or added (the dialect's documented base path, BaseRoot), as escaped in the base, and why.
type Change struct {
	Removed string
	Added   string
	Reason  string
}

// Options are the request options that send a request of the dialect to the upstream: its base URL,
// for a catalog target its site, endpoint and region (catalog conditions see them), the catalog's
// required headers and the caller's headers.
func (d *Dialect) Options() []dialect.RequestOption {
	opts := []dialect.RequestOption{dialect.WithBaseURL(d.BaseURL)}
	if d.site != "" {
		opts = append(opts, dialect.WithSite(d.site, d.Endpoint))
		if d.Region != "" {
			opts = append(opts, dialect.WithRegion(d.Region))
		}
	}
	for _, h := range []http.Header{d.required, d.CallerHeaders} {
		for _, k := range sortedKeys(h) {
			for _, v := range h[k] {
				opts = append(opts, dialect.WithHeader(k, v))
			}
		}
	}
	return opts
}

// ModelListing is how a target's models are listed.
type ModelListing int

const (
	// ModelsUnknown: no page the catalog cites says how.
	ModelsUnknown ModelListing = iota
	// ModelsByDialect: by Dialect (of kind models) at BaseURL.
	ModelsByDialect
	// ModelsByURL: at URL, an API on another host or a control plane that no dialect of the module
	// speaks.
	ModelsByURL
	// ModelsNone: the provider's pages say the endpoint has no way to list them.
	ModelsNone
	// ModelsByConvention: by Dialect at BaseURL as a convention says (Convention), not as any page
	// of the upstream's states: ManualTarget.RelayConventions.
	ModelsByConvention
)

// ModelList is where a target's models are listed.
type ModelList struct {
	How ModelListing
	// Dialect, Endpoint and BaseURL are the models dialect and where it is served (ModelsByDialect);
	// URL the listing's address (ModelsByURL), its region and variables filled in.
	Dialect, Endpoint, BaseURL, URL string
	// Auth is how a listing request authenticates (ModelsByDialect, ModelsByURL); Region the region a
	// signature names.
	Auth   []catalog.Auth
	Region string
	// Note and Source are the catalog's, where the listing is a catalog fact of its own (model_list).
	Note   string
	Source *catalog.Source
	// Convention names the convention a ModelsByConvention listing follows.
	Convention string
	// VerifiesCredentials is, for a catalog listing, whether the provider's pages say listing requires a
	// valid credential (true: a successful list proves the credential works) or is public (false); nil:
	// they do not say (catalog.Listing.VerifiesCredentials), and always for a convention.
	VerifiesCredentials *bool
}

// Signer builds a signer for a listing request, as Dialect.Signer does for the dialect's requests.
func (m ModelList) Signer(a catalog.Auth, c Credential) (auth.Signer, error) {
	x, ok := find(m.Auth, a)
	if !ok {
		return nil, &Error{Err: ErrAuthNotAccepted, Dialect: m.Dialect, Auth: a.Kind, Candidates: kinds(m.Auth)}
	}
	return NewSigner(x, m.Region, c)
}

func sortedKeys(h http.Header) []string {
	out := make([]string, 0, len(h))
	for k := range h {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// canonical copies a header set with canonical keys; never nil.
func canonical(h http.Header) http.Header {
	out := http.Header{}
	for k, vs := range h {
		out[http.CanonicalHeaderKey(k)] = append(out[http.CanonicalHeaderKey(k)], vs...)
	}
	return out
}

func kinds(as []catalog.Auth) []string {
	var out []string
	for _, a := range as {
		if !slices.Contains(out, a.Kind) {
			out = append(out, a.Kind)
		}
	}
	return out
}
