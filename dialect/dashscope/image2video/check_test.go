package image2video

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// An extension is made as a generation from the inputs: the action sets the operation. A second input of
// one field goes; an edit without the source video is refused.
func TestCheck(t *testing.T) {
	r := &neutral.VideoRequest{Model: "videoretalk", Operation: neutral.VideoExtend,
		Inputs: []neutral.MediaInput{in(neutral.RoleSource, "video"), in(neutral.RoleSource, "audio"), in(neutral.RoleSource, "audio")}}
	_, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	if !dialecttest.Has(d, "operation", "operation_unrepresentable") || !dialecttest.Has(d, "inputs[2]", "input_unrepresentable") || len(d.Issues) != 2 {
		t.Fatalf("issues %v", d.Issues)
	}
	if a := d.Issues[1].Actions[0]; a.Edits[0].Op != wire.OpSet || string(a.Edits[0].After) != `"generate"` {
		t.Errorf("action %+v", a)
	}
	edit := &neutral.VideoRequest{Model: "videoretalk", Operation: neutral.VideoEdit, Inputs: []neutral.MediaInput{in(neutral.RoleSource, "audio")}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(edit, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "source_required") || d.Issues[0].Kind != wire.Required {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := (codec{}).EncodeRequest(edit, wire.EncodeOptions{}); err == nil {
		t.Error("an edit without the video encoded")
	}
}
