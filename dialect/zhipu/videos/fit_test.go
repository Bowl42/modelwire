package videos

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
	m, ok := cat.Model("cogvideox-3")
	if !ok {
		t.Fatal("no cogvideox-3 in the catalog")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	r := &neutral.VideoRequest{Model: "cogvideox-3", Prompt: "p", Seconds: func() *float64 { s := 999.0; return &s }()}
	_, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: v})
	if !dialecttest.Has(d, "seconds", "") {
		t.Errorf("no issue on seconds: %v", d.Issues)
	}
}
