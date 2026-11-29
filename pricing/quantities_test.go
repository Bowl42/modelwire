package pricing

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

func render1(qs []Quantity) string {
	var s []string
	for _, q := range qs {
		x := q.Meter + "=" + Format(q.Quantity)
		if q.Split != nil {
			x += "[" + strings.Join(q.Split, ",") + "]"
		}
		s = append(s, x)
	}
	return strings.Join(s, " ")
}

func TestQuantities(t *testing.T) {
	opus := model(t, "claude-opus-5-5")         // cache lifetimes 5m and 1h
	image := model(t, "gpt-image-2-2026-04-21") // outputs images only
	oneLifetime := &catalog.Model{Cache: &catalog.Cache{Lifetimes: []catalog.CacheLifetime{{Name: "5m"}}}}
	for _, v := range []struct {
		name string
		u    neutral.Usage
		m    *catalog.Model
		want string
	}{
		{"plain", neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 100, OutputTokens: 20}, nil, "text_in=100 text_out=20"},
		{"cache and reasoning", neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 100, CacheReadTokens: 30, CacheWriteTokens: map[string]int{"5m": 10, "1h": 5},
			OutputTokens: 20, ReasoningTokens: 15}, opus,
			"cache_read=30 cache_write_1h=5 cache_write_5m=10 text_in=55 text_out=5 reasoning_out=15"},
		{"unstated lifetime over the model's lifetimes", neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 100, CacheWriteTokens: map[string]int{"": 40}}, opus,
			"cache_write=40[cache_write_5m,cache_write_1h] text_in=60"},
		{"unstated lifetime of a model with one", neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 100, CacheWriteTokens: map[string]int{"": 40}}, oneLifetime,
			"cache_write_5m=40 text_in=60"},
		{"unstated lifetime without a model", neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 100, CacheWriteTokens: map[string]int{"": 40}}, nil,
			"cache_write=40[cache_write_5m,cache_write_30m,cache_write_1h,cache_write_12h,cache_write_in_memory,cache_write_24h] text_in=60"},
		{"modalities with cache split", neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens, InputTokens: 1000, CacheReadTokens: 300,
			InputByModality: map[string]int{"text": 600, "image": 300, "audio": 100}, CacheReadByModality: map[string]int{"image": 200, "text": 100}}, nil,
			"cache_read_image=200 cache_read=100 image_in=100 audio_in=100 text_in=500"},
		{"cache reads not split by modality", neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens, InputTokens: 1000, CacheReadTokens: 300,
			InputByModality: map[string]int{"text": 700, "image": 300}}, nil,
			"cache_read=300[cache_read_image] text_in=700[image_in]"},
		{"cache writes beside image tokens", neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 1000, CacheWriteTokens: map[string]int{"5m": 200},
			InputByModality: map[string]int{"image": 300}}, nil,
			"cache_write_5m=200 text_in=800[image_in]"},
		{"partial split: only audio named", neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 1000, InputByModality: map[string]int{"audio": 250}}, nil,
			"audio_in=250 text_in=750"},
		{"output modalities", neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 10, OutputTokens: 1400, ReasoningTokens: 200, OutputByModality: map[string]int{"image": 1120, "text": 80}}, nil,
			"text_in=10 image_out=1120 text_out=80 reasoning_out=200"},
		{"image-only model's output", neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 10, OutputTokens: 4160}, image, "text_in=10 image_out=4160"},
		{"tool uses and units", neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 10, ToolUses: map[string]int{"web_search": 2},
			Units: map[string]neutral.Decimal{"video_out_seconds": "5.2", "images_out": "1"}}, nil,
			"text_in=10 web_search=2 images_out=1 video_out_seconds=5.2"},
		{"units exact beyond a float's precision", neutral.Usage{Units: map[string]neutral.Decimal{"video_out_seconds": "12345678901234567.0000001"}}, nil,
			"video_out_seconds=12345678901234567.0000001"},
		{"a units zero is a reported quantity of zero", neutral.Usage{Units: map[string]neutral.Decimal{"images_out": "0.0", "videos_out": "1e0"}}, nil,
			"images_out=0 videos_out=1"},
		{"tool prompt tokens are input", neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageToolInputTokens, InputTokens: 120, ToolInputTokens: 20}, nil, "text_in=120"},
	} {
		got, err := Quantities(v.u, v.m)
		if err != nil {
			t.Errorf("%s: %v", v.name, err)
			continue
		}
		if s := render1(got); s != v.want {
			t.Errorf("%s:\n got %s\nwant %s", v.name, s, v.want)
		}
	}
	for name, u := range map[string]neutral.Usage{
		"reads exceed input":     {InputTokens: 10, CacheReadTokens: 20, Reported: neutral.UsageInputTokens | neutral.UsageCacheReadTokens},
		"reasoning over output":  {OutputTokens: 10, ReasoningTokens: 20, Reported: neutral.UsageOutputTokens | neutral.UsageReasoningTokens},
		"modality over input":    {Reported: neutral.UsageInputTokens, InputTokens: 10, InputByModality: map[string]int{"image": 20}},
		"meter reported twice":   {Reported: neutral.UsageInputTokens, InputTokens: 10, Units: map[string]neutral.Decimal{"text_in": "10"}},
		"negative units":         {Units: map[string]neutral.Decimal{"images_out": "-1"}},
		"malformed units":        {Units: map[string]neutral.Decimal{"images_out": "1.5.2"}},
		"cache modality over in": {Reported: neutral.UsageInputTokens | neutral.UsageCacheReadTokens, InputTokens: 10, CacheReadTokens: 10, InputByModality: map[string]int{"image": 5}, CacheReadByModality: map[string]int{"image": 8}},
	} {
		if _, err := Quantities(u, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestUsageAttrs(t *testing.T) {
	a := catalog.Attrs{Numbers: map[string]*big.Rat{"output_tokens": big.NewRat(7, 1)}}
	got := UsageAttrs(neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 300, OutputTokens: 20, Units: map[string]neutral.Decimal{"video_out_seconds": "5.25"}}, a)
	if got.Numbers["input_tokens"].RatString() != "300" || got.Numbers["output_tokens"].RatString() != "7" ||
		got.Numbers["output_video_seconds"].RatString() != "21/4" {
		t.Fatal(got.Numbers)
	}
	if _, ok := a.Numbers["input_tokens"]; ok {
		t.Fatal("caller's map modified")
	}
}

// Every meter Quantities and the within relations name is a registry meter.
func TestMetersInRegistry(t *testing.T) {
	var names []string
	for _, m := range inputModalities {
		names = append(names, m.in, m.cacheRead)
	}
	for _, m := range outputModalities {
		names = append(names, m.out)
	}
	names = append(names, cacheWriteLifetimes...)
	names = append(names, "text_in", "text_out", "reasoning_out", "cache_read", "cache_write")
	for _, w := range within {
		names = append(names, w.child, w.parent)
		names = append(names, w.family...)
	}
	for _, ms := range measures {
		names = append(names, ms...)
	}
	for _, n := range names {
		if n != "" && !known(n) {
			t.Errorf("%s is not a registry meter", n)
		}
	}
}

// Tariff attributes are exact: a quantity one smallest unit across a threshold is across it, where float64
// would round it onto the threshold (30.0000000000000001 seconds is 30 as a float64, and so is 2^53+1
// tokens 2^53).
func TestUsageAttrsExact(t *testing.T) {
	var book catalog.PriceBook
	if err := json.Unmarshal([]byte(`{"currency": "USD", "rules": [
  {"meter": "video_out_seconds", "price": "1", "per": 1},
  {"meter": "video_out_seconds", "price": "2", "per": 1, "when": [{"attr": "output_video_seconds", "op": ">", "number": 30}]},
  {"meter": "text_in", "price": "1", "per": 1000000},
  {"meter": "text_in", "price": "2", "per": 1000000, "when": [{"attr": "input_tokens", "op": ">", "number": 9007199254740992}]}
]}`), &book); err != nil {
		t.Fatal(err)
	}
	src := Books(book)
	for _, c := range []struct {
		u     neutral.Usage
		price string
	}{
		{neutral.Usage{Units: map[string]neutral.Decimal{"video_out_seconds": "30"}}, "1"},
		{neutral.Usage{Units: map[string]neutral.Decimal{"video_out_seconds": "30.0000000000000001"}}, "2"},
		{neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 1 << 53}, "1"},
		{neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 1<<53 + 1}, "2"},
	} {
		a, err := AssessUsage(src, c.u, nil, catalog.Attrs{})
		if err != nil {
			t.Fatal(err)
		}
		if len(a.Items) != 1 || len(a.Items[0].Tiers) != 1 || a.Items[0].Tiers[0].Price.RatString() != c.price {
			t.Errorf("%+v: %+v, want price %s", c.u, a.Items, c.price)
		}
	}
}
