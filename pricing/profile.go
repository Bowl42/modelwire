package pricing

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"sync"

	"github.com/Bowl42/modelwire/catalog"
)

// Profile is how a quantity the source does not price under its own meter is billed: the fallback
// semantics, stated as data. A publisher's tariff prices its own meters; what a quantity of a meter it does
// not price is billed as is no fact of the tariff but a reading of it, the library's (DefaultProfile) or a
// billing contract's. A Profile states one; WithProfile applies it.
//
// A quantity is billed, in this order: under its own meter where the source prices it; else, with
// Containment, under a registry meter whose definition includes it; else, with Alternates, not at all where
// another measure of the same media in the call is billed; else under the first meter of Borrow[meter] the
// source prices; else it is Missing.
type Profile struct {
	// Containment bills a meter the source does not price under a meter the registry defines to include
	// it, where the source prices none of the kinds that meter's definition sets apart (Part.Via
	// ViaRegistry): image_in under image_tokens, then text_in ("where a publisher prices all input alike,
	// every input token"); audio, video and document input under text_in; audio cache reads under
	// cache_audio, then cache_read, image and video cache reads under cache_read; cache_write_<L> under
	// cache_write; reasoning_out and image, audio and video output under text_out.
	Containment bool `json:"containment,omitempty"`
	// Alternates leaves unbilled a quantity whose meter the source does not price where another measure of
	// the same media in the call is priced (images_out beside image_out tokens; video_tokens beside
	// video_out_seconds): Assessment.Alternates.
	Alternates bool `json:"alternates,omitempty"`
	// Borrow prices a meter the source does not price (and Containment does not place) at the price of the
	// first meter of its list the source prices, recorded as ViaBorrowed. Only the meters listed borrow, and
	// one level only: a borrowed meter's own list is not followed.
	Borrow map[string][]string `json:"borrow,omitempty"`
	// SplitAsMeter prices a quantity with Split as its Meter alone. Without it the quantity is billed only
	// where its Meter and every Split meter are billed under the same meter (a book that prices them all
	// alike), and is otherwise Borrowed or Missing (ReasonUnknownSplit, ReasonUnknownLifetime).
	SplitAsMeter bool `json:"split_as_meter,omitempty"`
	// CharacterRule is how a request's characters are counted (EstimateRequest) where the catalog states
	// no rule (speech.billed_characters): the caller's reading, in the catalog's own fields. Nil: none, and
	// a request whose model states none is Missing (ReasonNoRule).
	CharacterRule *catalog.BilledCharacters `json:"character_rule,omitempty"`
	// DurationFromResponse bills a duration meter the call did not report from the length the response
	// states (Settle with WithResponse): a measured quantity, From FromResponseLength. A single length is
	// no channel split, so a rule that applies per channel leaves it Missing (ReasonPerChannelUnknown).
	DurationFromResponse bool `json:"duration_from_response,omitempty"`
}

// DefaultProfile is the library's default reading: Containment and Alternates, no borrowing, and a Split
// quantity priced only where its meters are priced alike. It is a default, not protocol truth: a billing
// contract that borrows other prices states its own Profile.
func DefaultProfile() Profile { return Profile{Containment: true, Alternates: true} }

// WithProfile assesses under p instead of DefaultProfile. p is copied: changing it afterwards does not
// change the option.
func WithProfile(p Profile) Option {
	pp := prepareProfile(p)
	return optionFunc(func(o *options) { o.profile = pp })
}

// preparedProfile is a profile with its formula identity computed once.
type preparedProfile struct {
	Profile
	formula string
}

func prepareProfile(p Profile) *preparedProfile {
	c := p
	if p.Borrow != nil {
		c.Borrow = make(map[string][]string, len(p.Borrow))
		for k, v := range p.Borrow {
			c.Borrow[k] = slices.Clone(v)
		}
	}
	if p.CharacterRule != nil {
		r := *p.CharacterRule
		r.Weights = slices.Clone(r.Weights)
		c.CharacterRule = &r
	}
	return &preparedProfile{Profile: c, formula: c.Formula()}
}

var defaultProfile = sync.OnceValue(func() *preparedProfile { return prepareProfile(DefaultProfile()) })

// Formula is the formula identity of assessments under p (Assessment.Formula): "f-" and 12 hex digits of
// a SHA-256 over the library's canonical cases (formula.json: inputs and the results this implementation
// is tested to give for them) and p. A change of semantics changes a canonical case's result and so the
// identity; so does a different profile. Refactoring that keeps every result keeps it.
func (p Profile) Formula() string {
	h := sha256.New()
	h.Write(canonicalDigest())
	b, err := json.Marshal(p) // map keys sorted
	if err != nil {
		panic(err)
	}
	h.Write(b)
	return "f-" + hex.EncodeToString(h.Sum(nil))[:12]
}

// formulaCases are the canonical cases, in the conformance vectors' form (testdata/vectors.json); the
// package's tests check that Assess gives every result they state.
//
//go:embed formula.json
var formulaCases []byte

// canonicalDigest hashes the canonical cases, names and descriptions aside, each in a canonical encoding
// (object keys sorted, numbers as written).
var canonicalDigest = sync.OnceValue(func() []byte {
	var f struct {
		Vectors []map[string]json.RawMessage `json:"vectors"`
	}
	if err := json.Unmarshal(formulaCases, &f); err != nil || len(f.Vectors) == 0 {
		panic("pricing: formula.json: " + errText(err))
	}
	h := sha256.New()
	for _, v := range f.Vectors {
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if k == "name" {
				continue
			}
			d := json.NewDecoder(bytes.NewReader(v[k]))
			d.UseNumber()
			var x any
			if err := d.Decode(&x); err != nil {
				panic("pricing: formula.json: " + err.Error())
			}
			b, err := json.Marshal(x)
			if err != nil {
				panic("pricing: formula.json: " + err.Error())
			}
			h.Write([]byte(k))
			h.Write([]byte{0x1f})
			h.Write(b)
			h.Write([]byte{0x1e})
		}
		h.Write([]byte{0x1d})
	}
	return h.Sum(nil)
})

func errText(err error) string {
	if err == nil {
		return "no vectors"
	}
	return err.Error()
}
