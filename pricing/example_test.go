package pricing_test

import (
	"fmt"
	"math/big"
	"time"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/pricing"
)

// Pricing a call's usage, exactly, against a catalog model prepared once for many calls. What the
// library does not decide stays the caller's: a quantity it cannot price is Missing (never priced at
// zero) until the caller says how (WithProfile, WithAllowances, WithCurrency); a gateway's own discounts,
// rounding and ledger are applied to the Assessment. AllPriced says every quantity was priced; the usage
// status, recorded beside it, says whether the usage was complete.
func ExamplePrepare() {
	cat, err := embedded.Catalog()
	if err != nil {
		panic(err)
	}
	m, ok := cat.Model("claude-opus-5-5")
	if !ok {
		panic("no model")
	}
	src := pricing.Prepare(m) // tables expanded once; safe to share

	u := neutral.Usage{Reported: neutral.UsageCacheReadTokens | neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens, InputTokens: 12000, CacheReadTokens: 8000, CacheWriteTokens: map[string]int{"5m": 2000},
		OutputTokens: 900, ReasoningTokens: 400}
	a := catalog.Attrs{Time: time.Date(2026, 11, 18, 22, 0, 0, 0, time.UTC)}
	got, err := pricing.AssessUsage(src, u, m, a, pricing.WithUsageStatus(neutral.UsageReported))
	if err != nil {
		panic(err)
	}
	for _, it := range got.Items {
		fmt.Println(it.Meter, pricing.Format(it.Quantity), pricing.Format(it.Amount))
	}
	fmt.Println(got.Currency, pricing.Format(got.Total), got.AllPriced(), got.UsageStatus)
	// Output:
	// cache_read 8000 0.0016
	// cache_write_5m 2000 0.01
	// text_in 2000 0.008
	// text_out 900 0.018
	// USD 0.0376 true reported
}

// A meter the source does not price stays Missing, with its reason, until the caller's profile borrows
// another meter's price for it: an explicit reading, recorded on the item's part.
func ExampleWithProfile() {
	book := catalog.PriceBook{Currency: "USD", Rules: []catalog.PriceRule{
		{Meter: catalog.Meters{"image_in"}, Price: "3", Per: "1000000"}}}
	qs := []pricing.Quantity{{Meter: "document_in", Quantity: newRat(5000)}}

	got, err := pricing.Assess(pricing.Books(book), qs, catalog.Attrs{})
	if err != nil {
		panic(err)
	}
	fmt.Println(got.Missing[0].Meter, got.Missing[0].Reason)

	p := pricing.DefaultProfile()
	p.Borrow = map[string][]string{"document_in": {"image_in"}}
	got, err = pricing.Assess(pricing.Books(book), qs, catalog.Attrs{}, pricing.WithProfile(p))
	if err != nil {
		panic(err)
	}
	it := got.Items[0]
	fmt.Println(it.Meter, it.Parts[0].Meter, it.Parts[0].Via, pricing.Format(got.Total))
	// Output:
	// document_in no_price
	// image_in document_in borrowed 0.015
}

func newRat(n int64) *big.Rat { return big.NewRat(n, 1) }
