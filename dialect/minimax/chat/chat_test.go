package chat

// Fixtures are copied from https://platform.minimax.io/docs/api-reference/text-post.md: the Image request
// example on a served model with the schema's other fields (request.json), the Request response example
// (response.json) and the Stream example (stream.txt).

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequest(t *testing.T) {
	r := dialecttest.RequestRoundTrip(t, codec{}, &wire.Inbound{Method: "POST", Path: Path, Body: read(t, "request.json")}, nil)
	if !r.Stream || len(r.Tools) != 1 || len(r.Messages) != 1 || r.Messages[0].Parts[1].Type != neutral.PartImage {
		t.Errorf("%+v", r)
	}
	w, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if w.Path != Path {
		t.Error(w.Path)
	}
}

func TestResponse(t *testing.T) {
	body := read(t, "response.json")
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage.InputTokens != 26 || r.Usage.ReasoningTokens != 214 || len(r.Parts) != 2 {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "response", body, openAIDefaults(t, w.Body))
	// a failure with HTTP 200
	_, err = codec{}.DecodeResponse(wire.JSONResponse([]byte(`{"id":"","choices":null,"base_resp":{"status_code":1002,"status_msg":"rate limit"}}`)))
	if e, ok := err.(*neutral.Error); !ok || e.Kind != neutral.ErrRateLimit || e.Code != "1002" {
		t.Errorf("%v", err)
	}
	ew := codec{}.EncodeError(&neutral.Error{Kind: neutral.ErrAuthentication, Message: "invalid api key"})
	jsontest.Same(t, "error", []byte(`{"base_resp":{"status_code":1004,"status_msg":"invalid api key"}}`), ew.Body)
}

func TestStream(t *testing.T) {
	stream := read(t, "stream.txt")
	evs := dialecttest.Events(t, codec{}, bytes.NewReader(stream))
	resp := dialecttest.Accumulate(t, evs)
	if resp.StopReason != neutral.StopEnd || resp.Usage == nil || len(resp.Parts) != 1 ||
		resp.Parts[0].Text != "OkayHello! How can I assist you today?" {
		t.Fatalf("%+v", resp)
	}
	var buf bytes.Buffer
	enc := codec{}.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range evs {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("[DONE]")) || !bytes.Contains(buf.Bytes(), []byte(`"object":"chat.completion"`)) ||
		!bytes.Contains(buf.Bytes(), []byte(`"base_resp"`)) {
		t.Errorf("%s", buf.Bytes())
	}
	again := dialecttest.Accumulate(t, dialecttest.Events(t, codec{}, bytes.NewReader(buf.Bytes())))
	if again.Parts[0].Text != resp.Parts[0].Text || again.StopReason != resp.StopReason {
		t.Errorf("%+v", again)
	}
	for _, cut := range dialecttest.Cuts(stream, 3) {
		dialecttest.Truncated(t, codec{}, cut)
	}
	// a failure inside the stream
	d := codec{}.NewEventDecoder(bytes.NewReader([]byte("data: {\"base_resp\":{\"status_code\":1027,\"status_msg\":\"output new_sensitive\"}}\n\n")), wire.StreamContext{})
	e, err := d.Next()
	if err != nil || e.Type != neutral.EventError || e.Error.Code != "1027" {
		t.Fatalf("%+v %v", e, err)
	}
	if _, err := d.Next(); err != io.EOF {
		t.Error(err)
	}
}

func TestCrossDialect(t *testing.T) {
	ac, _ := wire.CodecOf[wire.Codec](anthropic.Name)
	r, err := ac.DecodeRequest(&wire.Inbound{Body: read(t, "../../../anthropic/testdata/request_tools.json")})
	if err != nil {
		t.Fatal(err)
	}
	r.Model = "MiniMax-M3"
	w, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || len(back.Messages) == 0 || w.Path != Path {
		t.Fatal(err, w.Path)
	}
}

// openAIDefaults drops the fields the Chat Completions codec writes with OpenAI's defaults (refusal,
// annotations, logprobs), which MiniMax leaves out.
func openAIDefaults(t *testing.T, b []byte) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, c := range m["choices"].([]any) {
		c := c.(map[string]any)
		if c["logprobs"] == nil {
			delete(c, "logprobs")
		}
		msg := c["message"].(map[string]any)
		if msg["refusal"] == nil {
			delete(msg, "refusal")
		}
		if a, ok := msg["annotations"].([]any); ok && len(a) == 0 {
			delete(msg, "annotations")
		}
	}
	out, _ := json.Marshal(m)
	return out
}
