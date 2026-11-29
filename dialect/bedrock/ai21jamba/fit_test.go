package ai21jamba

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/neutral"
)

// Requests are checked against the catalog's Jamba 1.5 Mini offer: a request that fits has no issue; an image part, which the offer says the model does not read (text only), is an issue whose action removes it.
func TestCheckCatalog(t *testing.T) {
	c, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](Name)
	if err != nil {
		t.Fatal(err)
	}
	opt := wire.EncodeOptions{Model: bedrocktest.Offer(t, model, Name)}
	max := 256
	r := &neutral.Request{Model: model, MaxOutputTokens: &max, Messages: bedrocktest.Hi()}
	bedrocktest.Check(t, "fitting", c, r, opt)
	r.Messages[0].Parts = append(r.Messages[0].Parts, bedrocktest.PNG())
	bedrocktest.Check(t, "breaking", c, r, opt, bedrocktest.Want{Path: "messages[0].parts[1]", Says: "does not read image input"})
}
