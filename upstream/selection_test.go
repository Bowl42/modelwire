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

// A plan's base changes billing: where a site serves a dialect at a standard endpoint and a plan's, an
// unnamed target is ambiguous between them. Other purposes (beta, regional, ...) stay off by default.
func TestPlanEndpointsAreAChoice(t *testing.T) {
	cat := load(t)
	for _, tc := range []struct {
		target upstream.CatalogTarget
		want   []string // ambiguity candidates; nil: resolves
		base   string
	}{
		{upstream.CatalogTarget{Provider: "zhipu", Site: "cn", Dialects: []string{"openai.chat_completions"}}, []string{"standard", "coding"}, ""},
		{upstream.CatalogTarget{Provider: "zhipu", Site: "intl", Dialects: []string{"openai.chat_completions"}}, []string{"standard", "coding"}, ""},
		{upstream.CatalogTarget{Provider: "bytedance", Site: "ark", Dialects: []string{"openai.chat_completions"}}, []string{"api", "coding_v3"}, ""},
		{upstream.CatalogTarget{Provider: "bytedance", Site: "ark", Dialects: []string{"anthropic.messages"}}, []string{"compatible", "coding"}, ""},
		{upstream.CatalogTarget{Provider: "alibaba", Site: "cn", Region: "cn-beijing", Dialects: []string{"openai.chat_completions"}},
			[]string{"workspace_openai_cn-beijing", "shared_openai_cn-beijing", "token_plan", "coding_plan"}, ""},
		// named, the standard endpoint is used
		{upstream.CatalogTarget{Provider: "zhipu", Site: "cn", Endpoint: "standard", Dialects: []string{"openai.chat_completions"}}, nil,
			"https://open.bigmodel.cn/api/paas/v4"},
		// a dialect only the standard endpoint serves is no choice
		{upstream.CatalogTarget{Provider: "zhipu", Site: "cn", Dialects: []string{"zhipu.images"}}, nil, "https://open.bigmodel.cn/api/paas/v4"},
		// beta, regional, specialised: off by default
		{upstream.CatalogTarget{Provider: "deepseek", Dialects: []string{"openai.chat_completions"}}, nil, "https://api.deepseek.com"},
		{upstream.CatalogTarget{Provider: "minimax", Site: "intl", Dialects: []string{"minimax.t2a"}}, nil, "https://api.minimax.io"},
		{upstream.CatalogTarget{Provider: "amazon", Region: "us-east-1", Dialects: []string{"openai.chat_completions"}}, nil,
			"https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"},
	} {
		u, err := upstream.Resolve(cat, tc.target)
		if tc.want != nil {
			var e *upstream.Error
			if !errors.As(err, &e) || e.Err != upstream.ErrAmbiguousTarget || e.Reason != upstream.ReasonEndpointChoice || !slices.Equal(e.Candidates, tc.want) {
				t.Errorf("%+v: %v", tc.target, err)
			}
			continue
		}
		if err != nil || u.Dialects[0].BaseURL != tc.base {
			t.Errorf("%+v: %v %v", tc.target, u, err)
		}
	}
}

// BaseChecked accepts a base only where it ends with a mount the dialect is documented at (a catalog
// endpoint's full base path for it, on any site, or its registry base_path), or, for a dialect its
// publisher documents at the root, carries no version; and the error lists no empty path.
func TestDocumentedMounts(t *testing.T) {
	cat := load(t)
	const r = "https://relay.example.com"
	for _, tc := range []struct {
		path, dialect string
		ok            bool
	}{
		{"/v1", "openai.chat_completions", true},
		{"/team/v1", "openai.chat_completions", true},
		{"/api/v3", "openai.chat_completions", true},        // Ark's base for it
		{"/api/paas/v4", "openai.chat_completions", true},   // Zhipu's
		{"/v1beta/openai", "openai.chat_completions", true}, // Gemini's OpenAI face
		{"/beta", "openai.chat_completions", true},          // DeepSeek's beta base
		{"/foo/v4", "openai.chat_completions", false},
		{"/v4", "openai.chat_completions", false},
		{"/api/v4", "openai.chat_completions", false},
		{"/x/v1", "openrouter.images", true}, // OpenRouter's /api/v1 ends with v1: a relay dropping /api
		{"/x/api/v1", "openrouter.images", true},
		{"/claude", "anthropic.messages", true}, // the publisher's own is the root
		{"", "anthropic.files", true},           // Anthropic's own Files API is at its root
		{"/v1/claude", "anthropic.messages", false},
		// a catalog mount does not excuse a version before it, for a dialect whose paths carry it
		{"/v1/anthropic", "anthropic.messages", false},
		{"/v1/apps/anthropic", "anthropic.messages", false},
		{"/v1beta/anthropic", "anthropic.messages", false},
		{"/apps/anthropic", "anthropic.messages", true},
		{"/team/anthropic", "anthropic.messages", true},
		{"/v1beta", "google.generate_content", false},
		{"/v1/gemini", "google.generate_content", false},
		{"/gemini", "google.generate_content", true},
		// a dialect whose documented base carries the version is not so restricted: a relay prefix before
		// its mount is the relay's own
		{"/gw/v2/api/v3", "ark.tasks", true},
		{"/v3", "ark.tasks", true}, // Ark's /api/v3 ends with v3
		{"/v1", "ark.tasks", false},
		{"/team/api/v3", "ark.tasks", true},
	} {
		_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: r + tc.path, Dialects: []string{tc.dialect}, Preset: upstream.NativeAuth})
		if (err == nil) != tc.ok {
			t.Errorf("%s %s: %v", tc.path, tc.dialect, err)
		}
		if err != nil && (strings.Contains(err.Error(), ", ,") || strings.Contains(err.Error(), "(,") || strings.Contains(err.Error(), ", )")) {
			t.Errorf("%s %s: an empty item: %v", tc.path, tc.dialect, err)
		}
	}
}

// A literal host is never also matched by a template whose placeholder captures its label: Alibaba's plan
// and trial hosts are not workspaces named token-plan or trial.
func TestLiteralHostWins(t *testing.T) {
	cat := load(t)
	for _, tc := range []struct{ url, endpoint string }{
		{"https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", "token_plan"},
		{"https://trial.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", "trial_openai_cn-beijing"},
		{"https://trial.ap-southeast-1.maas.aliyuncs.com/apps/anthropic", "trial_anthropic_ap-southeast-1"},
	} {
		ms, err := upstream.Lookup(cat, tc.url)
		if err != nil || len(ms) == 0 {
			t.Fatalf("%s: %v", tc.url, err)
		}
		for _, m := range ms {
			if strings.HasPrefix(m.Endpoint, "workspace_") {
				t.Errorf("%s: matched %v", tc.url, m)
			}
		}
		if ms[0].Endpoint != tc.endpoint {
			t.Errorf("%s: first %v", tc.url, ms[0])
		}
	}
	// a real workspace host still matches its template
	ms, _ := upstream.Lookup(cat, "https://ws-1.cn-beijing.maas.aliyuncs.com/compatible-mode/v1")
	if len(ms) == 0 || ms[0].Endpoint != "workspace_openai_cn-beijing" {
		t.Errorf("workspace: %v", ms)
	}
}

// An endpoint that serves exactly one region needs no Region.
func TestSingleRegionEndpoint(t *testing.T) {
	cat := load(t)
	u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "alibaba", Site: "intl", Endpoint: "workspace_openai_cn-beijing",
		Variables: map[string]string{"workspace_id": "w"}, Dialects: []string{"openai.chat_completions"}})
	if err != nil || u.Dialects[0].BaseURL != "https://w.cn-beijing.maas.aliyuncs.com/compatible-mode/v1" || u.Dialects[0].Region != "cn-beijing" {
		t.Errorf("%v %v", u, err)
	}
	u, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "alibaba", Site: "intl",
		Endpoints: map[string]string{"openai.chat_completions": "token_plan"}, Dialects: []string{"openai.chat_completions"}})
	if err != nil || u.Dialects[0].BaseURL != "https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1" {
		t.Errorf("%v %v", u, err)
	}
	// several regions still need one
	_, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "amazon", Endpoint: "runtime", Dialects: []string{"bedrock.converse"}})
	if !errors.Is(err, upstream.ErrMissingVariable) {
		t.Errorf("bedrock: %v", err)
	}
}

// A dialect only a plan's base serves is not picked silently either.
func TestOnlyPlanServes(t *testing.T) {
	cat, err := catalog.Load(fstest.MapFS{"acme/provider.json": {Data: []byte(`{
	  "key": "acme", "display_name": "Acme", "url": "https://example.com/",
	  "sites": [{"key": "main", "auth": [{"kind": "bearer"}], "endpoints": [
	    {"key": "api", "base_url": "https://api.example.com/v1", "dialects": ["openai.chat_completions"]},
	    {"key": "plan", "base_url": "https://api.example.com/plan/v1", "dialects": ["openai.responses"],
	     "purpose": {"kind": "plan", "source": {"ref": "docs"}}}
	  ]}]}`)}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = upstream.Resolve(cat, upstream.CatalogTarget{Provider: "acme", Dialects: []string{"openai.responses"}})
	var e *upstream.Error
	if !errors.As(err, &e) || e.Err != upstream.ErrDialectNotServed || e.Endpoint != "plan" || !strings.Contains(e.Detail, `Endpoints["openai.responses"]`) {
		t.Errorf("%v", err)
	}
	// a listing target leaves it out rather than fail on it
	if u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "acme"}); err != nil || len(u.Dialects) != 1 || u.Dialects[0].Name != "openai.chat_completions" {
		t.Errorf("listing: %v %v", u, err)
	}
	if u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "acme", Endpoint: "plan", Dialects: []string{"openai.responses"}}); err != nil ||
		u.Dialects[0].BaseURL != "https://api.example.com/plan/v1" {
		t.Errorf("named: %v %v", u, err)
	}
}

// For a dialect whose paths carry the version, the base's first version segment on is another dialect's.
func TestRootDialectVersionCut(t *testing.T) {
	cat := load(t)
	_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: "https://relay.example.com/team/v1beta/openai/v2",
		Dialects: []string{"google.generate_content"}, Preset: upstream.NativeAuth})
	var e *upstream.Error
	if !errors.As(err, &e) || e.Reason != upstream.ReasonVersionConflict || e.Name != "v1beta" || len(e.Candidates) != 0 {
		t.Errorf("%v", err)
	}
}
