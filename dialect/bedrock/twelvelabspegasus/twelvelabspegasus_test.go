package twelvelabspegasus

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples, verbatim from model-parameters-pegasus.html: request_s3.json (structured output),
// response.json and response_length.json; request_base64.json is the page's base64 example with the
// placeholder replaced by the first bytes of an MP4 file.

const model = "twelvelabs.pegasus-1-2-v1:0"

func registered(t *testing.T) wire.Endpoint[neutral.Request, neutral.Response] {
	t.Helper()
	c, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wire.CodecOf[wire.Codec](Name); err == nil {
		t.Error("a stream codec, though AWS documents no stream format")
	}
	return c
}

func TestRequests(t *testing.T) {
	c := registered(t)
	for _, f := range []string{"testdata/request_s3.json", "testdata/request_base64.json"} {
		body := dialecttest.Read(t, f)
		r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: runtime.InvokePath(model, false), Body: body})
		if err != nil {
			t.Fatal(f, err)
		}
		if r.Model != model || len(r.Messages[0].Parts) != 2 || r.Messages[0].Parts[1].Type != neutral.PartVideo {
			t.Fatalf("%s: %+v", f, r)
		}
		d := &wire.Diagnosis{Check: true}
		c.CheckRequest(r, wire.EncodeOptions{}, d)
		w, err := c.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || len(d.Issues) > 0 || !wirejson.Equal(w.Body.Flat(), body) {
			t.Errorf("%s: %s %v %v", f, w.Body.Flat(), d.Issues, err)
		}
		bedrocktest.NoAllocs(t, c, r, wire.EncodeOptions{})
	}
	r, _ := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: runtime.InvokePath(model, false), Body: dialecttest.Read(t, "testdata/request_s3.json")})
	if r.Output == nil || r.Output.Type != "json_schema" || r.Messages[0].Parts[1].Media.URL != "s3://path-to-video-object-in-s3" {
		t.Errorf("%+v", r)
	}
	// the prompt is one text: texts go joined, the first taking the text of all
	parts := r.Messages[0].Parts
	r.Messages[0].Parts = append([]neutral.Part{parts[0], parts[1], {Type: neutral.PartText, Text: " More."}}, parts[2:]...)
	w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
	if len(d.Issues) != 1 || d.Issues[0].Code != "text_joined" || d.Issues[0].Path != "messages[0].parts[2]" ||
		!bytes.Contains(w.Body.Flat(), []byte(parts[0].Text+` More."`)) || len(r.Messages[0].Parts) != 3 {
		t.Errorf("%s %v", w.Body.Flat(), d.Issues)
	}
	// a video is required: without one the request is refused
	r.Messages[0].Parts = parts[:1]
	d = &wire.Diagnosis{}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "video_required" || d.Issues[0].Kind != wire.Required {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := c.EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("a request without a video encoded")
	}
}

func TestResponses(t *testing.T) {
	c := registered(t)
	for f, want := range map[string]neutral.StopReason{"testdata/response.json": neutral.StopEnd, "testdata/response_length.json": neutral.StopMaxTokens} {
		body := dialecttest.Read(t, f)
		r, err := c.DecodeResponse(wire.JSONResponse(body))
		if err != nil || r.StopReason != want || r.Parts[0].Text == "" {
			t.Fatalf("%s: %+v %v", f, r, err)
		}
		out, err := c.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil || !wirejson.Equal(out.Body, body) {
			t.Errorf("%s: %s %v", f, out.Body, err)
		}
	}
}
