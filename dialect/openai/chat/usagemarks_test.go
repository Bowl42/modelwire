package chat

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// What a usage leaves out is in its Marks, apart from what it states as 0, and written again as it came:
// a details object that did not come is no report of 0, nor written as one; one that came with 0 is.
func TestUsageMarks(t *testing.T) {
	for _, c := range []struct {
		name, raw string
		marks     uint32
		extra     bool // members kept as they came (the details objects, whole)
	}{
		{"no details", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}`, UsageNoPromptTokensDetails | UsageNoCompletionTokensDetails, false},
		{"details of 0", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}`, 0, true},
		{"counts left out", `{"prompt_tokens_details":{"cached_tokens":1},"completion_tokens_details":{"reasoning_tokens":0}}`, UsageNoPromptTokens | UsageNoCompletionTokens | UsageNoTotalTokens, true},
		{"DeepSeek", `{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11,"prompt_cache_hit_tokens":4,"prompt_cache_miss_tokens":6,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens_details":{"reasoning_tokens":0}}`, UsagePromptCache, true},
		{"a member of its own", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12,"x_note":"a","prompt_tokens_details":{},"completion_tokens_details":{}}`, 0, true},
	} {
		u, err := decodeUsage([]byte(c.raw))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.marks != 0 && (u.Marks.Of != Name || u.Marks.Bits != c.marks) || c.marks == 0 && u.Marks != (neutral.UsageMarks{}) {
			t.Errorf("%s: marks %+v, want %b", c.name, u.Marks, c.marks)
		}
		if (u.Extra != nil) != c.extra {
			t.Errorf("%s: extra %v", c.name, u.Extra)
		}
		back, err := encodeUsage(u, wire.ResponseOptions{})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !wirejson.Equal(back, []byte(c.raw)) {
			t.Errorf("%s: written again %s", c.name, back)
		}
	}
}
