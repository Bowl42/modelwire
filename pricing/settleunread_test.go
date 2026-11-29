package pricing

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// A meter whose quantity depends on a count the usage could not read has no quantity from the usage: its
// own meter, a remainder taken from it, a total's whole family, every meter for a count that stands for
// none apart. Where the estimate gives none, each is Missing (ReasonUnreadCount) naming the counts, never
// priced from the counts read; the meters that do not depend on it are settled as read.
func TestSettleUnreadCounts(t *testing.T) {
	unread := func(name string, v string, c neutral.UsageCount) []neutral.UnreadCount {
		return []neutral.UnreadCount{{Name: name, Value: []byte(v), Count: c}}
	}
	const in, out, cr, rs = neutral.UsageInputTokens, neutral.UsageOutputTokens, neutral.UsageCacheReadTokens, neutral.UsageReasoningTokens
	oneLifetime := &catalog.Model{Cache: &catalog.Cache{Lifetimes: []catalog.CacheLifetime{{Name: "5m"}}}}
	for _, c := range []struct {
		name   string
		u      neutral.Usage
		m      *catalog.Model
		meters []string // the estimate's (est); none: no estimate
		want   string
	}{
		{name: "a cache read in the input total: text_in is its remainder, unknown too",
			u:    neutral.Usage{InputTokens: 100, OutputTokens: 10, Reported: in | out, Unread: unread("cache_read", `"40"`, neutral.CountOf(cr))},
			want: "cache_read!unread_count(cache_read) text_in!unread_count(cache_read) text_out=10@report"},
		{name: "the same, the estimate giving them",
			u:      neutral.Usage{InputTokens: 100, OutputTokens: 10, Reported: in | out, Unread: unread("cache_read", `"40"`, neutral.CountOf(cr))},
			meters: []string{"text_in", "cache_read"},
			want:   "cache_read=7@request text_in=7@request text_out=10@report"},
		{name: "a cache read beside input stated apart: the uncached input stands",
			u: neutral.Usage{InputTokens: 60, OutputTokens: 10, Reported: in | out, InputSplit: true,
				Unread: unread("cache_read_input_tokens", `"40"`, neutral.CountOf(cr))},
			want: "cache_read!unread_count(cache_read_input_tokens) text_in=60@report text_out=10@report"},
		{name: "a cache write lifetime in the input total",
			u: neutral.Usage{InputTokens: 100, CacheWriteTokens: map[string]int{"5m": 20}, Reported: in,
				Unread: unread("cache_creation.ephemeral_1h_input_tokens", `"x"`, neutral.CountIn(neutral.UsageCacheWrites, "1h"))},
			want: "cache_write_1h!unread_count(cache_creation.ephemeral_1h_input_tokens) cache_write_5m=20@report " +
				"text_in!unread_count(cache_creation.ephemeral_1h_input_tokens)"},
		{name: "a cache write lifetime beside input stated apart",
			u: neutral.Usage{InputTokens: 80, CacheWriteTokens: map[string]int{"5m": 20}, Reported: in, InputSplit: true,
				Unread: unread("cache_creation.ephemeral_1h_input_tokens", `"x"`, neutral.CountIn(neutral.UsageCacheWrites, "1h"))},
			want: "cache_write_1h!unread_count(cache_creation.ephemeral_1h_input_tokens) cache_write_5m=20@report text_in=60@report"},
		{name: "a cache write of no lifetime, on a model of one",
			u: neutral.Usage{InputTokens: 100, Reported: in, Unread: unread("cache_write_tokens", `"x"`, neutral.CountIn(neutral.UsageCacheWrites, ""))},
			m: oneLifetime, want: "cache_write_5m!unread_count(cache_write_tokens) text_in!unread_count(cache_write_tokens)"},
		{name: "reasoning: text_out is its remainder",
			u:    neutral.Usage{InputTokens: 5, OutputTokens: 50, Reported: in | out, Unread: unread("reasoning_tokens", `-1`, neutral.CountOf(rs))},
			want: "reasoning_out!unread_count(reasoning_tokens) text_in=5@report text_out!unread_count(reasoning_tokens)"},
		{name: "an output modality",
			u: neutral.Usage{InputTokens: 5, OutputTokens: 50, Reported: in | out,
				Unread: unread("candidatesTokensDetails.0.tokenCount", `"9"`, neutral.CountIn(neutral.UsageOutputByModality, "audio"))},
			want: "audio_out!unread_count(candidatesTokensDetails.0.tokenCount) text_in=5@report text_out!unread_count(candidatesTokensDetails.0.tokenCount)"},
		{name: "an input modality: its meter, text_in, and cache reads its split depends on",
			u: neutral.Usage{InputTokens: 100, CacheReadTokens: 10, Reported: in | cr,
				Unread: unread("prompt_tokens_details.image_tokens", `"9"`, neutral.CountIn(neutral.UsageInputByModality, "image"))},
			want: "cache_read!unread_count(prompt_tokens_details.image_tokens) image_in!unread_count(prompt_tokens_details.image_tokens) " +
				"text_in!unread_count(prompt_tokens_details.image_tokens)"},
		{name: "a cache read by modality",
			u: neutral.Usage{InputTokens: 100, CacheReadTokens: 10, InputByModality: map[string]int{"image": 30}, CacheReadByModality: map[string]int{},
				Reported: in | cr, Unread: unread("cacheTokensDetails.0.tokenCount", `"9"`, neutral.CountIn(neutral.UsageCacheReadByModality, "image"))},
			want: "cache_read!unread_count(cacheTokensDetails.0.tokenCount) cache_read_image!unread_count(cacheTokensDetails.0.tokenCount) " +
				"image_in!unread_count(cacheTokensDetails.0.tokenCount) text_in!unread_count(cacheTokensDetails.0.tokenCount)"},
		{name: "a cache read by modality, the counts read seeming inconsistent without it",
			u: neutral.Usage{InputTokens: 100, CacheReadTokens: 50, InputByModality: map[string]int{"image": 60}, CacheReadByModality: map[string]int{},
				Reported: in | cr, Unread: unread("cacheTokensDetails.0.tokenCount", `"40"`, neutral.CountIn(neutral.UsageCacheReadByModality, "image"))},
			want: "cache_read!unread_count(cacheTokensDetails.0.tokenCount) cache_read_image!unread_count(cacheTokensDetails.0.tokenCount) " +
				"image_in!unread_count(cacheTokensDetails.0.tokenCount) text_in!unread_count(cacheTokensDetails.0.tokenCount)"},
		{name: "unread input stated apart, beside a modality: the modality stands",
			u: neutral.Usage{InputByModality: map[string]int{"image": 7}, CacheReadTokens: 3, CacheReadByModality: map[string]int{}, OutputTokens: 4, Reported: cr | out, InputSplit: true,
				Unread: unread("input_tokens", `"x"`, neutral.CountOf(in))},
			want: "cache_read=3@report image_in=7@report text_in!unread_count(input_tokens) text_out=4@report"},
		{name: "input stated apart, read by a later report, beside a cache read unread",
			u: neutral.Usage{InputTokens: 60, OutputTokens: 5, Reported: in | out, InputSplit: true,
				Unread: []neutral.UnreadCount{{Name: "input_tokens", Value: []byte(`"abc"`), Count: neutral.CountOf(in)},
					{Name: "cache_read_input_tokens", Value: []byte(`"x"`), Count: neutral.CountOf(cr)}}},
			want: "cache_read!unread_count(cache_read_input_tokens) text_in=60@report text_out=5@report"},
		{name: "an unread input total: the whole input family",
			u: neutral.Usage{CacheReadTokens: 10, InputByModality: map[string]int{"image": 30}, OutputTokens: 4, Reported: cr | out,
				Unread: unread("prompt_tokens", `"100"`, neutral.CountOf(in))},
			want: "cache_read!unread_count(prompt_tokens) image_in!unread_count(prompt_tokens) text_in!unread_count(prompt_tokens) text_out=4@report"},
		{name: "unread input stated apart from the cache counts: the uncached input alone",
			u: neutral.Usage{CacheReadTokens: 5, CacheWriteTokens: map[string]int{"5m": 3}, InputTokens: 8, OutputTokens: 4, Reported: cr | out, InputSplit: true,
				Unread: unread("input_tokens", `"abc"`, neutral.CountOf(in))},
			want: "cache_read=5@report cache_write_5m=3@report text_in!unread_count(input_tokens) text_out=4@report"},
		{name: "an unread output total: the whole output family",
			u: neutral.Usage{InputTokens: 5, ReasoningTokens: 20, OutputByModality: map[string]int{"audio": 3}, Reported: in | rs,
				Unread: unread("completion_tokens", `"50"`, neutral.CountOf(out))},
			want: "audio_out!unread_count(completion_tokens) reasoning_out!unread_count(completion_tokens) text_in=5@report " +
				"text_out!unread_count(completion_tokens)"},
		{name: "a tool use and a unit: their own meters",
			u: neutral.Usage{InputTokens: 5, Reported: in, ToolUses: map[string]int{"web_fetch": 1}, Units: map[string]neutral.Decimal{"audio_out_duration": "2"},
				Unread: []neutral.UnreadCount{{Name: "server_tool_use.web_search_requests", Value: []byte(`"2"`), Count: neutral.CountIn(neutral.UsageToolUses, "web_search")},
					{Name: "duration", Value: []byte(`"3"`), Count: neutral.CountIn(neutral.UsageUnits, "audio_in_duration")}}},
			want: "audio_in_duration!unread_count(duration) audio_out_duration=2@report text_in=5@report web_fetch=1@report " +
				"web_search!unread_count(server_tool_use.web_search_requests)"},
		{name: "a count that stands for none apart: every meter the usage gives",
			u: neutral.Usage{InputTokens: 100, OutputTokens: 10, ToolUses: map[string]int{"web_fetch": 1}, Reported: in | out,
				Unread: unread("prompt_tokens_details", `"x"`, neutral.UsageCount{})},
			want: "text_in!unread_count(prompt_tokens_details) text_out!unread_count(prompt_tokens_details) web_fetch!unread_count(prompt_tokens_details)"},
		{name: "two counts one meter depends on",
			u: neutral.Usage{InputTokens: 100, Reported: in, Unread: []neutral.UnreadCount{
				{Name: "a", Value: []byte(`"1"`), Count: neutral.CountOf(cr)}, {Name: "b", Value: []byte(`"2"`), Count: neutral.CountIn(neutral.UsageCacheWrites, "5m")}}},
			want: "cache_read!unread_count(a) cache_write_5m!unread_count(b) text_in!unread_count(a,b)"},
		{name: "a count read again by a later report is not unread",
			u:    neutral.Usage{InputTokens: 100, CacheReadTokens: 40, Reported: in | cr, Unread: unread("cache_read", `"40"`, neutral.CountOf(cr))},
			want: "cache_read=40@report text_in=60@report"},
	} {
		var e *Estimate
		if c.meters != nil {
			e = est(c.meters...)
		}
		qs, ms, err := Settle(e, c.u, c.m)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := settled(qs, ms); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// An unread count of a modality without an input meter (Gemini's TEXT cache reads) leaves the uncached
// input text_in is taken from as it is: input by modality exceeding it stays an inconsistency.
func TestSettleUnreadUnmeteredModality(t *testing.T) {
	u := neutral.Usage{InputTokens: 100, CacheReadTokens: 10, InputByModality: map[string]int{"image": 95},
		CacheReadByModality: map[string]int{}, Reported: neutral.UsageInputTokens | neutral.UsageCacheReadTokens,
		Unread: []neutral.UnreadCount{{Name: "cacheTokensDetails", Value: []byte(`"x"`), Count: neutral.CountIn(neutral.UsageCacheReadByModality, "text")}}}
	if _, _, err := Settle(nil, u, nil); err == nil || !strings.Contains(err.Error(), "exceed uncached input") {
		t.Fatalf("err = %v, want input by modality exceeding the uncached input", err)
	}
}
