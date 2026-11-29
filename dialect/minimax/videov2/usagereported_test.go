package videov2

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a video task's usage states: a token count present as 0 is reported, one
// left out (or null) is not.
func TestUsageReported(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"output_seconds":6,"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`, in | out},
		{"input only", `{"output_seconds":6,"prompt_tokens":12}`, in},
		{"units only", `{"output_seconds":6,"completion_tokens":null}`, 0},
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
