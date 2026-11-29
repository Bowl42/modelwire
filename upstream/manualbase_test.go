package upstream_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/upstream"
)

// A rejected base URL never shows its credentials: not in Error(), %v, %+v or %#v of the joined error, nor in
// any field of the *Error.
func TestRejectedBaseRedacted(t *testing.T) {
	cat := load(t)
	for _, b := range []string{
		"https://user:s3cr3t@relay.example.com/v1",
		"https://s3cr3t@relay.example.com/v1",
		"https://relay.example.com/v1?key=s3cr3t",
		"https://relay.example.com/v1?s3cr3t",
		"https://relay.example.com/v1?a=1&key=s3cr3t#s3cr3t",
		"https://relay.example.com/v1#s3cr3t",
		"https://user:s3cr3t@relay example.com/v1",   // does not parse
		"https://user:s3cr3t@relay.example.com:x/v1", // a bad port, which url.Parse quotes
		"user:s3cr3t@relay.example.com/v1",
		"relay.example.com/v1?s3cr3t",
		"https://{region}.example.com/v1?key=s3cr3t",
	} {
		for _, mode := range []upstream.BaseMode{upstream.BaseChecked, upstream.BaseCorrected, upstream.BaseExact} {
			_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: b, Dialects: []string{"openai.chat_completions"},
				Preset: upstream.NativeAuth, Mode: mode})
			if !errors.Is(err, upstream.ErrInvalidBase) {
				t.Errorf("%s: %v", b, err)
				continue
			}
			var e *upstream.Error
			errors.As(err, &e)
			for _, f := range []string{"%v", "%+v", "%s", "%#v"} {
				for _, x := range []any{err, e, *e} {
					if s := fmt.Sprintf(f, x); strings.Contains(s, "s3cr3t") {
						t.Errorf("%s %s: %s", b, f, s)
					}
				}
			}
		}
		// a target without dialects names the base too
		_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: b})
		if s := fmt.Sprintf("%+v", err); strings.Contains(s, "s3cr3t") {
			t.Errorf("%s: %s", b, s)
		}
	}
}

// Legitimate mounts are never rewritten silently: a correction is an ambiguity unless asked for, and taken
// exactly the mount stays as typed.
func TestMountsNotRewrittenSilently(t *testing.T) {
	cat := load(t)
	for _, b := range []string{"https://relay.example.com/team/team/v1", "https://relay.example.com/v1/chat"} {
		u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: b, Dialects: []string{"openai.chat_completions"}, Preset: upstream.NativeAuth})
		if !errors.Is(err, upstream.ErrAmbiguousBase) {
			t.Errorf("%s: %v %v", b, u, err)
		}
		u, err = upstream.Resolve(cat, upstream.ManualTarget{BaseURL: b, Dialects: []string{"openai.chat_completions"},
			Preset: upstream.NativeAuth, Mode: upstream.BaseExact})
		if err != nil || u.Dialects[0].BaseURL != b || u.Dialects[0].Changes != nil {
			t.Errorf("%s exact: %v %v", b, u, err)
		}
		u, err = upstream.Resolve(cat, upstream.ManualTarget{BaseURL: b, Dialects: []string{"openai.chat_completions"},
			Preset: upstream.NativeAuth, Mode: upstream.BaseCorrected})
		if err != nil || u.Dialects[0].BaseURL == b || len(u.Dialects[0].Changes) == 0 {
			t.Errorf("%s corrected: %v %v", b, u, err)
		}
	}
}

// Escapes in a base survive every mode: %2F stays inside its segment, %3F and %23 never start a query or a
// fragment, %25 and spaces stay escaped.
func TestBaseEscapes(t *testing.T) {
	cat := load(t)
	for _, b := range []string{"https://relay.example.com/tenant%2Fblue/v1", "https://relay.example.com/a%3Fb/v1",
		"https://relay.example.com/a%23b/v1", "https://relay.example.com/a%25b/v1", "https://relay.example.com/my%20team/v1"} {
		for _, mode := range []upstream.BaseMode{upstream.BaseChecked, upstream.BaseCorrected, upstream.BaseExact} {
			u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: b + "/", Dialects: []string{"openai.chat_completions"},
				Preset: upstream.NativeAuth, Mode: mode})
			if err != nil || u.Dialects[0].BaseURL != b || u.Dialects[0].Typed != b {
				t.Errorf("%s mode %d: %v %v", b, mode, u, err)
			}
		}
	}
}

// A Gemini base at another version, or a pasted operation URL with its model filled in, does not pass.
func TestGeminiBases(t *testing.T) {
	cat := load(t)
	for _, b := range []string{"https://relay.example.com/v1",
		"https://relay.example.com/v1beta/models/foo:generateContent"} {
		u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: b, Dialects: []string{"google.generate_content"}, Preset: upstream.NativeAuth})
		if !errors.Is(err, upstream.ErrAmbiguousBase) {
			t.Errorf("%s: %v %v", b, u, err)
		}
	}
	_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1",
		Dialects: []string{"google.generate_content"}, Preset: upstream.NativeAuth, Mode: upstream.BaseCorrected})
	var e *upstream.Error
	if !errors.As(err, &e) || e.Err != upstream.ErrAmbiguousBase || e.Reason != upstream.ReasonVersionConflict {
		t.Errorf("a version is swapped when corrections are accepted: %v", err)
	}
}

// A server that takes requests unauthenticated is given catalog.AuthNone alone: its dialects' auth is none
// and its signer sends nothing. An empty list, none beside another way, and a credential given to none are
// refused; an absent list is still ErrNoAuth.
func TestUnauthenticatedServer(t *testing.T) {
	cat := load(t)
	none := []catalog.Auth{{Kind: catalog.AuthNone}}
	u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "http://localhost:8000/v1",
		Dialects: []string{"openai.chat_completions", "openai.models"},
		Auth:     map[string][]catalog.Auth{"openai.chat_completions": none, "openai.models": none}})
	if err != nil {
		t.Fatal(err)
	}
	d := u.Dialects[0]
	if !reflect.DeepEqual(d.Auth, none) || !reflect.DeepEqual(d.Models.Auth, none) {
		t.Errorf("auth: %v %v", d.Auth, d.Models.Auth)
	}
	s, err := d.Signer(catalog.Auth{Kind: catalog.AuthNone}, upstream.Credential{})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "http://localhost:8000/v1/chat/completions", nil)
	before := r.Header.Clone()
	if err := s.Sign(r); err != nil || !reflect.DeepEqual(r.Header, before) || r.URL.RawQuery != "" {
		t.Errorf("none signs: %v %v %q", err, r.Header, r.URL.RawQuery)
	}
	var e *upstream.Error
	if _, err := d.Signer(catalog.Auth{Kind: catalog.AuthNone}, upstream.Credential{Key: "k"}); !errors.As(err, &e) || e.Err != upstream.ErrCredentialMismatch {
		t.Errorf("a key for none: %v", err)
	}
	if _, err := d.Signer(catalog.Auth{Kind: "bearer"}, upstream.Credential{Key: "k"}); !errors.As(err, &e) || e.Err != upstream.ErrAuthNotAccepted ||
		!reflect.DeepEqual(e.Candidates, []string{catalog.AuthNone}) {
		t.Errorf("bearer: %v", err)
	}
	for _, tc := range []struct {
		auth []catalog.Auth
		want error
	}{
		{[]catalog.Auth{}, upstream.ErrNoAuth},
		{nil, upstream.ErrNoAuth},
		{[]catalog.Auth{{Kind: catalog.AuthNone}, {Kind: "bearer"}}, upstream.ErrInvalidAuth},
		{[]catalog.Auth{{Kind: catalog.AuthNone, DeploymentIDsOnly: true}}, upstream.ErrInvalidAuth},
		{[]catalog.Auth{{Kind: catalog.AuthNone, Dialects: []string{"openai.chat_completions"}}}, upstream.ErrInvalidAuth},
	} {
		_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "http://localhost:8000/v1", Dialects: []string{"openai.chat_completions"},
			Auth: map[string][]catalog.Auth{"openai.chat_completions": tc.auth}})
		if !errors.Is(err, tc.want) {
			t.Errorf("%v: %v, want %v", tc.auth, err, tc.want)
		}
	}
	if _, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "http://localhost:8000/v1", Dialects: []string{"openai.chat_completions"}}); !errors.Is(err, upstream.ErrNoAuth) {
		t.Errorf("absent: %v", err)
	}
}

// An empty segment inside a base path (team//blue) may be a mount of its own: it is never dropped
// silently. BaseChecked reports it as ambiguous, BaseCorrected collapses it and says so, BaseExact keeps
// it; only trailing slashes go in every mode.
func TestEmptySegments(t *testing.T) {
	cat := load(t)
	for _, tc := range []struct {
		base string
		mode upstream.BaseMode
		want string
		ch   []upstream.Change
		cand []string
	}{
		{"https://relay.example.com/team//blue/v1", upstream.BaseChecked, "", nil,
			[]string{"https://relay.example.com/team/blue/v1", "https://relay.example.com/team//blue/v1"}},
		{"https://relay.example.com/team//blue/v1//", upstream.BaseCorrected, "https://relay.example.com/team/blue/v1",
			[]upstream.Change{{Removed: "/", Reason: "the base had an empty segment (//)"}}, nil},
		{"https://relay.example.com/team//blue/v1/", upstream.BaseExact, "https://relay.example.com/team//blue/v1", nil, nil},
		{"https://relay.example.com//v1", upstream.BaseChecked, "", nil,
			[]string{"https://relay.example.com/v1", "https://relay.example.com//v1"}},
		{"https://relay.example.com//v1", upstream.BaseExact, "https://relay.example.com//v1", nil, nil},
		{"https://relay.example.com/team///v1", upstream.BaseCorrected, "https://relay.example.com/team/v1",
			[]upstream.Change{{Removed: "/", Reason: "the base had an empty segment (//)"}}, nil},
		{"https://relay.example.com/v1///", upstream.BaseChecked, "https://relay.example.com/v1", nil, nil},
	} {
		u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: tc.base, Dialects: []string{"openai.chat_completions"},
			Preset: upstream.NativeAuth, Mode: tc.mode})
		if tc.cand != nil {
			var e *upstream.Error
			if !errors.As(err, &e) || e.Err != upstream.ErrAmbiguousBase || !slices.Equal(e.Candidates, tc.cand) {
				t.Errorf("%s mode %d: %v", tc.base, tc.mode, err)
			}
			continue
		}
		if err != nil || u.Dialects[0].BaseURL != tc.want || !slices.Equal(u.Dialects[0].Changes, tc.ch) {
			t.Errorf("%s mode %d: %v %v", tc.base, tc.mode, u, err)
			continue
		}
		if tc.mode == upstream.BaseExact && u.Dialects[0].Typed != tc.want {
			t.Errorf("%s: typed %s", tc.base, u.Dialects[0].Typed)
		}
	}
}
