package catalog

import (
	"encoding/json"
	"fmt"
	"iter"
	"math/big"
	"slices"
	"strings"
	"time"
)

// PriceBook is one price book (model, offer, service or provider file): the list prices of one site, or of
// every site, in one currency.
type PriceBook struct {
	Site     string      `json:"site,omitempty"`
	Currency string      `json:"currency"`
	Rules    []PriceRule `json:"rules,omitempty"`
	// Tables are price tables as the source prints them; each cell stands for one rule (Expanded).
	Tables      []PriceTable `json:"tables,omitempty"`
	Adjustments []Adjustment `json:"adjustments,omitempty"`
	Allowances  []Allowance  `json:"allowances,omitempty"`
	Equivalents []Equivalent `json:"equivalents,omitempty"`
	Caps        []Cap        `json:"caps,omitempty"`
	// Unbilled are requests the book bills nothing for: any entry whose conditions all hold.
	Unbilled []struct {
		When []Condition `json:"when"`
		Note string      `json:"note,omitempty"`
	} `json:"unbilled,omitempty"`
	EffectiveFrom  string `json:"effective_from,omitempty"`
	EffectiveUntil string `json:"effective_until,omitempty"`
	// TimeZone is the zone of the book's and its rules' date-only instants, where the source states one.
	TimeZone string `json:"time_zone,omitempty"`
	Tax      string `json:"tax,omitempty"` // excluded, included; empty: unstated
	// Discount is a fraction taken off every price of the book, after adjustments.
	Discount string `json:"discount,omitempty"`
	// UnitValue: the book's prices are in a unit of the provider's own (credit), one unit costing Price in
	// Currency.
	UnitValue *struct {
		Unit  string `json:"unit"`
		Price string `json:"price"`
		Note  string `json:"note,omitempty"`
	} `json:"unit_value,omitempty"`
	// StorageBilling is how storage meters count time.
	StorageBilling []StorageBilling `json:"storage_billing,omitempty"`
	Note           string           `json:"note,omitempty"`
	Source         *Source          `json:"source,omitempty"`
	Sources        []Source         `json:"sources,omitempty"`
}

// Meters is a rule's meter: one, or several that each take the rule.
type Meters []string

func (m *Meters) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*m = Meters{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(m))
}

func (m Meters) MarshalJSON() ([]byte, error) {
	if len(m) == 1 {
		return json.Marshal(m[0])
	}
	return json.Marshal([]string(m))
}

// PriceRule is one rule.
type PriceRule struct {
	Meter          Meters      `json:"meter"`
	Price          string      `json:"price,omitempty"`
	Unpriced       bool        `json:"unpriced,omitempty"`
	Per            Amount      `json:"per,omitempty"`
	When           []Condition `json:"when,omitempty"`
	Above          Amount      `json:"above,omitempty"`
	Factor         string      `json:"factor,omitempty"`
	Of             string      `json:"of,omitempty"`
	OfUnits        string      `json:"of_units,omitempty"`
	Minimum        Amount      `json:"minimum,omitempty"`
	MinimumUnknown bool        `json:"minimum_unknown,omitempty"`
	// MinimumVariesBy are the attributes an unpublished minimum depends on.
	MinimumVariesBy []string `json:"minimum_varies_by,omitempty"`
	Increment       Amount   `json:"increment,omitempty"`
	MaxBillable     Amount   `json:"max_billable,omitempty"`
	EffectiveFrom   string   `json:"effective_from,omitempty"`
	EffectiveUntil  string   `json:"effective_until,omitempty"`
	TimeZone        string   `json:"time_zone,omitempty"`
	Promotional     bool     `json:"promotional,omitempty"`
	// AppliesPer is TariffPerChannel where the rule applies to each channel's quantity of a use separately
	// (its minimum and increment per channel, the channels' quantities then added); none: to the use's.
	AppliesPer TariffScope `json:"applies_per,omitempty"`
	// MaxBillablePer is the scope of MaxBillable where AppliesPer is TariffPerChannel: TariffPerUse (after
	// the channels' quantities are added; none means the same) or TariffPerChannel (each channel's, before).
	MaxBillablePer TariffScope `json:"max_billable_per,omitempty"`
	// ListPrice is the list price the publisher prints beside the charged Price; never charged.
	ListPrice string `json:"list_price,omitempty"`
	// Precision is, on a duration meter, the precision each use is billed to with the rounding direction
	// unstated (PT1S): a quantity that is a multiple of it is billed as it is, any other is undecided.
	Precision Amount `json:"precision,omitempty"`
	// BilledAt is, on voices_created, when a created voice is billed: creation or first_use; BilledWith the
	// dialects whose requests carry the charge.
	BilledAt   string   `json:"billed_at,omitempty"`
	BilledWith []string `json:"billed_with,omitempty"`
	Note       string   `json:"note,omitempty"`
}

// TariffScope is what a rule's tariff applies to (rule applies_per, max_billable_per): in JSON "use" or
// "channel"; the zero value, TariffPerNone, is unwritten.
type TariffScope uint8

const (
	// TariffPerNone: the rule states none.
	TariffPerNone TariffScope = iota
	// TariffPerUse: the use's (the call's) quantity, its channels added up.
	TariffPerUse
	// TariffPerChannel: each channel's quantity of a use, separately.
	TariffPerChannel
)

// MarshalText writes "use" or "channel" (nothing for TariffPerNone).
func (s TariffScope) MarshalText() ([]byte, error) {
	switch s {
	case TariffPerNone:
		return nil, nil
	case TariffPerUse:
		return []byte("use"), nil
	case TariffPerChannel:
		return []byte("channel"), nil
	}
	return nil, fmt.Errorf("catalog: unknown tariff scope %d", s)
}

// UnmarshalText reads "use" or "channel".
func (s *TariffScope) UnmarshalText(b []byte) error {
	switch string(b) {
	case "":
		*s = TariffPerNone
	case "use":
		*s = TariffPerUse
	case "channel":
		*s = TariffPerChannel
	default:
		return fmt.Errorf("catalog: unknown tariff scope %q", b)
	}
	return nil
}

// Adjustment multiplies prices when its conditions hold.
type Adjustment struct {
	Factor string      `json:"factor"`
	When   []Condition `json:"when"`
	Meters []string    `json:"meters,omitempty"`
	Note   string      `json:"note,omitempty"`
}

// Allowance is a free quota of a meter (or several sharing one total) per period.
type Allowance struct {
	Meter    string   `json:"meter,omitempty"`
	Meters   []string `json:"meters,omitempty"`
	Quantity Amount   `json:"quantity,omitempty"`
	// QuantityUnknown: the source says it exists but publishes no amount; UnitUnstated: it prints Quantity
	// without saying what it counts (no Meter).
	QuantityUnknown bool `json:"quantity_unknown,omitempty"`
	// QuantityAsPublished is the quantity as printed where the source prints it only abbreviated ("150K").
	QuantityAsPublished string `json:"quantity_as_published,omitempty"`
	UnitUnstated        bool   `json:"unit_unstated,omitempty"`
	// Period is hour, day, month or once; empty: the source states none.
	Period     string      `json:"period,omitempty"`
	Validity   string      `json:"validity,omitempty"`
	Starts     string      `json:"starts,omitempty"`
	Per        string      `json:"per,omitempty"`   // model_id, account
	Scope      string      `json:"scope,omitempty"` // account, project
	SharedWith string      `json:"shared_with,omitempty"`
	Excludes   []string    `json:"excludes,omitempty"`
	When       []Condition `json:"when,omitempty"`
	// Then is what use beyond it gets: billed (empty: billed) or unavailable.
	Then string `json:"then,omitempty"`
	Note string `json:"note,omitempty"`
}

// Equivalent is a per-unit figure a publisher prints that is not billed (an estimate, a conversion, a legacy
// table).
type Equivalent struct {
	Label string      `json:"label"`
	Price string      `json:"price"`
	Per   Amount      `json:"per"`
	Meter string      `json:"meter,omitempty"`
	Kind  string      `json:"kind"`
	When  []Condition `json:"when,omitempty"`
	// EffectiveFrom and EffectiveUntil (instants) bound when the figure holds, where the publisher dates it.
	EffectiveFrom  string `json:"effective_from,omitempty"`
	EffectiveUntil string `json:"effective_until,omitempty"`
	Note           string `json:"note,omitempty"`
}

// Cap is the most of a meter a period can bill.
type Cap struct {
	Meter    string      `json:"meter"`
	Quantity Amount      `json:"quantity"`
	Period   string      `json:"period"`
	When     []Condition `json:"when,omitempty"`
	Note     string      `json:"note,omitempty"`
}

// StorageBilling is how a storage meter's time is counted.
type StorageBilling struct {
	Meter   string `json:"meter"`
	Period  string `json:"period"`
	Partial string `json:"partial,omitempty"`
	Basis   string `json:"basis,omitempty"`
	Note    string `json:"note,omitempty"`
}

// Tier is the price of one quantity tier of a meter: Price for Per units, beyond Above (nil: from zero).
type Tier struct {
	Above Amount   // as the file writes it; empty: from zero
	Price *big.Rat // nil when Unpriced
	Per   Amount   // as the file writes it
	// Unpriced: the rule that applies states that the source gives no price here (PriceRule.Unpriced, a
	// table's null cell). The meter is unpriced, not free; no other book is read for it in this currency.
	Unpriced bool
	// ListPrice is the publisher's list price printed beside Price (for Per units, before adjustments), as
	// written; empty when none is printed. It is never what is charged.
	ListPrice string
	// When are the conditions of the rule that set this tier (none: the base rule).
	When []Condition
	// Minimum, Increment and MaxBillable are the rule's per-use billing quantities, as written (empty: none);
	// MinimumUnknown: the rule says a minimum exists without publishing it.
	Minimum        Amount
	Increment      Amount
	MaxBillable    Amount
	MinimumUnknown bool
	// Precision is the rule's billed precision with the rounding direction unstated (PriceRule.Precision).
	Precision Amount
	// PerChannel: the rule applies per channel (applies_per channel); MaxBillablePerChannel: its MaxBillable
	// caps each channel's quantity (max_billable_per channel), not the use's (PriceRule).
	PerChannel            bool
	MaxBillablePerChannel bool
}

func (t Tier) String() string {
	if t.Unpriced {
		return "unpriced"
	}
	s := t.Price.FloatString(10)
	for len(s) > 1 && s[len(s)-1] == '0' {
		s = s[:len(s)-1]
	}
	if s[len(s)-1] == '.' {
		s = s[:len(s)-1]
	}
	out := fmt.Sprintf("%s per %v", s, t.Per)
	if t.Above != "" {
		out = fmt.Sprintf("above %v: %s", t.Above, out)
	}
	return out
}

// Quote is the price of a meter in one price book, or, with Plans, that the use draws on a subscription
// plan's quota instead of any price book.
type Quote struct {
	Site     string // empty: the book is for every site
	Currency string
	Tiers    []Tier
	// ConcurrencyBilled: the request names an id billed by purchased concurrency only (OfferID.Billing
	// concurrency, attr model_id): no price book bills its use, so the quote has no currency and no tiers.
	// What the slots cost is the concurrency meter's price.
	ConcurrencyBilled bool
	// Plans, where set, are the keys of the site plans whose quota the request draws on (Site.BilledByPlan):
	// it is billed by no price book, so the quote has no currency and no tiers. A plan's own prices
	// (Plan.Prices) are what it costs, and its credit_rule how use draws on it.
	Plans []string
	// Assumes lists what the evaluation assumed where the catalog cannot decide ("not a cn_public_holidays
	// day": a calendar whose days the source does not list).
	Assumes []string
	// Undecided, where set, says the request meets a condition at a boundary the sources leave open
	// (Condition.Boundary unstated), so the book does not decide the price: Tiers and Allowances are empty,
	// and the meter is neither unpriced nor free but ambiguous.
	Undecided []string
	// Allowances are the free quotas of the book that priced the meter which cover it (its meter or one of
	// its meters, or an allowance whose unit the source leaves unstated) and whose conditions hold.
	Allowances []Allowance
}

// Price is the reference evaluation of the catalog's price semantics (schema model.schema.json,
// $defs.prices): the tiers of a meter for a request with these attributes at a.Time (zero: now), one quote per
// currency the request's site has a book in (attr site; books for every site always apply). No quote for a
// currency: the meter is unpriced there, never free. The model's (or offer's) book for a meter replaces the
// provider file's book of the same site and currency (billingBooks), also where its rule for the request
// states the meter unpriced: the quote's tier is then Unpriced (no price, as the source states none), and
// neither another of the model's books nor the provider's prices the meter instead.
//
// Instants are compared as times; a date or month is in its rule's or book's time_zone, and where the source
// states none the reference evaluation reads it as UTC.
//
// A request naming an id billed by concurrency (attr model_id; OfferID.Billing concurrency, among the ids of
// the request's site listing or of the offer) gets, for every meter but concurrency, one quote with
// ConcurrencyBilled: its use carries no per-use charge.
func (m *Model) Price(meter string, a Attrs) ([]Quote, error) {
	if meter != concurrencyMeter && m.concurrencyBilled(a) {
		return []Quote{{Site: a.Strings["site"], ConcurrencyBilled: true}}, nil
	}
	return price(m.Prices, m.Provider, meter, m.WithParameterDefaults(a))
}

const concurrencyMeter = "concurrency"

// SiteID is an id of a model on one site (a site listing's id), or with Site empty on every site of its
// platform (an offer's id).
type SiteID struct {
	Site string `json:"site,omitempty"`
	ID   string `json:"id"`
}

// ConcurrencyIDs are the model's ids billed by purchased concurrency only (OfferID.Billing concurrency):
// its site listings' ids with their site, and its offer's ids with none.
func (m *Model) ConcurrencyIDs() []SiteID {
	var out []SiteID
	for _, l := range m.Sites {
		for _, x := range l.IDs {
			if x.Billing == IDBillingConcurrency {
				out = append(out, SiteID{Site: l.Site, ID: x.ID})
			}
		}
	}
	if m.Offer != nil {
		for _, x := range m.Offer.IDs {
			if x.Billing == IDBillingConcurrency {
				out = append(out, SiteID{ID: x.ID})
			}
		}
	}
	return out
}

// concurrencyBilled reports whether the id the request names (attr model_id) is billed by concurrency on the
// request's site.
func (m *Model) concurrencyBilled(a Attrs) bool {
	id := a.Strings["model_id"]
	if id == "" {
		return false
	}
	for _, x := range m.ConcurrencyIDs() {
		if x.ID == id && (x.Site == "" || x.Site == a.Strings["site"]) {
			return true
		}
	}
	return false
}

// price evaluates own books, then the provider file's books for the currencies own does not price; a request
// a site bills from its plans' quota gets one quote naming those plans instead.
func price(ownBooks []PriceBook, prov *Provider, meter string, a Attrs) ([]Quote, error) {
	if a.Time.IsZero() {
		a.Time = time.Now()
	}
	if plans, ok := prov.BilledByPlan(a); ok {
		return []Quote{{Site: a.Strings["site"], Plans: plans}}, nil
	}
	own, err := expandBooks(ownBooks)
	if err != nil {
		return nil, err
	}
	var provBooks []PriceBook
	if prov != nil {
		if provBooks, err = expandBooks(prov.Prices); err != nil {
			return nil, err
		}
	}
	var out []Quote
	for p := range billingBooks(own, provBooks, a.Strings["site"], meter) {
		ev := &env{prov: prov}
		unbilled := p.unbilled(a, ev)
		if len(ev.undecided) > 0 {
			out = append(out, Quote{Site: p.Site, Currency: p.Currency, Assumes: ev.assumes, Undecided: ev.undecided})
			continue
		}
		if unbilled {
			out = append(out, Quote{Site: p.Site, Currency: p.Currency, Tiers: []Tier{{Price: new(big.Rat), Per: "1"}},
				Assumes: ev.assumes})
			continue
		}
		tiers, ok, err := p.tiers(meter, a, ev, map[string]bool{})
		if err != nil {
			return nil, err
		}
		if len(ev.undecided) > 0 {
			out = append(out, Quote{Site: p.Site, Currency: p.Currency, Assumes: ev.assumes, Undecided: ev.undecided})
			continue
		}
		if !ok {
			continue
		}
		f, err := p.factor(meter, a, ev)
		if err != nil {
			return nil, err
		}
		if f != nil {
			for i := range tiers {
				if tiers[i].Price != nil {
					tiers[i].Price.Mul(tiers[i].Price, f) // each tier's price is its own (tiers)
				}
			}
		}
		allowances := p.allowances(meter, a, ev)
		if len(ev.undecided) > 0 {
			out = append(out, Quote{Site: p.Site, Currency: p.Currency, Assumes: ev.assumes, Undecided: ev.undecided})
			continue
		}
		out = append(out, Quote{Site: p.Site, Currency: p.Currency, Tiers: tiers, Assumes: ev.assumes,
			Allowances: allowances})
	}
	slices.SortFunc(out, func(x, y Quote) int { return strings.Compare(x.Currency, y.Currency) })
	return out, nil
}

// billingBooks are the books that bill a meter at a site ("": no site), one per currency: of a model's own
// books, then its provider's (both expanded), the first of each currency whose site is none or this one and
// whose rules name the meter. A meter resolves book by book: one currency's quote for one meter may come
// from the model's books and another meter's from the provider's. Price quotes from these books, and the
// catalog's check of cache writes reads them the same way.
func billingBooks(own, prov []PriceBook, site, meter string) iter.Seq[*PriceBook] {
	return func(yield func(*PriceBook) bool) {
		var seen [4]string
		done := seen[:0] // the currencies billed already
		for _, books := range [...][]PriceBook{own, prov} {
			for i := range books {
				p := &books[i]
				if p.Site != "" && p.Site != site || slices.Contains(done, p.Currency) || !p.prices(meter) {
					continue
				}
				done = append(done, p.Currency)
				if !yield(p) {
					return
				}
			}
		}
	}
}

// unbilled reports whether the book bills nothing for the request (an unbilled entry holds).
func (p *PriceBook) unbilled(a Attrs, ev *env) bool {
	for _, u := range p.Unbilled {
		if allHold(u.When, a, ev) {
			return true
		}
	}
	return false
}

// allowances are the book's allowances that cover the meter and whose conditions hold.
func (p *PriceBook) allowances(meter string, a Attrs, ev *env) []Allowance {
	var out []Allowance
	for _, x := range p.Allowances {
		if (x.Meter == meter || contains(x.Meters, meter) || x.UnitUnstated) && allHold(x.When, a, ev) {
			out = append(out, x)
		}
	}
	return out
}

// expandBooks copies books with their tables' rules appended to their own.
func expandBooks(books []PriceBook) ([]PriceBook, error) {
	tables := false
	for i := range books {
		tables = tables || len(books[i].Tables) > 0
	}
	if !tables {
		return books, nil // nothing to expand; books are only read
	}
	out := make([]PriceBook, len(books))
	for i, b := range books {
		rs, err := b.Expanded()
		if err != nil {
			return nil, err
		}
		b.Rules = rs
		out[i] = b
	}
	return out, nil
}

// PriceTable is a price table (schema $defs.priceTable): shared conditions, one column per meter, one row
// per value of the keys. Each cell stands for one rule.
type PriceTable struct {
	When           []Condition   `json:"when,omitempty"`
	Keys           []string      `json:"keys"`
	Columns        []PriceColumn `json:"columns"`
	Rows           []PriceRow    `json:"rows"`
	EffectiveFrom  string        `json:"effective_from,omitempty"`
	EffectiveUntil string        `json:"effective_until,omitempty"`
	TimeZone       string        `json:"time_zone,omitempty"`
	Note           string        `json:"note,omitempty"`
	Source         *Source       `json:"source,omitempty"`
}

// PriceColumn is a table column: one meter, and what its cells share.
type PriceColumn struct {
	Meter       Meters `json:"meter"`
	Per         Amount `json:"per"`
	Above       Amount `json:"above,omitempty"`
	Minimum     Amount `json:"minimum,omitempty"`
	Increment   Amount `json:"increment,omitempty"`
	MaxBillable Amount `json:"max_billable,omitempty"`
	// Precision is the column's cells' (PriceRule).
	Precision   Amount      `json:"precision,omitempty"`
	When        []Condition `json:"when,omitempty"`
	Label       string      `json:"label,omitempty"`
	Promotional bool        `json:"promotional,omitempty"`
	Note        string      `json:"note,omitempty"`
	// AppliesPer and MaxBillablePer are the column's cells' (PriceRule).
	AppliesPer     TariffScope `json:"applies_per,omitempty"`
	MaxBillablePer TariffScope `json:"max_billable_per,omitempty"`
}

// PriceRow is a table row: the conditions of its key values (Keys; a key whose value is null has none) and
// one cell per column.
type PriceRow struct {
	Keys  map[string][]Condition `json:"-"`
	Cells []PriceCell            `json:"cells"`
}

func (r *PriceRow) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*r = PriceRow{Keys: map[string][]Condition{}}
	for k, v := range raw {
		if k == "cells" {
			if err := json.Unmarshal(v, &r.Cells); err != nil {
				return err
			}
			continue
		}
		cs, err := keyConditions(k, v)
		if err != nil {
			return err
		}
		r.Keys[k] = cs
	}
	return nil
}

// PriceCell is a cell as printed: a price, null (Null: unpriced), or an object with more than a price.
type PriceCell struct {
	Null            bool     `json:"-"`
	Price           string   `json:"price,omitempty"`
	Unpriced        bool     `json:"unpriced,omitempty"`
	Factor          string   `json:"factor,omitempty"`
	Of              string   `json:"of,omitempty"`
	OfUnits         string   `json:"of_units,omitempty"`
	Minimum         Amount   `json:"minimum,omitempty"`
	MinimumUnknown  bool     `json:"minimum_unknown,omitempty"`
	MinimumVariesBy []string `json:"minimum_varies_by,omitempty"`
	Increment       Amount   `json:"increment,omitempty"`
	MaxBillable     Amount   `json:"max_billable,omitempty"`
	Promotional     bool     `json:"promotional,omitempty"`
	ListPrice       string   `json:"list_price,omitempty"`
	// Precision, BilledAt and BilledWith are the cell's rule's, Precision over its column's (PriceRule).
	Precision  Amount   `json:"precision,omitempty"`
	BilledAt   string   `json:"billed_at,omitempty"`
	BilledWith []string `json:"billed_with,omitempty"`
	// EffectiveFrom, EffectiveUntil and TimeZone date this cell apart from its table.
	EffectiveFrom  string `json:"effective_from,omitempty"`
	EffectiveUntil string `json:"effective_until,omitempty"`
	TimeZone       string `json:"time_zone,omitempty"`
	Note           string `json:"note,omitempty"`
	// AppliesPer and MaxBillablePer are the cell's rule's, over its column's (PriceRule).
	AppliesPer     TariffScope `json:"applies_per,omitempty"`
	MaxBillablePer TariffScope `json:"max_billable_per,omitempty"`
}

func (c *PriceCell) UnmarshalJSON(b []byte) error {
	*c = PriceCell{}
	switch {
	case string(b) == "null":
		c.Null = true
		return nil
	case len(b) > 0 && b[0] == '"':
		return json.Unmarshal(b, &c.Price)
	}
	type plain PriceCell
	return json.Unmarshal(b, (*plain)(c))
}

// Expanded returns the book's rules with the rules its tables stand for: for row r and column c, the rule for
// c's meter with the table's, c's and r's key conditions, priced at the cell (unpriced where it is null).
func (p PriceBook) Expanded() ([]PriceRule, error) {
	out := append([]PriceRule(nil), p.Rules...)
	for _, t := range p.Tables {
		for _, row := range t.Rows {
			if len(row.Cells) != len(t.Columns) {
				return nil, fmt.Errorf("price table row: %d cells for %d columns", len(row.Cells), len(t.Columns))
			}
			var keys []Condition
			for _, k := range t.Keys {
				cs, ok := row.Keys[k]
				if !ok {
					return nil, fmt.Errorf("price table row has no %s", k)
				}
				keys = append(keys, cs...) // null: no condition, the row for every other value
			}
			for i, col := range t.Columns {
				cell := row.Cells[i]
				r := PriceRule{Meter: col.Meter, Per: col.Per, Above: col.Above, Minimum: col.Minimum, Increment: col.Increment,
					MaxBillable: col.MaxBillable, Precision: col.Precision, AppliesPer: col.AppliesPer, MaxBillablePer: col.MaxBillablePer,
					Promotional: col.Promotional, Note: col.Note,
					EffectiveFrom: t.EffectiveFrom, EffectiveUntil: t.EffectiveUntil, TimeZone: t.TimeZone}
				if cell.Null {
					r.Unpriced, r.Minimum, r.Increment, r.Precision = true, "", "", ""
				} else {
					// the cell's rule fields over the column's
					r.Price, r.Unpriced, r.Factor, r.Of, r.OfUnits = cell.Price, cell.Unpriced, cell.Factor, cell.Of, cell.OfUnits
					r.MinimumUnknown, r.MinimumVariesBy, r.ListPrice = cell.MinimumUnknown, cell.MinimumVariesBy, cell.ListPrice
					r.BilledAt, r.BilledWith = cell.BilledAt, cell.BilledWith
					r.Promotional = r.Promotional || cell.Promotional
					for _, x := range []struct {
						dst *Amount
						src Amount
					}{{&r.Minimum, cell.Minimum}, {&r.Increment, cell.Increment}, {&r.MaxBillable, cell.MaxBillable}, {&r.Precision, cell.Precision}} {
						if x.src != "" {
							*x.dst = x.src
						}
					}
					for _, x := range []struct {
						dst *string
						src string
					}{{&r.EffectiveFrom, cell.EffectiveFrom},
						{&r.EffectiveUntil, cell.EffectiveUntil}, {&r.TimeZone, cell.TimeZone}} {
						if x.src != "" {
							*x.dst = x.src
						}
					}
					if cell.Note != "" {
						r.Note = cell.Note
					}
					if cell.AppliesPer != TariffPerNone {
						r.AppliesPer = cell.AppliesPer
					}
					if cell.MaxBillablePer != TariffPerNone {
						r.MaxBillablePer = cell.MaxBillablePer
					}
				}
				r.When = append(append(append([]Condition(nil), t.When...), col.When...), keys...)
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// keyConditions reads a row's key value: a string is `is`, an array of strings `in`, an object any other op,
// an array of objects conditions that all hold, null none.
func keyConditions(attr string, raw json.RawMessage) ([]Condition, error) {
	var one string
	var many []string
	var objs []Condition
	switch {
	case len(raw) == 0 || string(raw) == "null":
		return nil, nil
	case json.Unmarshal(raw, &one) == nil:
		return []Condition{{Attr: attr, Op: "is", String: one}}, nil
	case json.Unmarshal(raw, &many) == nil:
		if len(many) == 1 {
			return []Condition{{Attr: attr, Op: "is", String: many[0]}}, nil
		}
		return []Condition{{Attr: attr, Op: "in", Strings: many}}, nil
	case json.Unmarshal(raw, &objs) == nil:
		for i := range objs {
			objs[i].Attr = attr
		}
		return objs, nil
	}
	var c Condition
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	c.Attr = attr
	return []Condition{c}, nil
}

func (p *PriceBook) prices(meter string) bool {
	for _, r := range p.Rules {
		for _, x := range r.Meter {
			if x == meter {
				return true
			}
		}
	}
	return false
}

// ParseInstant reads an instant (common.schema.json $defs.instant): an RFC 3339 date-time (seconds optional),
// a date or a month. A date or month is in zone (empty: UTC); as an end it is the first moment after its last
// day, so every end is exclusive.
func ParseInstant(s, zone string, end bool) (time.Time, error) {
	if strings.Contains(s, "T") {
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t, nil
			}
		}
		return time.Time{}, fmt.Errorf("bad instant %q", s)
	}
	loc := time.UTC
	if zone != "" {
		l, err := time.LoadLocation(zone)
		if err != nil {
			return time.Time{}, err
		}
		loc = l
	}
	layout := "2006-01-02"
	if len(s) == len("2006-01") {
		layout = "2006-01"
	}
	t, err := time.ParseInLocation(layout, s, loc)
	if err != nil {
		return time.Time{}, err
	}
	if end {
		if layout == "2006-01" {
			t = t.AddDate(0, 1, 0)
		} else {
			t = t.AddDate(0, 0, 1)
		}
	}
	return t, nil
}

// inEffect reports whether t is in [from, until); an empty bound is open.
func inEffect(from, until, zone string, t time.Time) (bool, error) {
	if from != "" {
		lo, err := ParseInstant(from, zone, false)
		if err != nil {
			return false, err
		}
		if t.Before(lo) {
			return false, nil
		}
	}
	if until != "" {
		hi, err := ParseInstant(until, zone, true)
		if err != nil {
			return false, err
		}
		if !t.Before(hi) {
			return false, nil
		}
	}
	return true, nil
}

// ruleApplies reports whether one of the book's rules applies to a request, whatever its quantity: in
// effect at the request's time (its window in its zone, else the book's) and every condition holding.
// Price picks among the rules that apply (tiers); the cache-write check asks it of each lifetime.
func (p *PriceBook) ruleApplies(r *PriceRule, a Attrs, ev *env) (bool, error) {
	zone := r.TimeZone
	if zone == "" {
		zone = p.TimeZone
	}
	if ok, err := inEffect(r.EffectiveFrom, r.EffectiveUntil, zone, a.Time); err != nil || !ok {
		return false, err
	}
	return allHold(r.When, a, ev), nil
}

// bills reports whether Price quotes the meter from this book (one billingBooks gave for it) for a
// request: the book is in effect and bills the request nothing, or a rule of the meter applies (priced,
// a factor or unpriced), or the request meets a condition at a boundary the sources leave open. Every
// quantity counts: a rule that applies from zero applies above any tier boundary too.
func (p *PriceBook) bills(meter string, a Attrs, ev *env) (bool, error) {
	if ok, err := inEffect(p.EffectiveFrom, p.EffectiveUntil, p.TimeZone, a.Time); err != nil || !ok {
		return false, err
	}
	if p.unbilled(a, ev) {
		return true, nil
	}
	for i := range p.Rules {
		r := &p.Rules[i]
		if !contains(r.Meter, meter) {
			continue
		}
		if ok, err := p.ruleApplies(r, a, ev); err != nil || ok {
			return ok, err
		}
	}
	return len(ev.undecided) > 0, nil
}

// tiers picks, per above tier, the matching rule with the most conditions; a factor rule takes its
// meter's unadjusted price in the same tier.
func (p *PriceBook) tiers(meter string, a Attrs, ev *env, seen map[string]bool) ([]Tier, bool, error) {
	if seen[meter] {
		return nil, false, fmt.Errorf("factor rules of %s loop", meter)
	}
	seen[meter] = true
	defer delete(seen, meter)
	if ok, err := inEffect(p.EffectiveFrom, p.EffectiveUntil, p.TimeZone, a.Time); err != nil || !ok {
		return nil, false, err
	}
	best := map[string]*PriceRule{}
	tied := map[string]*PriceRule{}
	var aboves []string
	for i := range p.Rules {
		r := &p.Rules[i]
		if !contains(r.Meter, meter) {
			continue
		}
		if ok, err := p.ruleApplies(r, a, ev); err != nil {
			return nil, false, err
		} else if !ok {
			continue
		}
		k := string(r.Above)
		cur, ok := best[k]
		if !ok {
			aboves = append(aboves, k)
		}
		switch {
		case !ok || len(r.When) > len(cur.When):
			best[k] = r
			delete(tied, k)
		case len(r.When) == len(cur.When) && !samePrice(r, cur):
			tied[k] = r
		}
	}
	for k, r := range tied {
		return nil, false, fmt.Errorf("%s: two rules with as many conditions apply: %v / %v", meter, best[k].When, r.When)
	}
	if len(best) == 0 {
		return nil, false, nil
	}
	slices.SortStableFunc(aboves, func(x, y string) int { return aboveCmp(best[x].Above, best[y].Above) })
	out := make([]Tier, 0, len(aboves))
	for _, k := range aboves {
		r := best[k]
		t := Tier{Above: r.Above, Per: r.Per, ListPrice: r.ListPrice, When: r.When, Minimum: r.Minimum,
			Increment: r.Increment, MaxBillable: r.MaxBillable, MinimumUnknown: r.MinimumUnknown, Precision: r.Precision,
			PerChannel: r.AppliesPer == TariffPerChannel, MaxBillablePerChannel: r.MaxBillablePer == TariffPerChannel}
		switch {
		case r.Unpriced:
			t.Unpriced = true
		case r.Factor != "" || r.OfUnits != "":
			of, ok, err := p.tiers(r.Of, a, ev, seen)
			if err != nil {
				return nil, false, err
			}
			var base *Tier
			for i := range of {
				if string(of[i].Above) == k {
					base = &of[i]
				}
			}
			if !ok || base == nil || base.Unpriced {
				t.Unpriced = true
				break
			}
			if r.OfUnits != "" {
				u, oku := new(big.Rat).SetString(r.OfUnits)
				per, okper := new(big.Rat).SetString(string(base.Per))
				if !oku || !okper || per.Sign() == 0 {
					return nil, false, fmt.Errorf("%s: of_units %s of %s per %v", meter, r.OfUnits, r.Of, base.Per)
				}
				t.Price, t.Per = new(big.Rat).Quo(new(big.Rat).Mul(base.Price, u), per), Amount("1")
				break
			}
			f, okf := new(big.Rat).SetString(r.Factor)
			if !okf {
				return nil, false, fmt.Errorf("%s: bad factor %s", meter, r.Factor)
			}
			t.Price, t.Per = new(big.Rat).Mul(base.Price, f), base.Per
		default:
			v, okp := parseRat(r.Price)
			if !okp {
				return nil, false, fmt.Errorf("%s: bad price %s", meter, r.Price)
			}
			t.Price = v
		}
		out = append(out, t)
	}
	return out, true, nil
}

func samePrice(a, b *PriceRule) bool {
	return a.Price == b.Price && a.Factor == b.Factor && a.OfUnits == b.OfUnits && a.Of == b.Of && a.Unpriced == b.Unpriced &&
		a.Per == b.Per
}

// aboveCmp orders tier starts: none (from zero) first, then by value; by text where one is not a number.
func aboveCmp(a, b Amount) int {
	switch {
	case a == b:
		return 0
	case a == "":
		return -1
	case b == "":
		return 1
	}
	x, okx := parseRat(string(a))
	y, oky := parseRat(string(b))
	if okx && oky {
		return x.Cmp(y)
	}
	return strings.Compare(string(a), string(b))
}

// factor is what the book multiplies a meter's prices by for the request: every adjustment whose conditions
// hold and which covers the meter, then the unit value and the discount; nil where there is none of these.
func (p *PriceBook) factor(meter string, a Attrs, ev *env) (*big.Rat, error) {
	var f *big.Rat
	times := func(v *big.Rat) {
		if f == nil {
			f = v
		} else {
			f.Mul(f, v)
		}
	}
	for _, adj := range p.Adjustments {
		if len(adj.Meters) > 0 && !contains(adj.Meters, meter) || !allHold(adj.When, a, ev) {
			continue
		}
		if v, ok := parseRat(adj.Factor); ok {
			times(v)
		}
	}
	if p.UnitValue != nil {
		u, ok := parseRat(p.UnitValue.Price)
		if !ok {
			return nil, fmt.Errorf("bad unit value %s", p.UnitValue.Price)
		}
		times(u)
	}
	if p.Discount != "" {
		d, ok := parseRat(p.Discount)
		if !ok {
			return nil, fmt.Errorf("bad discount %s", p.Discount)
		}
		times(d.Sub(big.NewRat(1, 1), d))
	}
	return f, nil
}

// parseRat reads a number as big.Rat.SetString does; a decimal of at most 18 digits (the catalog's prices)
// directly, without SetString's parsing and normalisation.
func parseRat(s string) (*big.Rat, bool) {
	var n, d int64 = 0, 1
	digits, point := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9' && digits < 18:
			digits++
			n = n*10 + int64(c-'0')
			if point {
				d *= 10
			}
		case c == '.' && !point && digits > 0 && i+1 < len(s):
			point = true
		default:
			return new(big.Rat).SetString(s)
		}
	}
	if digits == 0 {
		return new(big.Rat).SetString(s)
	}
	for x, y := n, d; y != 0; {
		x, y = y, x%y
		if y == 0 {
			n, d = n/x, d/x // in lowest terms
		}
	}
	r := new(big.Rat)
	r.Num().SetInt64(n)
	if d != 1 {
		r.Set(r) // sets r's denominator, to which Denom is then a reference
		r.Denom().SetInt64(d)
	}
	return r, true
}

// BilledByPlan reports whether a request (attrs site and endpoint, by key) draws on the quota of the site's
// plans rather than on price books, and the keys of the site plans that list the endpoint (every plan of the
// site where none lists endpoints). The request's key kind (attr key_kind) decides where the site states
// one: the most specific billing entry of that kind that applies (it names the endpoint, then the most
// conditions). Without a key kind, an endpoint that bills every request from plans ("bills": "plan") does.
func (p *Provider) BilledByPlan(a Attrs) ([]string, bool) {
	if p == nil {
		return nil, false
	}
	s, ok := p.Site(a.Strings["site"])
	if !ok {
		return nil, false
	}
	endpoint, ev := a.Strings["endpoint"], &env{prov: p}
	bills := ""
	if kk := a.Strings["key_kind"]; kk != "" {
		for _, k := range s.KeyKinds {
			if k.Key != kk {
				continue
			}
			best := -1
			for _, b := range k.Billing {
				score := len(b.When)
				if len(b.Endpoints) > 0 {
					if !contains(b.Endpoints, endpoint) {
						continue
					}
					score += 1000
				}
				if score > best && allHold(b.When, a, ev) {
					best, bills = score, b.Bills
				}
			}
		}
	}
	if bills == "" {
		for _, e := range s.Endpoints {
			if e.Key != "" && e.Key == endpoint {
				bills = e.Bills
			}
		}
	}
	if bills != "plan" {
		return nil, false
	}
	var listing, all []string
	for _, pl := range s.Plans {
		all = append(all, pl.Key)
		if contains(pl.Endpoints, endpoint) {
			listing = append(listing, pl.Key)
		}
	}
	if len(listing) > 0 {
		return listing, true
	}
	return all, true
}
