package generatecontent

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageRequiredNone pins that usageMetadata has no required member (UsageMetadata is all output
// only): a sample answer written back raises no usage_unstated, and a usage of another dialect that
// states no count is written without one and without a count of 0.
func TestUsageRequiredNone(t *testing.T) {
	c := codec_(t)
	var d wire.Diagnosis
	r, err := c.DecodeResponse(wire.JSONResponse(dialecttest.Read(t, "testdata/response.json")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.EncodeResponse(r, wire.ResponseOptions{Diag: &d}); err != nil {
		t.Fatal(err)
	}
	foreign := &neutral.Response{Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}},
		Usage: &neutral.Usage{}}
	out, err := c.EncodeResponse(foreign, wire.ResponseOptions{Diag: &d})
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range d.Issues {
		if is.Code == wire.LossUsageUnstated {
			t.Errorf("%+v", is)
		}
	}
	if bytes.Contains(out.Body, []byte(`:0`)) {
		t.Errorf("a count of 0 written: %s", out.Body)
	}
}
