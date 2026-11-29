package dsimage

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what an image task's usage states: a token count present as 0 is reported, one
// left out (or null) is not.
func TestUsageReported(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"image_count":1,"input_tokens":0,"output_tokens":0}`, in | out},
		{"input only", `{"image_count":1,"input_tokens":3}`, in},
		{"units only", `{"image_count":2,"output_tokens":null}`, 0},
	} {
		o, err := wirejson.Parse([]byte(c.raw))
		if err != nil {
			t.Fatal(err)
		}
		if u, _ := decodeUsage("dashscope.test", o); u.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, u.Reported, c.want)
		}
	}
}
