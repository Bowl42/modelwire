package pricing

import (
	"encoding/json"
	"math/big"
	"slices"

	"github.com/Bowl42/modelwire/catalog"
)

// What a source or an assessment returns is the caller's: deep copies of the price data a prepared source
// prices from (conditions, allowances), never views of it, so that changing a returned value cannot
// change what the source prices while its PriceVersion stays the same. Assess reads a prepared source's
// quotes without copying them (quoter) and copies only what it returns.

// quoter is a source whose quotes Assess may read without a copy: they are not returned as they are.
type quoter interface {
	quote(meter string, a catalog.Attrs) ([]catalog.Quote, error)
}

func cloneQuotes(qs []catalog.Quote) []catalog.Quote {
	if qs == nil {
		return nil
	}
	out := make([]catalog.Quote, len(qs))
	for i, q := range qs {
		q.Tiers = cloneTiers(q.Tiers)
		q.Plans = slices.Clone(q.Plans)
		q.Assumes = slices.Clone(q.Assumes)
		q.Undecided = slices.Clone(q.Undecided)
		q.Allowances = cloneAllowances(q.Allowances)
		out[i] = q
	}
	return out
}

func cloneTiers(ts []catalog.Tier) []catalog.Tier {
	if ts == nil {
		return nil
	}
	out := make([]catalog.Tier, len(ts))
	for i, t := range ts {
		if t.Price != nil {
			t.Price = new(big.Rat).Set(t.Price)
		}
		t.When = cloneConditions(t.When)
		out[i] = t
	}
	return out
}

func cloneAllowances(as []catalog.Allowance) []catalog.Allowance {
	if as == nil {
		return nil
	}
	out := make([]catalog.Allowance, len(as))
	for i, a := range as {
		out[i] = cloneAllowance(a)
	}
	return out
}

func cloneAllowance(a catalog.Allowance) catalog.Allowance {
	a.Meters = slices.Clone(a.Meters)
	a.Excludes = slices.Clone(a.Excludes)
	a.When = cloneConditions(a.When)
	return a
}

func cloneConditions(cs []catalog.Condition) []catalog.Condition {
	if cs == nil {
		return nil
	}
	out := make([]catalog.Condition, len(cs))
	for i, c := range cs {
		c.Number = cloneNumber(c.Number)
		c.NumberMax = cloneNumber(c.NumberMax)
		c.Strings = slices.Clone(c.Strings)
		if c.Time != nil {
			t := *c.Time
			t.Windows = slices.Clone(t.Windows)
			for j := range t.Windows {
				t.Windows[j].Weekdays = slices.Clone(t.Windows[j].Weekdays)
				t.Windows[j].Hours = slices.Clone(t.Windows[j].Hours)
			}
			t.ExceptCalendars = slices.Clone(t.ExceptCalendars)
			c.Time = &t
		}
		out[i] = c
	}
	return out
}

func cloneNumber(n *json.Number) *json.Number {
	if n == nil {
		return nil
	}
	v := *n
	return &v
}
