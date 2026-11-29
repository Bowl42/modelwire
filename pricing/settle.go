package pricing

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// WithResponse gives Settle the call's response, for the length it states: a *neutral.TranscriptionResponse
// (Seconds: the audio_in_duration meter) or a *neutral.SpeechResponse (Seconds: audio_out_duration). Settle
// takes it only under a profile with DurationFromResponse, and only for a meter the usage does not report.
// Any other type makes Settle return an error. Assess and EstimateRequest ignore it.
func WithResponse(resp any) Option {
	return optionFunc(func(o *options) {
		o.response = &responseLength{}
		switch r := resp.(type) {
		case *neutral.TranscriptionResponse:
			if r != nil {
				o.response = &responseLength{meter: "audio_in_duration", seconds: r.Seconds}
			}
		case *neutral.SpeechResponse:
			if r != nil {
				o.response = &responseLength{meter: "audio_out_duration", seconds: r.Seconds}
			}
		default:
			o.response.err = fmt.Errorf("pricing: WithResponse of a %T, which states no length", resp)
		}
	})
}

// responseLength is the length a response states (WithResponse).
type responseLength struct {
	meter   string
	seconds *neutral.Decimal
	err     error
}

// Settle is the final billable quantities of a call, meter by meter: the quantity the call's usage
// reports where it reports the meter (Quantities; a reported zero is a report, and replaces the
// estimate); else, under a profile with DurationFromResponse, the length the response states
// (WithResponse; BasisMeasured, FromResponseLength); else the estimate's quantity (From FromRequest);
// else, where the estimate lists the meter as Missing, that MissingQuantity. est may be nil (no estimate).
// The result is for Assess; the quantities share the estimate's and the usage's rationals.
//
// Whether the usage reports a meter is decided by the fields it is computed from (Usage.Reported for a
// scalar count, which a non-zero count implies; a map key's presence for the others):
//
//	meter                                   reported where
//	text_in, image_in, audio_in, video_in,  the input total is (UsageInputTokens): an optional breakdown the
//	document_in, cache_read,                wire leaves out (no InputByModality, no cache counts) does not make
//	cache_read_<m>, cache_write,            the total unreported, and the whole input family is reported, by
//	cache_write_<L>                         the remainder rules of Quantities
//	image_in, audio_in, video_in,           also on its own: InputByModality has its modality's key
//	document_in
//	cache_read                              also on its own: UsageCacheReadTokens
//	cache_read_<m>                          also on its own: CacheReadByModality has key m
//	cache_write_<L>                         also on its own: CacheWriteTokens has key L, or key "" on a model
//	                                        whose one cache lifetime is L
//	cache_write                             also on its own: CacheWriteTokens has key ""
//	text_out, reasoning_out, image_out,     the output total is (UsageOutputTokens), likewise
//	audio_out, video_out
//	reasoning_out                           also on its own: UsageReasoningTokens
//	image_out, audio_out, video_out         also on its own: OutputByModality has its modality's key
//	any meter k                             ToolUses or Units has key k (a present "0" is a reported zero)
//
// A count the upstream stated that could not be read (reported.Unread) is not reported, nor is any meter
// whose quantity depends on it (the table of dependents: its own meter, a remainder taken from it such as
// text_in or text_out, a total's whole family, every meter for a count that stands for none apart): each
// is settled from the response's length or the estimate where they give it, else is Missing with
// ReasonUnreadCount, naming the counts (MissingQuantity.Unread). It is never priced from the counts that
// were read. Input stated apart from the cache counts (InputSplit) keeps its uncached input (text_in)
// where only a cache count could not be read. A usage cumulated over one call's reports (neutral.Merge) reports
// the union of what they reported. A
// sum of several calls (neutral.Sum, Calls > 1) is refused with ErrSummedUsage: settle each call, then
// Combine the calls' quantities.
func Settle(est *Estimate, reported neutral.Usage, m *catalog.Model, opts ...Option) ([]Quantity, []MissingQuantity, error) {
	var o options
	for _, f := range opts {
		f.apply(&o)
	}
	r := o.response
	if r == nil {
		r = &responseLength{}
	}
	if r.err != nil {
		return nil, nil, r.err
	}
	p := o.profile
	if p == nil {
		p = defaultProfile()
	}
	if reported.Calls > 1 {
		return nil, nil, ErrSummedUsage
	}
	// a count the upstream stated that could not be read is not reported (the usage leaves it out): the
	// estimate stands for it as for any count the usage does not report
	qs, err := quantities(reported, m)
	if err != nil {
		return nil, nil, err
	}
	// a meter whose quantity depends on a count that could not be read has none from the usage
	dep := dependents(&reported, m)
	if len(dep) > 0 {
		qs = slices.DeleteFunc(qs, func(q Quantity) bool { return dep[q.Meter] != nil })
	}
	filled := "" // the meter the response's length fills
	if p.DurationFromResponse && r.meter != "" && r.seconds != nil && !reports(&reported, m, r.meter, dep) {
		v := *r.seconds
		if _, err := neutral.ParseDecimal(string(v)); err != nil || v.Sign() < 0 {
			return nil, nil, fmt.Errorf("pricing: response length %q", v)
		}
		filled = r.meter
		// a stated length of zero is a measure too: a per-use minimum still applies to it
		qs = append(qs, Quantity{Meter: r.meter, Quantity: v.Rat(), Basis: BasisMeasured, From: FromResponseLength})
	}
	var missing []MissingQuantity
	estimated := map[string]bool{filled: true}
	if est != nil {
		for _, q := range est.Quantities {
			if q.Meter != filled && !reports(&reported, m, q.Meter, dep) {
				qs = append(qs, q)
				estimated[q.Meter] = true
			}
		}
		for _, x := range est.Missing {
			if x.Meter != filled && !reports(&reported, m, x.Meter, dep) {
				missing = append(missing, x)
				estimated[x.Meter] = true
			}
		}
	}
	// what nothing else gives is missing for the counts that could not be read: never priced from the
	// counts read
	for _, meter := range sortedKeys(dep) {
		if !estimated[meter] {
			missing = append(missing, MissingQuantity{Meter: meter, Reason: ReasonUnreadCount, Unread: dep[meter]})
		}
	}
	return qs, missing, nil
}

// reports reports whether u reports meter (the table of Settle); never a meter whose quantity depends on
// a count it could not read (dep).
func reports(u *neutral.Usage, m *catalog.Model, meter string, dep unreadMeters) bool {
	if dep[meter] != nil {
		return false
	}
	if _, ok := u.Units[meter]; ok {
		return true
	}
	if _, ok := u.ToolUses[meter]; ok {
		return true
	}
	// a count the upstream stated that no reader could read is not reported, however a total holding it
	// reads: the estimate stands for it
	unstated := func(c neutral.UsageCount) bool { return u.Unstated(c) }
	in := inputStated(u)
	out := u.States(neutral.CountOf(neutral.UsageOutputTokens))
	switch meter {
	case "text_in":
		return in
	case "cache_read":
		return !unstated(neutral.CountOf(neutral.UsageCacheReadTokens)) && (in || u.States(neutral.CountOf(neutral.UsageCacheReadTokens)))
	case "cache_write":
		_, ok := u.CacheWriteTokens[""]
		return !unstated(neutral.CountIn(neutral.UsageCacheWrites, "")) && (in || ok)
	case "text_out":
		return out
	case "reasoning_out":
		return !unstated(neutral.CountOf(neutral.UsageReasoningTokens)) && (out || u.States(neutral.CountOf(neutral.UsageReasoningTokens)))
	}
	for _, mo := range inputModalities {
		switch meter {
		case mo.in:
			_, ok := u.InputByModality[mo.name]
			return !unstated(neutral.CountIn(neutral.UsageInputByModality, mo.name)) && (in || ok)
		case mo.cacheRead:
			_, ok := u.CacheReadByModality[mo.name]
			return !unstated(neutral.CountIn(neutral.UsageCacheReadByModality, mo.name)) && (in || ok)
		}
	}
	for _, mo := range outputModalities {
		if meter == mo.out {
			_, ok := u.OutputByModality[mo.name]
			return !unstated(neutral.CountIn(neutral.UsageOutputByModality, mo.name)) && (out || ok)
		}
	}
	if l, ok := strings.CutPrefix(meter, "cache_write_"); ok {
		if unstated(neutral.CountIn(neutral.UsageCacheWrites, l)) {
			return false
		}
		if _, ok := u.CacheWriteTokens[l]; ok || in {
			return true
		}
		if _, ok := u.CacheWriteTokens[""]; ok && m != nil {
			ls := lifetimes(m)
			return len(ls) == 1 && ls[0] == meter
		}
	}
	return false
}
