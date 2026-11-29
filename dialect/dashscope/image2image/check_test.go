package image2image

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The images way takes a reference image as an image to edit: the action sets its role to source. A
// second source of a one-source way goes; a name other than the foreground mask's goes; a request
// without a source image is refused.
func TestCheck(t *testing.T) {
	ref := in(neutral.RoleReference, "image")
	ref.Name = "style"
	w, d := dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Model: "m", Prompt: "p", Inputs: []neutral.MediaInput{ref}}, wire.EncodeOptions{})
	if !dialecttest.Has(d, "inputs[0].role", "input_role_unrepresentable") || !dialecttest.Has(d, "inputs[0].name", "input_name_unrepresentable") || len(d.Issues) != 2 {
		t.Fatalf("issues %v", d.Issues)
	}
	if a := d.Issues[1].Actions[0]; a.Edits[0].Op != wire.OpSet || string(a.Edits[0].After) != `"source"` {
		t.Errorf("action %+v", a)
	}
	if string(w.Body.Flat()) != `{"model":"m","input":{"prompt":"p","images":["https://example.com/x.image"]}}` {
		t.Errorf("body %s", w.Body.Flat())
	}
	two := []neutral.MediaInput{in(neutral.RoleSource, "image"), in(neutral.RoleMask, "image"), in(neutral.RoleSource, "image")}
	_, d = dialecttest.Encode(t, codec{}, &neutral.ImageRequest{Model: "m", Prompt: "p", Inputs: two}, wire.EncodeOptions{})
	if !dialecttest.Has(d, "inputs[2]", "input_unrepresentable") || len(d.Issues) != 1 {
		t.Errorf("issues %v", d.Issues)
	}
	none := &neutral.ImageRequest{Model: "m", Prompt: "p", Inputs: []neutral.MediaInput{in(neutral.RoleMask, "image")}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(none, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "source_required") {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := (codec{}).EncodeRequest(none, wire.EncodeOptions{}); err == nil {
		t.Error("no source encoded")
	}
}
