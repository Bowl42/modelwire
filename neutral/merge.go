package neutral

// Merge combines two reports of one call's usage, as a stream gives them: each count is cumulative, so
// each takes the larger of the two, never their sum (add only across separate calls). Cache writes by
// lifetime keep their total: the total is the larger total, each named lifetime the larger count, and
// the unknown lifetime ("") what the total leaves over the named ones (where none is named, present when
// either reports it, 0 too); one event naming 22732 tokens under 5m and another the same 22732 without a
// lifetime are 22732 tokens, not twice that. Maps by modality,
// tool or unit merge per key, in any order. InputTokens is the larger total, except where either report
// is of a dialect that states the input apart from the cache counts (InputSplit): then it is the
// uncached input of the reports that state the input with the merged cache counts (a report stating
// cache counts without the input states no uncached input). Reported is the union: a count either
// report stated is reported. Unread is a's counts that b does not read again (b states the count, and
// does not name it unread: a later report of a stream restating it), then b's: a count no later report
// states stays unread, and a count b names unread is left out (not Reported, no key, no charge) whatever
// a gave for it. Cost, Extra and Raw take b's where b has them; Marks of one dialect are both's. Either may be nil;
// the result is a new value; maps only one side has are shared with it, not copied.
func Merge(a, b *Usage) *Usage {
	if a == nil && b == nil {
		return nil
	}
	out := &Usage{}
	out.MergeFrom(a)
	out.MergeFrom(b)
	return out
}

// MergeFrom merges b into u in place, as Merge does; u's maps are replaced, never written into, so
// that a value u shares maps with is not changed. It allocates only for maps both sides have.
func (u *Usage) MergeFrom(b *Usage) {
	if b == nil || b == u {
		return
	}
	// where a dialect states the input apart from the cache counts (InputSplit), each part is merged on
	// its own: the uncached input from the reports that state the input, the cache counts as below, and
	// the total is their sum; otherwise InputTokens is a total as stated, and the larger one
	split := u.InputSplit || b.InputSplit
	uncached := -1
	for _, x := range [...]*Usage{u, b} {
		if x.InputSplit && x.Reported.Has(UsageInputTokens) {
			uncached = max(uncached, x.InputTokens-x.CacheReadTokens-sum(x.CacheWriteTokens))
		}
	}
	total := max(u.InputTokens, b.InputTokens)
	u.CacheReadTokens = max(u.CacheReadTokens, b.CacheReadTokens)
	u.CacheWriteTokens = mergeCacheWrites(u.CacheWriteTokens, b.CacheWriteTokens)
	if split {
		cached := u.CacheReadTokens + sum(u.CacheWriteTokens)
		if uncached >= 0 {
			total = uncached + cached
		} else {
			total = max(total, cached)
		}
		u.InputSplit = true
	}
	u.InputTokens = total
	u.OutputTokens = max(u.OutputTokens, b.OutputTokens)
	u.ReasoningTokens = max(u.ReasoningTokens, b.ReasoningTokens)
	u.InputByModality = mergeMax(u.InputByModality, b.InputByModality)
	u.CacheReadByModality = mergeMax(u.CacheReadByModality, b.CacheReadByModality)
	u.ToolUses = mergeMax(u.ToolUses, b.ToolUses)
	u.ToolInputTokens = max(u.ToolInputTokens, b.ToolInputTokens)
	u.OutputByModality = mergeMax(u.OutputByModality, b.OutputByModality)
	u.Reported |= b.Reported
	u.Unread = followUnread(u.Unread, b)
	for i := range b.Unread {
		// a count b states it could not read is no longer the one an earlier report gave
		if c := b.Unread[i].Count; c != (UsageCount{}) && !b.States(c) {
			u.unstate(c)
		}
	}
	if b.Cost != nil {
		u.Cost = b.Cost
	}
	if b.Raw != nil {
		u.Raw = b.Raw
	}
	switch {
	case len(b.Units) == 0:
	case len(u.Units) == 0:
		u.Units = b.Units
	default:
		units := make(map[string]Decimal, len(u.Units)+len(b.Units))
		for _, m := range []map[string]Decimal{u.Units, b.Units} {
			for k, v := range m {
				if w, ok := units[k]; !ok || v.Cmp(w) > 0 {
					units[k] = v
				}
			}
		}
		u.Units = units
	}
	if len(b.Extra) > 0 {
		u.Extra = mergeExtra(mergeExtra(nil, u.Extra), b.Extra)
	}
	u.Marks.merge(b.Marks)
}

func mergeMax(a, b map[string]int) map[string]int {
	switch {
	case len(b) == 0:
		return a
	case len(a) == 0:
		return b
	}
	out := make(map[string]int, max(len(a), len(b)))
	for _, m := range []map[string]int{a, b} {
		for k, v := range m {
			out[k] = max(out[k], v)
		}
	}
	return out
}

// mergeCacheWrites merges cache writes by lifetime keeping the total (see Merge).
func mergeCacheWrites(a, b map[string]int) map[string]int {
	switch {
	case len(b) == 0:
		return a
	case len(a) == 0:
		return b
	}
	total := max(sum(a), sum(b))
	out := map[string]int{}
	_, inA := a[""]
	_, inB := b[""]
	named := 0
	for _, m := range []map[string]int{a, b} {
		for k, v := range m {
			if k != "" && v > out[k] {
				named += v - out[k]
				out[k] = v
			}
		}
	}
	if named > total {
		total = named
	}
	if rest := total - named; rest > 0 || (inA || inB) && len(out) == 0 {
		out[""] = rest // with no lifetime named, a count either side reported is reported, as 0 too
	}
	return out
}

func sum(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}
