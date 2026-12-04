// Package xaiusage reads and writes the usage object of xAI's image and video APIs.
package xaiusage

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ticksPerUSD: one US dollar is 10,000,000,000 ticks.
const tickPlaces = 10

// NoTotalTokens is the mark (neutral.Usage.Marks, of the dialect) of a usage whose total_tokens came as
// null: not written again as a sum.
const NoTotalTokens uint32 = 1

// Read reads {"cost_in_usd_ticks", "input_tokens", "input_tokens_details", "output_tokens",
// "output_tokens_details", "total_tokens"}: the cost becomes US dollars (an exact shift of the decimal
// point), cached_tokens the cache reads, reasoning_tokens the reasoning, the details' other counts
// ("<modality>_tokens") the token counts by modality. Members that are none of them stay as they came,
// in the details objects too. A count (or the cost) that is not one is left out, named in Unread, and
// kept as it came; the others are read. Only a usage that is not an object is an error.
func Read(raw json.RawMessage, dialect string) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{}
	if v, ok := o["cost_in_usd_ticks"]; ok {
		switch {
		case jsonscan.IsNull(v):
			delete(o, "cost_in_usd_ticks")
		case !ticks(v):
			// a charge written otherwise is none; kept as it came
			u.AddUnread("cost_in_usd_ticks", v, neutral.CountIn(neutral.UsageCost, ""))
		default:
			delete(o, "cost_in_usd_ticks")
			u.Cost = &neutral.Cost{Amount: mediawire.Shift(string(v), -tickPlaces), Currency: "USD"}
		}
	}
	// Reported: each count whose member is present and not null
	count(u, o, "", "input_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	count(u, o, "", "output_tokens", &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	details(u, o, dialect, "input_tokens_details", "cached_tokens", &u.CacheReadTokens, neutral.UsageCacheReadTokens, &u.InputByModality, neutral.UsageInputByModality)
	details(u, o, dialect, "output_tokens_details", "reasoning_tokens", &u.ReasoningTokens, neutral.UsageReasoningTokens, &u.OutputByModality, neutral.UsageOutputByModality)
	// total_tokens is no count of the neutral form: one that is not a count stays as it came, as does
	// one Write would not make again (the sum of both counts stated, no count unread)
	switch t, stated, ok := jsonscan.Count(o["total_tokens"]); {
	case !ok:
	case !stated:
		delete(o, "total_tokens")
		u.Marks.Set(dialect, NoTotalTokens)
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

// ticks reports whether v is a number of ticks: a plain decimal number of 0 or more (written as JSON
// writes one, no exponent, which the shift to dollars reads exactly); a string, a negative number or
// anything else is none.
func ticks(v []byte) bool {
	if len(v) == 0 || v[0] == '"' || bytes.ContainsAny(v, "eE") {
		return false
	}
	d, err := neutral.ParseDecimal(string(v))
	return err == nil && d.Sign() >= 0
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

// details reads the details object name of o: its member own into n (the scalar count f), its other
// "<modality>_tokens" counts into *mods (the count map m; made where the object is one). Members that are
// no count, null, or a count that is not one (unread) are kept as they came in Extra ("@"+name, an
// object), to be written back with the counts; a value that is not an object holds no count that can be
// read: it is unread itself (standing for no count apart) and kept as it came (Extra name).
func details(u *neutral.Usage, o wirejson.Object, dialect, name, own string, n *int, f neutral.UsageFields, mods *map[string]int, m neutral.UsageMap) {
	raw, ok := o.TakeRaw(name)
	if !ok || jsonscan.IsNull(raw) {
		return
	}
	d, err := wirejson.Parse(raw)
	if err != nil || raw[0] != '{' {
		u.AddUnread(name, raw, neutral.UsageCount{})
		u.Extra.Set(dialect, name, raw)
		return
	}
	*mods = map[string]int{}
	if v, ok := d[own]; ok && !jsonscan.IsNull(v) { // null is kept as it came
		count(u, d, name, own, n, neutral.CountOf(f))
	}
	for it := jsonscan.Open(raw); ; { // in the order written, so that Unread is
		mb, ok := it.Next()
		if !ok {
			break
		}
		k := mb.Name()
		mod, isCount := strings.CutSuffix(k, "_tokens")
		var v int
		if isCount && k != own && !jsonscan.IsNull(d[k]) && count(u, d, name, k, &v, neutral.CountIn(m, mod)) { // null is kept as it came
			(*mods)[mod] = v
		}
	}
	if len(d) > 0 {
		b, _ := json.Marshal(map[string]json.RawMessage(d))
		u.Extra.Set(dialect, "@"+name, b)
	}
}

// Write writes a usage object back: the counts the usage states (a count other than 0, or a reported 0;
// never a negative one), and the members kept as they came (an unread count among them, so written again
// as it came, never as 0). total_tokens is the one that came, else the sum where the usage states both
// summands and has no unread count.
func Write(u *neutral.Usage, dialect string) json.RawMessage {
	var b wirejson.Builder
	x := u.Extra.Of(dialect)
	if u.Cost != nil && u.Cost.Currency == "USD" && neutral.Decimal(u.Cost.Amount).Sign() >= 0 {
		b.Set("cost_in_usd_ticks", json.RawMessage(mediawire.Shift(u.Cost.Amount, tickPlaces)))
	}
	stated := func(n int, f neutral.UsageFields) bool { return n >= 0 && u.States(neutral.CountOf(f)) }
	in, out := stated(u.InputTokens, neutral.UsageInputTokens), stated(u.OutputTokens, neutral.UsageOutputTokens)
	cached, reasoning := stated(u.CacheReadTokens, neutral.UsageCacheReadTokens), stated(u.ReasoningTokens, neutral.UsageReasoningTokens)
	inDetails, outDetails := x["@input_tokens_details"], x["@output_tokens_details"]
	if in {
		b.Set("input_tokens", u.InputTokens)
	}
	if u.InputByModality != nil || cached || inDetails != nil {
		b.Set("input_tokens_details", detailsObject("cached_tokens", u.CacheReadTokens, cached, u.InputByModality, inDetails))
	}
	if out {
		b.Set("output_tokens", u.OutputTokens)
	}
	if u.OutputByModality != nil || reasoning || outDetails != nil {
		b.Set("output_tokens_details", detailsObject("reasoning_tokens", u.ReasoningTokens, reasoning, u.OutputByModality, outDetails))
	}
	if !u.Marks.Has(dialect, NoTotalTokens) && in && out && len(u.Unread) == 0 {
		b.Set("total_tokens", u.InputTokens+u.OutputTokens)
	}
	b.Merge(x)
	if t, ok := x["total_tokens"]; ok {
		b.Set("total_tokens", t)
	}
	return b.Bytes()
}

// detailsObject is a details object: own (where stated), the modalities' counts (never a negative one),
// and the members kept as they came where the usage states no count of them.
func detailsObject(own string, n int, stated bool, mods map[string]int, kept json.RawMessage) json.RawMessage {
	d := map[string]json.RawMessage{}
	_ = json.Unmarshal(kept, &d)
	if stated {
		d[own] = json.RawMessage(strconv.Itoa(n))
	}
	for k, v := range mods {
		if v >= 0 {
			d[k+"_tokens"] = json.RawMessage(strconv.Itoa(v))
		}
	}
	return mediawire.JSON(d)
}
