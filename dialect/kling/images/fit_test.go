package images

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// Kling Image 4.0 (kling-4.0 on kling.images) takes 2k, 4k or 8k and no size; an image input of no role it
// knows has no place; a request without a model has no path.
func TestFit(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("kling-4.0")
	if !ok {
		t.Fatal("kling-4.0")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	n := 2
	r := &neutral.ImageRequest{Model: "kling-4.0", Prompt: "p", N: &n, Resolution: "4k", Size: "1024x1024",
		Inputs: []neutral.MediaInput{{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}},
			{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://example.com/m.png"}}}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: v})
	if !dialecttest.Has(d, "size", "") || !dialecttest.Has(d, "inputs[1]", "input_unrepresentable") || w.Path != "image-generation/kling-4.0" {
		t.Errorf("%v %s", d.Issues, w.Body.Flat())
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.ImageRequest{Prompt: "p"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "model", "model_required") {
		t.Error(d.Issues)
	}
}
