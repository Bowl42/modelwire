package batches

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a batch's usage states: a count present as 0 is reported, one left out (or
// null) is not, and a details object left out does not unset the total's bit; what the wire stated does
// not make the kept object differ.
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
		{"zeros", `{"input_tokens":0,"input_tokens_details":{"cached_tokens":0},"output_tokens":0,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":0}`, in | out | cr | rs},
		{"no details", `{"input_tokens":5,"output_tokens":7}`, in | out},
		{"null and absent", `{"input_tokens":null,"output_tokens_details":{"reasoning_tokens":null}}`, 0},
	} {
		u, err := decodeUsage([]byte(c.raw))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, u.Reported, c.want)
		}
		if got := encodeUsage(u, wire.ResponseOptions{}, "usage."); string(got) != c.raw {
			t.Errorf("%s: written %s, want the object kept", c.name, got)
		}
	}
}
