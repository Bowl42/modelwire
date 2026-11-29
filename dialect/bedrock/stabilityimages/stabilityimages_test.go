package stabilityimages

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// The request bodies are those of the code examples on the Stable Image Ultra and Stability AI Image
// Services pages (base64 images shortened); the responses are the two response examples of the Stable
// Image Ultra page (the image shortened).
func TestRequests(t *testing.T) {
	for f, model := range map[string]string{"request_ultra.json": "stability.stable-image-ultra-v1:1",
		"request_inpaint.json": "us.stability.stable-image-inpaint-v1:0", "request_outpaint.json": "us.stability.stable-outpaint-v1:0",
		"request_style_transfer.json": "us.stability.stable-style-transfer-v1:0", "request_creative_upscale.json": "us.stability.stable-creative-upscale-v1:0"} {
		r := bedrocktest.RequestRoundTrip(t, codec{}, &wire.Inbound{Method: "POST", Path: "model/" + model + "/invoke",
			Body: bedrocktest.Read(t, "testdata/"+f)})
		if r.Model != model {
			t.Errorf("%s: %+v", f, r)
		}
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Path: "model/m/invoke", Body: bedrocktest.Read(t, "testdata/request_inpaint.json")})
	if len(r.Inputs) != 2 || r.Inputs[1].Role != neutral.RoleMask {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, wire.Endpoint[neutral.ImageRequest, neutral.ImageResponse](codec{}), r, wire.EncodeOptions{})
	r, _ = codec{}.DecodeRequest(&wire.Inbound{Path: "model/m/invoke", Body: bedrocktest.Read(t, "testdata/request_style_transfer.json")})
	if len(r.Inputs) != 2 || r.Inputs[0].Role != neutral.RoleSource || r.Inputs[1].Role != neutral.RoleReference {
		t.Errorf("%+v", r)
	}
	// n has no place in the body; a video input neither
	n := 2
	r.N = &n
	r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.RoleReference, Kind: "video", Media: neutral.Media{Data: []byte("x")}})
	w, d := dialecttest.Encode(t, wire.Endpoint[neutral.ImageRequest, neutral.ImageResponse](codec{}), r, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "n", "field_unrepresentable") || !dialecttest.Has(d, "inputs[2]", "input_unrepresentable") || w == nil {
		t.Errorf("issues %v", d.Issues)
	}
	// an image by URL is invalid here, and refused
	r.N, r.Inputs = nil, append(r.Inputs[:1], neutral.MediaInput{Role: neutral.RoleMask, Kind: "image", Media: neutral.Media{URL: "https://example.com/m.png"}})
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "media_source_invalid" || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := (codec{}).EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("an image by URL encoded")
	}
}

func TestResponses(t *testing.T) {
	r := bedrocktest.ResponseRoundTrip(t, codec{}, bedrocktest.Read(t, "testdata/response.json"))
	if len(r.Images) != 1 || len(r.Images[0].Media.Data) != 8 {
		t.Errorf("%+v", r)
	}
	r = bedrocktest.ResponseRoundTrip(t, codec{}, bedrocktest.Read(t, "testdata/response_filtered.json"))
	if r.Images != nil {
		t.Errorf("%+v", r)
	}
	bedrocktest.Errors(t, codec{})
}
