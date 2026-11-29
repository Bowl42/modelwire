package v1images

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Kling Image 3.0 takes 1k or 2k and up to 9 images; 4k is the model's issue.
func TestFit(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model("kling-v3")
	if !ok {
		t.Fatal("kling-v3")
	}
	v, err := m.For(Generations)
	if err != nil {
		t.Fatal(err)
	}
	r := &neutral.ImageRequest{Model: "kling-v3", Prompt: "p", Resolution: "4k", AspectRatio: "16:9"}
	w, d := dialecttest.Encode(t, forName(Generations), r, wire.EncodeOptions{Model: v})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "resolution", "") {
		t.Fatalf("%v", d.Issues)
	}
	jsontest.Same(t, "fitted", []byte(`{"model_name":"kling-v3","prompt":"p","aspect_ratio":"16:9"}`), w.Body.Flat())
}

// multi-image2image takes no elements (one issue removing them all) and one scene image (the last).
func TestIssues(t *testing.T) {
	scene := func(u string) neutral.MediaInput {
		in := neutral.MediaInput{Role: neutral.RoleReference, Kind: "image", Media: neutral.Media{URL: u}}
		in.Extra.Set(MultiImage2Image, "@field", []byte(`"scene_image"`))
		return in
	}
	r := &neutral.ImageRequest{Model: "kling-v2", Prompt: "p", Inputs: []neutral.MediaInput{
		scene("https://example.com/a.png"), scene("https://example.com/b.png"),
		{Role: neutral.RoleUnspecified, Kind: "image", Media: neutral.Media{FileID: "1"}},
		{Role: neutral.RoleUnspecified, Kind: "image", Media: neutral.Media{FileID: "2"}},
	}}
	w, d := dialecttest.Encode(t, forName(MultiImage2Image), r, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "inputs[0]", "input_unrepresentable") || len(d.Issues[1].Actions[0].Edits) != 2 {
		t.Fatalf("%+v", d.Issues)
	}
	jsontest.Same(t, "multi", []byte(`{"model_name":"kling-v2","prompt":"p","scene_image":"https://example.com/b.png"}`), w.Body.Flat())
}
