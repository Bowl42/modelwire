package bedrock

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a Converse usage object states: a count present as 0 is reported, one left
// out is not, and the input total is reported by inputTokens whether the cache counts come or not.
func TestUsageReported(t *testing.T) {
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
		cr  = neutral.UsageCacheReadTokens
	)
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"inputTokens":0,"outputTokens":0,"totalTokens":0,"cacheReadInputTokens":0,"cacheWriteInputTokens":0}`, in | out | cr},
		{"no cache counts", `{"inputTokens":10,"outputTokens":4,"totalTokens":14}`, in | out},
		{"null and absent", `{"inputTokens":null,"totalTokens":3}`, 0},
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
