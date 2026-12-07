package pricing

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/neutral"
)

// at is a Wednesday, off-peak everywhere the catalog has peak windows by hour.
var at = time.Date(2026, 11, 18, 22, 0, 0, 0, time.UTC)

func attrs(kv ...string) catalog.Attrs {
	a := catalog.Attrs{Strings: map[string]string{}, Sets: map[string][]string{}, Numbers: map[string]*big.Rat{}, Time: at}
	for i := 0; i < len(kv); i += 2 {
		a.Strings[kv[i]] = kv[i+1]
	}
	return a
}

func model(t *testing.T, id string) *catalog.Model {
	t.Helper()
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := c.Model(id)
	if !ok {
		t.Fatalf("no model %s", id)
	}
	return m
}

// summary renders an assessment as "meter=amount ..." for items, "meter!reason" for missing, then the total.
func summary(a *Assessment) string {
	var s []string
	for _, it := range a.Items {
		x := it.Meter + "=" + Format(it.Amount)
		var via []string
		for _, p := range it.Parts {
			if p.Meter != it.Meter {
				via = append(via, p.Meter)
			}
		}
		if via != nil {
			x += "(+" + strings.Join(via, "+") + ")"
		}
		s = append(s, x)
	}
	for _, m := range a.Missing {
		s = append(s, m.Meter+"!"+string(m.Reason))
	}
	for _, m := range a.Alternates {
		s = append(s, m.Meter+"~"+m.BilledAs)
	}
	sort.Strings(s)
	return strings.Join(s, " ") + " total " + a.Currency + " " + Format(a.Total)
}

// Real catalog models, realistic usages; every expected amount is worked out by hand from the model's file
// (catalog/embedded/<provider>/models/<id>.json, prices).
func TestCatalogModels(t *testing.T) {
	for _, v := range []struct {
		name, model string
		u           neutral.Usage
		a           catalog.Attrs
		opts        []Option
		want        string
	}{
		{
			// anthropic/models/claude-opus-5-5.json: text_in 4, cache_write_5m 5, cache_write_1h 8, cache_read 0.20,
			// text_out 20 per 1M; no reasoning_out rule, so reasoning is text_out. 10000 input = 2500 uncached + 6000
			// read + 1000 + 500 written: 2500x4 = 0.01, 6000x0.2 = 0.0012, 1000x5 = 0.005, 500x8 = 0.004; 2000 output
			// x20 = 0.04 (per 1M). Total 0.0602.
			name: "claude opus 5.5 with cache", model: "claude-opus-5-5",
			u: neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 10000, CacheReadTokens: 6000, CacheWriteTokens: map[string]int{"5m": 1000, "1h": 500},
				OutputTokens: 2000, ReasoningTokens: 800},
			a:    attrs(),
			want: "cache_read=0.0012 cache_write_1h=0.004 cache_write_5m=0.005 text_in=0.01 text_out=0.04(+reasoning_out) total USD 0.0602",
		},
		{
			// The same with inference_geo us: the book's 1.1 adjustment covers every token meter: 0.0602 x 1.1.
			name: "claude opus 5.5 US-only inference", model: "claude-opus-5-5",
			u: neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 10000, CacheReadTokens: 6000, CacheWriteTokens: map[string]int{"5m": 1000, "1h": 500},
				OutputTokens: 2000, ReasoningTokens: 800},
			a:    attrs("inference_geo", "us"),
			want: "cache_read=0.00132 cache_write_1h=0.0044 cache_write_5m=0.0055 text_in=0.011 text_out=0.044(+reasoning_out) total USD 0.06622",
		},
		{
			// Two lifetimes and a write of unstated lifetime: not guessed.
			name: "claude opus 5.5 unknown cache lifetime", model: "claude-opus-5-5",
			u:    neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 3000, CacheWriteTokens: map[string]int{"": 1000}, OutputTokens: 100},
			a:    attrs(),
			want: "cache_write!unknown_lifetime text_in=0.008 text_out=0.002 total USD 0.01",
		},
		{
			// google/models/gemini-2.5-flash-lite.json, site api: text_in, image_in, video_in 0.10; cache_read 0.01;
			// text_out 0.40 per 1M ("Output prices include thinking tokens": no reasoning_out rule). 5000 input of
			// which 1258 image and 2000 read from cache (all text): image 1258x0.1 = 0.0001258, text 1742x0.1 =
			// 0.0001742, cache 2000x0.01 = 0.00002; output 300 + 600 thoughts = 900x0.4 = 0.00036. Total 0.00068.
			name: "gemini 2.5 flash-lite by modality", model: "gemini-2.5-flash-lite",
			u: neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 5000, CacheReadTokens: 2000, InputByModality: map[string]int{"text": 3742, "image": 1258},
				CacheReadByModality: map[string]int{"text": 2000}, OutputTokens: 900, ReasoningTokens: 600},
			a:    attrs("site", "api"),
			want: "cache_read=0.00002 image_in=0.0001258 text_in=0.0001742 text_out=0.00036(+reasoning_out) total USD 0.00068",
		},
		{
			// The book's allowance: 1500 grounded prompts a day free; without period totals the prompt is missing.
			name: "gemini 2.5 flash-lite grounding allowance", model: "gemini-2.5-flash-lite",
			u:    neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 1000, OutputTokens: 100, ToolUses: map[string]int{"google_search_grounded_prompts": 1}},
			a:    attrs("site", "api"),
			want: "google_search_grounded_prompts!needs_period_totals text_in=0.0001 text_out=0.00004 total USD 0.00014",
		},
		{
			// With the day's allowance used up: 35 per 1000 grounded prompts = 0.035.
			name: "gemini 2.5 flash-lite grounding beyond allowance", model: "gemini-2.5-flash-lite",
			u:    neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 1000, OutputTokens: 100, ToolUses: map[string]int{"google_search_grounded_prompts": 1}},
			a:    attrs("site", "api"),
			opts: []Option{WithAllowances(func(catalog.Allowance) (*big.Rat, bool) { return new(big.Rat), true })},
			want: "google_search_grounded_prompts=0.035 text_in=0.0001 text_out=0.00004 total USD 0.03514",
		},
		{
			// openai/models/gpt-5.5-2026-04-23.json: input_tokens > 272000 takes text_in 10, cache_read 1.00,
			// text_out 45 per 1M. 300000 input with 100000 cached: 200000x10 = 2, 100000x1 = 0.1; 5000 output
			// (reasoning included) x45 = 0.225. Total 2.325.
			name: "gpt-5.5 long context", model: "gpt-5.5-2026-04-23",
			u:    neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 300000, CacheReadTokens: 100000, OutputTokens: 5000, ReasoningTokens: 4000},
			a:    attrs(),
			want: "cache_read=0.1 text_in=2 text_out=0.225(+reasoning_out) total USD 2.325",
		},
		{
			// The same on a data-residency region: adjustment 1.1 on every meter: 2.325 x 1.1 = 2.5575.
			name: "gpt-5.5 long context in eu", model: "gpt-5.5-2026-04-23",
			u:    neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 300000, CacheReadTokens: 100000, OutputTokens: 5000, ReasoningTokens: 4000},
			a:    attrs("region", "eu"),
			want: "cache_read=0.11 text_in=2.2 text_out=0.2475(+reasoning_out) total USD 2.5575",
		},
		{
			// xai/models/grok-4.7.json: text_in 2, text_out 6 per 1M; no image_in rule ("Image input is billed as
			// input tokens"), so image tokens are text_in: 1000x2 = 0.002; 500x6 = 0.003. Batch: adjustment 0.8.
			name: "grok 4.7 image input, batch", model: "grok-4.7",
			u:    neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 1000, InputByModality: map[string]int{"text": 600, "image": 400}, OutputTokens: 500, ReasoningTokens: 200},
			a:    attrs("mode", "batch"),
			want: "text_in=0.0016(+image_in) text_out=0.0024(+reasoning_out) total USD 0.004",
		},
		{
			// deepseek/models/deepseek-v4-pro.json has a USD and a CNY book for every site: the account decides.
			name: "deepseek v4 pro needs a currency", model: "deepseek-v4-pro",
			u:    neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 10000, CacheReadTokens: 8000, OutputTokens: 1000},
			a:    attrs(),
			want: "cache_read!currency_choice text_in!currency_choice text_out!currency_choice total  0",
		},
		{
			// USD off-peak row (time null): cache_read 0.022, text_in 0.66, text_out 1.98 per 1M: 8000x0.022 =
			// 0.000176, 2000x0.66 = 0.00132, 1000x1.98 = 0.00198. Total 0.003476.
			name: "deepseek v4 pro USD off-peak", model: "deepseek-v4-pro",
			u:    neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 10000, CacheReadTokens: 8000, OutputTokens: 1000},
			a:    attrs(),
			opts: []Option{WithCurrency("USD")},
			want: "cache_read=0.000176 text_in=0.00132 text_out=0.00198 total USD 0.003476",
		},
		{
			// CNY off-peak: 0.15, 4.5, 13.5 per 1M: 0.0012 + 0.009 + 0.0135 = 0.0237.
			name: "deepseek v4 pro CNY off-peak", model: "deepseek-v4-pro",
			u:    neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 10000, CacheReadTokens: 8000, OutputTokens: 1000},
			a:    attrs(),
			opts: []Option{WithCurrency("CNY")},
			want: "cache_read=0.0012 text_in=0.009 text_out=0.0135 total CNY 0.0237",
		},
		{
			// moonshot/models/kimi-k3.json, site intl: text_in 3.00, cache_read 0.30, cache_write_1h 6.00, text_out
			// 15.00 per 1M. 20000 input = 12000 uncached + 5000 read + 3000 written for 1h: 0.036 + 0.0015 + 0.018;
			// 1000 output: 0.015. Total 0.0705.
			name: "kimi k3 cache write 1h", model: "kimi-k3",
			u:    neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 20000, CacheReadTokens: 5000, CacheWriteTokens: map[string]int{"1h": 3000}, OutputTokens: 1000},
			a:    attrs("site", "intl"),
			want: "cache_read=0.0015 cache_write_1h=0.018 text_in=0.036 text_out=0.015 total USD 0.0705",
		},
		{
			// bytedance/models/seed-2-0-lite-260428.json, site modelark, input_tokens > 131072: text_in 0.50,
			// audio_in 7.50, text_out 4.00 per 1M. 150000 input with 10000 audio: 140000x0.5 = 0.07, 10000x7.5 =
			// 0.075; 2000 output x4 = 0.008. Total 0.153.
			name: "seed 2.0 lite long input with audio", model: "seed-2-0-lite-260428",
			u:    neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 150000, InputByModality: map[string]int{"audio": 10000}, OutputTokens: 2000},
			a:    attrs("site", "modelark"),
			want: "audio_in=0.075 text_in=0.07 text_out=0.008 total USD 0.153",
		},
		{
			// openai/models/gpt-image-2-2026-04-21.json: text_in 5, image_in 8, image_out 30 per 1M; the model
			// outputs images only, so its output tokens are image_out: 100x5 = 0.0005, 400x8 = 0.0032, 4160x30 =
			// 0.1248. Total 0.1285.
			name: "gpt-image-2 edit", model: "gpt-image-2-2026-04-21",
			u:    neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 500, InputByModality: map[string]int{"text": 100, "image": 400}, OutputTokens: 4160},
			a:    attrs(),
			want: "image_in=0.0032 image_out=0.1248 text_in=0.0005 total USD 0.1285",
		},
		{
			// google/models/gemini-3-pro-image.json, site api: text_in and image_in 2.00, text_out 12.00, image_out
			// 120.00 per 1M. 600 input (560 image); 1400 output = 1120 image + 80 text + 200 thoughts: 40x2 =
			// 0.00008, 560x2 = 0.00112, 1120x120 = 0.1344, 280x12 = 0.00336. Total 0.13896.
			name: "gemini 3 pro image", model: "gemini-3-pro-image",
			u: neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 600, InputByModality: map[string]int{"text": 40, "image": 560}, OutputTokens: 1400,
				ReasoningTokens: 200, OutputByModality: map[string]int{"image": 1120}},
			a:    attrs("site", "api"),
			want: "image_in=0.00112 image_out=0.1344 text_in=0.00008 text_out=0.00336(+reasoning_out) total USD 0.13896",
		},
		{
			// kuaishou/models/kling-4.0.json, site intl, text to video (input lacks video), 1080p: video_out_seconds
			// 0.235 per second: 5 s = 1.175.
			name: "kling 4.0 text to video", model: "kling-4.0",
			u: neutral.Usage{Units: map[string]neutral.Decimal{"video_out_seconds": "5"}},
			a: func() catalog.Attrs {
				a := attrs("site", "intl", "parameters.resolution", "1080p")
				a.Sets["input_modalities"] = []string{"text"}
				return a
			}(),
			want: "video_out_seconds=1.175 total USD 1.175",
		},
		{
			// Video edit, 720p, an 8 s input longer than the 5 s output: input and output seconds each 0.094:
			// 0.47 + 0.752 = 1.222. UsageAttrs gives the conditions their input_video_seconds and
			// output_video_seconds.
			name: "kling 4.0 video edit", model: "kling-4.0",
			u: neutral.Usage{Units: map[string]neutral.Decimal{"video_out_seconds": "5", "video_in_seconds": "8"}},
			a: func() catalog.Attrs {
				a := attrs("site", "intl", "parameters.resolution", "720p")
				a.Sets["input_modalities"] = []string{"text", "video"}
				return a
			}(),
			want: "video_in_seconds=0.752 video_out_seconds=0.47 total USD 1.222",
		},
		{
			// bytedance/models/doubao-seedream-5-0-pro-260628.json, site ark: images_out 0.30 CNY up to 2610000
			// output pixels (layer_decomposition defaults to false); images_in free for the first, 0.02 each above
			// 1: 2x0.30 = 0.6 and 2x0.02 = 0.04. Total 0.64 CNY.
			name: "seedream 5.0 pro", model: "doubao-seedream-5-0-pro-260628",
			u: neutral.Usage{Units: map[string]neutral.Decimal{"images_out": "2", "images_in": "3"}},
			a: func() catalog.Attrs {
				a := attrs("site", "ark")
				a.Numbers["output_pixels"] = big.NewRat(1536*1536, 1)
				return a
			}(),
			want: "images_in=0.04 images_out=0.6 total CNY 0.64",
		},
	} {
		t.Run(v.name, func(t *testing.T) {
			m := model(t, v.model)
			for _, src := range []Source{m, Prepare(m)} {
				got, err := AssessUsage(src, v.u, m, v.a, v.opts...)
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

// An offer's view prices by the platform's book: Bedrock's table for the inference geo and region
// (catalog/embedded/amazon/offers/anthropic/anthropic.claude-opus-5-5.json): in-Region in eu-west-1 is 4.40 in,
// 22.00 out, 5.50 5m writes, 0.22 reads per 1M: 2500x4.4 = 0.011, 2000x22 = 0.044, 1000x5.5 = 0.0055, 6000x0.22 =
// 0.00132. Total 0.06182.
func TestOfferView(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	p, _ := c.Provider("amazon")
	o, ok := p.Offer("global.anthropic.claude-opus-5-5")
	if !ok {
		t.Fatal("no offer")
	}
	v, err := o.Model()
	if err != nil {
		t.Fatal(err)
	}
	u := neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 9500, CacheReadTokens: 6000, CacheWriteTokens: map[string]int{"5m": 1000}, OutputTokens: 2000}
	got, err := AssessUsage(v, u, v, attrs("region", "eu-west-1", "inference_geo", "eu"))
	if err != nil {
		t.Fatal(err)
	}
	want := "cache_read=0.00132 cache_write_5m=0.0055 text_in=0.011 text_out=0.044 total USD 0.06182"
	if s := summary(got); s != want {
		t.Errorf("\n got %s\nwant %s", s, want)
	}
	// Contract prices over the list: a caller's book for text_out only, the offer for the rest.
	contract := catalog.PriceBook{Currency: "USD", Rules: []catalog.PriceRule{{Meter: catalog.Meters{"text_out"}, Price: "18", Per: "1000000"}}}
	got, err = AssessUsage(Layered(Books(contract), v), u, v, attrs("region", "eu-west-1", "inference_geo", "eu"))
	if err != nil {
		t.Fatal(err)
	}
	want = "cache_read=0.00132 cache_write_5m=0.0055 text_in=0.011 text_out=0.036 total USD 0.05382"
	if s := summary(got); s != want {
		t.Errorf("\n got %s\nwant %s", s, want)
	}
	// Layering a CNY book under a USD one mixes currencies: an error, never a sum.
	cny := catalog.PriceBook{Currency: "CNY", Rules: []catalog.PriceRule{{Meter: catalog.Meters{"text_out"}, Price: "100", Per: "1000000"}}}
	if _, err := AssessUsage(Layered(Books(cny), v), u, v, attrs("region", "eu-west-1", "inference_geo", "eu")); !errors.Is(err, ErrCurrencyMismatch) {
		t.Errorf("mixed currencies: %v", err)
	}
}

func TestReportedCostPassedThrough(t *testing.T) {
	m := model(t, "claude-opus-5-5")
	u := neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 1000, OutputTokens: 10, Cost: &neutral.Cost{Amount: "0.0042", Currency: "USD"}}
	got, err := AssessUsage(m, u, m, attrs())
	if err != nil {
		t.Fatal(err)
	}
	if got.Reported == nil || got.Reported.Amount != "0.0042" || Format(got.Total) != "0.0042" {
		t.Fatalf("%+v %s", got.Reported, Format(got.Total))
	}
	// Total is computed, the report only carried: a different report leaves Total alone.
	u.Cost = &neutral.Cost{Amount: "1", Currency: "credits"}
	got, _ = AssessUsage(m, u, m, attrs())
	if Format(got.Total) != "0.0042" || got.Reported.Amount != "1" {
		t.Fatal(fmt.Sprint(got.Total, got.Reported))
	}
}
