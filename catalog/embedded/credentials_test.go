package embedded_test

import (
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
)

// Every endpoint has a key, unique within its site, and a list of ways to authenticate.
func TestEndpointsHaveKeys(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range c.Providers {
		for _, s := range p.Sites {
			seen := map[string]bool{}
			for _, e := range s.Endpoints {
				if e.Key == "" || seen[e.Key] {
					t.Errorf("%s site %s: endpoint %s has key %q", p.Key, s.Key, e.BaseURL, e.Key)
				}
				seen[e.Key] = true
				if len(s.AuthFor(e, e.Dialects[0])) == 0 {
					t.Errorf("%s site %s endpoint %s: no auth", p.Key, s.Key, e.Key)
				}
			}
		}
	}
}

// A listing's VerifiesCredentials reads an endpoint's own models dialect, a model list at a URL, and a models
// dialect at another endpoint of the site; it states nothing the pages do not.
func TestListingVerifiesCredentials(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		provider, site, endpoint string
		verifies, stated         bool
	}{
		{"anthropic", "api", "api", true, true},            // its own anthropic.models
		{"amazon", "bedrock", "runtime", true, true},       // ListFoundationModels at a URL
		{"amazon", "bedrock", "mantle_openai", true, true}, // openai.models at the mantle endpoint
		{"openai", "api", "api", false, false},             // the pages do not say
		{"deepseek", "api", "api", false, false},
		{"anthropic", "api", "openai_compat", false, false}, // no model list
	} {
		p, _ := c.Provider(x.provider)
		s, ok := p.Site(x.site)
		if !ok {
			t.Fatalf("%s: no site %s", x.provider, x.site)
		}
		var e *catalog.Endpoint
		for i := range s.Endpoints {
			if s.Endpoints[i].Key == x.endpoint {
				e = &s.Endpoints[i]
			}
		}
		if e == nil {
			t.Fatalf("%s %s: no endpoint %s", x.provider, x.site, x.endpoint)
		}
		v, stated := s.Listing(*e, e.Dialects[0], "us-east-1").VerifiesCredentials()
		if v != x.verifies || stated != x.stated {
			t.Errorf("%s %s %s: %v %v, want %v %v", x.provider, x.site, x.endpoint, v, stated, x.verifies, x.stated)
		}
	}
}
