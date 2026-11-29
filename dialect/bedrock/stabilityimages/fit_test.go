package stabilityimages

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/neutral"
)

// Requests are checked against the catalog's Stable Image Core offer: a prompt has no issue; a source image,
// which the offer says the model does not read (text in, image out), is an issue whose action removes it.
func TestCheckCatalog(t *testing.T) {
	const model = "stability.stable-image-core-v1:1"
	opt := wire.EncodeOptions{Model: bedrocktest.Offer(t, model, Name)}
	r := &neutral.ImageRequest{Model: model, Prompt: "a lighthouse at dusk", AspectRatio: "16:9", Format: "png"}
	bedrocktest.Check(t, "fitting", wire.Endpoint[neutral.ImageRequest, neutral.ImageResponse](codec{}), r, opt)
	r.Inputs = []neutral.MediaInput{{Role: neutral.RoleSource, Kind: "image", Media: neutral.Media{MIMEType: "image/png", Data: []byte("\x89PNG\r\n\x1a\n")}}}
	bedrocktest.Check(t, "breaking", wire.Endpoint[neutral.ImageRequest, neutral.ImageResponse](codec{}), r, opt, bedrocktest.Want{Path: "inputs[0]", Says: "does not read image"})
}
