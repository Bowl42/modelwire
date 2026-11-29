package mmwire

import (
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// A token count written as none is left out (not Reported, never 0), named in Unread and written again as
// it came; the other counts are read. Members the codec does not read as counts (and a total_tokens that
// is no count) never make one. A usage that is not an object cannot be read.
func TestUsageUnread(t *testing.T) {
	const in, out = neutral.UsageInputTokens, neutral.UsageOutputTokens
	for _, c := range []struct {
		name, raw string
		reported  neutral.UsageFields
		input     int
		output    int
		unread    []string
	}{
		{"unknown members", `{"total_tokens":"lots","input_tokens":3,"output_tokens":4,"foo":"bar","details":{"x":"y"}}`, in | out, 3, 4, nil},
		{"input a string", `{"total_tokens":7,"input_tokens":"3","output_tokens":4}`, out, 0, 4, []string{"input_tokens"}},
		{"output a fraction", `{"total_tokens":7,"input_tokens":3,"output_tokens":4.5}`, in, 3, 0, []string{"output_tokens"}},
		{"input negative", `{"input_tokens":-3,"output_tokens":4}`, out, 0, 4, []string{"input_tokens"}},
		{"both", `{"input_tokens":"3","output_tokens":{}}`, 0, 0, 0, []string{"input_tokens", "output_tokens"}},
	} {
		u, err := ReadTokens([]byte(c.raw), "minimax.test")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var names []string
		for _, x := range u.Unread {
			names = append(names, x.Name)
		}
		if u.Reported != c.reported || u.InputTokens != c.input || u.OutputTokens != c.output || !slices.Equal(names, c.unread) {
			t.Errorf("%s: %+v", c.name, u)
		}
		jsontest.Same(t, c.name, []byte(c.raw), WriteTokens(u, "minimax.test"))
	}
	for _, raw := range []string{`"x"`, `[1]`, `{"input_tokens":`} {
		if _, err := ReadTokens([]byte(raw), "minimax.test"); err == nil {
			t.Errorf("%s: read", raw)
		}
	}
}

// A usage of another dialect is written with only the counts it states: an unread count, or a zero
// nobody reported, is left out (never 0, never negative), and no total is made where a count is unread or
// unstated.
func TestPutTokensForeign(t *testing.T) {
	unread := func(u *neutral.Usage, name string, c neutral.UsageCount) *neutral.Usage {
		u.AddUnread(name, []byte(`"x"`), c)
		return u
	}
	for _, c := range []struct {
		name string
		u    *neutral.Usage
		want string
	}{
		{"both stated", &neutral.Usage{InputTokens: 3, OutputTokens: 4, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"total_tokens":7,"input_tokens":3,"output_tokens":4}`},
		{"a zero reported", &neutral.Usage{OutputTokens: 4, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"total_tokens":4,"input_tokens":0,"output_tokens":4}`},
		{"input unstated", &neutral.Usage{OutputTokens: 4, Reported: neutral.UsageOutputTokens}, `{"output_tokens":4}`},
		{"input unread", unread(&neutral.Usage{OutputTokens: 4, Reported: neutral.UsageOutputTokens}, "prompt_tokens", neutral.CountOf(neutral.UsageInputTokens)), `{"output_tokens":4}`},
		{"another count unread", unread(&neutral.Usage{InputTokens: 3, OutputTokens: 4, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, "cost", neutral.CountIn(neutral.UsageCost, "")), `{"input_tokens":3,"output_tokens":4}`},
		{"negative", &neutral.Usage{InputTokens: -3, OutputTokens: 4, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"output_tokens":4}`},
		// States decides (Reported), not the value: a non-zero count unreported is not stated, nor one an
		// unread entry stands for, whatever it holds
		{"not zero, unreported", &neutral.Usage{InputTokens: 3, OutputTokens: 4}, `{}`},
		{"not zero, unread", unread(&neutral.Usage{InputTokens: 3, OutputTokens: 4, Reported: neutral.UsageOutputTokens}, "input_tokens", neutral.CountOf(neutral.UsageInputTokens)), `{"output_tokens":4}`},
	} {
		jsontest.Same(t, c.name, []byte(c.want), WriteTokens(c.u, "minimax.test"))
	}
}
