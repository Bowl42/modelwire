package ai21jamba

import (
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// request.json is the Jamba 1.5 Large example body of model-parameters-jamba.html, verbatim. Neither that
// page nor AI21's Chat response page shows a response body, so response.json is assembled from the
// members the Chat response page lists (id; choices with index, message, finish_reason; usage with
// prompt_tokens, completion_tokens, total_tokens).

const model = "ai21.jamba-1-5-mini-v1:0"

func TestRequest(t *testing.T) {
	body := dialecttest.Read(t, "testdata/request.json")
	r, err := codec.DecodeRequest(&wire.Inbound{Method: "POST", Path: runtime.InvokePath(model, false), Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != model || len(r.System) != 1 || *r.MaxOutputTokens != 512 || r.Stop[0] != "###" {
		t.Errorf("%+v", r)
	}
	d := &wire.Diagnosis{Check: true}
	codec.CheckRequest(r, wire.EncodeOptions{}, d)
	w, err := codec.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 || !wirejson.Equal(w.Body.Flat(), body) {
		t.Errorf("%s %v %v", w.Body.Flat(), d.Issues, err)
	}
	bedrocktest.NoAllocs(t, codec, r, wire.EncodeOptions{})
	r.Stream = true
	d = &wire.Diagnosis{}
	codec.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "stream_unsupported" || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := codec.EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("a stream request encoded")
	}
	if e := codec.DecodeError(&wire.Response{Status: 424, Headers: http.Header{"X-Amzn-Errortype": {"ModelErrorException"}},
		Body: []byte(`{"message":"The model failed"}`)}); e.Kind != neutral.ErrServer || e.Origin != Name {
		t.Errorf("%+v", e)
	}
}

// A response round-trips with the members AI21 lists only; one from elsewhere is written without the
// members a chat completion object adds.
func TestResponse(t *testing.T) {
	r := bedrocktest.ResponseRoundTrip(t, codec, dialecttest.Read(t, "testdata/response.json"))
	if r.Origin != Name || r.StopReason != neutral.StopEnd || r.Parts[0].Text == "" ||
		r.Usage.InputTokens != 42 || r.Usage.OutputTokens != 19 {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	w, err := codec.EncodeResponse(&neutral.Response{ID: "r1", Model: "jamba", StopReason: neutral.StopMaxTokens,
		Parts: []neutral.Part{{Type: neutral.PartText, Text: "Earthquakes"}}, Usage: &neutral.Usage{InputTokens: 3, OutputTokens: 1, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}},
		wire.ResponseOptions{})
	want := `{"id":"r1","choices":[{"index":0,"message":{"role":"assistant","content":"Earthquakes"},"finish_reason":"length"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
	if err != nil || !wirejson.Equal(w.Body, []byte(want)) {
		t.Errorf("%s %v", w.Body, err)
	}
}
