package lumaray

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/neutral"
)

// Requests are checked against the catalog's Ray 2 offer: a 720p video has no issue; a resolution the offer
// does not list (its output modes are 540p and 720p) is an issue whose action removes it.
func TestCheckCatalog(t *testing.T) {
	const model = "luma.ray-v2:0"
	opt := wire.EncodeOptions{Model: bedrocktest.Offer(t, model, Name)}
	r := &neutral.VideoRequest{Model: model, Prompt: "a car", Resolution: "720p", Output: &neutral.Media{URL: "s3://your-bucket-name"}}
	bedrocktest.Check(t, "fitting", wire.Endpoint[neutral.VideoRequest, neutral.VideoJob](codec{}), r, opt)
	r.Resolution = "1080p"
	bedrocktest.Check(t, "breaking", wire.Endpoint[neutral.VideoRequest, neutral.VideoJob](codec{}), r, opt, bedrocktest.Want{Path: "resolution", Says: `does not make 1080p video this way`})
}
