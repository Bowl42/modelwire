package pricing

import (
	"slices"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadMeters are the meters whose quantity depends on a count the usage could not read, each with the
// names of those counts (neutral.UnreadCount.Name), in the usage's order.
type unreadMeters map[string][]string

// dependents is, for a usage settled with unread counts (Usage.Unread, Unstated), every meter whose
// quantity the counts read leave unknown: the count's own meter, a remainder it is taken from (text_in,
// the output's remainder meter), the whole family of a total that could not be read, and, for an unread
// count that stands for none apart (a details object that is no object: what it held is not known), every
// meter the usage names a count of. A count a later report read again (the usage states it) is not
// unread.
//
//	unread count                     meters
//	InputTokens                      every input meter the usage names a count of (namedInput), and text_in;
//	                                 stated apart from the cache counts (InputSplit), text_in alone
//	OutputTokens                     every output meter it names a count of, and the output's remainder meter
//	CacheReadTokens                  cache_read; text_in where the input total holds it (not InputSplit)
//	CacheWriteTokens[L]              its write meter; text_in likewise
//	InputByModality[m]               m's input meter; text_in; cache_read where reads are not split by
//	                                 modality (the split depends on m's tokens)
//	CacheReadByModality[m]           cache_read_m, cache_read, m's input meter and text_in (m metered)
//	ReasoningTokens                  reasoning_out and the output's remainder meter
//	OutputByModality[m]              m's output meter and the output's remainder meter
//	ToolUses[k], Units[k]            k
//	none apart                       every meter the usage names a count of (named), and both remainders
//
// A remainder is listed only where the usage gives one (its total stated). ToolInputTokens and the
// charge price no meter.
func dependents(u *neutral.Usage, m *catalog.Model) unreadMeters {
	if len(u.Unread) == 0 {
		return nil
	}
	in, out := inputStated(u), u.States(neutral.CountOf(neutral.UsageOutputTokens))
	rest := soleOutputMeter(*u, m)
	d := unreadMeters{}
	for i := range u.Unread {
		x := &u.Unread[i]
		c := x.Count
		if c.Map == "" && c.Field != 0 && u.Reported.Has(c.Field) || c.Map != "" && u.States(c) {
			continue // read again (a scalar count read is Reported, the input stated apart included)
		}
		add := func(meter string) {
			if !slices.Contains(d[meter], x.Name) {
				d[meter] = append(d[meter], x.Name)
			}
		}
		textIn := func() {
			if in {
				add("text_in")
			}
		}
		textOut := func() {
			if out {
				add(rest)
			}
		}
		switch c.Map {
		case "":
			if c.Field == 0 {
				for _, meter := range named(u, m) {
					add(meter)
				}
				textIn()
				textOut()
				continue
			}
			if c.Field&neutral.UsageInputTokens != 0 {
				if !u.InputSplit {
					// a total: every part of it is in question
					for _, meter := range namedInput(u, m) {
						add(meter)
					}
				}
				add("text_in") // stated apart from the cache counts, it is the uncached input alone
			}
			if c.Field&neutral.UsageOutputTokens != 0 {
				for _, meter := range namedOutput(u) {
					add(meter)
				}
				add(rest)
			}
			if c.Field&neutral.UsageCacheReadTokens != 0 {
				add("cache_read")
				if !u.InputSplit {
					textIn()
				}
			}
			if c.Field&neutral.UsageReasoningTokens != 0 {
				add("reasoning_out")
				textOut()
			}
		case neutral.UsageCacheWrites:
			add(writeMeter(c.Key, m))
			if !u.InputSplit {
				textIn()
			}
		case neutral.UsageInputByModality:
			if mo := inputModality(c.Key); mo.in != "" {
				add(mo.in)
			}
			textIn()
			if u.CacheReadTokens > 0 && u.CacheReadByModality == nil {
				add("cache_read")
			}
		case neutral.UsageCacheReadByModality:
			mo := inputModality(c.Key)
			if mo.cacheRead != "" {
				add(mo.cacheRead)
			}
			add("cache_read")
			if mo.in != "" {
				add(mo.in)
				textIn() // the uncached text is what the modality's uncached input leaves
			}
		case neutral.UsageOutputByModality:
			for _, mo := range outputModalities {
				if mo.name == c.Key {
					add(mo.out)
				}
			}
			textOut()
		case neutral.UsageToolUses, neutral.UsageUnits:
			add(c.Key)
		}
	}
	return d
}

// namedInput are the input meters the usage names a count of, whatever their value: the modalities
// (InputByModality keys), cache reads (a stated or non-zero total, CacheReadByModality keys) and cache
// writes (CacheWriteTokens keys), by Quantities' rules.
func namedInput(u *neutral.Usage, m *catalog.Model) []string {
	var out []string
	for _, mo := range inputModalities {
		if _, ok := u.InputByModality[mo.name]; ok {
			out = append(out, mo.in)
		}
		if _, ok := u.CacheReadByModality[mo.name]; ok && mo.cacheRead != "" {
			out = append(out, mo.cacheRead)
		}
	}
	if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) || u.CacheReadTokens > 0 {
		out = append(out, "cache_read")
	}
	for _, l := range sortedKeys(u.CacheWriteTokens) {
		out = append(out, writeMeter(l, m))
	}
	return out
}

// namedOutput are the output meters the usage names a count of: reasoning (stated or non-zero) and the
// modalities (OutputByModality keys).
func namedOutput(u *neutral.Usage) []string {
	var out []string
	if u.States(neutral.CountOf(neutral.UsageReasoningTokens)) || u.ReasoningTokens > 0 {
		out = append(out, "reasoning_out")
	}
	for _, mo := range outputModalities {
		if _, ok := u.OutputByModality[mo.name]; ok {
			out = append(out, mo.out)
		}
	}
	return out
}

// named are the meters the usage names a count of: namedInput, namedOutput, and its tool uses' and units'
// keys.
func named(u *neutral.Usage, m *catalog.Model) []string {
	out := append(namedInput(u, m), namedOutput(u)...)
	return append(append(out, sortedKeys(u.ToolUses)...), sortedKeys(u.Units)...)
}

// inputStated reports whether the usage gives an uncached input remainder (text_in): its input total is
// stated, or, where the input is stated apart from the cache counts (InputSplit), the uncached input is,
// whatever cache count could not be read.
func inputStated(u *neutral.Usage) bool {
	return u.States(neutral.CountOf(neutral.UsageInputTokens)) || u.InputSplit && u.Reported.Has(neutral.UsageInputTokens)
}

// writeMeter is the meter of cache writes of lifetime l ("" unstated): cache_write_<l>, or for "" the
// model's one lifetime's, else cache_write.
func writeMeter(l string, m *catalog.Model) string {
	if l != "" {
		return "cache_write_" + l
	}
	if ls := lifetimes(m); len(ls) == 1 && m != nil {
		return ls[0]
	}
	return "cache_write"
}
