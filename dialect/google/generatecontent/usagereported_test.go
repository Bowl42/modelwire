package generatecontent

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what usageMetadata states: a count present as 0 is reported, one left out (or
// null) is not, and the totals are reported by their base members (promptTokenCount,
// candidatesTokenCount) whether the breakdowns come or not.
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
		{"zeros", `{"promptTokenCount":0,"cachedContentTokenCount":0,"candidatesTokenCount":0,"thoughtsTokenCount":0,"toolUsePromptTokenCount":0}`, in | out | cr | rs | ti},
		{"no breakdowns", `{"promptTokenCount":8,"candidatesTokenCount":3,"totalTokenCount":11}`, in | out},
		{"thoughts only", `{"promptTokenCount":8,"thoughtsTokenCount":5,"totalTokenCount":13}`, in | rs},
		{"null", `{"promptTokenCount":null,"candidatesTokenCount":2}`, out},
		{"absent", `{"totalTokenCount":3}`, 0},
	} {
		u, _, err := decodeUsage([]byte(c.raw))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, u.Reported, c.want)
		}
	}
}
