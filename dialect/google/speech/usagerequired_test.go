package speech

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

// TestUsageRequiredNone pins that the usage object this dialect writes has no required member (the
// reference marks none): a sample answer written back raises no usage_unstated (gc.AppendUsage, whose
// tests write usages of other dialects).
func TestUsageRequiredNone(t *testing.T) {
	var d wire.Diagnosis
	body, err := os.ReadFile("testdata/response.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := (codec{}).DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (codec{}).EncodeResponse(r, wire.ResponseOptions{Diag: &d}); err != nil {
		t.Fatal(err)
	}
	for _, is := range d.Issues {
		if is.Code == wire.LossUsageUnstated {
			t.Errorf("%+v", is)
		}
	}
}
