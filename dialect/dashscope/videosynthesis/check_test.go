package videosynthesis

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// An input no media type takes goes, and so do a name and the output location; an extension without the
// source video is refused; an input by file id is invalid.
func TestCheck(t *testing.T) {
	first := neutral.MediaInput{Role: neutral.RoleFirstFrame, Kind: "image", Name: "a", Media: neutral.Media{URL: "https://x/a.png"}}
	mask := neutral.MediaInput{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://x/m.png"}}
	r := &neutral.VideoRequest{Model: "m", Prompt: "p", Inputs: []neutral.MediaInput{first, mask}, Output: &neutral.Media{URL: "oss://b/k"}}
	_, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
	for _, p := range []string{"inputs[0].name", "inputs[1]", "output"} {
		if !dialecttest.Has(d, p, "") {
			t.Errorf("no issue at %s: %v", p, d.Issues)
		}
	}
	ext := &neutral.VideoRequest{Model: "m", Operation: neutral.VideoExtend, Inputs: []neutral.MediaInput{{Role: neutral.RoleFirstFrame, Kind: "image"}}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(ext, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "inputs", "source_required") || !dialecttest.Has(d, "inputs[0]", "input_media_missing") {
		t.Errorf("issues %v", d.Issues)
	}
}
