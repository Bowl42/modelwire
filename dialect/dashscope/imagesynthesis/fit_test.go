package imagesynthesis

import (
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"testing"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsfittest"
	"github.com/Bowl42/modelwire/neutral"
)

func in(role neutral.MediaRole, kind string) neutral.MediaInput {
	return neutral.MediaInput{Role: role, Kind: kind, Media: neutral.Media{URL: "https://example.com/x." + kind}}
}

// A request is checked against the catalog model: wan2.2-t2i-plus reads text only, so an image input has an issue whose action removes it; a fitting request has none.
func TestFitCatalog(t *testing.T) {
	opt := dsfittest.Options(t, "wan2.2-t2i-plus", Name)
	ok := &neutral.ImageRequest{Model: "wan2.2-t2i-plus", Prompt: "a cat", Inputs: []neutral.MediaInput{}}
	_, d := dialecttest.Encode(t, codec{}, ok, opt)
	dsfittest.Check(t, "fitting", d)
	bad := &neutral.ImageRequest{Model: "wan2.2-t2i-plus", Prompt: "a cat", Inputs: []neutral.MediaInput{in(neutral.RoleReference, "image")}}
	_, d = dialecttest.Encode(t, codec{}, bad, opt)
	dsfittest.Check(t, "breaking", d, "inputs[0]")
}
