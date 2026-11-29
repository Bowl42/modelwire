package imagesynthesis

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Text-to-image requires a prompt; a size with a resolution: the resolution goes; an auto size goes;
// URLs asked for is a note.
func TestCheck(t *testing.T) {
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.ImageRequest{Model: "m"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "prompt", "prompt_required") || d.Issues[0].Kind != wire.Required {
		t.Errorf("issues %v", d.Issues)
	}
	w, d := dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Model: "m", Prompt: "p", Size: "1024x1024", Resolution: "2K", Deliver: neutral.DeliverURL}, wire.EncodeOptions{})
	if !dialecttest.Has(d, "resolution", "size_and_resolution") || len(d.Issues) != 1 || len(d.Notes) != 1 {
		t.Errorf("issues %v notes %v", d.Issues, d.Notes)
	}
	if string(w.Body.Flat()) != `{"model":"m","input":{"prompt":"p"},"parameters":{"size":"1024*1024"}}` {
		t.Errorf("body %s", w.Body.Flat())
	}
	w, d = dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Model: "m", Prompt: "p", Size: "auto", Resolution: "2K"}, wire.EncodeOptions{})
	if !dialecttest.Has(d, "size", "field_unrepresentable") || len(d.Issues) != 1 || string(w.Body.Flat()) != `{"model":"m","input":{"prompt":"p"},"parameters":{"size":"2K"}}` {
		t.Errorf("issues %v body %s", d.Issues, w.Body.Flat())
	}
}
