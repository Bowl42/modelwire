package pricing

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// Basis is what a quantity is with respect to the tariff: measured (before it) or billable (after it).
// A rule's per-use transformations (minimum, increment, applies_per, max_billable) apply only to measured
// quantities, so that a tariff is never applied twice (to a figure the publisher already billed) and never
// left out (from a count of what was used). The zero value is BasisUnknown on purpose: a quantity made
// without saying what it is has an unknown basis, and a rule with a transformation does not price it
// (ReasonBasisUnknown). In JSON a Basis is its name.
type Basis uint8

const (
	// BasisUnknown: the source of the figure does not say whether a tariff was applied to it.
	BasisUnknown Basis = iota
	// BasisMeasured: a count of what was used, before minimum, increment, per-channel application and
	// max_billable (the audio's length; a request's characters).
	BasisMeasured
	// BasisBillable: the publisher's billed figure, its tariff already applied (a usage documented as the
	// billing basis). Billed as it is.
	BasisBillable
	// BasisMixed is the basis of a Quantity whose Parts have different bases; each part's own decides for
	// it. Never the basis of a part, nor of a Quantity without Parts.
	BasisMixed
)

var basisNames = [...]string{"unknown", "measured", "billable", "mixed"}

func (b Basis) String() string {
	if int(b) < len(basisNames) {
		return basisNames[b]
	}
	return fmt.Sprintf("Basis(%d)", b)
}

// MarshalText writes the basis's name.
func (b Basis) MarshalText() ([]byte, error) {
	if int(b) >= len(basisNames) {
		return nil, fmt.Errorf("pricing: unknown basis %d", b)
	}
	return []byte(basisNames[b]), nil
}

// UnmarshalText reads a basis's name.
func (b *Basis) UnmarshalText(t []byte) error {
	for i, n := range basisNames {
		if n == string(t) {
			*b = Basis(i)
			return nil
		}
	}
	return fmt.Errorf("pricing: unknown basis %q", t)
}

// Provenance is where a quantity came from: the call's reported usage, the request (an estimate), or the
// response's stated length. It does not change what a quantity is billed at (Basis does); it says what
// the bill rests on. In JSON a Provenance is its name; the zero value, FromUnstated, is omitted.
//
// (The design called this Via; Part.Via already names how a quantity came under an item's meter, so the
// provenance has a name of its own.)
type Provenance uint8

const (
	// FromUnstated: the quantity's maker did not say (a quantity a caller writes by hand).
	FromUnstated Provenance = iota
	// FromReport: the call's reported usage (Quantities).
	FromReport
	// FromRequest: counted from the request by the catalog's or the profile's counting rule
	// (EstimateRequest), for a meter the call did not report.
	FromRequest
	// FromResponseLength: the length the response states (TranscriptionResponse.Seconds,
	// SpeechResponse.Seconds), taken by a profile with DurationFromResponse (Settle, WithResponse).
	FromResponseLength
	// FromMixed is the provenance of a Quantity whose Parts come from different places; each part states
	// its own. Never the provenance of a part, nor of a Quantity without Parts.
	FromMixed
)

var provenanceNames = [...]string{"", "report", "request", "response_length", "mixed"}

func (p Provenance) String() string {
	if int(p) < len(provenanceNames) {
		if p == FromUnstated {
			return "unstated"
		}
		return provenanceNames[p]
	}
	return fmt.Sprintf("Provenance(%d)", p)
}

// MarshalText writes the provenance's name ("" for FromUnstated).
func (p Provenance) MarshalText() ([]byte, error) {
	if int(p) >= len(provenanceNames) {
		return nil, fmt.Errorf("pricing: unknown provenance %d", p)
	}
	return []byte(provenanceNames[p]), nil
}

// UnmarshalText reads a provenance's name.
func (p *Provenance) UnmarshalText(t []byte) error {
	for i, n := range provenanceNames {
		if n == string(t) {
			*p = Provenance(i)
			return nil
		}
	}
	return fmt.Errorf("pricing: unknown provenance %q", t)
}

// QuantityPart is one tariff group of a Quantity: the quantity of one call (Call) of a merged answer, or of
// one channel (Channel) of a call, with its own basis and provenance.
type QuantityPart struct {
	// Call is the index of the call within a merged answer (Combine: the position of its list); 0 for the
	// one call of an unmerged answer. Each call is its own use: minimum, increment and tiers apply per call.
	Call int `json:"call"`
	// Channel is the audio channel the part counts (nil: the call's quantity, not split by channel). A rule
	// that applies per channel bills each channel's part separately.
	Channel  *int     `json:"channel,omitempty"`
	Quantity *big.Rat `json:"quantity"`
	// Basis decides for this part: BasisMeasured, BasisBillable or BasisUnknown, never BasisMixed.
	Basis Basis `json:"basis,omitempty"`
	// From is where this part came from; never FromMixed.
	From Provenance `json:"from,omitempty"`
}

// ErrSummedUsage is returned for a usage that adds up several calls (neutral.Sum; Calls > 1): each call is
// its own use, with its own minimum, increment and tiers, and a measured call and an already billable one
// never share a tariff decision. Price the calls (CallQuantities; or Settle each, then Combine).
var ErrSummedUsage = errors.New("pricing: usage is a sum of several calls: price each call's usage (CallQuantities, Combine)")

// ErrUnreadUsage is wrapped by the error returned for a usage with counts the upstream stated that could
// not be read (neutral.Usage.Unread): its quantities are not the call's, and pricing them as they are
// would price the call wrong (a remainder such as text_in would take what could not be read). Settle
// prices it: every meter that depends on such a count comes from the estimate, or is Missing
// (ReasonUnreadCount) with none (Settle(nil, ...)); assess the rest as partial
// (WithUsageStatus(neutral.UsagePartial)). The error also wraps the usage's *neutral.UnreadCountsError,
// naming them.
var ErrUnreadUsage = errors.New("pricing: usage has counts that could not be read")

// Combine merges the quantity lists of several calls (one list per call, as Quantities, Settle or
// EstimateRequest give them) into one list for Assess: one Quantity per meter, in order of first
// appearance, whose Parts are the calls' quantities of the meter, each with Call set to the index of its
// list and its own Basis and From. A call's quantity that is split by channel (Parts with Channel) keeps
// its channel parts as separate parts. The merged Quantity is the parts' exact sum, its Basis their common
// basis or BasisMixed, its From their common provenance or FromMixed, and its Split the union of the
// calls' Splits.
//
// A list that names a meter twice, a part of a call's list whose Call is not 0, or a quantity that is
// inconsistent (see Quantity) is an error. The lists are not modified; the result's parts share their
// quantities' rationals, which are not to be written to.
func Combine(calls ...[]Quantity) ([]Quantity, error) {
	var out []Quantity
	index := map[string]int{}
	for c, qs := range calls {
		for i := range qs {
			q := &qs[i]
			if err := checkQuantity(q); err != nil {
				return nil, err
			}
			for _, p := range qs[:i] {
				if p.Meter == q.Meter {
					return nil, fmt.Errorf("pricing: call %d: meter %s twice", c, q.Meter)
				}
			}
			k, ok := index[q.Meter]
			if !ok {
				k = len(out)
				index[q.Meter] = k
				out = append(out, Quantity{Meter: q.Meter, Quantity: new(big.Rat)})
			}
			m := &out[k]
			for _, s := range q.Split {
				if !contains(m.Split, s) {
					m.Split = append(m.Split, s)
				}
			}
			if len(q.Parts) == 0 {
				m.Parts = append(m.Parts, QuantityPart{Call: c, Quantity: q.Quantity, Basis: q.Basis, From: q.From})
			}
			for _, p := range q.Parts {
				if p.Call != 0 {
					return nil, fmt.Errorf("pricing: call %d: %s has a part of call %d", c, q.Meter, p.Call)
				}
				p.Call = c
				m.Parts = append(m.Parts, p)
			}
			m.Quantity.Add(m.Quantity, q.Quantity)
		}
	}
	for i := range out {
		q := &out[i]
		q.Basis, q.From = q.Parts[0].Basis, q.Parts[0].From
		for _, p := range q.Parts[1:] {
			if p.Basis != q.Basis {
				q.Basis = BasisMixed
			}
			if p.From != q.From {
				q.From = FromMixed
			}
		}
	}
	return out, nil
}

// CallQuantities is the quantities of the calls of a merged answer (neutral.EmbeddingResponse.Parts, in
// plan order): Quantities of each call's usage, then Combine. A call whose usage is nil reported none: its
// quantities are unknown, and CallQuantities returns an error; settle that call (Settle) and Combine the
// lists instead.
func CallQuantities(calls []*neutral.Usage, m *catalog.Model) ([]Quantity, error) {
	lists := make([][]Quantity, len(calls))
	for i, u := range calls {
		if u == nil {
			return nil, fmt.Errorf("pricing: call %d reported no usage: settle it (Settle) and Combine the calls' quantities", i)
		}
		qs, err := Quantities(*u, m)
		if err != nil {
			return nil, fmt.Errorf("pricing: call %d: %w", i, err)
		}
		lists[i] = qs
	}
	return Combine(lists...)
}

// checkQuantity reports a malformed quantity: missing or negative, or Parts that are not consistent with
// it (a part missing or negative, of a negative call or channel, of basis BasisMixed or provenance
// FromMixed; parts whose sum is not Quantity; Basis or From that is not the parts' common one, or Mixed
// where they differ). It allocates nothing for quantities that fit in 63 bits.
func checkQuantity(q *Quantity) error {
	if q.Quantity == nil || q.Quantity.Sign() < 0 {
		return fmt.Errorf("pricing: quantity of %s is missing or negative", q.Meter)
	}
	if len(q.Parts) == 0 {
		if q.Basis == BasisMixed || q.From == FromMixed {
			return fmt.Errorf("pricing: %s is mixed but has no parts", q.Meter)
		}
		if q.Basis > BasisMixed || q.From > FromMixed {
			return fmt.Errorf("pricing: %s has an unknown basis or provenance", q.Meter)
		}
		return nil
	}
	sum := zero
	basis, from := q.Parts[0].Basis, q.Parts[0].From
	for _, p := range q.Parts {
		if p.Quantity == nil || p.Quantity.Sign() < 0 {
			return fmt.Errorf("pricing: a part of %s is missing or negative", q.Meter)
		}
		if p.Call < 0 || p.Channel != nil && *p.Channel < 0 {
			return fmt.Errorf("pricing: a part of %s has a negative call or channel", q.Meter)
		}
		if p.Basis >= BasisMixed || p.From >= FromMixed {
			return fmt.Errorf("pricing: a part of %s has basis %v, provenance %v", q.Meter, p.Basis, p.From)
		}
		if p.Basis != basis {
			basis = BasisMixed
		}
		if p.From != from {
			from = FromMixed
		}
		sum = sum.add(exactOf(p.Quantity))
	}
	if sum.cmp(exactOf(q.Quantity)) != 0 {
		return fmt.Errorf("pricing: %s is %s, its parts sum to %s", q.Meter, Format(q.Quantity), Format(sum.rat()))
	}
	if q.Basis != basis {
		return fmt.Errorf("pricing: %s has basis %v, its parts %v", q.Meter, q.Basis, basis)
	}
	if q.From != from {
		return fmt.Errorf("pricing: %s has provenance %v, its parts %v", q.Meter, q.From, from)
	}
	return nil
}
