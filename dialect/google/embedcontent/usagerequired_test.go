package embedcontent

import (
	"bytes"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageRequiredNone pins that the usage object this dialect writes has no required member (the
// reference marks none): a sample answer written back raises no usage_unstated, and a usage of another
// dialect that states no count is written without one and without a count of 0.
func TestUsageRequiredNone(t *testing.T) {
	var d wire.Diagnosis
	body, err := os.ReadFile("testdata/response_embed.json")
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
	var foreign *neutral.EmbeddingResponse = &neutral.EmbeddingResponse{Vectors: []neutral.Vector{{Type: neutral.VectorFloat, Float: []float32{1}, Dimensions: 1}}, Usage: &neutral.Usage{}}
	out, err := (codec{}).EncodeResponse(foreign, wire.ResponseOptions{Diag: &d})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Body, []byte(`:0`)) {
		t.Errorf("a count of 0 written: %s", out.Body)
	}
	for _, is := range d.Issues {
		if is.Code == wire.LossUsageUnstated {
			t.Errorf("%+v", is)
		}
	}
}
