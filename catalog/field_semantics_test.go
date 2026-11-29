package catalog

import (
	"math/big"
	"testing"
	"time"
)

// The semantics of unbilled outcomes, capped pixel token
// rules, conditional image limits, request field defaults, endpoint auth and passed-through thinking words.
func TestFieldSemantics(t *testing.T) {
	m, err := parseModel([]byte(`{
  "id": "m", "family": "f", "display_name": "M",
  "image": {
    "input_formats": ["png", "jpeg", "webp"], "input_pixels": {"min": "196", "max": "36000000"},
    "input_tokens_rule": {"pixels_per_token": 784, "max": 1312, "rounding": "floor"},
    "when": [{"when": [{"attr": "parameters.layer_decomposition", "op": "is", "string": "true"}],
              "input_formats": ["png", "jpeg"], "input_pixels": {"min": "262144", "max": "36000000"}}]},
  "request_field_defaults": [
    {"field": "top_p", "value": "1"},
    {"field": "top_p", "value": "0.95", "when": [{"attr": "request", "op": "has", "string": "function_tools"}]}],
  "thinking": {"levels": [{"name": "low"}], "unlisted": {"gets": "passed_through", "source": {"ref": "example"}}},
  "prices": [{"currency": "USD",
    "rules": [{"meter": "video_tokens", "price": "7", "per": 1000000}],
    "unbilled": [{"when": [{"attr": "outcome", "op": "is_not", "string": "succeeded"}]}]}]
}`))
	if err != nil {
		t.Fatal(err)
	}
	a := func(kv ...string) Attrs {
		x := Attrs{Strings: map[string]string{}, Sets: map[string][]string{}, Numbers: map[string]*big.Rat{},
			Time: time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)}
		for i := 0; i < len(kv); i += 2 {
			x.Strings[kv[i]] = kv[i+1]
		}
		return x
	}
	for _, v := range []struct {
		name string
		a    Attrs
		want string
	}{{"billed", a(), "7 per 1000000"}, {"succeeded", a("outcome", "succeeded"), "7 per 1000000"},
		{"failed: unbilled", a("outcome", "failed"), "0 per 1"}} {
		q, err := m.Price("video_tokens", v.a)
		if err != nil || len(q) != 1 || len(q[0].Tiers) != 1 || q[0].Tiers[0].String() != v.want {
			t.Errorf("%s: %+v %v, want %s", v.name, q, err, v.want)
		}
	}

	// min(w*h/784, 1312) per image: 512x512 is 334 tokens, 2048x2048 is capped at 1312
	if n, ok := m.Image.InputTokensRule.Tokens([][3]int{{512, 512, 1}, {2048, 2048, 1}}); !ok || n != 334+1312 {
		t.Errorf("capped tokens %d %v", n, ok)
	}

	if im := m.Image.Under(a("parameters.layer_decomposition", "true")); len(im.InputFormats) != 2 || im.InputPixels.Min != "262144" {
		t.Errorf("layer decomposition limits not applied: %+v", im)
	}
	if im := m.Image.Under(a()); len(im.InputFormats) != 3 || im.InputPixels.Min != "196" {
		t.Errorf("default limits changed: %+v", im)
	}

	tools := a()
	tools.Sets["request"] = []string{"function_tools"}
	if v, ok := m.FieldDefault("top_p", tools); !ok || v != "0.95" {
		t.Errorf("top_p default with tools: %v %v", v, ok)
	}
	if v, ok := m.FieldDefault("top_p", a()); !ok || v != "1" {
		t.Errorf("top_p default: %v %v", v, ok)
	}

	if takes, known := m.Thinking.Accepts("level", "xhigh", "", ""); !takes || !known {
		t.Errorf("passed-through word: %v %v", takes, known)
	}

	s := Site{Auth: []Auth{{Kind: "bearer"}}}
	if got := s.AuthFor(Endpoint{}, ""); len(got) != 1 || got[0].Kind != "bearer" {
		t.Errorf("site auth: %+v", got)
	}
	if got := s.AuthFor(Endpoint{Auth: []Auth{{Kind: "volc_signature", Service: "ark", Region: "cn-beijing"}}}, ""); len(got) != 1 || got[0].Kind != "volc_signature" {
		t.Errorf("endpoint auth: %+v", got)
	}
}
