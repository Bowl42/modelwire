package image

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
	m, ok := cat.Model("image-01")
	if !ok {
		t.Fatal("no image-01 in the catalog")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	r := &neutral.ImageRequest{Model: "image-01", Prompt: "p", AspectRatio: "7:5"}
	_, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: v})
	if !dialecttest.Has(d, "aspect_ratio", "") {
		t.Errorf("no issue on aspect_ratio: %v", d.Issues)
	}
}

func TestCheckRequest(t *testing.T) {
	r := &neutral.ImageRequest{Model: "image-01", Prompt: "p", Size: "big", Quality: "high", Inputs: []neutral.MediaInput{
		{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://x/a.png"}, Name: "a"},
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://x/b.png"}},
	}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	for _, want := range [][2]string{{"inputs[0].name", "input_name_unrepresentable"}, {"inputs[1]", "input_unrepresentable"},
		{"size", "size_unrepresentable"}, {"quality", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s issue on %s: %v", want[1], want[0], d.Issues)
		}
	}
	if len(d.Issues) != 4 {
		t.Errorf("issues %v", d.Issues)
	}
	r2, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	if len(r2.Inputs) != 1 || r2.Size != "" || r.Size != "big" || len(r.Inputs) != 2 {
		t.Errorf("fixed %+v, original %+v", r2, r)
	}
}
