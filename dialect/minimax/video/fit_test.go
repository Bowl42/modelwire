package video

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
	m, ok := cat.Model("MiniMax-Hailuo-02")
	if !ok {
		t.Fatal("no MiniMax-Hailuo-02 in the catalog")
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	r := &neutral.VideoRequest{Model: "MiniMax-Hailuo-02", Prompt: "p", Resolution: "4K"}
	_, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{Model: v})
	if !dialecttest.Has(d, "resolution", "") {
		t.Errorf("no issue on resolution: %v", d.Issues)
	}
}

func TestCheckRequest(t *testing.T) {
	img := func(role neutral.MediaRole, name string) neutral.MediaInput {
		return neutral.MediaInput{Role: role, Kind: "image", Media: neutral.Media{URL: "https://x/" + name}}
	}
	r := &neutral.VideoRequest{Model: "MiniMax-Hailuo-02", Prompt: "p", Seed: new(int64), Output: &neutral.Media{URL: "s3://b/o"},
		Inputs: []neutral.MediaInput{img(neutral.RoleFirstFrame, "a"), img(neutral.RoleFirstFrame, "b"), img(neutral.RoleLastFrame, "c")}}
	w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	for _, want := range [][2]string{{"inputs[1]", "input_unrepresentable"}, {"output", "output_unrepresentable"}, {"seed", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s issue on %s: %v", want[1], want[0], d.Issues)
		}
	}
	if len(d.Issues) != 3 {
		t.Errorf("issues %v", d.Issues)
	}
	r2, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	if len(r2.Inputs) != 2 || r2.Inputs[1].Role != neutral.RoleLastFrame || len(r.Inputs) != 3 {
		t.Errorf("fixed %+v, original %+v", r2, r)
	}

	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.VideoRequest{Operation: neutral.VideoExtend, Prompt: "p"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "operation", "operation_invalid") || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("issues %v", d.Issues)
	}
}
