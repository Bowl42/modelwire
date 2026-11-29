package pricing

import (
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// OpenAI models before GPT-5.6 have "No additional cache-write charge" (the prompt-caching guide): a write
// is billed at the uncached input rate of the request, at every retention the model takes. Amounts worked
// out by hand from catalog/embedded/openai/models/<id>.json.
func TestOpenAICacheWriteAtInputRate(t *testing.T) {
	in := neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens
	for _, v := range []struct {
		name, model string
		u           neutral.Usage
		a           catalog.Attrs
		want        string
	}{
		{
			// gpt-5.5: text_in 5, cache_read 0.50, text_out 30 per 1M; one retention (24h), so a write of unstated
			// lifetime is its. 10000 input = 4000 uncached + 4000 read + 2000 written: 4000x5 = 0.02,
			// 4000x0.5 = 0.002, 2000x5 = 0.01; 1000 output x30 = 0.03. Total 0.062.
			name: "gpt-5.5", model: "gpt-5.5-2026-04-23",
			u: neutral.Usage{Reported: in, InputTokens: 10000, CacheReadTokens: 4000, CacheWriteTokens: map[string]int{"": 2000},
				OutputTokens: 1000},
			a:    attrs(),
			want: "cache_read=0.002 cache_write_24h=0.01 text_in=0.02 text_out=0.03 total USD 0.062",
		},
		{
			// The batch row: text_in 2.50, cache_read 0.25, text_out 15; the write follows text_in: 4000x2.5 = 0.01,
			// 4000x0.25 = 0.001, 2000x2.5 = 0.005, 1000x15 = 0.015. Total 0.031.
			name: "gpt-5.5 batch", model: "gpt-5.5-2026-04-23",
			u: neutral.Usage{Reported: in, InputTokens: 10000, CacheReadTokens: 4000, CacheWriteTokens: map[string]int{"": 2000},
				OutputTokens: 1000},
			a:    attrs("mode", "batch"),
			want: "cache_read=0.001 cache_write_24h=0.005 text_in=0.01 text_out=0.015 total USD 0.031",
		},
		{
			// gpt-5: text_in 1.25, cache_read 0.125, text_out 10 per 1M; two retentions (in_memory, 24h). A write
			// stated as in-memory: 3000x1.25 = 0.00375, 1000x0.125 = 0.000125, 1000x1.25 = 0.00125; 100x10 =
			// 0.001. Total 0.006125.
			name: "gpt-5 in-memory", model: "gpt-5-2025-08-07",
			u: neutral.Usage{Reported: in, InputTokens: 5000, CacheReadTokens: 1000, CacheWriteTokens: map[string]int{"in_memory": 1000},
				OutputTokens: 100},
			a:    attrs(),
			want: "cache_read=0.000125 cache_write_in_memory=0.00125 text_in=0.00375 text_out=0.001 total USD 0.006125",
		},
		{
			// A write of unstated retention on a model with two is a split no one meter bills (Profile.SplitAsMeter):
			// not guessed, though both retentions are priced alike; the caller states the retention it asked for.
			name: "gpt-5 unstated retention", model: "gpt-5-2025-08-07",
			u: neutral.Usage{Reported: in, InputTokens: 5000, CacheReadTokens: 1000, CacheWriteTokens: map[string]int{"": 1000},
				OutputTokens: 100},
			a:    attrs(),
			want: "cache_read=0.000125 cache_write!unknown_lifetime text_in=0.00375 text_out=0.001 total USD 0.004875",
		},
		{
			// The batch row of gpt-5 (text_in 0.625): the 24h write follows it, 1000x0.625 = 0.000625.
			name: "gpt-5 24h batch", model: "gpt-5-2025-08-07",
			u:    neutral.Usage{Reported: in, InputTokens: 1000, CacheWriteTokens: map[string]int{"24h": 1000}},
			a:    attrs("mode", "batch"),
			want: "cache_write_24h=0.000625 total USD 0.000625",
		},
	} {
		t.Run(v.name, func(t *testing.T) {
			m := model(t, v.model)
			for _, src := range []Source{m, Prepare(m)} {
				got, err := AssessUsage(src, v.u, m, v.a)
				if err != nil {
					t.Fatal(err)
				}
				if s := summary(got); s != v.want {
					t.Errorf("\n got %s\nwant %s", s, v.want)
				}
			}
		})
	}
}
