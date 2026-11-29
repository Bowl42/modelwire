package generatecontent

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// Image output (Gemini image models) needs nothing beyond the chat codec: the request's
// responseModalities and imageConfig ride in generationConfig, the images come back as inlineData
// parts, and image tokens are counted by modality. The bodies follow the generateContent reference
// (GenerationConfig.responseModalities and imageConfig, Part.inlineData, UsageMetadata).
func TestImageOutput(t *testing.T) {
	c := codec{}
	req := `{"contents":[{"role":"user","parts":[{"text":"Create a picture of a nano banana dish in a fancy restaurant with a Gemini theme"}]}],
		"generationConfig":{"responseModalities":["TEXT","IMAGE"],"imageConfig":{"aspectRatio":"16:9","imageSize":"2K"}}}`
	w := &wire.Inbound{Method: "POST", Path: path("gemini-3.1-flash-image", false), Body: []byte(req)}
	dialecttest.RequestRoundTrip(t, c, w, normalize)

	resp := `{"candidates":[{"content":{"role":"model","parts":[{"text":"Here is the dish."},
		{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgo="}}]},"finishReason":"STOP","index":0}],
		"usageMetadata":{"promptTokenCount":15,"candidatesTokenCount":1295,"totalTokenCount":1310,
		"promptTokensDetails":[{"modality":"TEXT","tokenCount":15}],
		"candidatesTokensDetails":[{"modality":"TEXT","tokenCount":5},{"modality":"IMAGE","tokenCount":1290}]},
		"modelVersion":"gemini-3.1-flash-image"}`
	r := dialecttest.ResponseRoundTrip(t, c, []byte(resp), normalize)
	if len(r.Parts) != 2 || r.Parts[1].Type != neutral.PartImage || r.Parts[1].Media.MIMEType != "image/png" || len(r.Parts[1].Media.Data) != 8 {
		t.Errorf("parts %+v", r.Parts)
	}
	if r.Usage.OutputByModality["image"] != 1290 || r.Usage.OutputByModality["text"] != 5 {
		t.Errorf("usage %+v", r.Usage)
	}
}
