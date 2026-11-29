package dschat

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a usage object states, read by the decoder and by the passthrough scan
// alike: a count present as 0 is reported, one left out (or null) is not, cache reads are reported at the
// top or under prompt_tokens_details, and a details object left out does not unset the total's bit.
func TestUsageReported(t *testing.T) {
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
		cr  = neutral.UsageCacheReadTokens
		rs  = neutral.UsageReasoningTokens
	)
	c := New("dashscope.text_generation", "", false)
	for _, tc := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"input_tokens":0,"output_tokens":0,"prompt_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}`, in | out | cr | rs},
		{"top cached", `{"input_tokens":4,"output_tokens":1,"cached_tokens":0}`, in | out | cr},
		{"no details", `{"input_tokens":4,"output_tokens":1,"total_tokens":5}`, in | out},
		{"null and absent", `{"input_tokens":null,"output_tokens_details":{"text_tokens":1},"total_tokens":1}`, 0},
	} {
		u, err := c.decodeUsage([]byte(tc.raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		s, err := c.scanUsage([]byte(tc.raw))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if u.Reported != tc.want || s.Reported != tc.want {
			t.Errorf("%s: Reported %v (decoded) and %v (scanned), want %v", tc.name, u.Reported, s.Reported, tc.want)
		}
	}
}
