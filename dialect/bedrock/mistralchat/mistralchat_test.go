package mistralchat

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

// Samples: assembled from the request and response shapes and the examples of
// model-parameters-mistral-chat-completion.html (the messages, tool, tool call and tool result are the
// page's own; the system message, max_tokens and temperature are added).

const model = "mistral.mistral-large-2407-v1:0"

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

func TestRequest(t *testing.T) {
	c := registered(t)
	w := &wire.Inbound{Method: "POST", Path: runtime.InvokePath(model, false), Body: dialecttest.Read(t, "testdata/request.json")}
	r, err := c.DecodeRequest(w)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.System) != 1 || len(r.Messages) != 3 || r.Messages[2].Role != neutral.RoleTool || r.ToolChoice.Mode != neutral.ToolAuto ||
		r.Messages[1].Parts[0].ToolCall.Name != "top_song" || len(r.Tools) != 1 {
		t.Fatalf("%+v", r)
	}
	d := &wire.Diagnosis{Check: true}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	out, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 || !jsonEqual(out.Body.Flat(), w.Body) {
		t.Errorf("%s %v %v", out.Body.Flat(), d.Issues, err)
	}
	bedrocktest.NoAllocs(t, c, r, wire.EncodeOptions{})
	// a named tool choice: the body asks for any tool call instead (the action's set), texts go joined
	named := *r
	named.ToolChoice = &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: "top_song"}
	named.System = append(append([]neutral.Part(nil), r.System...), neutral.Part{Type: neutral.PartText, Text: " Be brief."})
	out, d = dialecttest.Encode(t, c, &named, wire.EncodeOptions{})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "tool_choice", "tool_choice_unrepresentable") || !dialecttest.Has(d, "system[1]", "text_joined") ||
		!bytes.Contains(out.Body.Flat(), []byte(`"tool_choice":"any"`)) || !bytes.Contains(out.Body.Flat(), []byte(` Be brief."`)) {
		t.Errorf("%s %v", out.Body.Flat(), d.Issues)
	}
	if named.ToolChoice.Mode != neutral.ToolNamed || len(named.System) != 2 {
		t.Error("the request changed")
	}
	r.Stream = true
	d = &wire.Diagnosis{}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "stream_unsupported" || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("issues %v", d.Issues)
	}
	if _, err := c.EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("a stream request encoded")
	}
}

func TestResponse(t *testing.T) {
	c := registered(t)
	body := dialecttest.Read(t, "testdata/response.json")
	r, err := c.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	if r.StopReason != neutral.StopToolCall || len(r.Parts) != 1 || r.Parts[0].ToolCall.ID != "v6RMMiRlT7ygYkT4uULjtg" {
		t.Fatalf("%+v", r)
	}
	out, err := c.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil || !jsonEqual(out.Body, body) {
		t.Errorf("%s %v", out.Body, err)
	}
}

func TestErrors(t *testing.T) {
	w := registered(t).EncodeError(&neutral.Error{Kind: neutral.ErrRateLimit, Message: "slow down"})
	if w.Status != 429 || w.Headers.Get("X-Amzn-Errortype") != "ThrottlingException" {
		t.Errorf("%+v", w)
	}
}

func jsonEqual(a, b []byte) bool { return wirejson.Equal(a, b) }
