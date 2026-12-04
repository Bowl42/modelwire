package neutral

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
)

// UsageFields is a set of Usage's scalar counts: the ones an upstream stated (Usage.Reported).
type UsageFields uint8

const (
	UsageInputTokens UsageFields = 1 << iota
	UsageOutputTokens
	UsageCacheReadTokens
	UsageReasoningTokens
	UsageToolInputTokens
)

// usageFieldNames are the fields' names in JSON, in bit order.
var usageFieldNames = [...]string{"input_tokens", "output_tokens", "cache_read_tokens", "reasoning_tokens", "tool_input_tokens"}

// Has reports whether every field of g is in f.
func (f UsageFields) Has(g UsageFields) bool { return f&g == g }

// MarshalJSON writes the set as the list of its fields' JSON names.
func (f UsageFields) MarshalJSON() ([]byte, error) {
	b := []byte{'['}
	for i, n := range usageFieldNames {
		if f&(1<<i) == 0 {
			continue
		}
		if len(b) > 1 {
			b = append(b, ',')
		}
		b = append(append(append(b, '"'), n...), '"')
	}
	return append(b, ']'), nil
}

// UnmarshalJSON reads a list of field names.
func (f *UsageFields) UnmarshalJSON(b []byte) error {
	var names []string
	if err := json.Unmarshal(b, &names); err != nil {
		return err
	}
	*f = 0
next:
	for _, n := range names {
		for i, x := range usageFieldNames {
			if x == n {
				*f |= 1 << i
				continue next
			}
		}
		return fmt.Errorf("usage: unknown reported field %q", n)
	}
	return nil
}

// Sum adds the usages of separate calls (the requests of a split), as Merge does not: Merge takes the
// larger of two cumulative reports of one call. Every count and every key of the maps adds up; Units add
// exactly. Cost adds where both report one in the same currency, and is nil otherwise (the parts keep
// theirs). Reported is the intersection: a count is reported on the sum only where every call reported
// it (a call that reported nothing, nil, reports nothing); Unread lists both calls' (each its own, a
// name in both twice). Calls counts the calls added (a usage of one call counts 1). Raw and Extra are
// nil, Marks zero: each call's usage keeps its own. The result is new; a and b are not changed. Sum(nil, nil) is
// nil.
func Sum(a, b *Usage) *Usage {
	if a == nil && b == nil {
		return nil
	}
	var zero Usage
	x, y := a, b
	if x == nil {
		x = &zero
	}
	if y == nil {
		y = &zero
	}
	out := &Usage{
		InputTokens:         x.InputTokens + y.InputTokens,
		CacheReadTokens:     x.CacheReadTokens + y.CacheReadTokens,
		CacheWriteTokens:    addMaps(x.CacheWriteTokens, y.CacheWriteTokens),
		OutputTokens:        x.OutputTokens + y.OutputTokens,
		ReasoningTokens:     x.ReasoningTokens + y.ReasoningTokens,
		InputByModality:     addMaps(x.InputByModality, y.InputByModality),
		CacheReadByModality: addMaps(x.CacheReadByModality, y.CacheReadByModality),
		ToolUses:            addMaps(x.ToolUses, y.ToolUses),
		ToolInputTokens:     x.ToolInputTokens + y.ToolInputTokens,
		OutputByModality:    addMaps(x.OutputByModality, y.OutputByModality),
		Units:               addUnits(x.Units, y.Units),
		Calls:               calls(a) + calls(b),
		Unread:              append(append([]UnreadCount(nil), x.Unread...), y.Unread...),
	}
	if a != nil && b != nil {
		out.Reported = a.Reported & b.Reported
	}
	if a != nil && b != nil && a.Cost != nil && b.Cost != nil && a.Cost.Currency == b.Cost.Currency {
		if s, ok := addDecimalText(a.Cost.Amount, b.Cost.Amount); ok {
			out.Cost = &Cost{Amount: s, Currency: a.Cost.Currency}
		}
	}
	return out
}

// calls is how many calls a usage stands for: 1 for one call's (and for nil, a call that reported
// nothing), Calls for a sum.
func calls(u *Usage) int {
	if u == nil || u.Calls == 0 {
		return 1
	}
	return u.Calls
}

func addMaps(a, b map[string]int) map[string]int {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(map[string]int, len(a)+len(b))
	for k, v := range a {
		out[k] += v
	}
	for k, v := range b {
		out[k] += v
	}
	return out
}

func addUnits(a, b map[string]Decimal) map[string]Decimal {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make(map[string]Decimal, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		if w, ok := out[k]; ok {
			out[k] = AddDecimals(w, v)
		} else {
			out[k] = v
		}
	}
	return out
}

// AddDecimals is a + b, exact; both must be valid.
func AddDecimals(a, b Decimal) Decimal {
	return RatDecimal(new(big.Rat).Add(a.Rat(), b.Rat()))
}

// addDecimalText adds two decimal strings as Cost amounts are written; false where either is not a
// JSON number.
func addDecimalText(a, b string) (string, bool) {
	x, err1 := ParseDecimal(a)
	y, err2 := ParseDecimal(b)
	if err1 != nil || err2 != nil {
		return "", false
	}
	return string(AddDecimals(x, y)), true
}

// RatDecimal is r as a Decimal, exact; r must have a terminating decimal expansion (a denominator of
// the form 2^a 5^b, as every sum and product of Decimals has), else it panics.
func RatDecimal(r *big.Rat) Decimal {
	if r.IsInt() {
		return Decimal(r.Num().String())
	}
	// the number of fraction digits: the larger power of 2 or 5 in the denominator
	d := new(big.Int).Set(r.Denom())
	twos, fives := 0, 0
	two, five, zero := big.NewInt(2), big.NewInt(5), new(big.Int)
	m := new(big.Int)
	for m.Mod(d, two).Cmp(zero) == 0 {
		d.Quo(d, two)
		twos++
	}
	for m.Mod(d, five).Cmp(zero) == 0 {
		d.Quo(d, five)
		fives++
	}
	if d.Cmp(big.NewInt(1)) != 0 {
		panic(fmt.Sprintf("neutral: %s has no exact decimal form", r.RatString()))
	}
	s := r.FloatString(max(twos, fives))
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return Decimal(s)
}
