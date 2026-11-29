package mistraltext

import (
	"encoding/json"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/neutral"
)

// Requests are checked against the catalog's Mistral 7B Instruct offer: a request that fits has no issue; a function tool, which the offer says the model does not take (and the body has no field for), is an issue whose action removes it.
func TestCheckCatalog(t *testing.T) {
	c, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](Name)
	if err != nil {
		t.Fatal(err)
	}
	opt := wire.EncodeOptions{Model: bedrocktest.Offer(t, model, Name)}
	max := 256
	r := &neutral.Request{Model: model, MaxOutputTokens: &max, Messages: bedrocktest.Hi()}
	bedrocktest.Check(t, "fitting", c, r, opt)
	r.Tools = []neutral.Tool{{Name: "f", Parameters: json.RawMessage(`{"type":"object"}`)}}
	bedrocktest.Check(t, "breaking", c, r, opt, bedrocktest.Want{Path: "tools[0]", Says: "takes no function tools"},
		bedrocktest.Want{Path: "tools", Says: "has no field for it"})
}
