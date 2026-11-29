package images

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what an image usage states: a token count present as 0 is reported, one left
// out (or null) is not.
func TestUsageReported(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"generated_images":1,"input_tokens":0,"output_tokens":0,"total_tokens":0}`, in | out},
		{"output only", `{"generated_images":1,"output_tokens":16384,"total_tokens":16384}`, out},
		{"null and absent", `{"generated_images":1,"input_tokens":null}`, 0},
	} {
		u, err := readUsage([]byte(c.raw))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, u.Reported, c.want)
		}
	}
}
