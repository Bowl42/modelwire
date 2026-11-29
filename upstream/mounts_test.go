package upstream_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/upstream"
)

const relay = "https://relay.example.com"

// A refused base suggests no URL grafted from a documented mount onto the caller's prefix: it names the
// mounts the dialect is documented at and points at BaseExact instead.
func TestNoGraftedSuggestions(t *testing.T) {
	cat := load(t)
	for _, tc := range []struct{ path, dialect string }{
		{"/h3/v2", "openrouter.images"},
		{"/openai", "openai.chat_completions"},
		{"/foo/v4", "openai.chat_completions"},
		{"/v1", "ark.tasks"},
		{"/v1/anthropic", "anthropic.messages"},
		{"/v1beta/openai", "google.generate_content"},
	} {
		_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: relay + tc.path, Dialects: []string{tc.dialect}, Preset: upstream.NativeAuth})
		var e *upstream.Error
		if !errors.As(err, &e) || e.Err != upstream.ErrAmbiguousBase || len(e.Candidates) != 0 || len(e.Mounts) == 0 ||
			!strings.Contains(err.Error(), "BaseExact") {
			t.Errorf("%s %s: %v", tc.path, tc.dialect, err)
		}
	}
}

// A relay that drops the documented base's leading segments keeps its version: a base ending with the
// version segment that ends the dialect's documented base is accepted; another version, or none, is not.
func TestVersionEndingMounts(t *testing.T) {
	cat := load(t)
	for _, tc := range []struct {
		path, dialect string
		ok            bool
	}{
		{"/v1", "openrouter.images", true},
		{"/x/v1", "openrouter.images", true},
		{"/h3/v1", "openrouter.videos", true},
		{"/v2", "openrouter.images", false},
		{"/foo/v4", "openai.chat_completions", false},
		{"/api/v4", "openai.chat_completions", false},
		{"/v2", "openai.chat_completions", false},
		{"/openai", "openai.chat_completions", false},
		{"/v1/anthropic", "anthropic.messages", false},
		{"/claude", "anthropic.messages", true},
		{"/anthropic", "anthropic.messages", true},
		{"/gemini", "google.generate_content", true},
		{"/inference/v1", "openai.chat_completions", true},
		{"/api/paas/v4", "openai.chat_completions", true},
		{"/v1beta/openai", "openai.chat_completions", true},
		{"/api/v3", "openai.chat_completions", true},
		{"/beta", "openai.chat_completions", true},
		{"/v4", "zhipu.images", true}, // Zhipu's own documented base ends with v4
		{"/v1", "zhipu.images", false},
	} {
		_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: relay + tc.path, Dialects: []string{tc.dialect}, Preset: upstream.NativeAuth})
		if (err == nil) != tc.ok {
			t.Errorf("%s %s: %v", tc.path, tc.dialect, err)
		}
	}
}

// A documented root mount is a fact about the hosts it is documented on (DeepSeek's): a host the catalog
// does not know, stored bare, is "version missing" for a dialect whose documented mounts are not all
// root (the OpenAI shape: relays serve /v1/...), listing the mounts, the root not among them (no mount
// there for a manual base); on DeepSeek's own host the catalog
// target resolves at the root; a dialect documented at the root only (Anthropic, Gemini) is fine bare.
func TestBareHostRootMount(t *testing.T) {
	cat := load(t)
	for _, d := range []string{"openai.chat_completions", "openai.responses", "openrouter.images", "ark.tasks"} {
		_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: relay + "/", Dialects: []string{d}, Preset: upstream.NativeAuth})
		var e *upstream.Error
		if !errors.As(err, &e) || e.Reason != upstream.ReasonVersionMissing || len(e.Mounts) == 0 || len(e.Candidates) != 0 ||
			!strings.Contains(err.Error(), "BaseExact") || slices.Contains(e.Mounts, "/") {
			t.Errorf("relay bare %s: %v", d, err)
		}
	}
	// a dialect documented at the root alone lists the root among its mounts
	_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: relay + "/v1/anthropic", Dialects: []string{"anthropic.messages"}, Preset: upstream.NativeAuth})
	if e := (*upstream.Error)(nil); !errors.As(err, &e) || !slices.Contains(e.Mounts, "/") {
		t.Errorf("relay /v1/anthropic: %v", err)
	}
	for _, d := range []string{"anthropic.messages", "google.generate_content"} {
		if u, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: relay, Dialects: []string{d}, Preset: upstream.NativeAuth}); err != nil || u.Dialects[0].BaseURL != relay {
			t.Errorf("relay bare %s: %v %v", d, u, err)
		}
	}
	// DeepSeek's own bare host: the catalog target it looks up to resolves there
	ms, err := upstream.Lookup(cat, "https://api.deepseek.com")
	if err != nil || len(ms) == 0 {
		t.Fatal(err)
	}
	target := ms[0].Target
	target.Dialects = []string{"openai.chat_completions", "openai.responses"}
	u, err := upstream.Resolve(cat, target)
	if err != nil || u.Dialects[0].BaseURL != "https://api.deepseek.com" || u.Dialects[1].BaseURL != "https://api.deepseek.com" {
		t.Errorf("deepseek: %v %v", u, err)
	}
}

// A listing target on a site whose chat has a plan's base names each ambiguous dialect with its choices,
// and no dialect with one.
func TestListingAmbiguityNamesDialects(t *testing.T) {
	cat := load(t)
	_, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "zhipu", Site: "cn"})
	if err == nil {
		t.Fatal("no ambiguity")
	}
	var ambiguous []string
	for _, x := range err.(interface{ Unwrap() []error }).Unwrap() {
		var e *upstream.Error
		if !errors.As(x, &e) || e.Err != upstream.ErrAmbiguousTarget || len(e.Candidates) < 2 || e.Dialect == "" ||
			!strings.Contains(e.Error(), `Endpoints["`+e.Dialect+`"]`) {
			t.Errorf("%v", x)
			continue
		}
		ambiguous = append(ambiguous, e.Dialect)
	}
	if !slices.Equal(ambiguous, []string{"openai.chat_completions"}) {
		t.Errorf("ambiguous: %v", ambiguous)
	}
}
