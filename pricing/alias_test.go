package pricing

import (
	"encoding/json"
	"math/big"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// tieredBook prices text_in at 3 per million, and at 6 per million above a condition on input_tokens.
func tieredBook(t *testing.T, cond string) catalog.PriceBook {
	t.Helper()
	var b catalog.PriceBook
	if err := json.Unmarshal([]byte(`{"currency": "USD", "rules": [
		{"meter": "text_in", "price": "3", "per": "1000000"},
		{"meter": "text_in", "price": "6", "per": "1000000", "when": [`+cond+`]}],
		"allowances": [{"meter": "text_out", "quantity": "1000", "period": "month",
			"when": [{"attr": "input_tokens", "op": ">", "number": 1}]}]}`), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

// What a prepared source or an assessment returns is the caller's: changing it changes nothing the
// source prices, and its PriceVersion stays true.
func TestReturnedValuesAreTheCallers(t *testing.T) {
	src := Books(tieredBook(t, `{"attr": "input_tokens", "op": ">", "number": 1000}`))
	version := src.(Versioned).PriceVersion()
	u := neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, InputTokens: 2000, OutputTokens: 10}
	assess := func() *Assessment {
		a, err := AssessUsage(src, u, nil, catalog.Attrs{})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	before := assess()

	// a quote's tiers, prices, conditions and allowances
	a := catalog.Attrs{Numbers: map[string]*big.Rat{"input_tokens": big.NewRat(2000, 1)}}
	for _, meter := range []string{"text_in", "text_out"} {
		qs, err := src.Price(meter, a)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range qs {
			for i := range q.Tiers {
				if q.Tiers[i].Price != nil {
					q.Tiers[i].Price.SetInt64(1000)
				}
				for j := range q.Tiers[i].When {
					*q.Tiers[i].When[j].Number = "999999999"
					q.Tiers[i].When[j].Op = "<"
				}
			}
			for i := range q.Allowances {
				q.Allowances[i].Quantity = "0"
				for j := range q.Allowances[i].When {
					*q.Allowances[i].When[j].Number = "999999999"
				}
			}
		}
	}
	// an assessment's lines
	for _, it := range before.Items {
		for _, l := range it.Tiers {
			for _, c := range l.When() {
				*c.Number = "999999999"
			}
			l.Price.SetInt64(1000)
		}
	}
	for _, m := range before.Missing {
		for i := range m.Allowances {
			for j := range m.Allowances[i].When {
				*m.Allowances[i].When[j].Number = "999999999"
			}
		}
	}

	after := assess()
	if after.Total.Cmp(big.NewRat(2000*6+0, 1_000_000)) != 0 || src.(Versioned).PriceVersion() != version {
		t.Errorf("the source changed with what it returned: total %v (want %v), version %s",
			after.Total, big.NewRat(12000, 1_000_000), src.(Versioned).PriceVersion())
	}
	if w := after.Items[0].Tiers[0].When(); len(w) != 1 || string(*w[0].Number) != "1000" {
		t.Errorf("conditions %+v", w)
	}
}

// A quantity exactly at a boundary the sources leave open is ambiguous, never put on a side; either side
// of it is priced.
func TestUnstatedBoundaryIsAmbiguous(t *testing.T) {
	src := Books(tieredBook(t, `{"attr": "input_tokens", "op": ">", "number": 1000, "boundary": "unstated"}`))
	for _, x := range []struct {
		in    int
		price int64 // per million; 0: ambiguous
	}{{999, 3}, {1000, 0}, {1001, 6}} {
		a, err := AssessUsage(src, neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: x.in}, nil, catalog.Attrs{})
		if err != nil {
			t.Fatal(err)
		}
		if x.price == 0 {
			if len(a.Missing) != 1 || a.Missing[0].Reason != ReasonAmbiguous || len(a.Missing[0].Undecided) == 0 {
				t.Errorf("%d input tokens: %+v", x.in, a.Missing)
			}
			continue
		}
		if want := big.NewRat(int64(x.in)*x.price, 1_000_000); len(a.Missing) != 0 || a.Total.Cmp(want) != 0 {
			t.Errorf("%d input tokens: total %v, want %v (missing %+v)", x.in, a.Total, want, a.Missing)
		}
	}
	// a range of open boundary (512k: 512000 or 524288): undecided across it
	src = Books(tieredBook(t, `{"attr": "input_tokens", "op": ">", "number": 512000, "number_max": 524288, "boundary": "unstated"}`))
	for in, ambiguous := range map[int]bool{511999: false, 512000: true, 520000: true, 524288: true, 524289: false} {
		a, err := AssessUsage(src, neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: in}, nil, catalog.Attrs{})
		if err != nil {
			t.Fatal(err)
		}
		if got := len(a.Missing) == 1 && a.Missing[0].Reason == ReasonAmbiguous; got != ambiguous {
			t.Errorf("%d input tokens: ambiguous %v (%+v, total %v)", in, got, a.Missing, a.Total)
		}
	}
}
