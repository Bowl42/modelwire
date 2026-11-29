package images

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
	m := model(t, "doubao-seedream-4-0-250828")
	opt := wire.EncodeOptions{Model: m}
	if _, d := dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Model: m.ID, Prompt: "a cat", Resolution: "2K"}, opt); len(d.Issues) != 0 {
		t.Errorf("fitting request: %v", d.Issues)
	}
	// The model takes no background field (request_fields.background false).
	w, d := dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Model: m.ID, Prompt: "a cat", Background: "transparent"}, opt)
	if !dialecttest.Has(d, "background", "") || strings.Contains(string(w.Body.Flat()), "background") {
		t.Errorf("background: %v %s", d.Issues, w.Body.Flat())
	}
}

// A size with a resolution: the resolution goes; where the catalog removes the size, the size goes and
// the resolution is sent as the size.
func TestSizeAndResolution(t *testing.T) {
	r := &neutral.ImageRequest{Model: "m", Prompt: "a cat", Size: "2048x2048", Resolution: "2K"}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if !dialecttest.Has(d, "resolution", "size_and_resolution") || !strings.Contains(string(w.Body.Flat()), `"size":"2048x2048"`) {
		t.Errorf("%v %s", d.Issues, w.Body.Flat())
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.ImageRequest{Prompt: "p", Inputs: []neutral.MediaInput{{Role: neutral.RoleReference, Kind: "image"}}}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs[0]", "input_unrepresentable") {
		t.Errorf("an input without media: %v", d.Issues)
	}
}
