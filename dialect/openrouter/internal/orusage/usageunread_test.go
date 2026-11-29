package orusage

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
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
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
		cr  = neutral.UsageCacheReadTokens
		rs  = neutral.UsageReasoningTokens
	)
	for _, c := range []struct {
		name, raw string
		in, out   int
		outMods   map[string]int
		cost      string
		reported  neutral.UsageFields
		unread    []string
		kept      []string // written again as they came
	}{
		{"unknown members", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12,"cost":0.04,"prompt_tokens_details":{"cached_tokens":0,"note":"x"},"completion_tokens_details":{"image_tokens":7,"more":{"a":1},"audio_tokens":null},"is_byok":false,"foo":{"x":"y"}}`,
			5, 7, map[string]int{"image": 7}, "0.04", in | out | cr, nil,
			[]string{`"note":"x"`, `"more":{"a":1}`, `"audio_tokens":null`, `"cached_tokens":0`, `"image_tokens":7`, `"is_byok":false`, `"foo":{"x":"y"}`}},
		{"prompt a string", `{"prompt_tokens":"5","completion_tokens":7,"total_tokens":12}`,
			0, 7, nil, "", out, []string{"prompt_tokens"}, []string{`"prompt_tokens":"5"`, `"total_tokens":12`}},
		{"completion negative", `{"prompt_tokens":5,"completion_tokens":-7,"total_tokens":12}`,
			5, 0, nil, "", in, []string{"completion_tokens"}, []string{`"completion_tokens":-7`}},
		{"reasoning a fraction", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12,"completion_tokens_details":{"reasoning_tokens":2.5,"image_tokens":7}}`,
			5, 7, map[string]int{"image": 7}, "", in | out, []string{"completion_tokens_details.reasoning_tokens"}, []string{`"reasoning_tokens":2.5`, `"image_tokens":7`}},
		{"details no object", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12,"prompt_tokens_details":"x"}`,
			5, 7, nil, "", in | out, []string{"prompt_tokens_details"}, []string{`"prompt_tokens_details":"x"`}},
		{"cost a string", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12,"cost":"0.04"}`,
			5, 7, nil, "", in | out, []string{"cost"}, []string{`"cost":"0.04"`}},
		{"cost negative", `{"cost":-0.5}`, 0, 0, nil, "", 0, []string{"cost"}, []string{`"cost":-0.5`}},
	} {
		u, err := Read([]byte(c.raw), "openrouter.test")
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
		if u.InputTokens != c.in || u.OutputTokens != c.out || u.Reported != c.reported || cost != c.cost ||
			c.outMods != nil && !maps.Equal(u.OutputByModality, c.outMods) {
			t.Errorf("%s: %+v", c.name, u)
		}
		w, _ := Write(u, "openrouter.test", nil, wire.ResponseOptions{})
		for _, k := range c.kept {
			if !bytes.Contains(w, []byte(k)) {
				t.Errorf("%s: written %s, want %s in it", c.name, w, k)
			}
		}
		for _, x := range u.Unread {
			if n := x.Name[strings.LastIndexByte(x.Name, '.')+1:]; bytes.Contains(w, fmt.Appendf(nil, `"%s":0`, n)) {
				t.Errorf("%s: written %s: %s as 0", c.name, w, n)
			}
		}
	}
}

// A usage that is not an object cannot be read at all.
func TestUsageNotObject(t *testing.T) {
	for _, raw := range []string{`"x"`, `[1]`} {
		if _, err := Read([]byte(raw), "openrouter.test"); err == nil {
			t.Errorf("%s: read", raw)
		}
	}
}

// Each unread count stands for the count of the usage it is.
func TestUsageUnreadCount(t *testing.T) {
	u, err := Read([]byte(`{"cost":"0.1","prompt_tokens":"5","completion_tokens":1.5,"prompt_tokens_details":{"cached_tokens":-1,"cache_write_tokens":"2","audio_tokens":"3"},"completion_tokens_details":{"reasoning_tokens":"2","image_tokens":0.5}}`), "openrouter.test")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]neutral.UsageCount{
		"cost":                                neutral.CountIn(neutral.UsageCost, ""),
		"prompt_tokens":                       neutral.CountOf(neutral.UsageInputTokens),
		"completion_tokens":                   neutral.CountOf(neutral.UsageOutputTokens),
		"prompt_tokens_details.cached_tokens": neutral.CountOf(neutral.UsageCacheReadTokens),
		"prompt_tokens_details.cache_write_tokens":   neutral.CountIn(neutral.UsageCacheWrites, ""),
		"prompt_tokens_details.audio_tokens":         neutral.CountIn(neutral.UsageInputByModality, "audio"),
		"completion_tokens_details.reasoning_tokens": neutral.CountOf(neutral.UsageReasoningTokens),
		"completion_tokens_details.image_tokens":     neutral.CountIn(neutral.UsageOutputByModality, "image"),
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
	for _, c := range []struct {
		name string
		u    neutral.Usage
		want string
	}{
		{"stated", neutral.Usage{InputTokens: 3, OutputTokens: 5, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}`},
		{"none stated", neutral.Usage{}, `{}`},
		{"output unstated", neutral.Usage{InputTokens: 3, Reported: neutral.UsageInputTokens}, `{"prompt_tokens":3}`},
		{"a non-zero count an unread entry stands for", neutral.Usage{InputTokens: 3, OutputTokens: 5,
			Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"5"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}, Reported: neutral.UsageInputTokens}, `{"prompt_tokens":3}`},
		{"a count unread", neutral.Usage{InputTokens: 3, OutputTokens: 5, Unread: unread, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"prompt_tokens":3,"completion_tokens":5}`},
		{"negative", neutral.Usage{InputTokens: -3, OutputTokens: 5, OutputByModality: map[string]int{"image": -1, "audio": 2}, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"completion_tokens":5,"completion_tokens_details":{"audio_tokens":2}}`},
		{"cost", neutral.Usage{Cost: &neutral.Cost{Amount: "0.5", Currency: Currency}}, `{"cost":0.5}`},
		{"cost negative", neutral.Usage{Cost: &neutral.Cost{Amount: "-0.5", Currency: Currency}}, `{}`},
	} {
		if got, _ := Write(&c.u, "openrouter.test", nil, wire.ResponseOptions{}); string(got) != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
