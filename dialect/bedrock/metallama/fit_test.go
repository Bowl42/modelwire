package metallama

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/neutral"
)

// Requests are checked against the catalog's Llama 3 8B Instruct offer: a request that fits has no issue; an image part, which the offer says the model does not read (text only), is an issue whose action removes it.
// llama3 is a Llama 3 offer, which reads text only.
const llama3 = "meta.llama3-8b-instruct-v1:0"

func TestCheckCatalog(t *testing.T) {
	c, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](Name)
	if err != nil {
		t.Fatal(err)
	}
	opt := wire.EncodeOptions{Model: bedrocktest.Offer(t, llama3, Name)}
	max := 256
	r := &neutral.Request{Model: llama3, MaxOutputTokens: &max, Messages: bedrocktest.Hi()}
	bedrocktest.Check(t, "fitting", c, r, opt)
	r.Messages[0].Parts = append(r.Messages[0].Parts, bedrocktest.PNG())
	bedrocktest.Check(t, "breaking", c, r, opt, bedrocktest.Want{Path: "messages[0].parts[1]", Says: "does not read image input"})
}
