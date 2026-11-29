package chat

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
		{"no details", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}`, in | out},
		{"details without the counts", `{"prompt_tokens":5,"completion_tokens":7,"prompt_tokens_details":{"audio_tokens":1},"completion_tokens_details":{}}`, in | out},
		{"null counts", `{"prompt_tokens":null,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":null}}`, out},
		{"absent", `{"total_tokens":3}`, 0},
		{"DeepSeek cache counts", `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":10}`, in | out | cr},
	} {
		u, err := decodeUsage([]byte(c.raw))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, u.Reported, c.want)
		}
	}
}
