package upstream

import (
	"errors"
	"strings"
)

// The kinds of validation error; every *Error wraps one of them (errors.Is).
var (
	// ErrInvalidTarget: no such provider, site or endpoint, a manual target without dialects, or auth
	// given for a dialect the target does not use.
	ErrInvalidTarget = errors.New("invalid target")
	// ErrUnknownDialect: a dialect the registry does not define, or one no registered codec speaks.
	ErrUnknownDialect = errors.New("unknown dialect")
	// ErrDialectNotServed: the target does not serve the dialect; for a manual base URL, the base ends
	// with the path of another dialect of the same kind (an images API at images/generations given for
	// one at images). Candidates names the dialects of the same kind it serves.
	ErrDialectNotServed = errors.New("dialect not served")
	// ErrRegionNotServed: the site, or the endpoint serving the dialect, does not serve the region.
	// Candidates names the regions it serves.
	ErrRegionNotServed = errors.New("region not served")
	// ErrMissingVariable: a placeholder of a base URL has no value (Name: region, workspace_id, ...).
	ErrMissingVariable = errors.New("missing variable")
	// ErrNoAuth: a manual target gives no auth for a dialect, and the preset has none (no publisher
	// definition).
	ErrNoAuth = errors.New("no auth")
	// ErrInvalidAuth: an auth lacks what its kind needs (a header name, a service).
	ErrInvalidAuth = errors.New("invalid auth")
	// ErrAuthNotAccepted: a signer asked for an auth the target does not accept. Candidates names the
	// kinds it accepts.
	ErrAuthNotAccepted = errors.New("auth kind not accepted")
	// ErrCredentialMismatch: a credential that does not fit its auth kind (a secret for a bearer token,
	// no secret for a signature).
	ErrCredentialMismatch = errors.New("credential does not fit the auth kind")
	// ErrInvalidBase: a base URL that is not an absolute http or https URL without query, fragment or
	// placeholders.
	ErrInvalidBase = errors.New("invalid base URL")
	// ErrDoubledSegment: joining a catalog base URL and the dialect's paths would repeat a segment
	// (Name). A manual base that would is ErrAmbiguousBase, or is corrected (BaseCorrected) or kept
	// (BaseExact).
	ErrDoubledSegment = errors.New("doubled path segment")
	// ErrAmbiguousBase: a base URL that can be read more than one way; Reason says which way (a
	// correction, an uneven overlap, a version conflict, a missing version, no or several documented
	// base paths). Candidates are the bases it may mean, where the resolver can vouch for them (a
	// correction of the typed base, a root joined with the dialect's documented paths); a base mounted
	// where the dialect is documented nowhere lists the documented mounts (Mounts) instead.
	ErrAmbiguousBase = errors.New("ambiguous base URL")
	// ErrAmbiguousTarget: a catalog target that names no site or endpoint where several would do
	// (ReasonSiteChoice, ReasonEndpointChoice); Candidates are their keys.
	ErrAmbiguousTarget = errors.New("ambiguous target")
	// ErrOfficialEndpoint: a manual target whose host is a catalogued provider's; Matches are the
	// catalog endpoints its URL belongs to, ranked as Lookup ranks them (the best first, each with how
	// much of the URL matched), to resolve as a CatalogTarget instead.
	ErrOfficialEndpoint = errors.New("official endpoint: use a CatalogTarget")
)

// Reason says which case of ErrAmbiguousBase or ErrAmbiguousTarget an error is.
type Reason string

const (
	// ReasonCorrection: the base fits the dialect's paths only once a segment is removed (an empty or
	// repeated segment, a pasted operation URL, segments the paths start with); BaseCorrected makes it.
	ReasonCorrection Reason = "correction"
	// ReasonUnevenOverlap: the dialect's paths overlap the base's end in different ways.
	ReasonUnevenOverlap Reason = "uneven_overlap"
	// ReasonVersionConflict: the base names another API version than the dialect's documented base or
	// paths, or carries a version where the dialect's base carries none (another dialect's base).
	ReasonVersionConflict Reason = "version_conflict"
	// ReasonVersionMissing: the base has no version segment where every documented base path has one.
	ReasonVersionMissing Reason = "version_missing"
	// ReasonNoDocumentedBase: BaseRoot, and no documented base path the dialect's can be appended (none
	// is known, or it holds account values).
	ReasonNoDocumentedBase Reason = "no_documented_base"
	// ReasonSeveralBases: BaseRoot, and the dialect documents several base paths.
	ReasonSeveralBases Reason = "several_bases"
	// ReasonSiteChoice: several sites of the provider serve the target's dialects.
	ReasonSiteChoice Reason = "site_choice"
	// ReasonEndpointChoice: several endpoints of the site serve the dialect for the region.
	ReasonEndpointChoice Reason = "endpoint_choice"
)

// Error is one validation error: Err (one of the Err values above) and where it was found.
type Error struct {
	Err error
	// Reason is the case of an ambiguity (ErrAmbiguousBase, ErrAmbiguousTarget); empty otherwise.
	Reason Reason
	// Provider, Site, Endpoint, Region, Dialect and BaseURL are where; Name the variable or the repeated
	// segment; Auth the auth kind.
	Provider, Site, Endpoint, Region, Dialect, BaseURL string
	Name, Auth                                         string
	// Candidates are the values that would do: dialects, regions, auth kinds, base URLs, site or endpoint
	// keys.
	Candidates []string
	// Mounts are the base paths a dialect is documented at, where a base is mounted at none of them
	// (ErrAmbiguousBase, ReasonVersionMissing and ReasonVersionConflict): "/" is a server's root.
	Mounts []string
	// Matches are the catalog targets a URL belongs to (ErrOfficialEndpoint).
	Matches []Match
	Detail  string
}

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("upstream: ")
	for _, x := range [][2]string{{"provider", e.Provider}, {"site", e.Site}, {"endpoint", e.Endpoint},
		{"region", e.Region}, {"dialect", e.Dialect}, {"base", e.BaseURL}} {
		if x[1] != "" {
			b.WriteString(x[0] + " " + x[1] + ": ")
		}
	}
	b.WriteString(e.Err.Error())
	if e.Reason != "" {
		b.WriteString(" (" + string(e.Reason) + ")")
	}
	if e.Name != "" {
		b.WriteString(" " + e.Name)
	}
	if e.Auth != "" {
		b.WriteString(" " + e.Auth)
	}
	if e.Detail != "" {
		b.WriteString(": " + e.Detail)
	}
	if len(e.Candidates) > 0 {
		b.WriteString(" (candidates: " + strings.Join(e.Candidates, ", ") + ")")
	}
	if len(e.Mounts) > 0 {
		b.WriteString(" (documented mounts: " + strings.Join(e.Mounts, ", ") + ")")
	}
	if len(e.Matches) > 0 {
		var ts []string
		for _, m := range e.Matches {
			ts = append(ts, m.String())
		}
		b.WriteString(" (catalog targets: " + strings.Join(ts, ", ") + ")")
	}
	return b.String()
}
