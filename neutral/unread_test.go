package neutral

import (
	"encoding/json"
	"errors"
	"testing"
)

// Counts that could not be read are named with their values copied and the count they stand for; one
// named again replaces the one before (the last of a member named twice is the one read).
func TestUnread(t *testing.T) {
	v := []byte(`"800"`)
	a := &Usage{InputTokens: 10, Reported: UsageInputTokens}
	a.AddUnread("prompt_tokens_details.cached_tokens", v, CountOf(UsageCacheReadTokens))
	v[1] = '9'
	if len(a.Unread) != 1 || string(a.Unread[0].Value) != `"800"` || a.Unread[0].Count != CountOf(UsageCacheReadTokens) {
		t.Fatalf("%+v", a.Unread)
	}
	a.AddUnread("prompt_tokens_details.cached_tokens", []byte(`"7"`), CountOf(UsageCacheReadTokens))
	if len(a.Unread) != 1 || string(a.Unread[0].Value) != `"7"` {
		t.Fatalf("named again: %+v", a.Unread)
	}
	if !a.Unstated(CountOf(UsageCacheReadTokens)) || a.Unstated(CountOf(UsageInputTokens)) || !a.States(CountOf(UsageInputTokens)) {
		t.Errorf("unstated %+v", a)
	}
	var ue *UnreadCountsError
	b := &Usage{}
	b.AddUnread("cost", []byte(`"0.1"`), CountIn(UsageCost, ""))
	b.AddUnread("x", []byte("1.5"), CountIn(UsageToolUses, "web_search"))
	if err := b.UnreadErr(); !errors.As(err, &ue) || len(ue.Counts) != 2 ||
		err.Error() != `usage: cost is not a count: "0.1"; x is not a count: 1.5` {
		t.Errorf("%v", err)
	}
	if (&Usage{}).UnreadErr() != nil || (*Usage)(nil).UnreadErr() != nil {
		t.Errorf("an error without unread counts")
	}
	j, err := json.Marshal(b)
	var back Usage
	if err != nil || json.Unmarshal(j, &back) != nil || len(back.Unread) != 2 || back.Unread[1].Count != CountIn(UsageToolUses, "web_search") {
		t.Errorf("%s: %+v", j, back.Unread)
	}
}

// Merging a stream's reports: a count a later report names unread is left out whatever an earlier one
// gave (not Reported, no key, no charge, an input stated apart from the cache counts the cache counts
// alone); a count unread before that a later report states is no longer unread; one no later report
// states stays unread. A merge never writes into the maps or lists its parts hold.
func TestMergeUnread(t *testing.T) {
	start := &Usage{InputTokens: 10, OutputTokens: 1, Reported: UsageInputTokens | UsageOutputTokens, InputSplit: true}
	delta := &Usage{InputSplit: true}
	delta.AddUnread("output_tokens", []byte(`"x"`), CountOf(UsageOutputTokens))
	m := Merge(start, delta)
	if m.OutputTokens != 0 || m.Reported != UsageInputTokens || m.InputTokens != 10 || len(m.Unread) != 1 {
		t.Errorf("a later unread output: %+v", m)
	}
	later := &Usage{OutputTokens: 12, Reported: UsageOutputTokens, InputSplit: true}
	if m2 := Merge(m, later); len(m2.Unread) != 0 || m2.OutputTokens != 12 || !m2.Reported.Has(UsageOutputTokens) {
		t.Errorf("read again: %+v", m2)
	}
	if m3 := Merge(m, &Usage{InputTokens: 10, Reported: UsageInputTokens, InputSplit: true}); len(m3.Unread) != 1 {
		t.Errorf("a count no later report states stays unread: %+v", m3)
	}
	// an input stated apart from the cache counts: the cache counts alone
	in := &Usage{Reported: UsageCacheReadTokens, InputSplit: true, CacheReadTokens: 40}
	in.AddUnread("input_tokens", []byte(`"abc"`), CountOf(UsageInputTokens))
	if m := Merge(&Usage{InputTokens: 25, Reported: UsageInputTokens, InputSplit: true}, in); m.InputTokens != 40 || m.Reported.Has(UsageInputTokens) {
		t.Errorf("input unread: %+v", m)
	}
	// a cache count unread where the input is stated apart: the uncached input stays as stated
	for _, c := range []struct {
		name string
		c    UsageCount
		prev Usage
	}{
		{"cache_read_input_tokens", CountOf(UsageCacheReadTokens), Usage{Reported: UsageCacheReadTokens | UsageInputTokens, InputTokens: 14, CacheReadTokens: 4}},
		{"cache_creation.ephemeral_5m_input_tokens", CountIn(UsageCacheWrites, "5m"), Usage{Reported: UsageInputTokens, InputTokens: 14, CacheWriteTokens: map[string]int{"5m": 4}}},
	} {
		c.prev.InputSplit, c.prev.Reported = true, UsageInputTokens|c.prev.Reported
		next := &Usage{InputTokens: 10, Reported: UsageInputTokens, InputSplit: true}
		next.AddUnread(c.name, []byte(`"x"`), c.c)
		if m := Merge(&c.prev, next); m.InputTokens != 10 || m.States(c.c) || !m.Unstated(c.c) {
			t.Errorf("%s unread: %+v", c.name, m)
		}
	}
	// Reported is the record of what was stated: a count held without it is no count stated
	if v := (&Usage{InputTokens: 40}); v.States(CountOf(UsageInputTokens)) {
		t.Errorf("a count held without Reported is stated")
	}
	in.InputTokens, in.Reported = 40, 0
	if !in.Unstated(CountOf(UsageInputTokens)) || in.States(CountOf(UsageInputTokens)) {
		t.Errorf("the cache counts are no input stated: %+v", in)
	}
	// map keys and the charge
	tools := map[string]int{"web_search": 2, "web_fetch": 1}
	prev := &Usage{ToolUses: tools, Units: map[string]Decimal{"images_out": "1"}, Cost: &Cost{Amount: "1", Currency: "USD"}}
	next := &Usage{}
	next.AddUnread("server_tool_use.web_search_requests", []byte(`"2"`), CountIn(UsageToolUses, "web_search"))
	next.AddUnread("images", []byte(`1.5`), CountIn(UsageUnits, "images_out"))
	next.AddUnread("cost", []byte(`"1"`), CountIn(UsageCost, ""))
	m = Merge(prev, next)
	if _, ok := m.ToolUses["web_search"]; ok || m.ToolUses["web_fetch"] != 1 || len(m.Units) != 0 || m.Cost != nil || len(tools) != 2 {
		t.Errorf("keys: %+v, the part's map %v", m, tools)
	}
	if s := Sum(next, next); len(s.Unread) != 6 {
		t.Errorf("a sum keeps each call's: %+v", s.Unread)
	}
}

// An unread count that is a count, unconfirmed by another statement of it, says so, not that it is no count.
func TestUnreadCountUnconfirmedError(t *testing.T) {
	u := &Usage{Unread: []UnreadCount{{Name: "prompt_tokens_details.cached_tokens", Value: []byte(`4`), Count: CountOf(UsageCacheReadTokens), Unconfirmed: "prompt_cache_hit_tokens"}}}
	if got := u.UnreadErr().Error(); got != "usage: prompt_tokens_details.cached_tokens is 4, not confirmed by prompt_cache_hit_tokens" {
		t.Errorf("error %q", got)
	}
}

// A later report that reads the input stated apart from the cache counts reads the earlier report's unread
// input again, though a cache count of its own could not be read (States holds such an input no total).
func TestMergeReadsSplitInputAgain(t *testing.T) {
	a := &Usage{InputSplit: true, Unread: []UnreadCount{{Name: "input_tokens", Value: []byte(`"abc"`), Count: CountOf(UsageInputTokens)}}}
	b := &Usage{InputSplit: true, InputTokens: 60, OutputTokens: 5, Reported: UsageInputTokens | UsageOutputTokens,
		Unread: []UnreadCount{{Name: "cache_read_input_tokens", Value: []byte(`"x"`), Count: CountOf(UsageCacheReadTokens)}}}
	m := Merge(a, b)
	if len(m.Unread) != 1 || m.Unread[0].Name != "cache_read_input_tokens" || !m.Reported.Has(UsageInputTokens) || m.InputTokens != 60 {
		t.Errorf("merged %+v", m)
	}
}
