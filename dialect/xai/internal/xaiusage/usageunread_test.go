package xaiusage

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// unreadNames is the names of a usage's unread counts.
func unreadNames(u *neutral.Usage) []string {
	var s []string
	for _, c := range u.Unread {
		s = append(s, c.Name)
	}
	return s
}

// A count (or the cost) written as none (a string, a fraction, a negative number) is left out, not
// Reported, and named in Unread, the others read; written again it is as it came, never 0. Members that
// are no count of the neutral form, at the top or in the details objects, never make one and are kept.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, raw string
		in, out   int
		cached    int
		inMods    map[string]int
		cost      string
		reported  neutral.UsageFields
		unread    []string
		kept      []string // written again as they came
	}{
		{"unknown members", `{"cost_in_usd_ticks":100,"input_tokens":5,"input_tokens_details":{"cached_tokens":1,"text_tokens":5,"audio_tokens":null,"note":"x","more":{"a":1}},"output_tokens":7,"total_tokens":12,"foo":"bar","bar":{"x":1}}`,
			5, 7, 1, map[string]int{"text": 5}, "0.00000001", neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens, nil,
			[]string{`"note":"x"`, `"audio_tokens":null`, `"more":{"a":1}`, `"foo":"bar"`, `"bar":{"x":1}`}},
		{"input a string", `{"input_tokens":"5","output_tokens":7,"total_tokens":12}`,
			0, 7, 0, nil, "", neutral.UsageOutputTokens, []string{"input_tokens"}, []string{`"input_tokens":"5"`, `"total_tokens":12`}},
		{"output a fraction", `{"input_tokens":5,"output_tokens":7.5}`,
			5, 0, 0, nil, "", neutral.UsageInputTokens, []string{"output_tokens"}, []string{`"output_tokens":7.5`}},
		{"cached negative", `{"input_tokens":5,"input_tokens_details":{"cached_tokens":-1,"image_tokens":4},"output_tokens":7,"total_tokens":12}`,
			5, 7, 0, map[string]int{"image": 4}, "", neutral.UsageInputTokens | neutral.UsageOutputTokens, []string{"input_tokens_details.cached_tokens"}, []string{`"cached_tokens":-1`}},
		{"a modality a string", `{"input_tokens":5,"output_tokens":7,"output_tokens_details":{"reasoning_tokens":2,"image_tokens":"5"},"total_tokens":12}`,
			5, 7, 0, nil, "", neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, []string{"output_tokens_details.image_tokens"}, []string{`"image_tokens":"5"`}},
		{"details no object", `{"input_tokens":5,"input_tokens_details":[1],"output_tokens":7,"total_tokens":12}`,
			5, 7, 0, nil, "", neutral.UsageInputTokens | neutral.UsageOutputTokens, []string{"input_tokens_details"}, []string{`"input_tokens_details":[1]`}},
		{"cost a string", `{"cost_in_usd_ticks":"100","input_tokens":5,"output_tokens":7,"total_tokens":12}`,
			5, 7, 0, nil, "", neutral.UsageInputTokens | neutral.UsageOutputTokens, []string{"cost_in_usd_ticks"}, []string{`"cost_in_usd_ticks":"100"`}},
		{"total a string", `{"input_tokens":5,"output_tokens":7,"total_tokens":"12"}`,
			5, 7, 0, nil, "", neutral.UsageInputTokens | neutral.UsageOutputTokens, nil, []string{`"total_tokens":"12"`}},
	} {
		u, err := Read([]byte(c.raw), "xai.test")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := unreadNames(u); !slices.Equal(got, c.unread) {
			t.Errorf("%s: Unread %v, want %v", c.name, got, c.unread)
		}
		var cost string
		if u.Cost != nil {
			cost = u.Cost.Amount
		}
		if u.InputTokens != c.in || u.OutputTokens != c.out || u.CacheReadTokens != c.cached || u.Reported != c.reported || cost != c.cost ||
			c.inMods != nil && !maps.Equal(u.InputByModality, c.inMods) {
			t.Errorf("%s: %+v", c.name, u)
		}
		out := Write(u, "xai.test")
		for _, k := range c.kept {
			if !bytes.Contains(out, []byte(k)) {
				t.Errorf("%s: written %s, want %s in it", c.name, out, k)
			}
		}
		for _, x := range u.Unread {
			if n := x.Name[strings.LastIndexByte(x.Name, '.')+1:]; bytes.Contains(out, fmt.Appendf(nil, `"%s":0`, n)) {
				t.Errorf("%s: written %s: %s as 0", c.name, out, n)
			}
		}
	}
}

// A usage that is not an object cannot be read at all.
func TestUsageNotObject(t *testing.T) {
	for _, raw := range []string{`"x"`, `[1]`} {
		if _, err := Read([]byte(raw), "xai.test"); err == nil {
			t.Errorf("%s: read", raw)
		}
	}
}

// Each unread count stands for the count of the usage it is: a string of ticks is no charge.
func TestUsageUnreadCount(t *testing.T) {
	u, err := Read([]byte(`{"cost_in_usd_ticks":"100","input_tokens":"5","input_tokens_details":{"cached_tokens":1.5,"text_tokens":"5"},"output_tokens":-1,"output_tokens_details":{"reasoning_tokens":"2","image_tokens":0.5}}`), "xai.test")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]neutral.UsageCount{
		"cost_in_usd_ticks":                      neutral.CountIn(neutral.UsageCost, ""),
		"input_tokens":                           neutral.CountOf(neutral.UsageInputTokens),
		"output_tokens":                          neutral.CountOf(neutral.UsageOutputTokens),
		"input_tokens_details.cached_tokens":     neutral.CountOf(neutral.UsageCacheReadTokens),
		"input_tokens_details.text_tokens":       neutral.CountIn(neutral.UsageInputByModality, "text"),
		"output_tokens_details.reasoning_tokens": neutral.CountOf(neutral.UsageReasoningTokens),
		"output_tokens_details.image_tokens":     neutral.CountIn(neutral.UsageOutputByModality, "image"),
	}
	if len(u.Unread) != len(want) || u.Cost != nil || u.Reported != 0 {
		t.Fatalf("%+v", u)
	}
	for _, x := range u.Unread {
		if x.Count != want[x.Name] || !u.Unstated(x.Count) {
			t.Errorf("%s: %+v", x.Name, x.Count)
		}
	}
}

// Another dialect's usage is written with the counts it states only: an unread, unstated or negative
// count is left out (never 0), and no total is made where any count is unread or a summand unstated.
func TestWriteForeign(t *testing.T) {
	unread := []neutral.UnreadCount{{Name: "x", Value: []byte(`"5"`), Count: neutral.CountOf(neutral.UsageReasoningTokens)}}
	both := neutral.UsageInputTokens | neutral.UsageOutputTokens
	for _, c := range []struct {
		name string
		u    neutral.Usage
		want string
	}{
		{"stated", neutral.Usage{InputTokens: 3, OutputTokens: 5, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"input_tokens":3,"output_tokens":5,"total_tokens":8}`},
		{"reported zeros", neutral.Usage{Reported: both}, `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`},
		{"none stated", neutral.Usage{InputByModality: map[string]int{"text": 3}}, `{"input_tokens_details":{"text_tokens":3}}`},
		{"output unstated", neutral.Usage{InputTokens: 3, Reported: neutral.UsageInputTokens}, `{"input_tokens":3}`},
		{"a non-zero count an unread entry stands for", neutral.Usage{InputTokens: 3, OutputTokens: 5,
			Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"5"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}, Reported: neutral.UsageInputTokens}, `{"input_tokens":3}`},
		{"a count unread", neutral.Usage{InputTokens: 3, OutputTokens: 5, Unread: unread, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"input_tokens":3,"output_tokens":5}`},
		{"negative", neutral.Usage{InputTokens: -3, OutputTokens: 5, OutputByModality: map[string]int{"image": -1}, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"output_tokens":5,"output_tokens_details":{}}`},
		{"cost", neutral.Usage{Cost: &neutral.Cost{Amount: "0.07", Currency: "USD"}}, `{"cost_in_usd_ticks":700000000}`},
		{"cost negative", neutral.Usage{Cost: &neutral.Cost{Amount: "-0.07", Currency: "USD"}}, `{}`},
	} {
		if got := string(Write(&c.u, "xai.test")); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
