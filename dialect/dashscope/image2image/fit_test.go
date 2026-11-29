package image2image

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsfittest"
	"github.com/Bowl42/modelwire/neutral"
)

func in(role neutral.MediaRole, kind string) neutral.MediaInput {
	return neutral.MediaInput{Role: role, Kind: kind, Media: neutral.Media{URL: "https://example.com/x." + kind}}
}

// A request is checked against the catalog model: wan2.5-i2i-preview reads text and images, so a video input has an issue whose action removes it; a fitting request has none.
func TestFitCatalog(t *testing.T) {
	opt := dsfittest.Options(t, "wan2.5-i2i-preview", Name)
	ok := &neutral.ImageRequest{Model: "wan2.5-i2i-preview", Prompt: "a cat", Inputs: []neutral.MediaInput{in(neutral.RoleSource, "image")}}
	_, d := dialecttest.Encode(t, codec{}, ok, opt)
	dsfittest.Check(t, "fitting", d)
	bad := &neutral.ImageRequest{Model: "wan2.5-i2i-preview", Prompt: "a cat", Inputs: []neutral.MediaInput{in(neutral.RoleSource, "image"), in(neutral.RoleReference, "video")}}
	_, d = dialecttest.Encode(t, codec{}, bad, opt)
	dsfittest.Check(t, "breaking", d, "inputs[1]")
}

// The way inputs are named is the one the catalog model's request_fields names, for a request from
// another dialect (no marker): image-erase-completion takes image_url and mask_url, wanx2.1-imageedit
// base_image_url and mask_image_url, wan2.5-i2i-preview images, wanx-sketch-to-image-lite sketch_image_url.
func TestShapeFromCatalog(t *testing.T) {
	masked := []neutral.MediaInput{in(neutral.RoleSource, "image"), in(neutral.RoleMask, "image")}
	plain := []neutral.MediaInput{in(neutral.RoleSource, "image")}
	cases := []struct {
		model  string
		inputs []neutral.MediaInput
		want   string
	}{
		{"image-erase-completion", masked, `"image_url":"https://example.com/x.image","mask_url"`},
		{"wanx2.1-imageedit", masked, `"base_image_url":"https://example.com/x.image","mask_image_url"`},
		{"wan2.5-i2i-preview", plain, `"images":["https://example.com/x.image"]`},
		{"wanx-sketch-to-image-lite", plain, `"sketch_image_url":"https://example.com/x.image"`},
	}
	for _, c := range cases {
		r := &neutral.ImageRequest{Model: c.model, Prompt: "p", Inputs: c.inputs}
		w, _ := dialecttest.Encode(t, codec{}, r, dsfittest.Options(t, c.model, Name))
		if !strings.Contains(string(w.Body.Flat()), c.want) {
			t.Errorf("%s: %s", c.model, w.Body.Flat())
		}
	}
}
