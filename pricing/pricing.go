// Package pricing computes, exactly, what a call costs from a price source and the call's usage.
//
// The library supplies the computation; the caller supplies policy. Quantities turns a neutral.Usage into the
// quantities of the catalog's price meters (registry meters), and Assess prices them against a Source: a
// catalog model or offer view (*catalog.Model), a provider service (*catalog.Service), price books the caller
// writes in the catalog's own schema (Books), or several of these tried in order (Layered).
//
// Every amount is an exact rational (math/big.Rat); nothing is rounded and no float carries money or usage. A
// quantity with no applicable price is never priced at zero: it is reported in Assessment.Missing with a
// Reason.
//
// Tariff and policy. What the provider publishes is tariff, and is priced here from the catalog or the
// caller's books: list prices, the provider's own discounts (a book's discount, a batch mode's price), its
// minimums, increments and free allowances. What a gateway or reseller adds is policy, and is not here: its
// own discounts, markups, rounding, currency conversion, accounts and ledgers, applied by the caller to the
// Assessment. Between the two sits the fallback reading (Profile): how a quantity of a meter the tariff
// does not price is billed. DefaultProfile is the library's reading, not a fact of any tariff; a caller
// states its own with WithProfile.
//
// Calls, bases and settlement. Minimum, increment, per-channel application and max_billable are tariff
// transformations of a measured quantity, per use: Assess applies them only to quantities whose Basis is
// measured, bills billable ones as reported, and leaves an unknown basis Missing under a rule that
// transforms. Each call of a merged answer is its own use: Combine (or CallQuantities) keeps the calls
// apart as Quantity.Parts, and a summed usage (neutral.Sum) is refused (ErrSummedUsage). Before a call,
// EstimateRequest counts what the request bills by the catalog's counting rules; after it, Settle takes
// each meter from the usage where the usage reports it (a reported zero included), else from the
// response's stated length (Profile.DurationFromResponse), else from the estimate.
//
// Provenance. An Assessment records what it was computed from: its Formula (the library's canonical
// semantics and the profile), its PriceVersion (the price data, where known) and the UsageStatus of the
// usage it priced. AllPriced says every quantity supplied was priced; it does not say the usage was
// complete, which only the UsageStatus does.
package pricing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// Source gives the quotes of a meter for a request with the given attributes: one per currency it has a
// book in, none where the meter is unpriced (catalog.Model.Price is the reference evaluation and the
// semantics every Source follows). *catalog.Model (a model file, or an offer's or a site's view of one) and
// *catalog.Service are Sources.
type Source interface {
	Price(meter string, a catalog.Attrs) ([]catalog.Quote, error)
}

// Versioned is a Source that names the version of its price data (Assessment.PriceVersion). Prepare, Books
// and ProviderBooks return Versioned sources; Layered is Versioned where every layer is.
type Versioned interface {
	Source
	// PriceVersion identifies the price data; equal data, equal version.
	PriceVersion() string
}

// Books is a Source of price books in the catalog's own schema (schema/model.schema.json $defs.prices) that
// the caller supplies: an uncatalogued model, wholesale or contract prices. They are evaluated exactly as a
// model file's books with no provider file behind them (no plans, named time windows or calendars). Like
// Prepare, it prices from a snapshot of the books taken here.
func Books(books ...catalog.PriceBook) Source {
	return snapshot(books, nil, nil)
}

// ProviderBooks is Books evaluated against a provider: its sites' plans (a request a site bills from plan
// quota is quoted as plan-billed), parameters, named time windows and calendars, and its own books behind
// these. Like Prepare, it prices from a snapshot of the books and of p taken here.
func ProviderBooks(p *catalog.Provider, books ...catalog.PriceBook) Source {
	return snapshot(books, nil, p)
}

// Prepare returns a Source that prices exactly as m does now, for pricing many calls of one model or view.
//
// It prices from a snapshot of the price data m is priced from, taken here: m's books and parameters, and its
// provider's books, sites, parameters, time windows and calendars, the books' tables expanded into rules once
// rather than on every evaluation. The snapshot shares nothing with m: changing m, its provider or anything
// they hold afterwards changes neither what the source prices nor its PriceVersion, which fingerprints the
// snapshot. To price changed data, prepare it again. The source is immutable, and so safe to share.
func Prepare(m *catalog.Model) Source {
	return snapshot(m.Prices, m.Parameters, m.Provider, m.ConcurrencyIDs()...)
}

// priceData is everything catalog.Model.Price reads: the model's books, parameters and ids billed by
// concurrency (catalog.Model.ConcurrencyIDs), and of its provider
// the books, sites (plans), parameters, named time windows and calendars. Books are held with their tables
// expanded, so it encodes in JSON in full (a table row's keys do not).
type priceData struct {
	Prices     []catalog.PriceBook `json:"prices"`
	Parameters []catalog.Parameter `json:"parameters"`
	Provider   *providerData       `json:"provider"`
	// ConcurrencyIDs are left out where there are none, so data without them encodes (and versions) as
	// before they were read.
	ConcurrencyIDs []catalog.SiteID `json:"concurrency_ids,omitempty"`
}

type providerData struct {
	Key         string                         `json:"key"`
	Prices      []catalog.PriceBook            `json:"prices"`
	Sites       []catalog.Site                 `json:"sites"`
	Parameters  []catalog.Parameter            `json:"parameters"`
	TimeWindows map[string]catalog.TimeWindows `json:"time_windows"`
	Calendars   []catalog.Calendar             `json:"calendars"`
}

// snapshot is a prepared source of the price data as it is now. The data is encoded once; the version is a
// digest of that encoding, and the source prices from what decoding it gives back: values that share nothing
// with the caller's, and are exactly the data the version names (nothing priced from is left out of it).
func snapshot(books []catalog.PriceBook, params []catalog.Parameter, p *catalog.Provider, concurrency ...catalog.SiteID) Source {
	data := priceData{ConcurrencyIDs: concurrency}
	var err error
	if data.Prices, err = expanded(books); err != nil {
		return errSource{err}
	}
	data.Parameters = params
	if p != nil {
		data.Provider = &providerData{Key: p.Key, Sites: p.Sites, Parameters: p.Parameters, TimeWindows: p.TimeWindows,
			Calendars: p.Calendars}
		if data.Provider.Prices, err = expanded(p.Prices); err != nil {
			return errSource{err}
		}
	}
	b, err := json.Marshal(data)
	if err != nil {
		return errSource{fmt.Errorf("pricing: price data: %w", err)}
	}
	var c priceData
	if err := json.Unmarshal(b, &c); err != nil {
		return errSource{fmt.Errorf("pricing: price data: %w", err)}
	}
	m := &catalog.Model{Prices: c.Prices, Parameters: c.Parameters}
	// the ids billed by concurrency, as the listings and offer catalog.Model.Price reads them from
	for _, x := range c.ConcurrencyIDs {
		id := catalog.OfferID{ID: x.ID, Billing: catalog.IDBillingConcurrency}
		if x.Site == "" {
			if m.Offer == nil {
				m.Offer = &catalog.Offer{}
			}
			m.Offer.IDs = append(m.Offer.IDs, id)
			continue
		}
		m.Sites = append(m.Sites, catalog.SiteListing{Site: x.Site, IDs: []catalog.OfferID{id}})
	}
	if x := c.Provider; x != nil {
		m.Provider = &catalog.Provider{Key: x.Key, Prices: x.Prices, Sites: x.Sites, Parameters: x.Parameters,
			TimeWindows: x.TimeWindows, Calendars: x.Calendars}
	}
	sum := sha256.Sum256(b)
	return &prepared{m: m, version: "p-" + hex.EncodeToString(sum[:])[:12]}
}

// prepared prices a snapshot of price data (snapshot), which nothing outside it refers to.
type prepared struct {
	m       *catalog.Model
	version string
}

// Price returns quotes that are the caller's: deep copies, never views of the snapshot.
func (p *prepared) Price(meter string, a catalog.Attrs) ([]catalog.Quote, error) {
	qs, err := p.m.Price(meter, a)
	return cloneQuotes(qs), err
}

// quote is Price without the copy, for Assess, which copies what it returns.
func (p *prepared) quote(meter string, a catalog.Attrs) ([]catalog.Quote, error) {
	return p.m.Price(meter, a)
}

// PriceVersion is "p-" and 12 hex digits of a SHA-256 over the snapshot's JSON encoding.
func (p *prepared) PriceVersion() string { return p.version }

// expanded copies books with their tables expanded into rules (catalog.PriceBook.Expanded).
func expanded(books []catalog.PriceBook) ([]catalog.PriceBook, error) {
	out := make([]catalog.PriceBook, len(books))
	for i, b := range books {
		rs, err := b.Expanded()
		if err != nil {
			return nil, err
		}
		b.Rules, b.Tables = rs, nil
		out[i] = b
	}
	return out, nil
}

type errSource struct{ err error }

func (e errSource) Price(string, catalog.Attrs) ([]catalog.Quote, error) { return nil, e.err }

// Layered is a Source that, per meter, takes the quotes of the first source that quotes the meter at all
// (contract prices over list prices: Layered(Books(contract...), model)). Where every source is Versioned,
// its PriceVersion is theirs joined with "+". It holds its own copy of the list; each source is as stable as
// it is itself (Prepare's, Books' and ProviderBooks' are snapshots, a *catalog.Model is read live).
func Layered(srcs ...Source) Source {
	l := &layered{srcs: slices.Clone(srcs)}
	vs := make([]string, len(srcs))
	for i, s := range srcs {
		v, ok := s.(Versioned)
		if !ok || v.PriceVersion() == "" {
			return l
		}
		vs[i] = v.PriceVersion()
	}
	l.version = strings.Join(vs, "+")
	return l
}

type layered struct {
	srcs    []Source
	version string
}

func (l *layered) PriceVersion() string { return l.version }

func (l *layered) Price(meter string, a catalog.Attrs) ([]catalog.Quote, error) {
	qs, err := l.quote(meter, a)
	if err != nil {
		return nil, err
	}
	return cloneQuotes(qs), nil
}

// quote is the first layer's quotes that has any, read without copies where a layer allows it.
func (l *layered) quote(meter string, a catalog.Attrs) ([]catalog.Quote, error) {
	for _, s := range l.srcs {
		qs, err := quotesOf(s, meter, a)
		if err != nil {
			return nil, err
		}
		if len(qs) > 0 {
			return qs, nil
		}
	}
	return nil, nil
}

// quotesOf is a source's quotes, read without a copy where the source is one of this package's.
func quotesOf(s Source, meter string, a catalog.Attrs) ([]catalog.Quote, error) {
	if q, ok := s.(quoter); ok {
		return q.quote(meter, a)
	}
	return s.Price(meter, a)
}

// Quantity is how much of one meter a call used.
type Quantity struct {
	// Meter is a registry meter (catalog/registry.json meters).
	Meter string `json:"meter"`
	// Quantity is in the meter's registry unit; for a meter of unit duration, in seconds.
	Quantity *big.Rat `json:"quantity"`
	// Split are other meters some of Quantity may be billed under, in amounts the usage does not report
	// (image tokens among input tokens when cache reads are not split by modality; cache writes of an
	// unstated lifetime). How such a quantity is billed is the profile's (Profile.SplitAsMeter); by default
	// only where Meter and every Split meter resolve to the same price meter (a book that prices all of them
	// alike).
	Split []string `json:"split,omitempty"`
	// Basis is whether Quantity is measured (before the tariff's per-use transformations) or billable
	// (after them): with Parts, their common basis or BasisMixed. Unknown (the zero value) where its maker
	// does not say; a rule with a transformation does not price an unknown basis.
	Basis Basis `json:"basis,omitempty"`
	// From is where Quantity came from: with Parts, their common provenance or FromMixed.
	From Provenance `json:"from,omitempty"`
	// Parts are the quantity's tariff groups, where it has several: one per call of a merged answer
	// (Combine), one per channel of a call where it is split by channel. Quantity is their exact sum, and
	// each part's Basis decides for that part. Nil: one group, of call 0, with the Quantity's own Basis
	// and From. Assess returns an error for parts inconsistent with the Quantity.
	Parts []QuantityPart `json:"parts,omitempty"`
}

// Assessment is what a call costs under a Source, and what it was computed from.
type Assessment struct {
	// Currency of every item (empty when nothing is priced).
	Currency string
	// Total is the sum of the items' amounts: exact, unrounded, and never including Missing quantities.
	Total *big.Rat
	Items []Item
	// Missing are quantities that could not be priced; while there are any, Total is not the call's cost.
	Missing []Missing
	// Alternates are quantities not billed because another measure of the same media, which the source
	// prices, is (images_out beside image_out tokens; video_tokens beside video_out_seconds).
	Alternates []Alternate
	// Reported is the charge the API itself reported (neutral.Usage.Cost), passed through; never in Total.
	Reported *neutral.Cost
	// Formula identifies the semantics the assessment was computed under: the library's canonical cases
	// and the profile (Profile.Formula). Equal formula, quantities, attributes and price data: equal result.
	Formula string
	// PriceVersion identifies the price data: WithPriceVersion's, else the source's (Versioned); empty
	// where neither tells one.
	PriceVersion string
	// UsageStatus is how complete the usage priced was (WithUsageStatus); empty where the caller does not
	// say. An assessment of partial or estimated usage can be AllPriced and still not be the call's cost.
	UsageStatus neutral.UsageStatus
}

// AllPriced reports whether every quantity supplied was priced (nothing is Missing). It says nothing of
// whether the usage itself was complete: see UsageStatus.
func (a *Assessment) AllPriced() bool { return len(a.Missing) == 0 }

// Item is one priced line: the quantities billed under one price meter.
type Item struct {
	// Meter is the meter whose price applies.
	Meter string
	// Parts are the usage quantities billed under Meter: its own, and others the profile put under it.
	Parts []Part
	// Quantity is the parts' sum; Billed is what the per-use rules (minimum, increment, max_billable) and
	// free allowances leave of it to price.
	Quantity *big.Rat
	Billed   *big.Rat
	// Unit is the meter's registry unit (second for a meter of unit duration).
	Unit string
	// Site is the site of the book that priced it (empty: a book for every site).
	Site string
	// Tiers are the tiers Billed reaches, lowest first; their amounts sum to Amount.
	Tiers []Line
	// Allowance is the quantity a free allowance covered (nil: none applied).
	Allowance *big.Rat
	Amount    *big.Rat
	// Assumes is what the evaluation assumed where the catalog cannot decide (catalog.Quote.Assumes).
	Assumes []string
}

// Part is one usage quantity of an item: a Quantity, or one of its Parts.
type Part struct {
	Meter    string
	Quantity *big.Rat
	// Via is how it came under the item's meter: "" its own meter, ViaRegistry, ViaBorrowed.
	Via string
	// Call and Channel are the tariff group it was billed in (QuantityPart); Basis and From, what it is and
	// where it came from.
	Call    int
	Channel *int
	Basis   Basis
	From    Provenance
	// TariffSkipped: the rule states per-use transformations (minimum, increment, applies_per,
	// max_billable) and the part was billable already (BasisBillable), so it is billed as reported, the
	// tariff stated but not applied a second time.
	TariffSkipped bool
}

const (
	// ViaRegistry: the source does not price this meter, and the registry's definition of the item's meter
	// includes it (text_in: "where a publisher prices all input alike, every input token"): Profile.Containment.
	ViaRegistry = "registry"
	// ViaBorrowed: the source does not price this meter; it is priced at the item's meter's price by the
	// profile's Borrow.
	ViaBorrowed = "borrowed"
)

// Line is the part of an item's billed quantity in one tier: Quantity at Price per Per units. Tiers apply
// per call: an item of several calls has each call's lines, in call order.
type Line struct {
	// Call is the call whose billed quantity the line prices (QuantityPart.Call).
	Call int
	// Above is where the tier starts (0: from zero); the tier prices the quantity beyond it (schema rule.above).
	Above    *big.Rat
	Quantity *big.Rat
	// Price is for Per units, after the book's adjustments, unit value and discount (catalog.Quote).
	Price  *big.Rat
	Per    *big.Rat
	Amount *big.Rat
	// ListPrice is the publisher's struck-through list price, as written; never charged.
	ListPrice string
	// when are the conditions of the rule that set the price, the source's own (When copies them)
	when []catalog.Condition
}

// When are the conditions of the rule that set the price (none: the base rule): a copy, the caller's.
func (l Line) When() []catalog.Condition { return cloneConditions(l.when) }

// Missing is a quantity that could not be priced, and why.
type Missing struct {
	Meter    string
	Quantity *big.Rat
	Reason   Reason
	// Parts are the usage quantities it holds, where more than its own meter's.
	Parts []Part
	// Plans are the site plans whose quota the call draws on (ReasonPlanBilled).
	Plans []string
	// Meters are the other meters involved: the Split meters (ReasonUnknownSplit, ReasonUnknownLifetime),
	// the meters sharing an allowance (ReasonAmbiguous).
	Meters []string
	// Currencies are the currencies the meter is quoted in (ReasonCurrencyChoice).
	Currencies []string
	// Allowances are the allowances that apply (ReasonNeedsPeriodTotals, ReasonAmbiguous,
	// ReasonBeyondAllowance).
	Allowances []catalog.Allowance
	// Undecided are the conditions the request meets at a boundary the sources leave open
	// (ReasonAmbiguous; catalog.Quote.Undecided).
	Undecided []string
}

// Reason is why a quantity is Missing.
type Reason string

const (
	// ReasonNoPrice: no rule of the source applies to the meter for this request.
	ReasonNoPrice Reason = "no_price"
	// ReasonUnknownMeter: the meter is not in the registry and the source does not price it.
	ReasonUnknownMeter Reason = "unknown_meter"
	// ReasonUnpriced: the source prints no price where the quantity falls (an unpriced rule, a '-' cell, or
	// the quantity below the lowest tier's above).
	ReasonUnpriced Reason = "unpriced"
	// ReasonPlanBilled: the call draws on a subscription plan's quota (Plans), not on a price book.
	ReasonPlanBilled Reason = "plan_billed"
	// ReasonConcurrencyBilled: the request names an id billed by purchased concurrency only (catalog
	// OfferID.Billing concurrency, attr model_id): its use has no per-use charge, and none is computed from
	// usage. The slots' own price is the concurrency meter's.
	ReasonConcurrencyBilled Reason = "concurrency_billed"
	// ReasonRoundingUnstated: the rule bills a duration to a precision with the rounding direction unstated
	// (rule precision) and the measured quantity of a use is not a multiple of it.
	ReasonRoundingUnstated Reason = "rounding_unstated"
	// ReasonNeedsPeriodTotals: a free allowance applies; what it leaves depends on the period's earlier use
	// (WithAllowances).
	ReasonNeedsPeriodTotals Reason = "needs_period_totals"
	// ReasonBeyondAllowance: the use exceeds an allowance after which the model is unavailable (then:
	// unavailable); the source states no price for it.
	ReasonBeyondAllowance Reason = "beyond_allowance"
	// ReasonUnknownLifetime: cache writes of an unstated lifetime, which the source prices by lifetime.
	ReasonUnknownLifetime Reason = "unknown_lifetime"
	// ReasonUnknownSplit: the usage does not say how much of the quantity is billed under each of Meters,
	// which the source prices apart.
	ReasonUnknownSplit Reason = "unknown_split"
	// ReasonCurrencyChoice: the source quotes the meter in several currencies (Currencies) and none was
	// chosen (WithCurrency).
	ReasonCurrencyChoice Reason = "currency_choice"
	// ReasonMinimumUnknown: the rule has a minimum billable quantity the source does not publish.
	ReasonMinimumUnknown Reason = "minimum_unknown"
	// ReasonAmbiguous: the catalog's semantics do not decide the amount (rules of several tiers with
	// different per-use quantities; several allowances; an allowance partly covering tiered or shared use;
	// the request at a condition's boundary whose side the sources leave open, Missing.Undecided).
	ReasonAmbiguous Reason = "ambiguous"
	// ReasonBasisUnknown: the rule has a per-use transformation (minimum, increment, applies_per,
	// max_billable) and a quantity of the meter has an unknown basis: whether the transformation is still
	// to be applied is unknown (Quantity.Basis); or the rule has a precision and a use's quantity of unknown
	// basis is not a multiple of it.
	ReasonBasisUnknown Reason = "basis_unknown"
	// ReasonPerChannelUnknown: the rule applies per channel and a measured quantity is not split by channel
	// (no QuantityPart.Channel). A total is never multiplied by a channel count.
	ReasonPerChannelUnknown Reason = "per_channel_unknown"
	// ReasonUnstatedCounting (MissingQuantity): a counting rule for the meter exists but does not state what
	// it counts (billed_characters.counts unstated).
	ReasonUnstatedCounting Reason = "unstated_counting"
	// ReasonUnstatedComponent (MissingQuantity): the request uses a part (MissingQuantity.Component:
	// instructions, ssml, turns) whose counting the rule leaves unstated.
	ReasonUnstatedComponent Reason = "unstated_component"
	// ReasonNoRule (MissingQuantity): neither the catalog nor the profile states a counting rule for the
	// meter (Profile.CharacterRule).
	ReasonNoRule Reason = "no_rule"
	// ReasonUnreadCount (MissingQuantity, Settle): the meter's quantity depends on a count the usage states
	// but could not be read (MissingQuantity.Unread), and neither the response nor the estimate gives it.
	ReasonUnreadCount Reason = "unread_count"
)

// Alternate is a quantity not billed because another measure of the same media is.
type Alternate struct {
	Meter    string
	Quantity *big.Rat
	// BilledAs is the priced meter that measures the same media.
	BilledAs string
}

// ErrCurrencyMismatch is returned when the quantities of one call are priced in more than one currency.
var ErrCurrencyMismatch = errors.New("pricing: items priced in different currencies")
