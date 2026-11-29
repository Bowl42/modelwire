package images

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a usage object states: a count present as 0 is reported, one left out (or
// null) is not, and a details object left out does not unset the total's bit.
func TestUsageReported(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`, in | out},
		{"no details", `{"input_tokens":50,"output_tokens":4160,"total_tokens":4210}`, in | out},
		{"null and absent", `{"input_tokens":null,"input_tokens_details":{"text_tokens":3}}`, 0},
	} {
		u, err := readUsage([]byte(c.raw), GenerationsName)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, u.Reported, c.want)
		}
	}
}
