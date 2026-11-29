package neutral

import (
	"encoding/json"
	"math/big"
	"reflect"
	"testing"
)

func TestUsageFieldsJSON(t *testing.T) {
	for _, c := range []struct {
		f    UsageFields
		json string
	}{
		{0, `[]`},
		{UsageInputTokens, `["input_tokens"]`},
		{UsageInputTokens | UsageOutputTokens | UsageCacheReadTokens | UsageReasoningTokens | UsageToolInputTokens,
			`["input_tokens","output_tokens","cache_read_tokens","reasoning_tokens","tool_input_tokens"]`},
		{UsageOutputTokens | UsageReasoningTokens, `["output_tokens","reasoning_tokens"]`},
	} {
		b, err := json.Marshal(c.f)
		if err != nil || string(b) != c.json {
			t.Errorf("%b: %s, %v; want %s", c.f, b, err, c.json)
		}
		var back UsageFields = UsageToolInputTokens // replaced, not added to
		if err := json.Unmarshal(b, &back); err != nil || back != c.f {
			t.Errorf("%s: read back %b, %v", b, back, err)
		}
	}
	var f UsageFields
	if err := json.Unmarshal([]byte(`["input_tokens","cache_write_tokens"]`), &f); err == nil {
		t.Error("an unknown field name read without error")
	}
	if err := json.Unmarshal([]byte(`"input_tokens"`), &f); err == nil {
		t.Error("a string read as a list")
	}
	// in a usage, omitted where empty
	b, _ := json.Marshal(Usage{InputTokens: 1})
	if string(b) != `{"input_tokens":1,"output_tokens":0}` {
		t.Errorf("usage without Reported: %s", b)
	}
	b, _ = json.Marshal(Usage{Reported: UsageInputTokens})
	if string(b) != `{"input_tokens":0,"output_tokens":0,"reported":["input_tokens"]}` {
		t.Errorf("usage with Reported: %s", b)
	}
	if !(UsageInputTokens | UsageOutputTokens).Has(UsageInputTokens) || UsageInputTokens.Has(UsageInputTokens|UsageOutputTokens) ||
		!UsageFields(0).Has(0) {
		t.Error("Has is not a subset test")
	}
}

func TestSum(t *testing.T) {
	a := &Usage{InputTokens: 100, CacheReadTokens: 10, CacheWriteTokens: map[string]int{"5m": 4}, OutputTokens: 20, ReasoningTokens: 5,
		InputByModality: map[string]int{"image": 30}, ToolUses: map[string]int{"web_search": 1}, ToolInputTokens: 3,
		Units: map[string]Decimal{"audio_in_duration": "1.25"}, Cost: &Cost{Amount: "0.10", Currency: "USD"},
		Reported: UsageInputTokens | UsageOutputTokens | UsageCacheReadTokens, Raw: json.RawMessage(`{}`), Extra: Extra{"x": {"y": json.RawMessage(`1`)}}}
	b := &Usage{InputTokens: 50, CacheWriteTokens: map[string]int{"5m": 1, "1h": 2}, OutputTokens: 7,
		InputByModality: map[string]int{"image": 5, "audio": 9}, CacheReadByModality: map[string]int{"image": 2},
		OutputByModality: map[string]int{"audio": 6}, Units: map[string]Decimal{"audio_in_duration": "0.005", "images_in": "2"},
		Cost: &Cost{Amount: "0.025", Currency: "USD"}, Reported: UsageInputTokens | UsageReasoningTokens}
	aCopy, bCopy := *a, *b
	s := Sum(a, b)
	want := &Usage{InputTokens: 150, CacheReadTokens: 10, CacheWriteTokens: map[string]int{"5m": 5, "1h": 2}, OutputTokens: 27, ReasoningTokens: 5,
		InputByModality: map[string]int{"image": 35, "audio": 9}, CacheReadByModality: map[string]int{"image": 2},
		ToolUses: map[string]int{"web_search": 1}, ToolInputTokens: 3, OutputByModality: map[string]int{"audio": 6},
		Units: map[string]Decimal{"audio_in_duration": "1.255", "images_in": "2"}, Cost: &Cost{Amount: "0.125", Currency: "USD"},
		Reported: UsageInputTokens, Calls: 2}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("Sum:\n got %+v\nwant %+v", s, want)
	}
	if !reflect.DeepEqual(*a, aCopy) || !reflect.DeepEqual(*b, bCopy) {
		t.Error("Sum changed its arguments")
	}
	s.CacheWriteTokens["5m"] = 99
	if a.CacheWriteTokens["5m"] != 4 || b.CacheWriteTokens["5m"] != 1 {
		t.Error("the sum shares a map with an argument")
	}

	// Calls counts the calls added, through sums of sums; a nil usage is a call that reported nothing
	three := Sum(Sum(a, b), &Usage{InputTokens: 1, Reported: UsageInputTokens})
	if three.Calls != 3 || three.Reported != UsageInputTokens {
		t.Errorf("three calls: Calls %d, Reported %b", three.Calls, three.Reported)
	}
	withNil := Sum(a, nil)
	if withNil.Calls != 2 || withNil.Reported != 0 || withNil.InputTokens != 100 || withNil.Cost != nil {
		t.Errorf("a call with no usage: %+v", withNil)
	}
	if Sum(nil, nil) != nil {
		t.Error("Sum(nil, nil) is not nil")
	}

	// Cost: only in one currency, and only where both report one
	for _, c := range []struct {
		x, y *Cost
		want *Cost
	}{
		{&Cost{"1", "USD"}, &Cost{"2", "CNY"}, nil},
		{&Cost{"1", "USD"}, nil, nil},
		{&Cost{"1", "credits"}, &Cost{"0.5", "credits"}, &Cost{"1.5", "credits"}},
		{&Cost{"bad", "USD"}, &Cost{"1", "USD"}, nil},
	} {
		if got := Sum(&Usage{Cost: c.x}, &Usage{Cost: c.y}).Cost; !reflect.DeepEqual(got, c.want) {
			t.Errorf("cost %v + %v = %v, want %v", c.x, c.y, got, c.want)
		}
	}
}

func TestAddDecimals(t *testing.T) {
	for _, c := range [][3]Decimal{
		{"1", "2", "3"},
		{"0.1", "0.2", "0.3"},
		{"1.25", "0.005", "1.255"},
		{"1e3", "1", "1001"},
		{"2.5e-3", "0.0025", "0.005"},
		{"12345678901234567.0000001", "0.0000009", "12345678901234567.000001"},
		{"-1.5", "1.5", "0"},
	} {
		if got := AddDecimals(c[0], c[1]); got != c[2] {
			t.Errorf("%s + %s = %s, want %s", c[0], c[1], got, c[2])
		}
	}
}

func TestRatDecimal(t *testing.T) {
	for _, c := range []struct {
		r    *big.Rat
		want Decimal
	}{
		{big.NewRat(0, 1), "0"},
		{big.NewRat(-7, 1), "-7"},
		{big.NewRat(1, 8), "0.125"},
		{big.NewRat(-3, 20), "-0.15"},
		{big.NewRat(1, 1024), "0.0009765625"},
		{big.NewRat(123, 10), "12.3"},
	} {
		if got := RatDecimal(c.r); got != c.want {
			t.Errorf("RatDecimal(%s) = %s, want %s", c.r.RatString(), got, c.want)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("RatDecimal(1/3) did not panic")
		}
	}()
	RatDecimal(big.NewRat(1, 3))
}

// Merge takes the union of what two reports of one call stated: an Anthropic-shaped stream reports the
// input in message_start and the output in the last message_delta.
func TestMergeReportedUnion(t *testing.T) {
	start := &Usage{InputTokens: 1200, CacheReadTokens: 0, Reported: UsageInputTokens | UsageCacheReadTokens}
	last := &Usage{OutputTokens: 300, Reported: UsageOutputTokens}
	m := Merge(start, last)
	if m.Reported != UsageInputTokens|UsageCacheReadTokens|UsageOutputTokens || m.InputTokens != 1200 || m.OutputTokens != 300 {
		t.Errorf("Merge: %+v", m)
	}
	var u Usage
	u.MergeFrom(start)
	u.MergeFrom(last)
	if u.Reported != m.Reported {
		t.Errorf("MergeFrom: Reported %b, Merge %b", u.Reported, m.Reported)
	}
	// a later report stating less does not take back what an earlier one stated
	u.MergeFrom(&Usage{OutputTokens: 300})
	if u.Reported != m.Reported {
		t.Errorf("a report stating nothing changed Reported to %b", u.Reported)
	}
	if Merge(nil, last).Reported != UsageOutputTokens {
		t.Error("Merge with nil")
	}
}

// A cache write count of no stated lifetime reported as 0 stays reported through Merge (its key present),
// where no lifetime is named; with a named one, the rest left over is what the key holds.
func TestMergeReportedZeroCacheWrites(t *testing.T) {
	zero := map[string]int{"": 0}
	if m := Merge(&Usage{CacheWriteTokens: zero}, &Usage{CacheWriteTokens: zero}); len(m.CacheWriteTokens) != 1 || m.CacheWriteTokens[""] != 0 {
		t.Errorf("two reports of 0: %v", m.CacheWriteTokens)
	}
	if m := Merge(&Usage{CacheWriteTokens: map[string]int{"5m": 10}}, &Usage{CacheWriteTokens: map[string]int{"": 10}}); len(m.CacheWriteTokens) != 1 || m.CacheWriteTokens["5m"] != 10 {
		t.Errorf("the same writes named and not: %v", m.CacheWriteTokens)
	}
}
