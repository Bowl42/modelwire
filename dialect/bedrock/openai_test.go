package bedrock

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/bedrocktest"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// openai_request.json is the InvokeModel request body of the user guide's gpt-oss example
// (model-parameters-openai.html); the guide shows no response, so openai_response.json is a chat
// completion object with the reasoning in <reasoning> tags at the start of the content, as the guide
// describes it (assembled).

func openAIEndpoint(t *testing.T) wire.Endpoint[neutral.Request, neutral.Response] {
	t.Helper()
	c, err := wire.CodecOf[wire.Endpoint[neutral.Request, neutral.Response]](OpenAIChatName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wire.CodecOf[wire.Codec](OpenAIChatName); err == nil {
		t.Error("the dialect has no documented stream, yet its codec streams")
	}
	return c
}

func TestOpenAIRequest(t *testing.T) {
	c := openAIEndpoint(t)
	body := dialecttest.Read(t, "testdata/openai_request.json")
	w := &wire.Inbound{Method: "POST", Path: "model/openai.gpt-oss-20b-1:0/invoke", Body: body}
	r, err := c.DecodeRequest(w)
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "openai.gpt-oss-20b-1:0" || len(r.System) != 1 || len(r.Messages) != 2 || *r.MaxOutputTokens != 150 {
		t.Errorf("%+v", r)
	}
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	out, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 {
		t.Fatal(err, d.Issues)
	}
	jsontest.Same(t, "request", body, out.Body.Flat())
	if out.Path != "model/openai.gpt-oss-20b-1:0/invoke" {
		t.Errorf("path %s", out.Path)
	}
	bedrocktest.NoAllocs(t, c, r, wire.EncodeOptions{})
	if p, err := c.Peek(out.Inbound()); err != nil || p.Model != "openai.gpt-oss-20b-1:0" || p.Stream {
		t.Errorf("%+v %v", p, err)
	}
	// a request from another dialect: no model in the body
	r.Extra = nil
	out, err = c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(out.Body.Flat(), &fields)
	if fields["model"] != nil || fields["messages"] == nil {
		t.Errorf("%s", out.Body.Flat())
	}
	// streams are not documented: an invalid request, which the encoder refuses
	r.Stream = true
	d = &wire.Diagnosis{}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "stream", "stream_unsupported") || d.Issues[0].Kind != wire.Invalid || len(d.Issues[0].Actions) != 0 {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := c.EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("a streamed request encoded")
	}
	// stream_options kept for the chat codec: the body has no place for it
	r.Stream = false
	r.Extra.Set("openai.chat_completions", "stream_options", json.RawMessage(`{"include_usage":true}`))
	out, d = dialecttest.Encode(t, c, r, wire.EncodeOptions{})
	if !dialecttest.Has(d, "extra[openai.chat_completions][stream_options]", "field_unrepresentable") || strings.Contains(string(out.Body.Flat()), "stream_options") {
		t.Errorf("issues %v body %s", d.Issues, out.Body.Flat())
	}
	// the body's model must be the path's
	w.Path = "model/openai.gpt-oss-120b-1:0/invoke"
	if _, err := c.DecodeRequest(w); err == nil {
		t.Error("a body naming another model decoded")
	}
}

func TestOpenAIResponse(t *testing.T) {
	c := openAIEndpoint(t)
	body := dialecttest.Read(t, "testdata/openai_response.json")
	r, err := c.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Parts) != 2 || r.Parts[0].Type != neutral.PartReasoning || r.Parts[1].Type != neutral.PartText ||
		r.Parts[1].Text[:12] != "I don't have" || r.Usage.InputTokens != 38 || r.Origin != OpenAIChatName {
		t.Fatalf("%+v", r)
	}
	out, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "response", body, out.Body)
	// text without tags stays text
	plain := &neutral.Response{ID: "x", Model: "m", Parts: []neutral.Part{{Type: neutral.PartText, Text: "<reasoning> unclosed"}}}
	out, _ = c.EncodeResponse(plain, wire.ResponseOptions{})
	back, err := c.DecodeResponse(wire.JSONResponse(out.Body))
	if err != nil || len(back.Parts) != 1 || back.Parts[0].Text != "<reasoning> unclosed" {
		t.Errorf("%+v %v", back, err)
	}
}

func TestOpenAIErrors(t *testing.T) {
	c := openAIEndpoint(t)
	wr := &wire.Response{Status: 400, Headers: http.Header{"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/"}},
		Body: []byte(`{"message":"stream must be false"}`)}
	e := c.DecodeError(wr)
	if e.Kind != neutral.ErrInvalidRequest || e.Type != "ValidationException" || e.Origin != OpenAIChatName {
		t.Errorf("%+v", e)
	}
	if _, err := c.DecodeResponse(wr); err == nil {
		t.Error("an error decoded as a response")
	}
	if out := c.EncodeError(e); out.Status != 400 {
		t.Errorf("%+v", out)
	}
}
