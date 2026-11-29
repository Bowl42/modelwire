package responses

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

// OpenRouter's usage accounting page: the Responses API sample, with cost in credits.
func TestOpenRouterUsage(t *testing.T) {
	raw := []byte(`{"input_tokens":194,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":100},` +
		`"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":196,"cost":0.95,"is_byok":false,` +
		`"cost_details":{"upstream_inference_cost":null,"upstream_inference_input_cost":18,"upstream_inference_output_cost":1}}`)
	u, err := decodeUsage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Cost == nil || u.Cost.Amount != "0.95" || u.Cost.Currency != "credits" || u.CacheWriteTokens[""] != 100 {
		t.Errorf("usage %+v", u)
	}
	if !wire.JSONEqual(encodeUsage(u, true, wire.ResponseOptions{}), raw) {
		t.Errorf("usage back %s", encodeUsage(u, true, wire.ResponseOptions{}))
	}
}
