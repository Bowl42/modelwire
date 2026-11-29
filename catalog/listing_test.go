package catalog

import "testing"

// Listing lists by the requested dialect where it is of kind models, else by the first the endpoint
// serves, else as model_list says; VerifiesCredentials reads that list, so an endpoint with two models
// dialects answers for the one a request lists by.
func TestListing(t *testing.T) {
	yes := true
	s := &Site{Endpoints: []Endpoint{{Key: "api", BaseURL: "https://api.example.com",
		Dialects: []string{"openai.chat_completions", "openai.models", "anthropic.models"}}, {Key: "other",
		BaseURL: "https://other.example.com", Dialects: []string{"anthropic.messages"},
		ModelList: &ModelList{Dialect: "anthropic.models", Endpoint: "api"}}}}
	s.Endpoints[0].DialectBehavior = []DialectBehavior{{Dialect: "anthropic.models", VerifiesCredentials: &yes}}
	for _, tc := range []struct {
		endpoint, dialect, want string
		verifies, stated        bool
	}{
		{"api", "anthropic.models", "anthropic.models", true, true},
		{"api", "openai.models", "openai.models", false, false},
		{"api", "openai.chat_completions", "openai.models", false, false},
		{"other", "anthropic.messages", "anthropic.models", true, true},
	} {
		var e Endpoint
		for _, x := range s.Endpoints {
			if x.Key == tc.endpoint {
				e = x
			}
		}
		l := s.Listing(e, tc.dialect, "")
		v, stated := l.VerifiesCredentials()
		if l.Dialect != tc.want || l.At == nil || l.At.Key != "api" || v != tc.verifies || stated != tc.stated {
			t.Errorf("%s %s: %+v %v %v", tc.endpoint, tc.dialect, l, v, stated)
		}
	}
}
