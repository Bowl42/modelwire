// Package orusage reads and writes the usage objects of OpenRouter's image and video APIs.
package orusage

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Currency is the unit OpenRouter reports cost in: its credits.
const Currency = "credits"

// The marks of a usage Read reads (neutral.Usage.Marks, of the dialect): the member the usage left out,
// written again without it, not reported.
const (
	NoPromptTokens uint32 = 1 << iota
	NoCompletionTokens
	NoTotalTokens
)

// noMember is the mark of the member m left out; 0 for a member with none.
func noMember(m string) uint32 {
	switch m {
	case "prompt_tokens":
		return NoPromptTokens
	case "completion_tokens":
		return NoCompletionTokens
	case "total_tokens":
		return NoTotalTokens
	}
	return 0
}

// Read reads {"prompt_tokens", "completion_tokens", "total_tokens", "prompt_tokens_details",
// "completion_tokens_details", "cost", ...}; any field may be absent (a video's usage has only cost). The
// details' counts the neutral form holds are cached_tokens, cache_write_tokens, reasoning_tokens and
// the modalities' ("<modality>_tokens"); members that are none of them stay as they came, in the details
// objects too. A count (or the cost) that is not one is left out, named in Unread, and kept as it came;
// the others are read. Only a usage that is not an object is an error.
func Read(raw json.RawMessage, dialect string) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{}
	if v, ok := o["cost"]; ok {
		switch d, err := neutral.ParseDecimal(string(v)); {
		case jsonscan.IsNull(v):
			delete(o, "cost")
		case err != nil || d.Sign() < 0:
			// a charge written otherwise (as a string too) is none; kept as it came
			u.AddUnread("cost", v, neutral.CountIn(neutral.UsageCost, ""))
		default:
			delete(o, "cost")
			u.Cost = &neutral.Cost{Amount: string(d), Currency: Currency}
		}
	}
	// Reported: each count whose member is present and not null
	// a member left out is marked, so that Write does not report it as a required member the usage does
	// not state (ImageRequired); null stays as it came
	for _, m := range [...]struct {
		name string
		n    *int
		f    neutral.UsageFields
	}{{"prompt_tokens", &u.InputTokens, neutral.UsageInputTokens}, {"completion_tokens", &u.OutputTokens, neutral.UsageOutputTokens}} {
		if _, ok := o[m.name]; !ok {
			u.Marks.Set(dialect, noMember(m.name))
		} else if !jsonscan.IsNull(o[m.name]) {
			count(u, o, "", m.name, m.n, neutral.CountOf(m.f))
		}
	}
	for _, f := range []string{"prompt_tokens_details", "completion_tokens_details"} {
		raw, ok := o.TakeRaw(f)
		if !ok || string(raw) == "null" {
			if ok {
				u.Extra.Set(dialect, f, raw)
			}
			continue
		}
		d, err := wirejson.Parse(raw)
		if err != nil || raw[0] != '{' {
			// holds no count that can be read: unread itself, kept as it came
			u.AddUnread(f, raw, neutral.UsageCount{})
			u.Extra.Set(dialect, f, raw)
			continue
		}
		keys := []string{}
		for it := jsonscan.Open(raw); ; { // in the order written, so that Unread is
			m, ok := it.Next()
			if !ok {
				break
			}
			k := m.Name()
			var other int
			n := &other
			var field neutral.UsageFields
			mod, isCount := strings.CutSuffix(k, "_tokens")
			c := neutral.CountIn(neutral.UsageOutputByModality, mod)
			switch {
			case !isCount || jsonscan.IsNull(d[k]):
				continue // no count, or null: kept as it came
			case f == "prompt_tokens_details" && k == "cached_tokens":
				n, field = &u.CacheReadTokens, neutral.UsageCacheReadTokens
				c = neutral.CountOf(field)
			case f == "completion_tokens_details" && k == "reasoning_tokens":
				n, field = &u.ReasoningTokens, neutral.UsageReasoningTokens
				c = neutral.CountOf(field)
			case f == "prompt_tokens_details" && k == "cache_write_tokens":
				c = neutral.CountIn(neutral.UsageCacheWrites, "") // OpenRouter does not say which lifetime
			case f == "prompt_tokens_details":
				c = neutral.CountIn(neutral.UsageInputByModality, mod)
			}
			if !count(u, d, f, k, n, c) {
				continue // null, unread, or a name seen already: kept as it came, or read
			}
			keys = append(keys, k)
			switch {
			case f == "prompt_tokens_details" && k == "cache_write_tokens":
				u.CacheWriteTokens = map[string]int{"": *n}
			case field != 0:
			case f == "prompt_tokens_details":
				if u.InputByModality == nil {
					u.InputByModality = map[string]int{}
				}
				u.InputByModality[mod] = *n
			default:
				if u.OutputByModality == nil {
					u.OutputByModality = map[string]int{}
				}
				u.OutputByModality[mod] = *n
			}
		}
		sort.Strings(keys)
		u.Extra.Set(dialect, "@"+f, mediawire.JSON(keys))
		if len(d) > 0 {
			u.Extra.Set(dialect, "@"+f+"_kept", mediawire.JSON(map[string]json.RawMessage(d)))
		}
	}
	// total_tokens is no count of the neutral form: one that is not a count stays as it came, as does
	// one Write would not make again (the sum of both counts stated, no count unread)
	switch t, stated, ok := jsonscan.Count(o["total_tokens"]); {
	case !ok:
	case o["total_tokens"] == nil:
		u.Marks.Set(dialect, NoTotalTokens)
	case !stated: // null: stays as it came
	case t != u.InputTokens+u.OutputTokens || len(u.Unread) > 0 ||
		!u.Reported.Has(neutral.UsageInputTokens) || !u.Reported.Has(neutral.UsageOutputTokens):
		delete(o, "total_tokens")
		u.Extra.Set(dialect, "total_tokens", mediawire.JSON(t))
	default:
		delete(o, "total_tokens")
	}
	mediawire.Keep(&u.Extra, dialect, o.Rest())
	return u, nil
}

// count takes the count member name of o (at the path in, "" at the top) into n, the count c of the
// usage (wire.ReadCountIn), and reports whether it was read. A count that is not one is unread and stays
// in o, as it came; null is taken, stating none.
func count(u *neutral.Usage, o wirejson.Object, in, name string, n *int, c neutral.UsageCount) bool {
	raw, ok := o[name]
	if !ok {
		return false
	}
	read := wire.ReadCountIn(u, in, name, raw, n, c)
	if read || jsonscan.IsNull(raw) {
		delete(o, name)
	}
	return read
}

// ImageRequired are the members OpenRouter's image usage requires (ImageGenerationUsage's required list
// in https://openrouter.ai/docs/openapi/openapi.yaml, checked 2026-11-22); its video usage requires none
// (VideoGenerationUsage).
var ImageRequired = []string{"prompt_tokens", "completion_tokens", "total_tokens"}

// Write writes a usage object back: the counts the usage states (neutral.Usage.States; never a negative
// one), and the members kept as they came (an unread count among them, so written again as it came, never
// as 0). total_tokens is the one that came, else the sum where the usage states both summands and has no
// unread count. A member of required that is written by none of them, nor marked as left out by the
// upstream answer read, is reported (wire.UsageUnstated) and left out: the error is the first such
// report's, for a stream encoder to return.
func Write(u *neutral.Usage, dialect string, required []string, opt wire.ResponseOptions) (json.RawMessage, error) {
	var b wirejson.Builder
	x := u.Extra.Of(dialect)
	stated := func(n int, f neutral.UsageFields) bool { return n >= 0 && u.States(neutral.CountOf(f)) }
	in, out := stated(u.InputTokens, neutral.UsageInputTokens), stated(u.OutputTokens, neutral.UsageOutputTokens)
	if in {
		b.Set("prompt_tokens", u.InputTokens)
	} else if v, ok := x["prompt_tokens"]; ok {
		b.Set("prompt_tokens", v) // as it came: null, or unread
	}
	if out {
		b.Set("completion_tokens", u.OutputTokens)
	} else if v, ok := x["completion_tokens"]; ok {
		b.Set("completion_tokens", v)
	}
	if t, ok := x["total_tokens"]; ok {
		b.Set("total_tokens", t)
	} else if !u.Marks.Has(dialect, NoTotalTokens) && in && out && len(u.Unread) == 0 {
		b.Set("total_tokens", u.InputTokens+u.OutputTokens)
	}
	var err error
	for _, m := range required {
		if b.Has(m) || u.Marks.Has(dialect, noMember(m)) {
			continue
		}
		if e := wire.UsageUnstated(opt, "usage."+m); err == nil {
			err = e
		}
	}
	for _, f := range []string{"prompt_tokens_details", "completion_tokens_details"} {
		var keys []string
		_ = json.Unmarshal(x["@"+f], &keys)
		d := map[string]json.RawMessage{}
		_ = json.Unmarshal(x["@"+f+"_kept"], &d)
		// val is the count of member k where the usage states it (never a negative one)
		val := func(k string) (int, bool) {
			switch {
			case f == "prompt_tokens_details" && k == "cached_tokens":
				return u.CacheReadTokens, stated(u.CacheReadTokens, neutral.UsageCacheReadTokens)
			case f == "prompt_tokens_details" && k == "cache_write_tokens":
				v, ok := u.CacheWriteTokens[""]
				return v, ok && v >= 0
			case f == "completion_tokens_details" && k == "reasoning_tokens":
				return u.ReasoningTokens, stated(u.ReasoningTokens, neutral.UsageReasoningTokens)
			case f == "prompt_tokens_details":
				v, ok := u.InputByModality[strings.TrimSuffix(k, "_tokens")]
				return v, ok && v >= 0
			}
			v, ok := u.OutputByModality[strings.TrimSuffix(k, "_tokens")]
			return v, ok && v >= 0
		}
		if keys == nil {
			mods := u.InputByModality
			if f == "completion_tokens_details" {
				mods = u.OutputByModality
			}
			for m := range mods {
				keys = append(keys, m+"_tokens")
			}
		}
		for _, k := range keys {
			if v, ok := val(k); ok {
				d[k] = json.RawMessage(strconv.Itoa(v))
			}
		}
		if len(d) > 0 {
			b.Set(f, d)
		}
	}
	if u.Cost != nil && u.Cost.Currency == Currency && neutral.Decimal(u.Cost.Amount).Sign() >= 0 {
		b.Set("cost", json.RawMessage(u.Cost.Amount))
	}
	b.Merge(x)
	return b.Bytes(), err
}
