package imagecontext

// Checking against the real catalog model: the model's facts are reported as issues.

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/neutral"
)

func TestFitCatalog(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("MiniMax-H3-Image")
	if !ok {
		t.Fatal("no MiniMax-H3-Image in the catalog")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	r := &neutral.ImageRequest{Model: "MiniMax-H3-Image", Prompt: "p", N: func() *int { n := 2; return &n }()}
	_, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: v})
	if !dialecttest.Has(d, "n", "") {
		t.Errorf("no issue on n: %v", d.Issues)
	}
}

func TestCheckRequest(t *testing.T) {
	r := &neutral.ImageRequest{Model: "MiniMax-H3-Image", Prompt: "p", Seed: new(int64), Inputs: []neutral.MediaInput{
		{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{URL: "https://x/a.png"}},
		{Role: neutral.RoleReference, Kind: "video", Media: neutral.Media{URL: "https://x/b.mp4"}},
	}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	for _, want := range [][2]string{{"inputs[0].role", "input_role_unrepresentable"}, {"inputs[1]", "input_unrepresentable"},
		{"seed", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s issue on %s: %v", want[1], want[0], d.Issues)
		}
	}
	if a := d.Issues[0].Actions; len(a) == 0 || a[0].Edits[0].Op != wire.OpSet {
		t.Errorf("the role issue's first action is not a set: %+v", d.Issues[0])
	}
	r2, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	if len(r2.Inputs) != 1 || r2.Inputs[0].Role != neutral.RoleReference || r.Inputs[0].Role != neutral.RoleSource {
		t.Errorf("fixed %+v, original %+v", r2, r)
	}
}
