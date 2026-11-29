package mmwire

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a token usage states: a count present as 0 is reported, one left out (or
// null) is not.
func TestUsageReported(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"total_tokens":0,"input_tokens":0,"output_tokens":0}`, in | out},
		{"input only", `{"total_tokens":3,"input_tokens":3}`, in},
		{"null and absent", `{"input_tokens":null}`, 0},
	} {
		u, err := ReadTokens([]byte(c.raw), "minimax.test")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, u.Reported, c.want)
		}
	}
}
