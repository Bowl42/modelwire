package upstream_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/upstream"
)

// credentialFor is a credential of the shape an auth kind takes.
func credentialFor(kind string) upstream.Credential {
	switch kind {
	case "bearer", "header", "query":
		return upstream.Credential{Key: "k1"}
	case "aws_sigv4", "volc_signature":
		return upstream.Credential{Key: "AKID", Secret: "secret", SessionToken: "tok"}
	case catalog.AuthNone:
		return upstream.Credential{}
	default:
		return upstream.Credential{Key: "k1", Secret: "k2"}
	}
}

// Every way to authenticate the catalog states (sites, endpoints, model listings) builds the auth
// package's own signer, which signs a request as the kind says.
func TestSignerForEveryCatalogAuth(t *testing.T) {
	cat := load(t)
	seen := map[string]bool{}
	check := func(where string, a catalog.Auth) {
		seen[a.Kind] = true
		s, err := upstream.NewSigner(a, "us-east-1", credentialFor(a.Kind))
		if err != nil {
			t.Errorf("%s %s: %v", where, a.Kind, err)
			return
		}
		r, _ := http.NewRequest("POST", "https://api.example.com/v1/x", strings.NewReader("{}"))
		if err := s.Sign(r); err != nil {
			t.Errorf("%s %s: %v", where, a.Kind, err)
			return
		}
		var ok bool
		switch a.Kind {
		case "bearer":
			ok = s == auth.Bearer("k1") && r.Header.Get("Authorization") == "Bearer k1"
		case "header":
			sep := a.Separator
			if sep == "" {
				sep = " "
			}
			want := "k1"
			if a.Scheme != "" {
				want = a.Scheme + sep + "k1"
			}
			ok = r.Header.Get(a.Name) == want
		case "query":
			ok = r.URL.Query().Get(a.Name) == "k1"
		case "header_pair":
			ok = r.Header.Get(a.Name) == "k1" && r.Header.Get(a.SecondName) == "k2"
		case "jwt_hs256":
			ok = strings.Count(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".") == 2
		case "aws_sigv4":
			ok = strings.Contains(r.Header.Get("Authorization"), "/us-east-1/"+a.Service+"/aws4_request") &&
				r.Header.Get("X-Amz-Security-Token") == "tok"
		case "volc_signature":
			ok = strings.Contains(r.Header.Get("Authorization"), "/"+a.Region+"/"+a.Service+"/request") &&
				r.Header.Get("X-Security-Token") == "tok"
		}
		if !ok {
			t.Errorf("%s %+v signed %v %s", where, a, r.Header, r.URL)
		}
	}
	for _, p := range cat.Providers {
		for _, s := range p.Sites {
			for _, a := range s.Auth {
				check(p.Key+"/"+s.Key, a)
			}
			for _, e := range s.Endpoints {
				for _, a := range e.Auth {
					check(p.Key+"/"+s.Key+"/"+e.Key, a)
				}
				if e.ModelList != nil {
					for _, a := range e.ModelList.Auth {
						check(p.Key+"/"+s.Key+"/"+e.Key+" model_list", a)
					}
				}
			}
		}
	}
	for _, k := range []string{"bearer", "header", "query", "header_pair", "jwt_hs256", "aws_sigv4", "volc_signature"} {
		if !seen[k] {
			t.Errorf("no catalog auth of kind %s", k)
		}
	}
}

// The signer is the auth package's value itself: signing through it costs what the auth signer costs.
func TestSignerIsTheAuthSigner(t *testing.T) {
	s, err := upstream.NewSigner(catalog.Auth{Kind: "header", Name: "Authorization", Scheme: "Bearer", Separator: ";"}, "",
		upstream.Credential{Key: "t"})
	if err != nil || s != (auth.Header{Name: "Authorization", Scheme: "Bearer", Separator: ";", Key: "t"}) {
		t.Fatalf("%#v %v", s, err)
	}
	r, _ := http.NewRequest("GET", "https://api.example.com/", nil)
	direct := auth.Header{Name: "Authorization", Scheme: "Bearer", Separator: ";", Key: "t"}
	if a, b := testing.AllocsPerRun(100, func() { s.Sign(r) }), testing.AllocsPerRun(100, func() { direct.Sign(r) }); a != b {
		t.Errorf("signing allocates %v times, the auth signer %v", a, b)
	}
	v, _ := upstream.NewSigner(catalog.Auth{Kind: "aws_sigv4", Service: "bedrock"}, "us-west-2",
		upstream.Credential{Key: "AKID", Secret: "s"})
	if v.(auth.SigV4).Region != "us-west-2" || v.(auth.SigV4).Service != "bedrock" {
		t.Errorf("%#v", v)
	}
}

func TestSignerErrors(t *testing.T) {
	for _, tc := range []struct {
		a      catalog.Auth
		region string
		c      upstream.Credential
		err    error
	}{
		{catalog.Auth{Kind: "bearer"}, "", upstream.Credential{}, upstream.ErrCredentialMismatch},
		{catalog.Auth{Kind: "bearer"}, "", upstream.Credential{Key: "k", Secret: "s"}, upstream.ErrCredentialMismatch},
		{catalog.Auth{Kind: "header", Name: "x-api-key"}, "", upstream.Credential{Key: "k", SessionToken: "t"}, upstream.ErrCredentialMismatch},
		{catalog.Auth{Kind: "header_pair", Name: "A", SecondName: "B"}, "", upstream.Credential{Key: "k"}, upstream.ErrCredentialMismatch},
		{catalog.Auth{Kind: "jwt_hs256"}, "", upstream.Credential{Key: "k"}, upstream.ErrCredentialMismatch},
		{catalog.Auth{Kind: "jwt_hs256"}, "", upstream.Credential{Key: "k", Secret: "s", SessionToken: "t"}, upstream.ErrCredentialMismatch},
		{catalog.Auth{Kind: "aws_sigv4", Service: "bedrock"}, "us-east-1", upstream.Credential{Key: "k"}, upstream.ErrCredentialMismatch},
		{catalog.Auth{Kind: "aws_sigv4", Service: "bedrock"}, "", upstream.Credential{Key: "k", Secret: "s"}, upstream.ErrMissingVariable},
		{catalog.Auth{Kind: "volc_signature", Service: "ark", Region: "cn-beijing"}, "", upstream.Credential{Key: "k"}, upstream.ErrCredentialMismatch},
		{catalog.Auth{Kind: "header"}, "", upstream.Credential{Key: "k"}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: "bearer", Name: "x"}, "", upstream.Credential{Key: "k"}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: "query", Name: "key", Scheme: "Key"}, "", upstream.Credential{Key: "k"}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: "header", Name: "a", Separator: ";"}, "", upstream.Credential{Key: "k"}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: "header_pair", Name: "A"}, "", upstream.Credential{Key: "k", Secret: "s"}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: "aws_sigv4"}, "us-east-1", upstream.Credential{Key: "k", Secret: "s"}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: "volc_signature", Service: "ark"}, "", upstream.Credential{Key: "k", Secret: "s"}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: "bearer", Region: "x"}, "", upstream.Credential{Key: "k"}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: "oauth"}, "", upstream.Credential{Key: "k"}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: catalog.AuthNone}, "", upstream.Credential{Key: "k"}, upstream.ErrCredentialMismatch},
		{catalog.Auth{Kind: catalog.AuthNone, Name: "x"}, "", upstream.Credential{}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: catalog.AuthNone, DeploymentIDsOnly: true}, "", upstream.Credential{}, upstream.ErrInvalidAuth},
		{catalog.Auth{Kind: catalog.AuthNone, Dialects: []string{"openai.chat_completions"}}, "", upstream.Credential{}, upstream.ErrInvalidAuth},
	} {
		if _, err := upstream.NewSigner(tc.a, tc.region, tc.c); !errors.Is(err, tc.err) {
			t.Errorf("%+v %+v: %v, want %v", tc.a, tc.c, err, tc.err)
		}
	}
}

// The signer of none sends no credential: the request is unchanged.
func TestSignerNone(t *testing.T) {
	s, err := upstream.NewSigner(catalog.Auth{Kind: catalog.AuthNone}, "", upstream.Credential{})
	if err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest(http.MethodGet, "http://localhost:8000/v1/models?x=1", nil)
	if err := s.Sign(r); err != nil || len(r.Header) != 0 || r.URL.RawQuery != "x=1" {
		t.Errorf("signed: %v %v %q", err, r.Header, r.URL.RawQuery)
	}
}

// A dialect's signer is built only for a way the target accepts.
func TestDialectSigner(t *testing.T) {
	cat := load(t)
	u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "amazon", Region: "eu-west-1",
		Dialects: []string{"bedrock.converse"}})
	if err != nil {
		t.Fatal(err)
	}
	d := u.Dialects[0]
	if len(d.Auth) != 2 || d.Auth[0].Kind != "aws_sigv4" || d.Auth[1].Kind != "bearer" {
		t.Fatalf("bedrock candidates: %+v", d.Auth)
	}
	s, err := d.Signer(d.Auth[0], upstream.Credential{Key: "AKID", Secret: "s"})
	if err != nil || s.(auth.SigV4).Region != "eu-west-1" {
		t.Errorf("sigv4: %#v %v", s, err)
	}
	if s, err := d.Signer(catalog.Auth{Kind: "bearer", Note: "any note"}, upstream.Credential{Key: "bedrock-key"}); err != nil || s != auth.Bearer("bedrock-key") {
		t.Errorf("bearer: %v", err)
	}
	_, err = d.Signer(catalog.Auth{Kind: "header", Name: "x-api-key"}, upstream.Credential{Key: "k"})
	var ue *upstream.Error
	if !errors.As(err, &ue) || ue.Err != upstream.ErrAuthNotAccepted || ue.Dialect != "bedrock.converse" ||
		strings.Join(ue.Candidates, ",") != "aws_sigv4,bearer" {
		t.Errorf("x-api-key on Bedrock: %v", err)
	}
	// Ark's two bearer ways differ in what the model field takes: each is its own candidate
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "bytedance", Site: "ark", Endpoint: "api", Dialects: []string{"openai.chat_completions"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Dialects[0].Signer(catalog.Auth{Kind: "bearer", DeploymentIDsOnly: true}, upstream.Credential{Key: "k"}); err != nil {
		t.Error(err)
	}
	// ... and a deployment-ids-only bearer token is not a plain one
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "openai", Dialects: []string{"openai.chat_completions"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Dialects[0].Signer(catalog.Auth{Kind: "bearer", DeploymentIDsOnly: true}, upstream.Credential{Key: "k"}); !errors.Is(err, upstream.ErrAuthNotAccepted) {
		t.Errorf("deployment ids only on OpenAI: %v", err)
	}
	// header names in any case
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "anthropic", Dialects: []string{"anthropic.messages"}})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := u.Dialects[0].Signer(catalog.Auth{Kind: "header", Name: "X-API-KEY"}, upstream.Credential{Key: "k"}); err != nil || s == nil {
		t.Error(err)
	}
}
