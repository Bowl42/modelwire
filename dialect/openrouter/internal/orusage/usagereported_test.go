package orusage

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a usage object states: a count present as 0 is reported, one left out (or
// null) is not, and a details object left out does not unset the total's bit.
func TestUsageReported(t *testing.T) {
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
		cr  = neutral.UsageCacheReadTokens
		rs  = neutral.UsageReasoningTokens
	)
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"prompt_tokens":0,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}`, in | out | cr | rs},
		{"no details", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12,"cost":0.01}`, in | out},
		{"cost only", `{"cost":0.5}`, 0},
		{"null", `{"prompt_tokens":null,"prompt_tokens_details":{"cached_tokens":null}}`, 0},
	} {
		u, err := Read([]byte(c.raw), "openrouter.test")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, u.Reported, c.want)
		}
	}
}
