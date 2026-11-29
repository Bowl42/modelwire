package images

// Encoding against the real catalog model: the check reports what the model's facts say against the request.

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

func TestFitCatalog(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("glm-image")
	if !ok {
		t.Fatal("no glm-image in the catalog")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	r := &neutral.ImageRequest{Model: "glm-image", Prompt: "p", Size: "1x1"}
	_, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: v})
	if !dialecttest.Has(d, "size", "") {
		t.Errorf("no issue on size: %v", d.Issues)
	}
}
