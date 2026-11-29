package pricing

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

func rat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		panic(s)
	}
	return r
}

func intp(n int) *int { return &n }

// audioBook prices audio_in_duration at 0.06 per minute, at least 15 seconds per use, by the started
// second; rule fields may be added.
func audioBook(extra ...func(*catalog.PriceRule)) Source {
	r := catalog.PriceRule{Meter: catalog.Meters{"audio_in_duration"}, Price: "0.06", Per: "PT1M", Minimum: "PT15S", Increment: "PT1S"}
	for _, f := range extra {
		f(&r)
	}
	return Books(catalog.PriceBook{Currency: "USD", Rules: []catalog.PriceRule{r}})
}

func transcriber(reports string) *catalog.Model {
	return &catalog.Model{Transcription: &catalog.Transcription{TranscriptionLimits: catalog.TranscriptionLimits{UsageReports: reports}}}
}

// Criterion 1: a measured call and an already billable call never share one tariff decision. Two calls of
// a merged answer, one whose usage reports the audio's length (measured: the 15 s minimum applies to its
// 10.2 s) and one whose usage reports the billed figure (7 s, billed as it is), cost 15 + 7 seconds; a sum
// of their usages (17.2 s of one basis or the other) could only give 17.2 or 18, both wrong, and is refused.
func TestBasisSurvivesAggregation(t *testing.T) {
	measuredCall := neutral.Usage{Units: map[string]neutral.Decimal{"audio_in_duration": "10.2"}}
	billableCall := neutral.Usage{Units: map[string]neutral.Decimal{"audio_in_duration": "7"}}
	a, err := Quantities(measuredCall, transcriber("audio_length"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Quantities(billableCall, transcriber("billed"))
	if err != nil {
		t.Fatal(err)
	}
	if a[0].Basis != BasisMeasured || b[0].Basis != BasisBillable || a[0].From != FromReport {
		t.Fatalf("bases %v %v, from %v", a[0].Basis, b[0].Basis, a[0].From)
	}
	qs, err := Combine(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) != 1 || qs[0].Basis != BasisMixed || Format(qs[0].Quantity) != "17.2" || len(qs[0].Parts) != 2 ||
		qs[0].Parts[1].Call != 1 || qs[0].Parts[1].Basis != BasisBillable {
		t.Fatalf("Combine: %+v", qs)
	}
	as, err := Assess(audioBook(), qs, catalog.Attrs{})
	if err != nil {
		t.Fatal(err)
	}
	if !as.AllPriced() || len(as.Items) != 1 {
		t.Fatalf("%+v", as)
	}
	it := as.Items[0]
	if Format(it.Billed) != "22" || Format(as.Total) != "0.022" || it.Parts[0].TariffSkipped || !it.Parts[1].TariffSkipped ||
		len(it.Tiers) != 2 || it.Tiers[1].Call != 1 {
		t.Errorf("billed %s, total %s, parts %+v, tiers %+v", Format(it.Billed), Format(as.Total), it.Parts, it.Tiers)
	}

	// the sum of the two usages is refused everywhere a usage is priced
	sum := neutral.Sum(&measuredCall, &billableCall)
	if sum.Calls != 2 {
		t.Fatalf("Sum: Calls %d", sum.Calls)
	}
	if _, err := Quantities(*sum, transcriber("billed")); !errors.Is(err, ErrSummedUsage) {
		t.Errorf("Quantities of a sum: %v", err)
	}
	if _, err := AssessUsage(audioBook(), *sum, nil, catalog.Attrs{}); !errors.Is(err, ErrSummedUsage) {
		t.Errorf("AssessUsage of a sum: %v", err)
	}
	if _, _, err := Settle(nil, *sum, nil); !errors.Is(err, ErrSummedUsage) {
		t.Errorf("Settle of a sum: %v", err)
	}
	// a usage of one call (Calls 0 or 1) is not a sum
	if _, err := Quantities(neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 1, Calls: 1}, nil); err != nil {
		t.Errorf("one call: %v", err)
	}
}

// Two calls of the same model and basis are still two uses: each takes the minimum.
func TestCallsAreSeparateUses(t *testing.T) {
	m := transcriber("audio_length")
	five := &neutral.Usage{Units: map[string]neutral.Decimal{"audio_in_duration": "5"}}
	qs, err := CallQuantities([]*neutral.Usage{five, five}, m)
	if err != nil {
		t.Fatal(err)
	}
	as, err := Assess(audioBook(), qs, catalog.Attrs{})
	if err != nil {
		t.Fatal(err)
	}
	if Format(as.Total) != "0.03" || Format(as.Items[0].Billed) != "30" {
		t.Errorf("two 5 s calls: billed %s, total %s; want 30 s, 0.03", Format(as.Items[0].Billed), Format(as.Total))
	}
	// one call of 10 s takes the minimum once
	one, err := Quantities(neutral.Usage{Units: map[string]neutral.Decimal{"audio_in_duration": "10"}}, m)
	if err != nil {
		t.Fatal(err)
	}
	if as, err = Assess(audioBook(), one, catalog.Attrs{}); err != nil || Format(as.Total) != "0.015" {
		t.Errorf("one 10 s call: %v %v", as, err)
	}
	// a call that reported nothing cannot be priced from the others
	if _, err := CallQuantities([]*neutral.Usage{five, nil}, m); err == nil || !strings.Contains(err.Error(), "call 1") {
		t.Errorf("a call without usage: %v", err)
	}
}

func TestQuantitiesBasis(t *testing.T) {
	u := neutral.Usage{Reported: neutral.UsageInputTokens, InputTokens: 10, Units: map[string]neutral.Decimal{"audio_in_duration": "3", "images_in": "2"}}
	for _, c := range []struct {
		m    *catalog.Model
		want Basis
	}{
		{nil, BasisUnknown},
		{&catalog.Model{}, BasisUnknown},
		{transcriber(""), BasisUnknown},
		{transcriber("unstated"), BasisUnknown},
		{transcriber("audio_length"), BasisMeasured},
		{transcriber("billed"), BasisBillable},
	} {
		qs, err := Quantities(u, c.m)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range qs {
			want := BasisUnknown
			if q.Meter == "audio_in_duration" {
				want = c.want
			}
			if q.Basis != want || q.From != FromReport || q.Parts != nil {
				t.Errorf("%+v: %s basis %v from %v, want %v", c.m, q.Meter, q.Basis, q.From, want)
			}
		}
	}
}

func TestCombine(t *testing.T) {
	call0 := []Quantity{
		{Meter: "text_in", Quantity: rat("100"), From: FromReport},
		{Meter: "audio_in_duration", Quantity: rat("9"), Basis: BasisMeasured, From: FromReport, Parts: []QuantityPart{
			{Channel: intp(0), Quantity: rat("4"), Basis: BasisMeasured, From: FromReport},
			{Channel: intp(1), Quantity: rat("5"), Basis: BasisMeasured, From: FromReport}}},
		{Meter: "cache_write", Quantity: rat("10"), Split: []string{"cache_write_5m"}},
	}
	call1 := []Quantity{
		{Meter: "audio_in_duration", Quantity: rat("3"), Basis: BasisMeasured, From: FromResponseLength},
		{Meter: "cache_write", Quantity: rat("5"), Split: []string{"cache_write_1h", "cache_write_5m"}},
		{Meter: "text_in", Quantity: rat("50"), From: FromReport},
	}
	got, err := Combine(call0, call1)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	want := `[{"meter":"text_in","quantity":"150","from":"report","parts":[{"call":0,"quantity":"100","from":"report"},{"call":1,"quantity":"50","from":"report"}]},` +
		`{"meter":"audio_in_duration","quantity":"12","basis":"measured","from":"mixed","parts":[{"call":0,"channel":0,"quantity":"4","basis":"measured","from":"report"},{"call":0,"channel":1,"quantity":"5","basis":"measured","from":"report"},{"call":1,"quantity":"3","basis":"measured","from":"response_length"}]},` +
		`{"meter":"cache_write","quantity":"15","split":["cache_write_5m","cache_write_1h"],"parts":[{"call":0,"quantity":"10"},{"call":1,"quantity":"5"}]}]`
	if string(b) != want {
		t.Errorf("Combine:\n got %s\nwant %s", b, want)
	}
	// the result reads back, and is a consistent input to Assess
	var back []Quantity
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	for i := range back {
		if err := checkQuantity(&back[i]); err != nil {
			t.Error(err)
		}
	}
	if call0[1].Parts[0].Call != 0 || call1[0].Parts != nil {
		t.Error("Combine changed its arguments")
	}
	for name, calls := range map[string][][]Quantity{
		"meter twice in a call":   {{{Meter: "text_in", Quantity: rat("1")}, {Meter: "text_in", Quantity: rat("2")}}},
		"a part of another call":  {{{Meter: "text_in", Quantity: rat("1"), Parts: []QuantityPart{{Call: 1, Quantity: rat("1")}}}}},
		"parts that do not sum":   {{{Meter: "text_in", Quantity: rat("2"), Parts: []QuantityPart{{Quantity: rat("1")}}}}},
		"mixed without parts":     {{{Meter: "text_in", Quantity: rat("1"), Basis: BasisMixed}}},
		"missing quantity":        {{{Meter: "text_in"}}},
		"a part of a mixed basis": {{{Meter: "text_in", Quantity: rat("1"), Basis: BasisMixed, Parts: []QuantityPart{{Quantity: rat("1"), Basis: BasisMixed}}}}},
	} {
		if _, err := Combine(calls...); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// Assess refuses a Quantity whose Parts do not agree with it.
func TestAssessInconsistentQuantity(t *testing.T) {
	for name, q := range map[string]Quantity{
		"wrong sum": {Meter: "audio_in_duration", Quantity: rat("10"), Basis: BasisMeasured,
			Parts: []QuantityPart{{Quantity: rat("4"), Basis: BasisMeasured}, {Call: 1, Quantity: rat("5"), Basis: BasisMeasured}}},
		"wrong common basis": {Meter: "audio_in_duration", Quantity: rat("9"), Basis: BasisMeasured,
			Parts: []QuantityPart{{Quantity: rat("4"), Basis: BasisMeasured}, {Call: 1, Quantity: rat("5"), Basis: BasisBillable}}},
		"mixed of one basis": {Meter: "audio_in_duration", Quantity: rat("9"), Basis: BasisMixed,
			Parts: []QuantityPart{{Quantity: rat("4"), Basis: BasisMeasured}, {Call: 1, Quantity: rat("5"), Basis: BasisMeasured}}},
		"wrong provenance": {Meter: "audio_in_duration", Quantity: rat("9"), Basis: BasisMeasured, From: FromReport,
			Parts: []QuantityPart{{Quantity: rat("4"), Basis: BasisMeasured, From: FromReport}, {Call: 1, Quantity: rat("5"), Basis: BasisMeasured}}},
		"negative part": {Meter: "audio_in_duration", Quantity: rat("1"), Basis: BasisMeasured,
			Parts: []QuantityPart{{Quantity: rat("2"), Basis: BasisMeasured}, {Call: 1, Quantity: rat("-1"), Basis: BasisMeasured}}},
		"negative channel": {Meter: "audio_in_duration", Quantity: rat("1"), Basis: BasisMeasured,
			Parts: []QuantityPart{{Channel: intp(-1), Quantity: rat("1"), Basis: BasisMeasured}}},
		"mixed without parts": {Meter: "audio_in_duration", Quantity: rat("1"), From: FromMixed},
	} {
		if _, err := Assess(audioBook(), []Quantity{q}, catalog.Attrs{}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// Per-channel parts from Quantities' caller (a dialect that reports channel durations) bill each channel;
// a per-channel rule over a total does not multiply it.
func TestAppliesPerChannel(t *testing.T) {
	perChannel := func(r *catalog.PriceRule) { r.AppliesPer = catalog.TariffPerChannel }
	split := Quantity{Meter: "audio_in_duration", Quantity: rat("24.5"), Basis: BasisMeasured, Parts: []QuantityPart{
		{Channel: intp(0), Quantity: rat("4"), Basis: BasisMeasured}, {Channel: intp(1), Quantity: rat("20.5"), Basis: BasisMeasured}}}
	as, err := Assess(audioBook(perChannel), []Quantity{split}, catalog.Attrs{})
	if err != nil || Format(as.Items[0].Billed) != "36" {
		t.Fatalf("per channel: %+v %v", as, err)
	}
	// without the rule, a call's channels are summed first: 24.5 -> 25
	if as, err = Assess(audioBook(), []Quantity{split}, catalog.Attrs{}); err != nil || Format(as.Items[0].Billed) != "25" {
		t.Fatalf("per use: %+v %v", as, err)
	}
	total := Quantity{Meter: "audio_in_duration", Quantity: rat("24.5"), Basis: BasisMeasured}
	if as, err = Assess(audioBook(perChannel), []Quantity{total}, catalog.Attrs{}); err != nil || len(as.Missing) != 1 ||
		as.Missing[0].Reason != ReasonPerChannelUnknown {
		t.Fatalf("per channel over a total: %+v %v", as, err)
	}
	// the response's length is such a total
	m := transcriber("")
	qs, _, err := Settle(nil, neutral.Usage{}, m, WithProfile(Profile{DurationFromResponse: true}),
		WithResponse(&neutral.TranscriptionResponse{Seconds: seconds("24.5")}))
	if err != nil {
		t.Fatal(err)
	}
	if as, err = Assess(audioBook(perChannel), qs, catalog.Attrs{}); err != nil || len(as.Missing) != 1 ||
		as.Missing[0].Reason != ReasonPerChannelUnknown {
		t.Fatalf("per channel over the response's length: %+v %v", as, err)
	}
}

func seconds(s string) *neutral.Decimal {
	d := neutral.Decimal(s)
	return &d
}

// The rule fields reach Assess from a catalog book's rules and tables (catalog.Tier).
func TestTariffFieldsFromCatalog(t *testing.T) {
	var book catalog.PriceBook
	if err := json.Unmarshal([]byte(`{"currency": "USD",
  "tables": [{"keys": ["mode"], "columns": [{"meter": "audio_in_duration", "per": "PT1M", "increment": "PT1S", "max_billable": "PT30S",
    "applies_per": "channel", "max_billable_per": "use"}],
    "rows": [{"mode": "fast", "cells": [{"price": "0.06", "max_billable_per": "channel"}]}, {"mode": null, "cells": ["0.06"]}]}]}`), &book); err != nil {
		t.Fatal(err)
	}
	q := Quantity{Meter: "audio_in_duration", Quantity: rat("50"), Basis: BasisMeasured, Parts: []QuantityPart{
		{Channel: intp(0), Quantity: rat("40"), Basis: BasisMeasured}, {Channel: intp(1), Quantity: rat("10"), Basis: BasisMeasured}}}
	for mode, want := range map[string]string{"": "30", "fast": "40"} {
		a := catalog.Attrs{Strings: map[string]string{}}
		if mode != "" {
			a.Strings["mode"] = mode
		}
		for name, src := range map[string]Source{"books": Books(book), "model": &catalog.Model{Prices: []catalog.PriceBook{book}}} {
			as, err := Assess(src, []Quantity{q}, a)
			if err != nil || len(as.Items) != 1 || Format(as.Items[0].Billed) != want {
				t.Errorf("%s, mode %q: %+v %v; want billed %s", name, mode, as, err, want)
			}
		}
	}
	qs, err := (&catalog.Model{Prices: []catalog.PriceBook{book}}).Price("audio_in_duration", catalog.Attrs{Strings: map[string]string{"mode": "fast"}})
	if err != nil || len(qs) != 1 || !qs[0].Tiers[0].PerChannel || !qs[0].Tiers[0].MaxBillablePerChannel {
		t.Errorf("tier: %+v %v", qs, err)
	}
}

func TestBasisJSON(t *testing.T) {
	for _, b := range []Basis{BasisUnknown, BasisMeasured, BasisBillable, BasisMixed} {
		t1, err := b.MarshalText()
		var back Basis
		if err != nil || back.UnmarshalText(t1) != nil || back != b {
			t.Errorf("%v: %s %v", b, t1, err)
		}
	}
	for _, p := range []Provenance{FromUnstated, FromReport, FromRequest, FromResponseLength, FromMixed} {
		t1, err := p.MarshalText()
		var back Provenance = FromMixed
		if err != nil || back.UnmarshalText(t1) != nil || back != p {
			t.Errorf("%v: %s %v", p, t1, err)
		}
	}
	var b Basis
	var p Provenance
	if b.UnmarshalText([]byte("estimated")) == nil || p.UnmarshalText([]byte("guess")) == nil {
		t.Error("an unknown name read without error")
	}
	if _, err := Basis(9).MarshalText(); err == nil {
		t.Error("an unknown basis written")
	}
}

// Explicitly reported zeros keep their basis, provenance and call through pricing, and stay apart: a
// measured zero takes the per-use minimum, a billable zero bills nothing under the same tariff, an
// unknown-basis zero under a transforming rule is Missing, and a zero that replaced a positive estimate is
// the report's (FromReport), not the estimate's.
func TestExplicitZeros(t *testing.T) {
	zero := neutral.Usage{Units: map[string]neutral.Decimal{"audio_in_duration": "0"}}
	price := func(m *catalog.Model) (*Assessment, []Quantity) {
		t.Helper()
		qs, err := Quantities(zero, m)
		if err != nil || len(qs) != 1 || qs[0].Quantity.Sign() != 0 || qs[0].From != FromReport {
			t.Fatalf("quantities %+v %v", qs, err)
		}
		as, err := Assess(audioBook(), qs, catalog.Attrs{})
		if err != nil {
			t.Fatal(err)
		}
		return as, qs
	}
	measured, mq := price(transcriber("audio_length"))
	if mq[0].Basis != BasisMeasured || Format(measured.Items[0].Billed) != "15" || Format(measured.Total) != "0.015" {
		t.Errorf("measured zero: %+v", measured)
	}
	billable, bq := price(transcriber("billed"))
	if bq[0].Basis != BasisBillable || len(billable.Items) != 1 || Format(billable.Items[0].Billed) != "0" ||
		Format(billable.Total) != "0" || !billable.Items[0].Parts[0].TariffSkipped {
		t.Errorf("billable zero: %+v", billable)
	}
	unknown, uq := price(transcriber(""))
	if uq[0].Basis != BasisUnknown || len(unknown.Missing) != 1 || unknown.Missing[0].Reason != ReasonBasisUnknown {
		t.Errorf("unknown zero: %+v", unknown)
	}
	// a zero replacing a positive estimate: the report's zero, measured, takes the minimum
	est := &Estimate{Quantities: []Quantity{{Meter: "audio_in_duration", Quantity: rat("40"), Basis: BasisMeasured, From: FromRequest}}}
	qs, _, err := Settle(est, zero, transcriber("audio_length"))
	if err != nil || len(qs) != 1 || qs[0].From != FromReport || qs[0].Quantity.Sign() != 0 {
		t.Fatalf("settled %+v %v", qs, err)
	}
	if as, err := Assess(audioBook(), qs, catalog.Attrs{}); err != nil || Format(as.Total) != "0.015" {
		t.Errorf("settled zero: %+v %v", as, err)
	}
	// a stated response length of zero is a measure too (DurationFromResponse)
	sec := neutral.Decimal("0")
	qs, _, err = Settle(nil, neutral.Usage{}, nil, WithProfile(Profile{DurationFromResponse: true}),
		WithResponse(&neutral.TranscriptionResponse{Seconds: &sec}))
	if err != nil || len(qs) != 1 || qs[0].From != FromResponseLength || qs[0].Basis != BasisMeasured {
		t.Errorf("zero response length: %+v %v", qs, err)
	}
	// per call: a call reporting zero is still a use, apart from a call reporting 5 s
	five := &neutral.Usage{Units: map[string]neutral.Decimal{"audio_in_duration": "5"}}
	cq, err := CallQuantities([]*neutral.Usage{five, &zero}, transcriber("audio_length"))
	if err != nil || len(cq) != 1 || len(cq[0].Parts) != 2 || cq[0].Parts[1].Call != 1 {
		t.Fatalf("calls %+v %v", cq, err)
	}
	if as, err := Assess(audioBook(), cq, catalog.Attrs{}); err != nil || Format(as.Items[0].Billed) != "30" {
		t.Errorf("a 5 s call and a zero call: %+v %v", as, err)
	}
}
