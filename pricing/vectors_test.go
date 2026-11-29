package pricing

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

// The conformance vectors are the contract a second implementation is checked against; this test runs them
// against Assess. testdata/vectors.json are the library's semantics under DefaultProfile and the profiles its
// vectors state; testdata/borrowing.json a billing contract's profile, stated in the file; formula.json the
// canonical cases the formula identity is computed from (Profile.Formula).
var vectorFiles = []string{"testdata/vectors.json", "testdata/borrowing.json", "formula.json"}

type vectorFile struct {
	Description string `json:"description"`
	// Profile applies to every vector of the file that states none (none: DefaultProfile).
	Profile *Profile `json:"profile"`
	Vectors []vector `json:"vectors"`
}

type vector struct {
	Name     string              `json:"name"`
	Books    []catalog.PriceBook `json:"books"`
	Provider *catalog.Provider   `json:"provider"`
	// Quantities are in Quantity's own JSON form (meter, quantity, split, basis, from, parts with call,
	// channel, quantity, basis, from).
	Quantities []Quantity `json:"quantities"`
	Attrs      struct {
		Strings map[string]string          `json:"strings"`
		Sets    map[string][]string        `json:"sets"`
		Numbers map[string]neutral.Decimal `json:"numbers"`
		Time    string                     `json:"time"`
	} `json:"attrs"`
	Options struct {
		Profile    *Profile          `json:"profile"`
		Currency   string            `json:"currency"`
		Allowances map[string]string `json:"allowances"`
	} `json:"options"`
	Want  *vectorAssessment `json:"want"`
	Error string            `json:"error"`
}

type vectorAssessment struct {
	Currency string `json:"currency,omitempty"`
	Total    string `json:"total"`
	Items    []struct {
		Meter     string       `json:"meter"`
		Quantity  string       `json:"quantity"`
		Billed    string       `json:"billed"`
		Allowance string       `json:"allowance,omitempty"`
		Amount    string       `json:"amount"`
		Parts     []vectorPart `json:"parts"`
		Tiers     []struct {
			Call     int    `json:"call,omitempty"`
			Above    string `json:"above"`
			Quantity string `json:"quantity"`
			Price    string `json:"price"`
			Per      string `json:"per"`
			Amount   string `json:"amount"`
		} `json:"tiers,omitempty"`
	} `json:"items,omitempty"`
	Missing []struct {
		Meter      string       `json:"meter"`
		Quantity   string       `json:"quantity"`
		Reason     string       `json:"reason"`
		Parts      []vectorPart `json:"parts,omitempty"`
		Plans      []string     `json:"plans,omitempty"`
		Meters     []string     `json:"meters,omitempty"`
		Currencies []string     `json:"currencies,omitempty"`
	} `json:"missing,omitempty"`
	Alternates []struct {
		Meter    string `json:"meter"`
		Quantity string `json:"quantity"`
		BilledAs string `json:"billed_as"`
	} `json:"alternates,omitempty"`
}

type vectorPart struct {
	Meter    string `json:"meter"`
	Quantity string `json:"quantity"`
	Via      string `json:"via,omitempty"`
	Call     int    `json:"call,omitempty"`
	Channel  *int   `json:"channel,omitempty"`
	Basis    string `json:"basis,omitempty"`
	From     string `json:"from,omitempty"`
	Skipped  bool   `json:"tariff_skipped,omitempty"`
}

// render writes an assessment in the vectors' form, through JSON so both sides compare alike.
func render(a *Assessment) (*vectorAssessment, error) {
	parts := func(ps []Part) []map[string]any {
		var out []map[string]any
		for _, p := range ps {
			m := map[string]any{"meter": p.Meter, "quantity": Format(p.Quantity)}
			if p.Via != "" {
				m["via"] = p.Via
			}
			if p.Call != 0 {
				m["call"] = p.Call
			}
			if p.Channel != nil {
				m["channel"] = *p.Channel
			}
			if p.Basis != BasisUnknown {
				m["basis"] = p.Basis.String()
			}
			if p.From != FromUnstated {
				m["from"] = p.From.String()
			}
			if p.TariffSkipped {
				m["tariff_skipped"] = true
			}
			out = append(out, m)
		}
		return out
	}
	doc := map[string]any{"currency": a.Currency, "total": Format(a.Total)}
	var items, missing, alts []map[string]any
	for _, it := range a.Items {
		m := map[string]any{"meter": it.Meter, "quantity": Format(it.Quantity), "billed": Format(it.Billed),
			"amount": Format(it.Amount), "parts": parts(it.Parts)}
		if it.Allowance != nil {
			m["allowance"] = Format(it.Allowance)
		}
		var ts []map[string]any
		for _, l := range it.Tiers {
			x := map[string]any{"above": Format(l.Above), "quantity": Format(l.Quantity),
				"price": Format(l.Price), "per": Format(l.Per), "amount": Format(l.Amount)}
			if l.Call != 0 {
				x["call"] = l.Call
			}
			ts = append(ts, x)
		}
		if ts != nil {
			m["tiers"] = ts
		}
		items = append(items, m)
	}
	for _, x := range a.Missing {
		m := map[string]any{"meter": x.Meter, "quantity": Format(x.Quantity), "reason": string(x.Reason)}
		if x.Parts != nil {
			m["parts"] = parts(x.Parts)
		}
		for k, v := range map[string][]string{"plans": x.Plans, "meters": x.Meters, "currencies": x.Currencies} {
			if v != nil {
				m[k] = v
			}
		}
		missing = append(missing, m)
	}
	for _, x := range a.Alternates {
		alts = append(alts, map[string]any{"meter": x.Meter, "quantity": Format(x.Quantity), "billed_as": x.BilledAs})
	}
	for k, v := range map[string][]map[string]any{"items": items, "missing": missing, "alternates": alts} {
		if v != nil {
			doc[k] = v
		}
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	out := &vectorAssessment{}
	return out, json.Unmarshal(b, out)
}

func TestVectors(t *testing.T) {
	for _, file := range vectorFiles {
		t.Run(file, func(t *testing.T) { runVectors(t, file) })
	}
}

func runVectors(t *testing.T, file string) {
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var f vectorFile
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		t.Fatal(err)
	}
	if len(f.Vectors) == 0 {
		t.Fatal("no vectors")
	}
	names := map[string]bool{}
	for _, v := range f.Vectors {
		if names[v.Name] {
			t.Fatalf("vector %q twice", v.Name)
		}
		names[v.Name] = true
		t.Run(v.Name, func(t *testing.T) {
			src := ProviderBooks(v.Provider, v.Books...)
			if v.Provider == nil {
				src = Books(v.Books...)
			}
			qs := v.Quantities
			a := catalog.Attrs{Strings: v.Attrs.Strings, Sets: v.Attrs.Sets, Numbers: map[string]*big.Rat{},
				Time: time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)}
			for k, n := range v.Attrs.Numbers {
				a.Numbers[k] = n.Rat()
			}
			if v.Attrs.Time != "" {
				if a.Time, err = time.Parse(time.RFC3339, v.Attrs.Time); err != nil {
					t.Fatal(err)
				}
			}
			var opts []Option
			if p := cmp.Or(v.Options.Profile, f.Profile); p != nil {
				opts = append(opts, WithProfile(*p))
			}
			if v.Options.Currency != "" {
				opts = append(opts, WithCurrency(v.Options.Currency))
			}
			if v.Options.Allowances != nil {
				opts = append(opts, WithAllowances(func(al catalog.Allowance) (*big.Rat, bool) {
					key := al.Meter
					if key == "" {
						key = strings.Join(al.Meters, "+")
					}
					s, ok := v.Options.Allowances[key]
					if !ok {
						return nil, false
					}
					r, ok := new(big.Rat).SetString(s)
					return r, ok
				}))
			}
			got, err := Assess(src, qs, a, opts...)
			if v.Error != "" {
				if v.Error == "currency_mismatch" && errors.Is(err, ErrCurrencyMismatch) {
					return
				}
				t.Fatalf("got %v, want error %s", err, v.Error)
			}
			if err != nil {
				t.Fatal(err)
			}
			r, err := render(got)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r, v.Want) {
				gj, _ := json.Marshal(r)
				wj, _ := json.Marshal(v.Want)
				t.Errorf("\n got %s\nwant %s", gj, wj)
			}
		})
	}
}
