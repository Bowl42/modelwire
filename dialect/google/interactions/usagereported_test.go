package interactions

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a usage object states: a count present as 0 is reported (and kept as it
// came), one left out (or null) is not, and the totals are reported by their base members whether the
// breakdowns come or not.
func TestUsageReported(t *testing.T) {
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
		cr  = neutral.UsageCacheReadTokens
		rs  = neutral.UsageReasoningTokens
		ti  = neutral.UsageToolInputTokens
	)
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"total_input_tokens":0,"total_output_tokens":0,"total_thought_tokens":0,"total_cached_tokens":0,"total_tool_use_tokens":0}`, in | out | cr | rs | ti},
		{"no breakdowns", `{"total_input_tokens":8,"total_output_tokens":3,"total_tokens":11}`, in | out},
		{"null", `{"total_input_tokens":null,"total_output_tokens":2}`, out},
		{"absent", `{"total_tokens":3}`, 0},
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
