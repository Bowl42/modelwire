package pricing

import (
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// Option sets caller policy for Assess.
type Option interface{ apply(*options) }

type optionFunc func(*options)

func (f optionFunc) apply(o *options) { f(o) }

type options struct {
	profile      *preparedProfile
	currency     string
	allowances   func(catalog.Allowance) (*big.Rat, bool)
	priceVersion string
	usage        neutral.UsageStatus
	response     *responseLength // Settle's (WithResponse)
}

// WithPriceVersion names the version of the price data (a contract's revision), recorded as the
// assessment's PriceVersion in place of the source's.
func WithPriceVersion(v string) Option { return optionFunc(func(o *options) { o.priceVersion = v }) }

// WithUsageStatus records how complete the usage priced was (Assessment.UsageStatus): the quantities of
// partial or estimated usage are priced alike, and the status says what the result is worth.
func WithUsageStatus(st neutral.UsageStatus) Option {
	return optionFunc(func(o *options) { o.usage = st })
}

// WithCurrency picks the currency where the source quotes a meter in several (a site whose accounts hold
// balances in several currencies); a meter not quoted in it is Missing with ReasonNoPrice.
func WithCurrency(c string) Option { return optionFunc(func(o *options) { o.currency = c }) }

// WithAllowances supplies what a free allowance has left before this call, in its meter's unit (seconds for
// a duration): the caller's period totals. remaining 0: used up; ok false: unknown, and the quantity stays
// Missing with ReasonNeedsPeriodTotals. For an allowance whose unit the source leaves unstated, only 0 is
// usable. Without this option every quantity an allowance covers is Missing with ReasonNeedsPeriodTotals.
func WithAllowances(remaining func(a catalog.Allowance) (remaining *big.Rat, ok bool)) Option {
	return optionFunc(func(o *options) { o.allowances = remaining })
}

// Within relations (Profile.Containment): where the source prices none of family, the registry's definition
// of parent includes child, so child's quantity is billed under parent. Tried in order (catalog/registry.json
// meters):
//
//	image_tokens  "Image tokens, where the source prices image tokens without saying input or output."
//	text_in       "Text input tokens; where a publisher prices all input alike, every input token."
//	cache_audio   "Cached audio input tokens, where the source prices them without saying whether read
//	              from or written to the cache."
//	cache_read    "Input tokens read from the prompt cache."
//	cache_write   "Input tokens written to the cache, where the source states no cache lifetime for the price."
//	text_out      "Output tokens, reasoning included unless reasoning_out prices it."
//
// A family is every meter the parent's definition sets apart: the source pricing any of them (an image_in
// rule) means it does not price that kind alike, and a family member it does not price is Missing.
var within = []struct {
	child, parent string
	family        []string
}{
	{"image_in", "image_tokens", []string{"image_in"}},
	{"image_out", "image_tokens", []string{"image_out"}},
	{"image_in", "text_in", inputFamily},
	{"audio_in", "text_in", inputFamily},
	{"video_in", "text_in", inputFamily},
	{"document_in", "text_in", inputFamily},
	{"cache_read_audio", "cache_audio", []string{"cache_read_audio"}},
	{"cache_read_image", "cache_read", cacheReadFamily},
	{"cache_read_video", "cache_read", cacheReadFamily},
	{"cache_read_audio", "cache_read", cacheReadFamily},
	{"cache_write_5m", "cache_write", cacheWriteLifetimes},
	{"cache_write_30m", "cache_write", cacheWriteLifetimes},
	{"cache_write_1h", "cache_write", cacheWriteLifetimes},
	{"cache_write_12h", "cache_write", cacheWriteLifetimes},
	{"cache_write_in_memory", "cache_write", cacheWriteLifetimes},
	{"cache_write_24h", "cache_write", cacheWriteLifetimes},
	{"reasoning_out", "text_out", []string{"reasoning_out"}},
	{"image_out", "text_out", outputFamily},
	{"audio_out", "text_out", outputFamily},
	{"video_out", "text_out", outputFamily},
}

var (
	inputFamily     = []string{"image_in", "audio_in", "video_in", "document_in"}
	cacheReadFamily = []string{"cache_read_image", "cache_read_video", "cache_read_audio"}
	outputFamily    = []string{"image_out", "audio_out", "video_out"}
)

// measures (Profile.Alternates) are meters that measure the same media in different units (registry: image_out "Image output
// tokens", images_out "Images generated"; video_out "Video output tokens", video_tokens "Tokens a video
// generation bills", video_out_seconds "Seconds of video generated", videos_out "Videos generated";
// image_in and images_in; video_in and video_in_seconds). A publisher bills a medium by the measures it
// prices; one the source does not price is an Alternate where another of the same medium is priced.
var measures = [][]string{
	{"image_out", "images_out"},
	{"video_out", "video_tokens", "video_out_seconds", "videos_out"},
	{"image_in", "images_in"},
	{"video_in", "video_in_seconds"},
}

// assessor holds one assessment's state.
type assessor struct {
	src Source
	a   catalog.Attrs
	o   options
	p   *preparedProfile
	qs  []Quantity
	// quotes are the source's quotes by meter, each asked for once.
	quotes []quoted
	// tiers are the tiers of the group being priced; lines, a block the items' tiers are cut from.
	tiers []tier
	lines []Line
	// calls are the billed quantities of the calls of the item being priced, where it has several (perUse)
	calls []billedCall
	// first room for quotes and tiers, so that a typical call needs no more
	quoteBuf [8]quoted
	tierBuf  [2]tier
	// nums makes the results' rationals; total is the sum of the items' amounts.
	nums  arena
	total exact
}

type quoted struct {
	meter string
	qs    []catalog.Quote
}

func (s *assessor) quote(meter string) ([]catalog.Quote, error) {
	for _, q := range s.quotes {
		if q.meter == meter {
			return q.qs, nil
		}
	}
	qs, err := quotesOf(s.src, meter, s.a)
	if err != nil {
		return nil, fmt.Errorf("pricing: %s: %w", meter, err)
	}
	s.quotes = append(s.quotes, quoted{meter: meter, qs: qs})
	return qs, nil
}

func (s *assessor) priced(meter string) (bool, error) {
	qs, err := s.quote(meter)
	return len(qs) > 0, err
}

// resolve is the meter a quantity of meter is billed under by the source and the registry alone: its own,
// or with Containment a parent whose definition includes it.
func (s *assessor) resolve(meter string) (string, string, error) {
	if ok, err := s.priced(meter); err != nil || ok {
		return meter, "", err
	}
	if !s.p.Containment {
		return "", "", nil
	}
next:
	for _, w := range within {
		if w.child != meter {
			continue
		}
		for _, f := range w.family {
			if ok, err := s.priced(f); err != nil {
				return "", "", err
			} else if ok {
				continue next
			}
		}
		if ok, err := s.priced(w.parent); err != nil {
			return "", "", err
		} else if ok {
			return w.parent, ViaRegistry, nil
		}
	}
	return "", "", nil
}

// borrow is the meter whose price meter borrows (Profile.Borrow).
func (s *assessor) borrow(meter string) (string, error) {
	for _, f := range s.p.Borrow[meter] {
		if ok, err := s.priced(f); err != nil || ok {
			return f, err
		}
	}
	return "", nil
}

// group is the quantities billed under one meter, and their sum.
type group struct {
	meter string
	parts []Part
	sum   exact
	// calls: the parts are of more than one call
	calls bool
}

// Assess prices quantities against a source for a request with attributes a (catalog conditions: site,
// mode, region, input_tokens, ...; UsageAttrs adds what the usage measures). Each quantity is billed under
// its own meter where the source prices it, else as the profile says (WithProfile; DefaultProfile), else it
// is Missing. Quantities billed under one meter are summed before its tiers apply. An error is returned for a failing source, a malformed
// price or quantity, or items in different currencies (ErrCurrencyMismatch).
//
// Semantics, from schema/model.schema.json $defs.rule and $defs.priceBook:
//   - a tier (rule.above) "prices only the quantity of the meter in a request beyond this; the quantity up
//     to it takes the rule with the next lower above, or none": marginal, by the quantity of each call
//     (QuantityPart.Call; a quantity without Parts is call 0); quantity below the lowest tier is Missing
//     (ReasonUnpriced);
//   - minimum, increment, applies_per and max_billable bill "each use": the call. They apply only to
//     measured parts (Basis): per call, the measured parts are summed and billed as the least multiple of
//     increment at or above max(quantity, minimum), then at most max_billable. With applies_per channel,
//     each channel's measured parts of a call are billed so separately and then added, max_billable
//     applying per channel (max_billable_per channel) or to the call's sum (use, the default). Billable
//     parts are added as they are (Part.TariffSkipped records that the rule's tariff was not applied to
//     them). An unknown basis under a rule with any of these is Missing (ReasonBasisUnknown); a measured
//     part not split by channel under applies_per channel is Missing (ReasonPerChannelUnknown). A rule
//     with none of them prices every basis alike;
//   - precision bills a duration "to this precision with the rounding direction unstated": a use's measured
//     quantity (each channel's under applies_per channel) that is a multiple of it is billed as it is, any
//     other is Missing (ReasonRoundingUnstated); a quantity of unknown basis likewise, else Missing
//     (ReasonBasisUnknown); billable quantities as reported;
//   - a request naming an id billed by concurrency (catalog Quote.ConcurrencyBilled) has no per-use charge:
//     each of its quantities is Missing (ReasonConcurrencyBilled), none priced from usage;
//   - adjustments, unit_value and discount are already in the quote's prices (catalog.Model.Price);
//   - an allowance's free quantity is taken off before the tiers (only where the calls' total draw is
//     wholly inside or wholly beyond it, or the meter has one tier), from the first calls first; caps
//     (refusing requests beyond them) do not change what a served call costs.
func Assess(src Source, qs []Quantity, a catalog.Attrs, opts ...Option) (*Assessment, error) {
	s := &assessor{src: src, a: a, qs: qs, total: zero}
	s.quotes, s.tiers = s.quoteBuf[:0], s.tierBuf[:0]
	for _, f := range opts {
		f.apply(&s.o)
	}
	if s.p = s.o.profile; s.p == nil {
		s.p = defaultProfile()
	}
	for i := range qs {
		if err := checkQuantity(&qs[i]); err != nil {
			return nil, err
		}
	}
	out := &Assessment{Formula: s.p.formula, PriceVersion: s.o.priceVersion, UsageStatus: s.o.usage}
	if v, ok := src.(Versioned); ok && out.PriceVersion == "" {
		out.PriceVersion = v.PriceVersion()
	}
	// each quantity's place: the group (by first appearance) it is billed in
	type place struct {
		group int
		part  Part
	}
	var placeBuf [16]place
	var groupBuf [8]group
	places, groups := placeBuf[:0], groupBuf[:0]
	// into places q's parts (one, or one per QuantityPart) in meter's group
	into := func(meter string, q *Quantity, via string) {
		g := -1
		for i := range groups {
			if groups[i].meter == meter {
				g = i
				break
			}
		}
		if g < 0 {
			groups = append(groups, group{meter: meter})
			g = len(groups) - 1
		}
		if len(q.Parts) == 0 {
			places = append(places, place{g, Part{Meter: q.Meter, Quantity: q.Quantity, Via: via, Basis: q.Basis, From: q.From}})
			return
		}
		for _, p := range q.Parts {
			// a part of zero is a call (or channel) that used none: a per-use minimum still applies to it
			places = append(places, place{g, Part{Meter: q.Meter, Quantity: p.Quantity, Via: via, Call: p.Call, Channel: p.Channel,
				Basis: p.Basis, From: p.From}})
		}
	}
	for i := range qs {
		q := &qs[i]
		target, via, err := s.resolve(q.Meter)
		if err != nil {
			return nil, err
		}
		if q.Quantity.Sign() == 0 && target == "" {
			// a reported zero of a meter the source does not price: nothing to bill, nothing missing (a
			// zero the source prices is billed: its rule's per-use minimum may apply)
			continue
		}
		split := q.Split
		if s.p.SplitAsMeter {
			split = nil
		}
		splitOK := true
		for _, sp := range split {
			t, _, err := s.resolve(sp)
			if err != nil {
				return nil, err
			}
			if t != target {
				splitOK = false
			}
		}
		if target != "" && splitOK {
			into(target, q, via)
			continue
		}
		if target == "" && len(split) == 0 && s.p.Alternates {
			if alt, err := s.alternate(q.Meter); err != nil {
				return nil, err
			} else if alt != "" {
				out.Alternates = append(out.Alternates, Alternate{Meter: q.Meter, Quantity: q.Quantity, BilledAs: alt})
				continue
			}
		}
		if f, err := s.borrow(q.Meter); err != nil {
			return nil, err
		} else if f != "" {
			into(f, q, ViaBorrowed)
			continue
		}
		m := Missing{Meter: q.Meter, Quantity: q.Quantity, Reason: ReasonNoPrice}
		switch {
		case len(split) > 0 && (target != "" || !splitOK || s.anyPriced(split)):
			m.Reason, m.Meters = ReasonUnknownSplit, split
			if strings.HasPrefix(q.Meter, "cache_write") {
				m.Reason = ReasonUnknownLifetime
			}
		case !known(q.Meter):
			m.Reason = ReasonUnknownMeter
		}
		out.Missing = append(out.Missing, m)
	}
	// the groups' parts, cut from one block in quantity order
	parts := make([]Part, len(places))
	n := 0
	for i := range groups {
		g := &groups[i]
		start := n
		g.sum = zero
		for _, p := range places {
			if p.group == i {
				parts[n] = p.part
				g.sum = g.sum.add(exactOf(p.part.Quantity))
				g.calls = g.calls || p.part.Call != parts[start].Call
				n++
			}
		}
		g.parts = parts[start:n:n]
	}
	s.nums.block = 7*len(groups) + 1
	// price each group; an allowance several meters share sees every group
	for i := range groups {
		if err := s.price(&groups[i], groups, out); err != nil {
			return nil, err
		}
	}
	out.Total = s.nums.rat(s.total)
	return out, nil
}

func (s *assessor) anyPriced(ms []string) bool {
	for _, m := range ms {
		if ok, _ := s.priced(m); ok {
			return true
		}
	}
	return false
}

// alternate is a priced meter in the call that measures the same media as meter.
func (s *assessor) alternate(meter string) (string, error) {
	for _, ms := range measures {
		if !contains(ms, meter) {
			continue
		}
		for _, x := range ms {
			if x == meter || !s.present(x) {
				continue
			}
			if ok, err := s.priced(x); err != nil {
				return "", err
			} else if ok {
				return x, nil
			}
		}
	}
	return "", nil
}

// present reports whether the call used some of meter.
func (s *assessor) present(meter string) bool {
	for _, q := range s.qs {
		if q.Meter == meter && q.Quantity.Sign() > 0 {
			return true
		}
	}
	return false
}

func known(meter string) bool {
	_, ok := catalog.Vocabulary().Meters[meter]
	return ok
}

// unit is a meter's registry unit, a duration's quantity counted in seconds.
func unit(meter string) string {
	u := catalog.Vocabulary().Meters[meter].Unit
	if u == "duration" {
		return "second"
	}
	return u
}

func (s *assessor) price(g *group, groups []group, out *Assessment) error {
	q := g.sum
	miss := func(r Reason) *Missing {
		m := Missing{Meter: g.meter, Quantity: s.nums.rat(q), Reason: r}
		if len(g.parts) > 1 || g.parts[0].Meter != g.meter {
			m.Parts = g.parts
		}
		out.Missing = append(out.Missing, m)
		return &out.Missing[len(out.Missing)-1]
	}
	qs, err := s.quote(g.meter)
	if err != nil {
		return err
	}
	var quote *catalog.Quote
	for i := range qs {
		if len(qs[i].Plans) > 0 {
			miss(ReasonPlanBilled).Plans = slices.Clone(qs[i].Plans)
			return nil
		}
		if qs[i].ConcurrencyBilled {
			miss(ReasonConcurrencyBilled)
			return nil
		}
		if s.o.currency == "" || qs[i].Currency == s.o.currency {
			if quote != nil {
				m := miss(ReasonCurrencyChoice)
				for _, x := range qs {
					m.Currencies = append(m.Currencies, x.Currency)
				}
				return nil
			}
			quote = &qs[i]
		}
	}
	if quote == nil {
		miss(ReasonNoPrice)
		return nil
	}
	if len(quote.Undecided) > 0 {
		// the request sits at a boundary whose side the sources leave open (catalog Condition.Boundary)
		miss(ReasonAmbiguous).Undecided = slices.Clone(quote.Undecided)
		return nil
	}
	tiers, err := s.tiersOf(g.meter, quote.Tiers)
	if err != nil {
		return err
	}
	billed, r, err := s.perUse(g, tiers)
	if err != nil {
		return err
	}
	if r != "" {
		miss(r)
		return nil
	}
	var free *big.Rat
	if als := s.applying(quote.Allowances); len(als) > 0 {
		f, r := s.allowance(g, als, billed, groups, len(tiers))
		if r != "" {
			miss(r).Allowances = cloneAllowances(als)
			return nil
		}
		billed = billed.sub(f)
		s.takeFree(f)
		if billed.sign() > 0 && als[0].Then == "unavailable" {
			miss(ReasonBeyondAllowance).Allowances = cloneAllowances(als)
			return nil
		}
		free = s.nums.rat(f)
	}
	lines, amt, ok := s.segmentCalls(g.parts[0].Call, billed, tiers)
	if !ok {
		miss(ReasonUnpriced)
		return nil
	}
	if out.Currency == "" {
		out.Currency = quote.Currency
	} else if out.Currency != quote.Currency {
		return fmt.Errorf("%w: %s and %s (%s)", ErrCurrencyMismatch, out.Currency, quote.Currency, g.meter)
	}
	if out.Items == nil {
		out.Items = make([]Item, 0, len(groups))
	}
	out.Items = append(out.Items, Item{Meter: g.meter, Parts: g.parts, Quantity: s.nums.rat(q), Billed: s.nums.rat(billed),
		Unit: unit(g.meter), Site: quote.Site, Tiers: lines, Allowance: free, Amount: s.nums.rat(amt), Assumes: quote.Assumes})
	s.total = s.total.add(amt)
	return nil
}

// applying are the allowances the request draws on: those whose excludes (mode names, as the catalog's
// files write them) do not name the request's mode.
func (s *assessor) applying(als []catalog.Allowance) []catalog.Allowance {
	var out []catalog.Allowance
	mode := s.a.Strings["mode"]
	for _, x := range als {
		if mode != "" && contains(x.Excludes, mode) {
			continue
		}
		out = append(out, x)
	}
	return out
}

// allowance is the free part of a group's billed quantity, or why it cannot be known.
func (s *assessor) allowance(g *group, als []catalog.Allowance, billed exact, groups []group, tiers int) (exact, Reason) {
	if len(als) > 1 {
		return zero, ReasonAmbiguous
	}
	al := als[0]
	if s.o.allowances == nil {
		return zero, ReasonNeedsPeriodTotals
	}
	rem, ok := s.o.allowances(cloneAllowance(al))
	if !ok || rem == nil {
		return zero, ReasonNeedsPeriodTotals
	}
	if rem.Sign() <= 0 {
		return zero, ""
	}
	if al.UnitUnstated {
		return zero, ReasonAmbiguous
	}
	// the call's whole draw on the allowance: this group's billed quantity and every other group it covers
	draw := billed
	shared := false
	for i := range groups {
		if x := &groups[i]; x != g && (x.meter == al.Meter || contains(al.Meters, x.meter)) {
			draw = draw.add(x.sum)
			shared = true
		}
	}
	left := exactOf(rem)
	if left.cmp(draw) >= 0 {
		return billed, ""
	}
	if shared || tiers > 1 {
		return zero, ReasonAmbiguous
	}
	return left, ""
}

// tier is a quote tier with its amounts read.
type tier struct {
	above, per exact
	price      exact // where priced
	t          catalog.Tier
}

// tiersOf are a quote's tiers, lowest first, in s.tiers (reused by every group).
func (s *assessor) tiersOf(meter string, ts []catalog.Tier) ([]tier, error) {
	out := s.tiers[:0]
	for _, t := range ts {
		x := tier{above: zero, t: t}
		if t.Above != "" {
			var err error
			if x.above, err = exactAmount(t.Above); err != nil {
				return nil, fmt.Errorf("pricing: %s above: %w", meter, err)
			}
		}
		per, err := exactAmount(t.Per)
		if err != nil || per.sign() <= 0 {
			return nil, fmt.Errorf("pricing: %s per %q: %v", meter, t.Per, err)
		}
		x.per = per
		if t.Price != nil {
			x.price = exactOf(t.Price)
		}
		out = append(out, x)
	}
	slices.SortStableFunc(out, func(a, b tier) int { return a.above.cmp(b.above) })
	s.tiers = out
	return out, nil
}

// tariff is a meter's per-use rule fields, read once per item (every tier states the same ones).
type tariff struct {
	min, inc, max, prec             exact
	hasMin, hasInc, hasMax, hasPrec bool
	perChannel                      bool // applies_per channel
	maxPerChannel                   bool // max_billable_per channel
	minimumUnknown                  bool
}

// transforms reports whether the tariff changes a measured quantity: minimum (stated or not), increment,
// applies_per or max_billable. A precision changes none: it decides only whether a quantity is billed as it
// is (precisionReason).
func (t *tariff) transforms() bool {
	return t.hasMin || t.hasInc || t.hasMax || t.perChannel || t.minimumUnknown
}

// apply bills one tariff group's measured quantity: minimum, then increment rounded up, then max_billable
// where it applies at this group's scope (capped).
func (t *tariff) apply(q exact, capped bool) exact {
	if t.hasMin && q.cmp(t.min) < 0 {
		q = t.min
	}
	if t.hasInc {
		q = q.quo(t.inc).ceil().mul(t.inc)
	}
	if capped && t.hasMax && q.cmp(t.max) > 0 {
		q = t.max
	}
	return q
}

// tariffOf reads the tiers' per-use fields; ReasonAmbiguous where tiers state different ones.
func tariffOf(meter string, ts []tier) (tariff, Reason, error) {
	var t tariff
	if len(ts) == 0 {
		return t, "", nil
	}
	first := ts[0].t
	for _, x := range ts {
		if x.t.Minimum != first.Minimum || x.t.Increment != first.Increment || x.t.MaxBillable != first.MaxBillable ||
			x.t.MinimumUnknown != first.MinimumUnknown || x.t.PerChannel != first.PerChannel ||
			x.t.MaxBillablePerChannel != first.MaxBillablePerChannel || x.t.Precision != first.Precision {
			return t, ReasonAmbiguous, nil
		}
	}
	var err error
	if first.Minimum != "" {
		if t.min, err = exactAmount(first.Minimum); err != nil {
			return t, "", fmt.Errorf("pricing: %s minimum: %w", meter, err)
		}
		t.hasMin = true
	}
	if first.Increment != "" {
		if t.inc, err = exactAmount(first.Increment); err != nil || t.inc.sign() <= 0 {
			return t, "", fmt.Errorf("pricing: %s increment %q: %v", meter, first.Increment, err)
		}
		t.hasInc = true
	}
	if first.MaxBillable != "" {
		if t.max, err = exactAmount(first.MaxBillable); err != nil {
			return t, "", fmt.Errorf("pricing: %s max_billable: %w", meter, err)
		}
		t.hasMax = true
	}
	if first.Precision != "" {
		if t.prec, err = exactAmount(first.Precision); err != nil || t.prec.sign() <= 0 {
			return t, "", fmt.Errorf("pricing: %s precision %q: %v", meter, first.Precision, err)
		}
		t.hasPrec = true
	}
	t.perChannel, t.maxPerChannel, t.minimumUnknown = first.PerChannel, first.MaxBillablePerChannel, first.MinimumUnknown
	return t, "", nil
}

// billedCall is the billed quantity of one call of an item.
type billedCall struct {
	call   int
	billed exact
}

// perUse bills a group's parts by the tiers' per-use rule fields (see Assess), one tariff group per call
// and, with applies_per channel, per channel of a call, and returns the billed sum. It marks the billable
// parts left as reported under a rule that transforms (Part.TariffSkipped). For parts of several calls it
// leaves each call's billed quantity in s.calls, in call order; for one call s.calls is empty.
func (s *assessor) perUse(g *group, ts []tier) (total exact, r Reason, err error) {
	t, r, err := tariffOf(g.meter, ts)
	if err != nil || r != "" {
		return zero, r, err
	}
	if t.hasPrec {
		if r := precisionReason(g, &t); r != "" {
			return zero, r, nil
		}
	}
	transforms := t.transforms()
	if transforms {
		var measured, unknown, billable, unsplit bool
		for _, p := range g.parts {
			switch p.Basis {
			case BasisMeasured:
				measured = true
				unsplit = unsplit || p.Channel == nil
			case BasisBillable:
				billable = true
			default:
				unknown = true
			}
		}
		switch {
		case t.minimumUnknown && (measured || unknown):
			return zero, ReasonMinimumUnknown, nil
		case unknown:
			return zero, ReasonBasisUnknown, nil
		case t.perChannel && unsplit:
			return zero, ReasonPerChannelUnknown, nil
		}
		for i := range g.parts {
			g.parts[i].TariffSkipped = billable && g.parts[i].Basis == BasisBillable
		}
	}
	s.calls = s.calls[:0]
	switch {
	case !g.calls && !transforms:
		return g.sum, "", nil
	case !g.calls:
		return billCall(g, &t, g.parts[0].Call), "", nil
	}
	// the calls, in call order (an insertion sort: there are few)
next:
	for _, p := range g.parts {
		for _, c := range s.calls {
			if c.call == p.Call {
				continue next
			}
		}
		i := len(s.calls)
		s.calls = append(s.calls, billedCall{call: p.Call})
		for ; i > 0 && s.calls[i-1].call > p.Call; i-- {
			s.calls[i], s.calls[i-1] = s.calls[i-1], s.calls[i]
		}
	}
	total = zero
	for k := range s.calls {
		c := &s.calls[k]
		c.billed = billCall(g, &t, c.call)
		total = total.add(c.billed)
	}
	return total, "", nil
}

// precisionReason checks a group's parts against the rule's precision (rule precision: billed to it, the
// rounding direction unstated). Each use's measured quantity (each channel's, under applies_per channel)
// that is not a multiple of the precision is ReasonRoundingUnstated, as is each use's quantity of unknown
// basis that is not one (ReasonBasisUnknown: it may be measured or billed). Billable quantities are billed as
// reported. "" where every quantity is billed as it is.
func precisionReason(g *group, t *tariff) Reason {
	multiple := func(q exact) bool { x := q.quo(t.prec); return x.ceil().cmp(x) == 0 }
	type key struct {
		call    int
		channel int
		split   bool
	}
	measured, unknown := map[key]exact{}, map[int]exact{}
	for _, p := range g.parts {
		switch p.Basis {
		case BasisMeasured:
			k := key{call: p.Call}
			if t.perChannel && p.Channel != nil {
				k.channel, k.split = *p.Channel, true
			}
			if x, ok := measured[k]; ok {
				measured[k] = x.add(exactOf(p.Quantity))
			} else {
				measured[k] = exactOf(p.Quantity)
			}
		case BasisBillable:
		default:
			if x, ok := unknown[p.Call]; ok {
				unknown[p.Call] = x.add(exactOf(p.Quantity))
			} else {
				unknown[p.Call] = exactOf(p.Quantity)
			}
		}
	}
	for _, q := range measured {
		if !multiple(q) {
			return ReasonRoundingUnstated
		}
	}
	for _, q := range unknown {
		if !multiple(q) {
			return ReasonBasisUnknown
		}
	}
	return ""
}

// billCall is the billed quantity of one call's parts of a group (see Assess): its billable and unknown
// parts as they are, and its measured parts by the tariff, per channel where the tariff applies per
// channel (every measured part then has a channel: perUse checked).
func billCall(g *group, t *tariff, call int) exact {
	transforms := t.transforms()
	as, measured, seen := zero, zero, false
	for i, p := range g.parts {
		if p.Call != call {
			continue
		}
		if !transforms || p.Basis != BasisMeasured {
			as = as.add(exactOf(p.Quantity))
			continue
		}
		if !t.perChannel {
			measured, seen = measured.add(exactOf(p.Quantity)), true
			continue
		}
		// a channel's group: its first part sums every measured part of the call's channel
		first := true
		for _, x := range g.parts[:i] {
			if x.Call == call && x.Basis == BasisMeasured && *x.Channel == *p.Channel {
				first = false
				break
			}
		}
		if !first {
			continue
		}
		ch := zero
		for _, x := range g.parts[i:] {
			if x.Call == call && x.Basis == BasisMeasured && *x.Channel == *p.Channel {
				ch = ch.add(exactOf(x.Quantity))
			}
		}
		measured, seen = measured.add(t.apply(ch, t.maxPerChannel)), true
	}
	if seen {
		if t.perChannel {
			if !t.maxPerChannel && t.hasMax && measured.cmp(t.max) > 0 {
				measured = t.max
			}
		} else {
			measured = t.apply(measured, true)
		}
		as = as.add(measured)
	}
	return as
}

// takeFree takes an allowance's free quantity off the calls' billed quantities, from the first call on.
func (s *assessor) takeFree(f exact) {
	for k := range s.calls {
		if f.sign() <= 0 {
			return
		}
		c := &s.calls[k]
		x := c.billed
		if f.cmp(x) < 0 {
			x = f
		}
		c.billed, f = c.billed.sub(x), f.sub(x)
	}
}

// segmentCalls splits each call's billed quantity (s.calls; else billed, of the one call) over marginal
// tiers, and sums the lines' amounts; false where some of it falls where the source prints no price. The
// lines are cut from one block, in call order.
func (s *assessor) segmentCalls(call int, billed exact, ts []tier) ([]Line, exact, bool) {
	need := max(len(s.calls), 1) * len(ts)
	if len(s.lines) < need {
		s.lines = make([]Line, max(need, s.nums.block/7))
	}
	out := s.lines[:0:need]
	total := zero
	if len(s.calls) == 0 {
		var ok bool
		if out, total, ok = s.segment(call, billed, ts, out); !ok {
			return nil, zero, false
		}
	}
	for _, c := range s.calls {
		var amt exact
		var ok bool
		if out, amt, ok = s.segment(c.call, c.billed, ts, out); !ok {
			return nil, zero, false
		}
		total = total.add(amt)
	}
	if len(out) == 0 {
		return nil, total, true
	}
	s.lines = s.lines[len(out):]
	return out[:len(out):len(out)], total, true
}

// segment appends to out the lines of one call's billed quantity over marginal tiers, and sums their
// amounts; false where some of it falls where the source prints no price.
func (s *assessor) segment(call int, q exact, ts []tier, out []Line) ([]Line, exact, bool) {
	if q.sign() == 0 {
		return out, zero, true
	}
	if len(ts) == 0 || ts[0].above.sign() > 0 {
		return out, zero, false
	}
	total := zero
	for i, t := range ts {
		if q.cmp(t.above) <= 0 {
			break
		}
		top := q
		if i+1 < len(ts) && ts[i+1].above.cmp(q) < 0 {
			top = ts[i+1].above
		}
		n := top.sub(t.above)
		if n.sign() == 0 {
			continue
		}
		if t.t.Unpriced {
			return out, zero, false
		}
		amt := n.mul(t.price).quo(t.per)
		total = total.add(amt)
		out = append(out, Line{Call: call, Above: s.nums.rat(t.above), Quantity: s.nums.rat(n), Price: t.t.Price, Per: s.nums.rat(t.per),
			Amount: s.nums.rat(amt), ListPrice: t.t.ListPrice, when: t.t.When})
	}
	return out, total, true
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
