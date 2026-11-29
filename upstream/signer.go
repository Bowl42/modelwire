package upstream

import (
	"net/http"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/catalog"
)

// Credential is what a signer is built with, given when it is built and kept only by the signer: Key
// (an API key or token; the access key id of a signature or a JWT; the first header of a header_pair),
// Secret (the secret key of a signature or a JWT; the second header's value of a header_pair) and
// SessionToken (temporary credentials of a signature).
type Credential struct {
	Key, Secret, SessionToken string
}

// Signer builds the signer for one of the dialect's ways to authenticate (an element of Auth) with a
// credential: an *Error wrapping ErrAuthNotAccepted, naming the kinds it accepts, for another. For a
// server that takes no credentials (Auth is catalog.AuthNone alone) it is the signer of none, with no
// credential: it sends nothing.
func (d *Dialect) Signer(a catalog.Auth, c Credential) (auth.Signer, error) {
	x, ok := find(d.Auth, a)
	if !ok {
		return nil, &Error{Err: ErrAuthNotAccepted, Dialect: d.Name, Auth: a.Kind, Candidates: kinds(d.Auth)}
	}
	s, err := NewSigner(x, d.Region, c)
	if e, ok := err.(*Error); ok {
		e.Dialect = d.Name
	}
	return s, err
}

// NewSigner builds the signer of package auth for a catalog auth and a credential: bearer (auth.Bearer),
// header (auth.Header, with its scheme and separator), header_pair (auth.HeaderPair), jwt_hs256
// (auth.JWTHS256), query (auth.Query), aws_sigv4 (auth.SigV4 for the auth's service, in region) and
// volc_signature (auth.Volcengine for the auth's service and region), and none (catalog.AuthNone: a signer
// that sends no credential, built with none). An auth that lacks what its kind
// needs is ErrInvalidAuth; a credential that does not fit it (a secret where the kind takes a key alone,
// no secret where it signs) ErrCredentialMismatch; aws_sigv4 without a region ErrMissingVariable.
func NewSigner(a catalog.Auth, region string, c Credential) (auth.Signer, error) {
	if err := validAuth(a); err != nil {
		return nil, err
	}
	mismatch := func(detail string) error {
		return &Error{Err: ErrCredentialMismatch, Auth: a.Kind, Detail: detail}
	}
	if a.Kind == catalog.AuthNone {
		if c != (Credential{}) {
			return nil, mismatch("the kind takes no credential")
		}
		return noCredential{}, nil
	}
	if c.Key == "" {
		return nil, mismatch("no key")
	}
	switch a.Kind {
	case "bearer", "header", "query":
		if c.Secret != "" || c.SessionToken != "" {
			return nil, mismatch("the kind takes a key alone")
		}
	case "header_pair", "jwt_hs256":
		if c.Secret == "" {
			return nil, mismatch("the kind takes a key and a secret")
		}
		if c.SessionToken != "" {
			return nil, mismatch("the kind takes no session token")
		}
	case "aws_sigv4", "volc_signature":
		if c.Secret == "" {
			return nil, mismatch("the kind takes an access key id and a secret access key")
		}
	}
	switch a.Kind {
	case "bearer":
		return auth.Bearer(c.Key), nil
	case "header":
		return auth.Header{Name: a.Name, Scheme: a.Scheme, Separator: a.Separator, Key: c.Key}, nil
	case "query":
		return auth.Query{Name: a.Name, Key: c.Key}, nil
	case "header_pair":
		return auth.HeaderPair{Name: a.Name, Key: c.Key, SecondName: a.SecondName, SecondKey: c.Secret}, nil
	case "jwt_hs256":
		return auth.JWTHS256{AccessKey: c.Key, SecretKey: c.Secret}, nil
	case "aws_sigv4":
		if region == "" {
			return nil, &Error{Err: ErrMissingVariable, Name: "region", Auth: a.Kind, Detail: "a SigV4 signature names a region"}
		}
		return auth.SigV4{AccessKeyID: c.Key, SecretAccessKey: c.Secret, SessionToken: c.SessionToken,
			Region: region, Service: a.Service}, nil
	default: // volc_signature
		return auth.Volcengine{AccessKeyID: c.Key, SecretAccessKey: c.Secret, SessionToken: c.SessionToken,
			Region: a.Region, Service: a.Service}, nil
	}
}

// validAuth reports an auth that lacks what its kind needs, or has what it does not take, as the
// provider schema states it.
func validAuth(a catalog.Auth) error {
	bad := func(detail string) error { return &Error{Err: ErrInvalidAuth, Auth: a.Kind, Detail: detail} }
	named := a.Kind == "header" || a.Kind == "query" || a.Kind == "header_pair"
	signs := a.Kind == "aws_sigv4" || a.Kind == "volc_signature"
	switch {
	case !knownKind(a.Kind):
		return bad("unknown kind")
	case named != (a.Name != ""):
		return bad("name is for header, query and header_pair, which need one")
	case (a.Kind == "header_pair") != (a.SecondName != ""):
		return bad("second_name is for header_pair, which needs one")
	case a.Scheme != "" && a.Kind != "header", a.Separator != "" && a.Scheme == "":
		return bad("scheme is for header; separator needs a scheme")
	case signs != (a.Service != ""):
		return bad("service is for aws_sigv4 and volc_signature, which need one")
	case (a.Kind == "volc_signature") != (a.Region != ""):
		return bad("region is for volc_signature, which needs one")
	case a.Kind == catalog.AuthNone && (a.DeploymentIDsOnly || len(a.Dialects) > 0):
		return bad("none takes no deployment_ids_only or dialects: a server that takes no credentials takes none for any request")
	}
	return nil
}

func knownKind(k string) bool {
	switch k {
	case "bearer", "header", "query", "aws_sigv4", "volc_signature", "jwt_hs256", "header_pair", catalog.AuthNone:
		return true
	}
	return false
}

// find returns the entry of as that is a: the same way to authenticate, its notes and lifecycle aside,
// header names in any case.
func find(as []catalog.Auth, a catalog.Auth) (catalog.Auth, bool) {
	for _, x := range as {
		if sameAuth(x, a) {
			return x, true
		}
	}
	return catalog.Auth{}, false
}

func accepts(as []catalog.Auth, a catalog.Auth) bool {
	_, ok := find(as, a)
	return ok
}

func sameAuth(x, a catalog.Auth) bool {
	name := func(a catalog.Auth) string {
		if a.Kind == "query" {
			return a.Name
		}
		return http.CanonicalHeaderKey(a.Name)
	}
	return x.Kind == a.Kind && name(x) == name(a) && x.Scheme == a.Scheme && x.Separator == a.Separator &&
		x.Service == a.Service && x.Region == a.Region &&
		http.CanonicalHeaderKey(x.SecondName) == http.CanonicalHeaderKey(a.SecondName) &&
		x.DeploymentIDsOnly == a.DeploymentIDsOnly
}

// noCredential is the signer of catalog.AuthNone: the server takes no credentials, so it sends none.
type noCredential struct{}

func (noCredential) Sign(*http.Request) error { return nil }
