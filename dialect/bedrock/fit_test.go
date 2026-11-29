package bedrock

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/neutral"
)

// Requests are checked against real catalog offers: a request that fits has no issue; one that breaks a
// fact the offer states has an issue on its path, whose action removes what it breaks.
func TestCheckCatalog(t *testing.T) {
	max := 1024
	for _, tc := range []struct {
		name, offer, dialect string
		bad                  func(r *neutral.Request)
		want                 []bedrocktest.Want
	}{
		// deepseek.v3-v1:0 offers the priority, flex and batch modes only (and Converse sets no other mode)
		{name: "converse", offer: "deepseek.v3-v1:0", dialect: ConverseName,
			bad: func(r *neutral.Request) { r.ServiceMode = "reserved" },
			want: []bedrocktest.Want{{Path: "service_mode", Says: "does not offer mode reserved"},
				{Path: "service_mode", Says: "not set on a Converse request"}}},
		// Claude Haiku 4.5 takes structured output as json_schema only
		{name: "anthropic messages", offer: "us.anthropic.claude-haiku-4-5-20251001-v1:0", dialect: AnthropicMessagesName,
			bad:  func(r *neutral.Request) { r.Output = &neutral.OutputFormat{Type: "json"} },
			want: []bedrocktest.Want{{Path: "output", Says: "does not take output format json"}, {Path: "output", Says: "takes no output format json"}}},
		// gpt-oss-120b reads text only
		{name: "openai chat completions", offer: "openai.gpt-oss-120b-1:0", dialect: OpenAIChatName,
			bad:  func(r *neutral.Request) { r.Messages[0].Parts = append(r.Messages[0].Parts, bedrocktest.PNG()) },
			want: []bedrocktest.Want{{Path: "messages[0].parts[1]", Says: "does not read image input"}}},
	} {
		c, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](tc.dialect)
		if err != nil {
			t.Fatal(err)
		}
		opt := wire.EncodeOptions{Model: bedrocktest.Offer(t, tc.offer, tc.dialect)}
		r := &neutral.Request{Model: tc.offer, MaxOutputTokens: &max, Messages: hi()}
		bedrocktest.Check(t, tc.name+": fitting", c, r, opt)
		tc.bad(r)
		bedrocktest.Check(t, tc.name+": breaking", c, r, opt, tc.want...)
	}
}
