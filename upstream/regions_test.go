package upstream_test

import (
	"errors"
	"testing"
	"testing/fstest"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/upstream"
)

// A URL on an official host whose captures disagree (two regions) or name a region the endpoint does not
// serve is still on an official host: Lookup keeps a host-level match saying why, and a manual target is
// refused as official, whatever its mode.
func TestConflictingCapturesStayOfficial(t *testing.T) {
	cat := load(t)
	for _, u := range []string{
		"https://us-central1-aiplatform.googleapis.com/v1/projects/p/locations/europe-west1",
		"https://bedrock-runtime.mars-1.amazonaws.com",
	} {
		ms, err := upstream.Lookup(cat, u)
		if err != nil || len(ms) == 0 || ms[0].Kind != upstream.MatchHost || len(ms[0].Conflicts) == 0 || ms[0].Target.Region != "" {
			t.Errorf("Lookup(%s) = %v %v", u, ms, err)
		}
		for _, mode := range []upstream.BaseMode{upstream.BaseExact, upstream.BaseChecked, upstream.BaseRoot} {
			_, err := upstream.Resolve(cat, upstream.ManualTarget{BaseURL: u, Mode: mode, Preset: upstream.NativeAuth,
				Dialects: []string{"google.predict_long_running"}})
			if !errors.Is(err, upstream.ErrOfficialEndpoint) {
				t.Errorf("%s mode %d: %v", u, mode, err)
			}
		}
	}
}

// Endpoints keys are dialect names: a misspelt one is an error, not ignored; a registered dialect the
// target does not use stays allowed (Lookup's hints name several).
func TestEndpointsKeysValidated(t *testing.T) {
	cat := load(t)
	_, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "zhipu", Site: "cn",
		Endpoints: map[string]string{"openai.chat_completion": "coding"}, Dialects: []string{"openai.chat_completions"}})
	var e *upstream.Error
	if !errors.As(err, &e) || e.Err != upstream.ErrUnknownDialect || e.Dialect != "openai.chat_completion" {
		t.Errorf("misspelt key: %v", err)
	}
	u, err := upstream.Resolve(cat, upstream.CatalogTarget{Provider: "zhipu", Site: "cn",
		Endpoints: map[string]string{"openai.chat_completions": "coding", "anthropic.messages": "anthropic"}, Dialects: []string{"openai.chat_completions"}})
	if err != nil || u.Dialects[0].Endpoint != "coding" {
		t.Errorf("unused registered key: %v %v", u, err)
	}
}

// Two regions read for one {region}, both served: still a conflict, the region left unknown.
func TestTwoServedRegionsConflict(t *testing.T) {
	cat, err := catalog.Load(fstest.MapFS{"acme/provider.json": {Data: []byte(`{
	  "key": "acme", "display_name": "Acme", "url": "https://example.com/",
	  "sites": [{"key": "main", "regions": ["east", "west"], "auth": [{"kind": "bearer"}], "endpoints": [
	    {"base_url": "https://{region}.api.example.com/v1/locations/{region}", "regions": ["east", "west"], "dialects": ["openai.chat_completions"]}
	  ]}]}`)}})
	if err != nil {
		t.Fatal(err)
	}
	ms, err := upstream.Lookup(cat, "https://east.api.example.com/v1/locations/west")
	if err != nil || len(ms) != 1 || ms[0].Kind != upstream.MatchHost || ms[0].Target.Region != "" || len(ms[0].Conflicts) != 1 {
		t.Errorf("%v %v", ms, err)
	}
	ms, _ = upstream.Lookup(cat, "https://east.api.example.com/v1/locations/east")
	if len(ms) != 1 || ms[0].Kind != upstream.MatchExact || ms[0].Target.Region != "east" || len(ms[0].Conflicts) != 0 {
		t.Errorf("consistent: %v", ms)
	}
}
