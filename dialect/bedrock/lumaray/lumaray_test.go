package lumaray

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

// The requests are the Advanced Text-to-Video and the start-and-end-frames examples of the Luma AI
// parameters page (the page's base64 sample padded to valid base64); the job answers follow the
// StartAsyncInvoke and GetAsyncInvoke references.
func TestRequests(t *testing.T) {
	r := bedrocktest.RequestRoundTrip(t, codec{}, &wire.Inbound{Method: "POST", Path: "async-invoke", Body: bedrocktest.Read(t, "testdata/start_advanced.json")})
	if r.Model != "luma.ray-v2:0" || *r.Seconds != 5 || r.Resolution != "720p" || r.Output.URL != "s3://your-bucket-name" {
		t.Errorf("%+v", r)
	}
	r = bedrocktest.RequestRoundTrip(t, codec{}, &wire.Inbound{Method: "POST", Path: "async-invoke", Body: bedrocktest.Read(t, "testdata/start_keyframes.json")})
	if len(r.Inputs) != 2 || r.Inputs[0].Role != neutral.RoleFirstFrame || r.Inputs[1].Media.MIMEType != "image/jpeg" {
		t.Errorf("%+v", r)
	}
	bedrocktest.NoAllocs(t, wire.Endpoint[neutral.VideoRequest, neutral.VideoJob](codec{}), r, wire.EncodeOptions{})
	// the output location is required: without it the request is refused
	bare := &neutral.VideoRequest{Model: "luma.ray-v2:0", Prompt: "a car"}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(bare, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "output_required" || d.Issues[0].Kind != wire.Required {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := (codec{}).EncodeRequest(bare, wire.EncodeOptions{}); err == nil {
		t.Error("encoded without an output location")
	}
	// two first frames: the last is sent; a reference image and a seed have no place
	seed := int64(7)
	r.Seed = &seed
	r.Inputs = append([]neutral.MediaInput{r.Inputs[0], {Role: neutral.RoleReference, Kind: "image", Media: r.Inputs[0].Media}}, r.Inputs...)
	w, d := dialecttest.Encode(t, wire.Endpoint[neutral.VideoRequest, neutral.VideoJob](codec{}), r, wire.EncodeOptions{})
	if len(d.Issues) != 3 || !dialecttest.Has(d, "inputs[0]", "input_unrepresentable") || !dialecttest.Has(d, "inputs[1]", "input_unrepresentable") ||
		!dialecttest.Has(d, "seed", "field_unrepresentable") || strings.Contains(string(w.Body.Flat()), "seed") {
		t.Errorf("%s %v", w.Body.Flat(), d.Issues)
	}
}

func TestJobs(t *testing.T) {
	r := bedrocktest.ResponseRoundTrip(t, codec{}, []byte(`{"invocationArn":"arn:aws:bedrock:us-west-2:123456789012:async-invoke/abc123def456"}`))
	if r.Status != neutral.JobPending || r.ID == "" {
		t.Errorf("%+v", r)
	}
	r = bedrocktest.ResponseRoundTrip(t, codec{}, []byte(`{"invocationArn":"arn:aws:bedrock:us-west-2:123456789012:async-invoke/abc123def456","modelArn":"arn:aws:bedrock:us-west-2::foundation-model/luma.ray-v2:0","outputDataConfig":{"s3OutputDataConfig":{"s3Uri":"s3://your-bucket-name/abc123def456"}},"status":"Completed","submitTime":"2026-11-18T10:00:00Z","endTime":"2026-11-18T10:02:00Z"}`))
	if r.Status != neutral.JobCompleted || r.Output.URL != "s3://your-bucket-name/abc123def456" || len(r.Videos) != 0 {
		t.Errorf("%+v", r)
	}
	if id, ok := (codec{}).DecodePoll((codec{}).EncodePoll("arn:aws:bedrock:us-west-2:123456789012:async-invoke/abc123def456").Inbound()); !ok || id != "arn:aws:bedrock:us-west-2:123456789012:async-invoke/abc123def456" {
		t.Errorf("poll %s %v", id, ok)
	}
	bedrocktest.Errors(t, codec{})
}
