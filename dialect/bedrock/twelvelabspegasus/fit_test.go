package twelvelabspegasus

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/neutral"
)

// Requests are checked against the catalog's Pegasus 1.2 offer: a prompt on a video has no issue; an image
// part, which the offer says the model does not read (text and video only), and the body has no place for, is an issue whose action removes it.
func TestCheckCatalog(t *testing.T) {
	c := registered(t)
	opt := wire.EncodeOptions{Model: bedrocktest.Offer(t, model, Name)}
	r := &neutral.Request{Model: model, Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "Describe the video."},
		{Type: neutral.PartVideo, Media: &neutral.Media{MIMEType: "video/mp4", URL: "s3://path-to-video-object-in-s3"}}}}}}
	bedrocktest.Check(t, "fitting", c, r, opt)
	r.Messages[0].Parts = append(r.Messages[0].Parts, bedrocktest.PNG())
	bedrocktest.Check(t, "breaking", c, r, opt, bedrocktest.Want{Path: "messages[0].parts[2]", Says: "does not read image input"},
		bedrocktest.Want{Path: "messages[0].parts[2]", Says: "no place for this image part"})
}
