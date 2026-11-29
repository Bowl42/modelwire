package upstream_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/upstream"
)

// testCatalog is a one-provider catalog whose endpoints a real catalog would not have.
func testCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.Load(fstest.MapFS{"acme/provider.json": {Data: []byte(`{
	  "key": "acme", "display_name": "Acme", "url": "https://example.com/",
	  "sites": [{"key": "main", "regions": ["us"], "auth": [{"kind": "bearer"}], "endpoints": [
	    {"key": "doubled", "base_url": "https://api.example.com/v1", "dialects": ["anthropic.messages"]},
	    {"key": "own", "base_url": "https://api.example.com/v1/chat/completions", "dialects": ["openai.chat_completions"]},
	    {"key": "other", "base_url": "https://api.example.com/v1/images", "dialects": ["openai.images_generations"]},
	    {"key": "repeat", "base_url": "https://api.example.com/v1/v1", "dialects": ["openai.responses"]},
	    {"key": "empty", "base_url": "https://api.example.com/team//v1", "dialects": ["openai.embeddings"]}
	  ]}]}`)}})
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// Each validation error, typed and specific.
func TestErrors(t *testing.T) {
	cat, acme := load(t), testCatalog(t)
	for _, tc := range []struct {
		name   string
		cat    *catalog.Catalog
		target upstream.Target
		err    error
		check  func(e *upstream.Error) bool
	}{
		{"unknown provider", cat, upstream.CatalogTarget{Provider: "nobody"}, upstream.ErrInvalidTarget, nil},
		{"site needed", cat, upstream.CatalogTarget{Provider: "zhipu"}, upstream.ErrAmbiguousTarget,
			func(e *upstream.Error) bool {
				return e.Reason == upstream.ReasonSiteChoice && slices.Equal(e.Candidates, []string{"cn", "intl"})
			}},
		{"site needed for a dialect both serve", cat, upstream.CatalogTarget{Provider: "moonshot", Dialects: []string{"openai.chat_completions"}},
			upstream.ErrAmbiguousTarget, func(e *upstream.Error) bool { return e.Reason == upstream.ReasonSiteChoice }},
		{"site inferred", cat, upstream.CatalogTarget{Provider: "zhipu", Dialects: []string{"zhipu.audio_speech"}}, nil, nil},
		{"site inferred from the region", cat, upstream.CatalogTarget{Provider: "bytedance", Region: "ap-southeast-1",
			Endpoint: "api", Dialects: []string{"ark.images"}}, nil, nil},
		{"no site serves it", cat, upstream.CatalogTarget{Provider: "zhipu", Dialects: []string{"anthropic.models"}}, upstream.ErrInvalidTarget, nil},
		{"endpoint needed", cat, upstream.CatalogTarget{Provider: "alibaba", Site: "intl", Region: "ap-southeast-1", Dialects: []string{"openai.chat_completions"}},
			upstream.ErrAmbiguousTarget, func(e *upstream.Error) bool {
				return e.Reason == upstream.ReasonEndpointChoice &&
					slices.Equal(e.Candidates, []string{"workspace_openai_ap-southeast-1", "shared_openai_ap-southeast-1", "token_plan", "coding_plan"})
			}},
		{"endpoints for beta features are not the default", cat, upstream.CatalogTarget{Provider: "deepseek", Dialects: []string{"openai.chat_completions"}}, nil, nil},
		{"a plan's base is a choice", cat, upstream.CatalogTarget{Provider: "zhipu", Site: "cn", Dialects: []string{"openai.chat_completions"}},
			upstream.ErrAmbiguousTarget, func(e *upstream.Error) bool { return slices.Equal(e.Candidates, []string{"standard", "coding"}) }},
		{"only an endpoint with a stated purpose serves it", cat, upstream.CatalogTarget{Provider: "deepseek", Dialects: []string{"openai.completions"}},
			upstream.ErrAmbiguousTarget, func(e *upstream.Error) bool {
				return e.Reason == upstream.ReasonEndpointChoice && slices.Equal(e.Candidates, []string{"beta"})
			}},
		{"endpoint chosen by the region", cat, upstream.CatalogTarget{Provider: "openai", Region: "eu", Dialects: []string{"openai.chat_completions"}}, nil, nil},
		{"unknown endpoint", cat, upstream.CatalogTarget{Provider: "deepseek", Endpoint: "gamma"}, upstream.ErrInvalidTarget,
			func(e *upstream.Error) bool { return slices.Contains(e.Candidates, "beta") }},
		{"manual without dialects", cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1"}, upstream.ErrInvalidTarget, nil},
		{"auth for an unused dialect", cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1",
			Dialects: []string{"openai.chat_completions"}, Preset: upstream.NativeAuth,
			Auth: map[string][]catalog.Auth{"openai.responses": {{Kind: "bearer"}}}}, upstream.ErrInvalidTarget, nil},
		{"unknown dialect", cat, upstream.CatalogTarget{Provider: "openai", Dialects: []string{"openai.chat"}}, upstream.ErrUnknownDialect, nil},
		{"dialect without a codec", cat, upstream.CatalogTarget{Provider: "amazon", Region: "us-east-1",
			Dialects: []string{"bedrock.twelvelabs_marengo"}}, upstream.ErrUnknownDialect, nil},
		{"dialect not served", cat, upstream.CatalogTarget{Provider: "openai", Dialects: []string{"openrouter.images"}},
			upstream.ErrDialectNotServed, func(e *upstream.Error) bool {
				return slices.Equal(e.Candidates, []string{"openai.images_edits", "openai.images_generations"})
			}},
		{"dialect not served by the endpoint", cat, upstream.CatalogTarget{Provider: "deepseek", Endpoint: "beta",
			Dialects: []string{"openai.responses"}}, upstream.ErrDialectNotServed,
			func(e *upstream.Error) bool {
				return slices.Equal(e.Candidates, []string{"openai.chat_completions", "openai.completions"})
			}},
		{"region not on the site", cat, upstream.CatalogTarget{Provider: "openai", Region: "mars"}, upstream.ErrRegionNotServed,
			func(e *upstream.Error) bool { return slices.Contains(e.Candidates, "eu") }},
		{"region not on the endpoint", cat, upstream.CatalogTarget{Provider: "amazon", Endpoint: "mantle", Region: "ca-central-1",
			Dialects: []string{"openai.responses"}}, upstream.ErrRegionNotServed,
			func(e *upstream.Error) bool {
				return e.Endpoint == "mantle" && slices.Contains(e.Candidates, "us-east-1")
			}},
		{"region served by another endpoint", cat, upstream.CatalogTarget{Provider: "openai", Region: "eu", Endpoint: "",
			Dialects: []string{"openai.chat_completions"}}, nil, nil},
		{"region missing", cat, upstream.CatalogTarget{Provider: "amazon", Dialects: []string{"bedrock.converse"}},
			upstream.ErrMissingVariable, func(e *upstream.Error) bool { return e.Name == "region" }},
		{"variable missing", cat, upstream.CatalogTarget{Provider: "alibaba", Site: "intl", Region: "cn-beijing",
			Endpoint: "workspace_openai_cn-beijing", Dialects: []string{"openai.chat_completions"}},
			upstream.ErrMissingVariable, func(e *upstream.Error) bool {
				return e.Name == "workspace_id" && e.Endpoint == "workspace_openai_cn-beijing" && e.Provider == "alibaba"
			}},
		{"variables missing", cat, upstream.CatalogTarget{Provider: "google", Site: "agent_platform",
			Dialects: []string{"google.predict_long_running"}},
			upstream.ErrMissingVariable, func(e *upstream.Error) bool { return e.Name == "region" }},
		{"no auth", cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1", Dialects: []string{"openai.chat_completions"}},
			upstream.ErrNoAuth, nil},
		{"invalid auth", cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1", Dialects: []string{"openai.chat_completions"},
			Auth: map[string][]catalog.Auth{"openai.chat_completions": {{Kind: "header"}}}}, upstream.ErrInvalidAuth,
			func(e *upstream.Error) bool { return e.Dialect == "openai.chat_completions" }},
		{"doubled by the catalog", acme, upstream.CatalogTarget{Provider: "acme", Endpoint: "doubled"}, upstream.ErrDoubledSegment,
			func(e *upstream.Error) bool { return e.Name == "v1" && e.Endpoint == "doubled" }},
		{"own path in the catalog", acme, upstream.CatalogTarget{Provider: "acme", Endpoint: "own"}, upstream.ErrDoubledSegment,
			func(e *upstream.Error) bool { return e.Name == "chat/completions" }},
		{"repeated in the catalog", acme, upstream.CatalogTarget{Provider: "acme", Endpoint: "repeat"}, upstream.ErrDoubledSegment,
			func(e *upstream.Error) bool { return e.Name == "v1" }},
		{"empty segment in the catalog", acme, upstream.CatalogTarget{Provider: "acme", Endpoint: "empty"}, upstream.ErrInvalidBase,
			func(e *upstream.Error) bool { return e.Endpoint == "empty" }},
		{"another shape in the catalog", acme, upstream.CatalogTarget{Provider: "acme", Endpoint: "other"}, upstream.ErrDialectNotServed,
			func(e *upstream.Error) bool { return slices.Equal(e.Candidates, []string{"openrouter.images"}) }},
		{"doubled manual base", cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/v1/v1",
			Dialects: []string{"openai.chat_completions"}, Preset: upstream.NativeAuth}, upstream.ErrAmbiguousBase,
			func(e *upstream.Error) bool {
				return e.Reason == upstream.ReasonCorrection && slices.Contains(e.Candidates, "https://relay.example.com/v1")
			}},
		{"ambiguous base", cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/openai", Dialects: []string{"openai.chat_completions"},
			Preset: upstream.NativeAuth}, upstream.ErrAmbiguousBase, nil},
		{"invalid base", cat, upstream.ManualTarget{BaseURL: "relay", Dialects: []string{"openai.chat_completions"},
			Preset: upstream.NativeAuth}, upstream.ErrInvalidBase, nil},
	} {
		_, err := upstream.Resolve(tc.cat, tc.target)
		if tc.err == nil {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		var e *upstream.Error
		if !errors.Is(err, tc.err) || !errors.As(err, &e) || (tc.check != nil && !tc.check(e)) {
			t.Errorf("%s: %v (%+v), want %v", tc.name, err, e, tc.err)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "upstream: ") {
			t.Errorf("%s: %q", tc.name, err)
		}
	}
	// every problem is reported, not only the first
	_, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "google", Site: "agent_platform", Region: "",
		Dialects: []string{"google.predict_long_running", "openai.chat_completions"}})
	if !errors.Is(err, upstream.ErrMissingVariable) || !errors.Is(err, upstream.ErrDialectNotServed) {
		t.Errorf("joined: %v", err)
	}
	if _, err := upstream.Resolve(nil, upstream.CatalogTarget{}); !errors.Is(err, upstream.ErrInvalidTarget) {
		t.Errorf("nil catalog: %v", err)
	}
}
