package neutral

import "testing"

// A dialect that states the input apart from the cache counts (InputSplit, Anthropic's input_tokens) has
// each part merged on its own: a report stating cache counts without the input (a message_delta without
// input_tokens) keeps the uncached input the other report stated. A total stated as one (Chat
// Completions' prompt_tokens, which holds its cached tokens) is never taken apart: the larger total.
func TestMergeInputBasis(t *testing.T) {
	start := &Usage{InputTokens: 25, OutputTokens: 1, Reported: UsageInputTokens | UsageOutputTokens, InputSplit: true}
	delta := &Usage{InputTokens: 40, CacheReadTokens: 40, CacheWriteTokens: map[string]int{"": 0}, OutputTokens: 12,
		Reported: UsageCacheReadTokens | UsageOutputTokens, InputSplit: true}
	for _, u := range []*Usage{Merge(start, delta), Merge(delta, start)} {
		if u.InputTokens != 65 || u.CacheReadTokens != 40 || u.OutputTokens != 12 || !u.InputSplit ||
			u.Reported != UsageInputTokens|UsageOutputTokens|UsageCacheReadTokens {
			t.Errorf("%+v, want 65 input, 40 of them cached", u)
		}
	}
	// an inclusive total and a later report of its cached part: 100 input, 80 of them cached
	total := &Usage{InputTokens: 100, Reported: UsageInputTokens}
	cached := &Usage{CacheReadTokens: 80, Reported: UsageCacheReadTokens}
	for _, u := range []*Usage{Merge(total, cached), Merge(cached, total)} {
		if u.InputTokens != 100 || u.CacheReadTokens != 80 || u.InputSplit {
			t.Errorf("%+v, want 100 input, 80 of them cached", u)
		}
	}
	// a split basis stating no input: the cache counts, which the input holds
	if u := Merge(&Usage{CacheReadTokens: 10, InputTokens: 10, InputSplit: true},
		&Usage{CacheWriteTokens: map[string]int{"5m": 7}, InputTokens: 7, InputSplit: true}); u.InputTokens != 17 {
		t.Errorf("%+v, want the 17 cached tokens", u)
	}
}

// Marks of one dialect add up across reports; another dialect's replace them; none leave them.
func TestMergeMarks(t *testing.T) {
	a := &Usage{Marks: UsageMarks{Of: "x", Bits: 1}}
	if m := Merge(a, &Usage{Marks: UsageMarks{Of: "x", Bits: 2}}).Marks; m != (UsageMarks{Of: "x", Bits: 3}) {
		t.Errorf("one dialect: %+v", m)
	}
	if m := Merge(a, &Usage{}).Marks; m != a.Marks {
		t.Errorf("none: %+v", m)
	}
	if m := Merge(a, &Usage{Marks: UsageMarks{Of: "y", Bits: 4}}).Marks; m != (UsageMarks{Of: "y", Bits: 4}) {
		t.Errorf("another: %+v", m)
	}
	if !a.Marks.Has("x", 1) || a.Marks.Has("y", 1) || a.Marks.Has("x", 2) {
		t.Error("Has")
	}
	var m UsageMarks
	m.Set("x", 1)
	m.Set("y", 2)
	if m != (UsageMarks{Of: "y", Bits: 2}) {
		t.Errorf("Set: %+v", m)
	}
	if s := Sum(a, a); s.Marks != (UsageMarks{}) {
		t.Errorf("Sum: %+v", s.Marks)
	}
}
