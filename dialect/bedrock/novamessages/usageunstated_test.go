package novamessages

import (
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/internal/wire"
)

// TestUsageUnstated pins that a Nova answer, Converse's TokenUsage with its required members, is written
// again with no usage_unstated.
func TestUsageUnstated(t *testing.T) {
	r, err := Messages.DecodeResponse(http.Header{}, bedrocktest.Read(t, "testdata/response.json"))
	if err != nil {
		t.Fatal(err)
	}
	out, issues, err := Messages.EncodeResponse(http.Header{}, r)
	for _, x := range issues {
		if x.Code == wire.LossUsageUnstated {
			t.Errorf("%s: %v", out, x)
		}
	}
	if err != nil {
		t.Error(err)
	}
}
