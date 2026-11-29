package mistralchat

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/neutral"
)

// Requests are checked against the catalog's Mistral Large (24.07) offer: a request that fits has no issue; a service mode the offer does not list (it offers batch only), and the body has no field for, is an issue whose action removes it.
func TestCheckCatalog(t *testing.T) {
	c, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](Name)
	if err != nil {
		t.Fatal(err)
	}
	opt := wire.EncodeOptions{Model: bedrocktest.Offer(t, model, Name)}
	max := 256
	r := &neutral.Request{Model: model, MaxOutputTokens: &max, Messages: bedrocktest.Hi()}
	bedrocktest.Check(t, "fitting", c, r, opt)
	r.ServiceMode = "priority"
	bedrocktest.Check(t, "breaking", c, r, opt, bedrocktest.Want{Path: "service_mode", Says: "does not offer mode priority"},
		bedrocktest.Want{Path: "service_mode", Says: "has no field for it"})
}
