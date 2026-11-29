package tasks

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/neutral"
)

// model is a catalog model as this dialect serves it.
func model(t *testing.T, id string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model(id)
	if !ok {
		t.Fatalf("%s is not in the catalog", id)
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFitCatalog(t *testing.T) {
	m := model(t, "doubao-seedance-1-0-pro-fast-251015")
	opt := wire.EncodeOptions{Model: m}
	five, twenty := 5.0, 20.0
	if _, d := dialecttest.Encode(t, codec{}, &neutral.VideoRequest{Model: m.ID, Prompt: "a cat", Seconds: &five, Resolution: "720p", AspectRatio: "16:9"}, opt); len(d.Issues) != 0 {
		t.Errorf("fitting request: %v", d.Issues)
	}
	// 2 to 12 seconds; no 4k.
	w, d := dialecttest.Encode(t, codec{}, &neutral.VideoRequest{Model: m.ID, Prompt: "a cat", Seconds: &twenty, Resolution: "4k"}, opt)
	if !dialecttest.Has(d, "seconds", "") || !dialecttest.Has(d, "resolution", "") || strings.Contains(string(w.Body.Flat()), "duration") {
		t.Errorf("out of range: %v %s", d.Issues, w.Body.Flat())
	}
}
