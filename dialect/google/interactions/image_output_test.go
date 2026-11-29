package interactions

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// Image output (Gemini image models) needs nothing beyond the chat codec: the image generation guide's
// request asks for an image with response_format, kept whole, and images come back as image content in
// model_output steps.
func TestImageOutput(t *testing.T) {
	c := codec{}
	req := `{"model":"gemini-nano-banana-2.1","input":"Update this infographic to be in Spanish. Do not change any other elements of the image.",
		"previous_interaction_id":"[PREVIOUS_INTERACTION_ID]",
		"response_format":{"type":"image","mime_type":"image/jpeg","aspect_ratio":"16:9","image_size":"2K"}}`
	w := &wire.Inbound{Method: "POST", Path: Path, Body: []byte(req)}
	r := dialecttest.RequestRoundTrip(t, c, w, normalize)
	if r.PreviousResponseID != "[PREVIOUS_INTERACTION_ID]" || r.Extra.Of(Name)["response_format"] == nil {
		t.Errorf("%+v", r)
	}
	body, err := os.ReadFile("testdata/response.json")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range resp.Parts {
		found = found || p.Type == neutral.PartImage && p.Media != nil && len(p.Media.Data) > 0
	}
	if !found {
		t.Errorf("no image part in %+v", resp.Parts)
	}
}
