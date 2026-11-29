package neutral

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
)

// UnreadCount is a count an upstream stated that its dialect could not read: a known count, unit, tool
// count or charge written as none (a string, a fraction, a negative number, one past what an int
// holds), or a count the usage states twice where the two statements cannot be confirmed to agree
// (Unconfirmed). It is left out of the usage's counts, never read as 0 or as a fallback: the count it stands
// for (Count) is not Reported, its map key not present. The other counts of the usage are read all the same, and the
// usage is partial (UsagePartial). Members a dialect does not read as counts are never unread counts:
// they stay in Extra.
type UnreadCount struct {
	// Name is where the count is, its members' names joined by dots from the usage object
	// ("prompt_tokens_details.cached_tokens"), or from the answer where the count is read outside it
	// ("tool_usage.web_search.num_requests"); a list's element is its index
	// ("promptTokensDetails.0.tokenCount").
	Name string `json:"name"`
	// Value is the value as the upstream wrote it (JSON), a copy of its own.
	Value json.RawMessage `json:"value"`
	// Count is the count of the usage it stands for; zero where it stands for none apart (a details
	// object that is no object, a total the usage derives).
	Count UsageCount `json:"count,omitzero"`
	// Unconfirmed, where set, is where the usage states the same count again (named as Name is): the
	// two could not be confirmed to agree (the other is no count, they differ, or what checks the other
	// does not hold), so neither is read, whatever Value is. Empty for a count written as none.
	Unconfirmed string `json:"unconfirmed,omitempty"`
}

// UsageCount names one count of a Usage: a scalar count (Field, one field), a key of one of its count
// maps (Map and Key), or its charge (Map UsageCost). The zero value names none.
type UsageCount struct {
	Field UsageFields `json:"field,omitempty"`
	Map   UsageMap    `json:"map,omitempty"`
	Key   string      `json:"key,omitempty"`
}

// UsageMap names a count map of a Usage by its JSON name, or the charge.
type UsageMap string

// The count maps of a Usage, and its charge.
const (
	UsageCacheWrites         UsageMap = "cache_write_tokens"
	UsageInputByModality     UsageMap = "input_by_modality"
	UsageCacheReadByModality UsageMap = "cache_read_by_modality"
	UsageToolUses            UsageMap = "tool_uses"
	UsageOutputByModality    UsageMap = "output_by_modality"
	UsageUnits               UsageMap = "units"
	UsageCost                UsageMap = "cost"
)

// CountOf names a scalar count of a Usage (one field).
func CountOf(f UsageFields) UsageCount { return UsageCount{Field: f} }

// CountIn names the key of a count map of a Usage (Map UsageCost names the charge, key "").
func CountIn(m UsageMap, key string) UsageCount { return UsageCount{Map: m, Key: key} }

// States reports whether the usage states the count c: a scalar count Reported (Reported is the one
// record of what the upstream stated: a usage a caller makes states what it knows by setting it), but
// for the input stated apart from the cache counts (InputSplit), which is no input total where a cache
// count could not be read (the uncached input is Reported; the total is not known); a map's key
// present; a charge. Encoders write a count where the usage states it, and decide so by States, never
// by its value.
func (u *Usage) States(c UsageCount) bool {
	switch c.Map {
	case "":
		if c.Field == 0 || !u.Reported.Has(c.Field) {
			return false
		}
		return c.Field != UsageInputTokens || !u.InputSplit || !u.cacheUnstated()
	case UsageCost:
		return u.Cost != nil
	case UsageUnits:
		_, ok := u.Units[c.Key]
		return ok
	}
	_, ok := u.countMap(c.Map)[c.Key]
	return ok
}

// Unstated reports whether the count c is one the upstream stated and no reader could read: an unread
// count stands for it, and the usage does not state it. An encoder writes no count for it (a count of 0
// would be a report): it leaves it out, or writes the value as it came where the dialect is the same.
func (u *Usage) Unstated(c UsageCount) bool {
	if len(u.Unread) == 0 || u.States(c) {
		return false
	}
	for i := range u.Unread {
		if u.Unread[i].Count == c {
			return true
		}
	}
	return false
}

// UnreadValue is the value, as it came, of the count c where it is Unstated (the last unread count that
// stands for it): what an encoder of the dialect it came from writes back in its place, where it keeps
// that member; ok false where c is not Unstated.
func (u *Usage) UnreadValue(c UsageCount) (json.RawMessage, bool) {
	if !u.Unstated(c) {
		return nil, false
	}
	for i := len(u.Unread) - 1; i >= 0; i-- {
		if u.Unread[i].Count == c {
			return u.Unread[i].Value, true
		}
	}
	return nil, false
}

// cacheUnstated reports whether a cache count (the reads, or writes of a lifetime) could not be read.
func (u *Usage) cacheUnstated() bool {
	for i := range u.Unread {
		if x := u.Unread[i].Count; x == CountOf(UsageCacheReadTokens) || x.Map == UsageCacheWrites {
			if !u.States(x) {
				return true
			}
		}
	}
	return false
}

// countMap is the count map m names; nil for units, the charge and none.
func (u *Usage) countMap(m UsageMap) map[string]int {
	switch m {
	case UsageCacheWrites:
		return u.CacheWriteTokens
	case UsageInputByModality:
		return u.InputByModality
	case UsageCacheReadByModality:
		return u.CacheReadByModality
	case UsageToolUses:
		return u.ToolUses
	case UsageOutputByModality:
		return u.OutputByModality
	}
	return nil
}

// unstate leaves the count c out of the usage: a scalar count 0 and not Reported, a map's key gone (the
// map replaced, never written into: a usage may share it), no charge. Where the input is stated apart
// from the cache counts (InputSplit), InputTokens holds them: an input left out is the cache counts
// alone, and a cache count left out is taken out of it, so that the input stated stays as stated.
func (u *Usage) unstate(c UsageCount) {
	switch c.Map {
	case "":
		u.Reported &^= c.Field
		if c.Field&UsageInputTokens != 0 {
			u.InputTokens = 0
		}
		if c.Field&UsageOutputTokens != 0 {
			u.OutputTokens = 0
		}
		if c.Field&UsageCacheReadTokens != 0 {
			if u.InputSplit {
				u.InputTokens -= u.CacheReadTokens // the input stated apart stays as stated
			}
			u.CacheReadTokens = 0
		}
		if c.Field&UsageReasoningTokens != 0 {
			u.ReasoningTokens = 0
		}
		if c.Field&UsageToolInputTokens != 0 {
			u.ToolInputTokens = 0
		}
		if c.Field&UsageInputTokens != 0 && u.InputSplit {
			u.InputTokens = u.CacheReadTokens + sum(u.CacheWriteTokens)
		}
	case UsageCost:
		u.Cost = nil
	case UsageUnits:
		if _, ok := u.Units[c.Key]; ok {
			m := make(map[string]Decimal, len(u.Units))
			for k, v := range u.Units {
				if k != c.Key {
					m[k] = v
				}
			}
			u.Units = m
		}
	default:
		old := u.countMap(c.Map)
		if _, ok := old[c.Key]; !ok {
			return
		}
		m := make(map[string]int, len(old))
		for k, v := range old {
			if k != c.Key {
				m[k] = v
			}
		}
		switch c.Map {
		case UsageCacheWrites:
			if u.InputSplit {
				u.InputTokens -= old[c.Key] // the input stated apart stays as stated
			}
			u.CacheWriteTokens = m
		case UsageInputByModality:
			u.InputByModality = m
		case UsageCacheReadByModality:
			u.CacheReadByModality = m
		case UsageToolUses:
			u.ToolUses = m
		case UsageOutputByModality:
			u.OutputByModality = m
		}
	}
}

// AddUnread records a count the upstream stated that could not be read (UnreadCount): name is where it
// is, v its value as written (copied), c the count of the usage it stands for, which the reader leaves
// out (not Reported, no key). A count recorded again under name replaces the one before (the last of a
// member named twice is the one read, as encoding/json reads it).
//
// It is a frame of its own (never inlined): a decoder's frame, deep in a Scan, does not carry its entry.
//
//go:noinline
func (u *Usage) AddUnread(name string, v []byte, c UsageCount) {
	// the entries are indexed, never copied out: an UnreadCount copy on the stack is a frame a Scan's
	// deepest point (an unread count) carries
	for i := range u.Unread {
		if u.Unread[i].Name == name {
			l := append([]UnreadCount(nil), u.Unread...)
			l[i] = UnreadCount{Name: name, Value: append(json.RawMessage(nil), v...), Count: c}
			u.Unread = l
			return
		}
	}
	n := len(u.Unread)
	u.Unread = append(u.Unread[:n:n], UnreadCount{Name: name, Value: append(json.RawMessage(nil), v...), Count: c})
}

// UnreadErr is the error of the usage's unread counts (an *UnreadCountsError); nil where it has none.
func (u *Usage) UnreadErr() error {
	if u == nil || len(u.Unread) == 0 {
		return nil
	}
	return &UnreadCountsError{Counts: u.Unread}
}

// UnreadCountsError is the error of counts a usage states that could not be read (Usage.Unread): the
// usage is partial, its other counts read.
type UnreadCountsError struct {
	Counts []UnreadCount
}

func (e *UnreadCountsError) Error() string {
	var b strings.Builder
	b.WriteString("usage: ")
	for i, c := range e.Counts {
		if i > 0 {
			b.WriteString("; ")
		}
		b.WriteString(c.Name)
		if c.Unconfirmed != "" {
			b.WriteString(" is ")
			b.Write(c.Value)
			b.WriteString(", not confirmed by ")
			b.WriteString(c.Unconfirmed)
			continue
		}
		b.WriteString(" is not a count: ")
		b.Write(c.Value)
	}
	return b.String()
}

// followUnread is the unread counts of a stream's usage after a report b, a being those so far: a's that
// b does not read again (b states the count it stands for, or, for one that stands for none apart, b's
// usage object Raw states a value at the same place; and b does not name it unread itself), then b's. A
// count no later report states stays unread. It allocates only where a has some that b keeps.
func followUnread(a []UnreadCount, b *Usage) []UnreadCount {
	if len(a) == 0 {
		return b.Unread
	}
	var kept []UnreadCount
	for i := range a {
		if readAgain(&a[i], b) {
			if kept == nil {
				kept = append(make([]UnreadCount, 0, len(a)), a[:i]...)
			}
			continue
		}
		if kept != nil {
			kept = append(kept, a[i])
		}
	}
	if kept == nil {
		kept = a
	}
	return mergeUnread(kept, b.Unread)
}

// readAgain reports whether a report b reads the count an earlier report named unread (u): b does not
// name it unread, and reads its count (Reported for a scalar count, else States), or, for one that stands for none apart, its usage object (Raw)
// states a value at its place, not null.
func readAgain(u *UnreadCount, b *Usage) bool {
	for i := range b.Unread {
		if c := &b.Unread[i]; c.Name == u.Name || u.Count != (UsageCount{}) && c.Count == u.Count {
			return false
		}
	}
	if c := u.Count; c != (UsageCount{}) {
		if c.Map == "" {
			// a scalar count read is Reported: the input stated apart from the cache counts is read even
			// where States holds it no total (a cache count unread)
			return b.Reported.Has(c.Field)
		}
		return b.States(c)
	}
	name := u.Name
	if len(b.Raw) == 0 {
		return false
	}
	v := []byte(b.Raw)
	for part := range strings.SplitSeq(name, ".") {
		v = bytes.TrimSpace(v)
		if i, err := strconv.Atoi(part); err == nil && len(v) > 0 && v[0] == '[' {
			var el []byte
			n := 0
			_, _ = jsonscan.Elements(v, 0, func(s, e int) bool {
				if n == i {
					el = v[s:e]
					return false
				}
				n++
				return true
			})
			if el == nil {
				return false
			}
			v = el
			continue
		}
		x, ok := jsonscan.Find(v, part)
		if !ok {
			return false
		}
		v = x
	}
	return !jsonscan.IsNull(bytes.TrimSpace(v))
}

// mergeUnread is the union of two lists of unread counts (by Name), a the earlier report's: where both
// name one, b's (the later value); a's others first, then b's, so that the last that stands for a count
// is the latest report's (Usage.UnreadValue). It allocates only where both have some.
func mergeUnread(a, b []UnreadCount) []UnreadCount {
	switch {
	case len(b) == 0:
		return a
	case len(a) == 0:
		return b
	}
	out := make([]UnreadCount, 0, len(a)+len(b))
next:
	for i := range a {
		for j := range b {
			if b[j].Name == a[i].Name {
				continue next
			}
		}
		out = append(out, a[i])
	}
	return append(out, b...)
}
