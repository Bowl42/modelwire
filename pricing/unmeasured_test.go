package pricing

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// No usage yields a meter whose quantity the source leaves open (tokens_unstated, input_count, output_count)
// or that is bought rather than used (concurrency): a price on one is never applied to a call, and the
// call's own meters stay Missing where nothing else prices them.
func TestUnmeasuredMeters(t *testing.T) {
	for _, meter := range []string{"tokens_unstated", "input_count", "output_count", "concurrency"} {
		if _, ok := catalog.Vocabulary().Meters[meter]; !ok {
			t.Errorf("%s is not a registry meter", meter)
		}
		for name, u := range map[string]neutral.Usage{
			"units":     {Units: map[string]neutral.Decimal{meter: "1"}},
			"tool uses": {ToolUses: map[string]int{meter: 1}},
		} {
			if qs, err := Quantities(u, nil); err == nil || !strings.Contains(err.Error(), "no usage measures") {
				t.Errorf("%s in %s: %v %v, want an error", meter, name, qs, err)
			}
		}
	}
	// a book pricing only tokens_unstated leaves a transcription call's audio and text Missing
	src := Books(catalog.PriceBook{Currency: "USD", Rules: []catalog.PriceRule{{Meter: catalog.Meters{"tokens_unstated"}, Price: "0.03", Per: "1000000"}}})
	qs, err := Quantities(neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 100, InputByModality: map[string]int{"audio": 100}, OutputTokens: 20}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := Assess(src, qs, attrs())
	if err != nil {
		t.Fatal(err)
	}
	if got := summary(a); got != "audio_in!no_price text_out!no_price total  0" {
		t.Errorf("got %s", got)
	}
}

// A request naming an id billed by concurrency carries no per-use charge: every meter of the call is
// Missing with ReasonConcurrencyBilled, from the model and from its prepared snapshot alike, while the
// slots' own price stays the concurrency meter's. Other ids of the model price by the rules.
func TestConcurrencyBilledIDs(t *testing.T) {
	m := &catalog.Model{ID: "tts",
		Sites: []catalog.SiteListing{{Site: "cn", IDs: []catalog.OfferID{{ID: "tts-concurr", Billing: catalog.IDBillingConcurrency}, {ID: "tts-1", Billing: catalog.IDBillingPerUse}}}},
		Prices: []catalog.PriceBook{{Site: "cn", Currency: "CNY", Rules: []catalog.PriceRule{
			{Meter: catalog.Meters{"text_in_characters"}, Price: "5", Per: "10000"},
			{Meter: catalog.Meters{"concurrency"}, Price: "2000", Per: "P1M"}}}}}
	qs := []Quantity{{Meter: "text_in_characters", Quantity: rat("10000"), From: FromReport}}
	for name, src := range map[string]Source{"model": m, "prepared": Prepare(m)} {
		for id, want := range map[string]string{
			"tts-concurr": "text_in_characters!concurrency_billed total  0",
			"tts-1":       "text_in_characters=5 total CNY 5",
			"":            "text_in_characters=5 total CNY 5",
		} {
			a, err := Assess(src, qs, attrs("site", "cn", "model_id", id))
			if err != nil {
				t.Fatal(err)
			}
			if got := summary(a); got != want {
				t.Errorf("%s, id %q: %s, want %s", name, id, got, want)
			}
		}
		q, err := src.Price("concurrency", attrs("site", "cn", "model_id", "tts-concurr"))
		if err != nil || len(q) != 1 || q[0].ConcurrencyBilled || len(q[0].Tiers) != 1 {
			t.Errorf("%s: concurrency price %+v %v", name, q, err)
		}
	}
	// an id listed on another site is not this site's
	if a, err := Assess(m, qs, attrs("site", "intl", "model_id", "tts-concurr")); err != nil || summary(a) != "text_in_characters!no_price total  0" {
		t.Errorf("other site: %v %v", summary(a), err)
	}
}
