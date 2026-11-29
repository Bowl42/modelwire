package tasks

import (
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a video task's usage states: prompt_tokens present as 0 is reported, left
// out (or null) is not; completion_tokens is the video_tokens unit, never an output count.
func TestUsageReported(t *testing.T) {
	const in = neutral.UsageInputTokens
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zero", `{"prompt_tokens":0,"completion_tokens":108900,"total_tokens":108900}`, in},
		{"units only", `{"completion_tokens":108900,"total_tokens":108900}`, 0},
		{"null", `{"prompt_tokens":null,"completion_tokens":1}`, 0},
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
