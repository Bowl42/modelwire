package pricing

import (
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

var chatUsage = neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 12000, CacheReadTokens: 8000, CacheWriteTokens: map[string]int{"5m": 2000},
	OutputTokens: 900, ReasoningTokens: 400}

// A typical chat call: cached prompt, a 5-minute cache write, reasoning, priced by a catalog model.
func BenchmarkAssessChat(b *testing.B) {
	m := model(&testing.T{}, "claude-opus-5-5")
	qs, err := Quantities(chatUsage, m)
	if err != nil {
		b.Fatal(err)
	}
	a := UsageAttrs(chatUsage, attrs())
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Assess(m, qs, a); err != nil {
			b.Fatal(err)
		}
	}
}

// The same, prepared once (tables expanded in Prepare).
func BenchmarkAssessChatPrepared(b *testing.B) {
	m := model(&testing.T{}, "claude-opus-5-5")
	src := Prepare(m)
	qs, err := Quantities(chatUsage, m)
	if err != nil {
		b.Fatal(err)
	}
	a := UsageAttrs(chatUsage, attrs())
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Assess(src, qs, a); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkQuantities(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Quantities(chatUsage, nil); err != nil {
			b.Fatal(err)
		}
	}
}

// A merged answer of two transcription calls, one measured and one billable, split by channel: per-call and
// per-channel tariff groups.
func BenchmarkAssessCalls(b *testing.B) {
	two := func(n int) *int { return &n }
	qs := []Quantity{{Meter: "audio_in_duration", Quantity: rat("31.5"), Basis: BasisMixed, Parts: []QuantityPart{
		{Channel: two(0), Quantity: rat("4"), Basis: BasisMeasured}, {Channel: two(1), Quantity: rat("20.5"), Basis: BasisMeasured},
		{Call: 1, Quantity: rat("7"), Basis: BasisBillable}}}}
	src := audioBook(func(r *catalog.PriceRule) { r.AppliesPer = catalog.TariffPerChannel })
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Assess(src, qs, catalog.Attrs{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSettle(b *testing.B) {
	e := &Estimate{Quantities: []Quantity{{Meter: "text_in_characters", Quantity: rat("1200"), Basis: BasisMeasured, From: FromRequest}}}
	u := neutral.Usage{InputTokens: 300, OutputTokens: 900, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := Settle(e, u, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEstimateSpeech(b *testing.B) {
	m := speechModel(&catalog.BilledCharacters{Counts: "code_points", Weights: []catalog.ScriptWeight{{Script: "Hani", Weight: 2}},
		SSML: "text_only", Instructions: "counted"})
	req := &neutral.SpeechRequest{SSML: true, Instructions: "calm, slow",
		Text: "<speak>" + repeat("你好，世界。<break time=\"500ms\"/>Hello &amp; welcome. ", 40) + "</speak>"}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := EstimateRequest(req, m); err != nil {
			b.Fatal(err)
		}
	}
}
