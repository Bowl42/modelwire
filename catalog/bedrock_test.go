package catalog

import (
	"fmt"
	"math/big"
	"testing"
)

// bedrockView returns the Amazon Bedrock offer view of a catalog model whose first id is id.
func bedrockView(t *testing.T, c *Catalog, model, id string) *Model {
	t.Helper()
	m, ok := c.Model(model)
	if !ok {
		t.Fatalf("%s missing", model)
	}
	for _, o := range c.Offers(m) {
		if o.Provider.Key == "amazon" && o.IDs[0].ID == id {
			v, err := o.Model()
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
	}
	t.Fatalf("no Bedrock offer %s of %s", id, model)
	return nil
}

// Reserved tier prices are per hour per 1K TPM of reserved capacity, by commitment term and inference geo,
// copied from the pricing page's Reserved Tier Pricing tables.
func TestBedrockReservedPrices(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	if u := Vocabulary().Meters["reserved_input_tpm"].Unit; u != "tpm_hour" {
		t.Fatalf("reserved_input_tpm unit %q", u)
	}
	v := bedrockView(t, c, "claude-haiku-4-5-20251001", "anthropic.claude-haiku-4-5")
	for _, tc := range []struct {
		meter, geo, term, want string
	}{
		{"reserved_input_tpm", "global", "P1M", "0.06"},
		{"reserved_output_tpm", "global", "P3M", "0.27"},
		{"reserved_input_tpm", "us", "P3M", "0.0594"},
		{"reserved_output_tpm", "eu", "P1M", "0.33"},
	} {
		a := Attrs{Strings: map[string]string{"region": "us-east-1", "inference_geo": tc.geo, "mode": "reserved", "commitment": tc.term}}
		q, err := v.Price(tc.meter, a)
		if err != nil {
			t.Fatal(err)
		}
		if len(q) != 1 || len(q[0].Tiers) != 1 || q[0].Tiers[0].Price == nil {
			t.Fatalf("%s %s %s: %+v", tc.meter, tc.geo, tc.term, q)
		}
		want, _ := new(big.Rat).SetString(tc.want)
		if got := q[0].Tiers[0].Price; got.Cmp(want) != 0 || fmt.Sprint(q[0].Tiers[0].Per) != "1000" {
			t.Errorf("%s %s %s: %s per %v, want %s per 1000", tc.meter, tc.geo, tc.term, got.FloatString(4), q[0].Tiers[0].Per, tc.want)
		}
	}
	// no commitment named: the reserved meters are unpriced, never free
	q, err := v.Price("reserved_input_tpm", Attrs{Strings: map[string]string{"region": "us-east-1", "inference_geo": "global", "mode": "reserved"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(q) != 0 {
		t.Errorf("reserved_input_tpm without commitment: %+v", q)
	}
}

// InvokeModel with Chat Completions bodies is a dialect of gpt-oss on bedrock-runtime, not of models whose
// InvokeModel body Amazon does not document.
func TestBedrockOpenAIInvoke(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	const d = "bedrock.openai_chat_completions"
	if Vocabulary().Dialects[d].Description == "" {
		t.Fatalf("%s is not a registry dialect", d)
	}
	if v := bedrockView(t, c, "gpt-oss-120b", "openai.gpt-oss-120b-1:0"); !v.Serves(d) {
		t.Errorf("gpt-oss-120b on Bedrock does not serve %s", d)
	}
	if v := bedrockView(t, c, "gpt-oss-safeguard-20b", "openai.gpt-oss-safeguard-20b"); v.Serves(d) {
		t.Errorf("gpt-oss-safeguard-20b serves %s, whose body Amazon documents for gpt-oss only", d)
	}
}

// Bedrock retires Claude 3 Haiku Region by Region: the offer's site listings replace its lifecycle there.
func TestBedrockRegionalLifecycle(t *testing.T) {
	c, err := tree()
	if err != nil {
		t.Fatal(err)
	}
	v := bedrockView(t, c, "claude-3-haiku-20240307", "anthropic.claude-3-haiku-20240307-v1:0")
	if l, d := v.LifecycleIn(Location{Site: "bedrock", Region: "us-east-1"}); l != "retired" || d == nil || d.RetiresAt != "2026-09-10" {
		t.Errorf("us-east-1: %s %+v", l, d)
	}
	if l, d := v.LifecycleIn(Location{Site: "bedrock", Region: "ca-central-1"}); l != "deprecated" || d == nil || d.RetiresAt != "2026-11-27" || d.ExtendedAccessAt != "2026-10-15" {
		t.Errorf("ca-central-1: %s %+v", l, d)
	}
	// the publisher's own file says nothing of Bedrock's schedule
	m, _ := c.Model("claude-3-haiku-20240307")
	if m.Lifecycle != "retired" || len(m.Sites) != 0 || m.Sites == nil {
		t.Errorf("model file: %s %v", m.Lifecycle, m.Sites)
	}
}
