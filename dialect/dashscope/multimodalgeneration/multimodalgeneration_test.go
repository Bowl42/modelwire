package multimodalgeneration

// The testdata are the samples of Model Studio's pages (checked 2026-11-18): request_images.json and
// request_tools.json from https://help.aliyun.com/zh/model-studio/qwen-api-via-dashscope, response.json
// from https://help.aliyun.com/zh/model-studio/text-generation, response_vision.json from
// https://help.aliyun.com/zh/model-studio/context-cache, request_image.json and response_image.json from
// https://help.aliyun.com/zh/model-studio/text-to-image, stream_thinking.sse from
// https://help.aliyun.com/zh/model-studio/deep-thinking (the page prints each event on one line and
// elides the middle; here each field has its line), request_tools_stream.json and stream_tools.sse from
// https://www.alibabacloud.com/help/en/model-studio/qwen-function-calling. That page prints the tool call
// stream as the Java SDK's chunk objects; stream_tools.sse frames those chunks as the HTTP API's events
// (id, event and :HTTP_STATUS lines) with the HTTP field name request_id for the SDK's requestId.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/neutral"
)

func codecT(t *testing.T) wire.Codec {
	t.Helper()
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRequests(t *testing.T) {
	c := codecT(t)
	for _, f := range []string{"request_images.json", "request_tools.json", "request_image.json"} {
		w := &wire.Inbound{Method: "POST", Path: Path, Body: dialecttest.Read(t, "testdata/"+f)}
		dialecttest.RequestRoundTrip(t, c, w, nil)
	}
	w := &wire.Inbound{Method: "POST", Path: Path, Body: dialecttest.Read(t, "testdata/request_images.json")}
	r, _ := c.DecodeRequest(w)
	ps := r.Messages[0].Parts
	if len(ps) != 4 || ps[0].Type != neutral.PartImage || ps[0].Media.URL != "https://dashscope.oss-cn-beijing.aliyuncs.com/images/dog_and_girl.jpeg" ||
		ps[3].Text != "这些是什么?" {
		t.Errorf("parts %+v", ps)
	}
	w = &wire.Inbound{Method: "POST", Path: Path, Headers: http.Header{"X-Dashscope-Sse": {"enable"}},
		Body: dialecttest.Read(t, "testdata/request_tools_stream.json")}
	r = dialecttest.RequestRoundTrip(t, c, w, nil)
	if !r.Stream || r.Thinking == nil || r.Thinking.On == nil || !*r.Thinking.On || len(r.Tools) != 2 || r.Tools[1].Name != "get_current_weather" {
		t.Errorf("request %+v", r)
	}
}

func TestFrames(t *testing.T) {
	c := codecT(t)
	body := []byte(`{"model":"qwen3-vl-plus","input":{"messages":[{"role":"user","content":[
		{"video":["https://img.alicdn.com/a.jpg","https://img.alicdn.com/b.jpg"],"fps":2},{"text":"描述这段视频"}]}]}}`)
	r := dialecttest.RequestRoundTrip(t, c, &wire.Inbound{Method: "POST", Path: Path, Body: body}, nil)
	ps := r.Messages[0].Parts
	if len(ps) != 3 || ps[0].Type != neutral.PartImage || ps[0].Group == "" || ps[0].Group != ps[1].Group {
		t.Errorf("frames %+v", ps)
	}
}

func TestResponses(t *testing.T) {
	c := codecT(t)
	dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response.json"), nil)
	r := dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response_vision.json"), nil)
	u := r.Usage
	if u.InputByModality["image"] != 1249 || u.InputByModality["text"] != 43 || u.OutputByModality["text"] != 87 ||
		u.CacheReadTokens != 1152 {
		t.Errorf("usage %+v", u)
	}
	r = dialecttest.ResponseRoundTrip(t, c, dialecttest.Read(t, "testdata/response_image.json"), nil)
	if len(r.Parts) != 1 || r.Parts[0].Type != neutral.PartImage || !strings.HasPrefix(r.Parts[0].Media.URL, "https://dashscope-result-sz") ||
		r.Usage.Units["images_out"] != "1" || r.Usage.Units["images_in"].Sign() != 0 {
		t.Errorf("image %+v usage %+v", r.Parts, r.Usage)
	}
}

func TestThinkingStream(t *testing.T) {
	c := codecT(t)
	stream := dialecttest.Read(t, "testdata/stream_thinking.sse")
	r := dialecttest.StreamRoundTrip(t, c, stream)
	if len(r.Parts) != 2 || r.Parts[0].Type != neutral.PartReasoning || r.Parts[0].Reasoning.Text != "嗯，用户问“" ||
		r.Parts[1].Text != "帮助，欢迎随时告诉我！" || r.StopReason != neutral.StopEnd || r.Usage.OutputTokens != 367 {
		t.Errorf("response %+v", r)
	}
	for _, cut := range dialecttest.Cuts(stream, 2) {
		dialecttest.Truncated(t, c, cut)
	}
}

func TestToolStream(t *testing.T) {
	c := codecT(t)
	r := dialecttest.StreamRoundTrip(t, c, dialecttest.Read(t, "testdata/stream_tools.sse"))
	var call *neutral.ToolCall
	for _, p := range r.Parts {
		if p.Type == neutral.PartToolCall {
			call = p.ToolCall
		}
	}
	if call == nil || call.ID != "call_ecc41296dccc47baa01567" || call.Name != "get_current_weather" ||
		!wire.JSONEqual(call.Arguments, json.RawMessage(`{"location": "Hangzhou"}`)) || r.StopReason != neutral.StopToolCall {
		t.Errorf("call %+v response %+v", call, r)
	}
}

// A content item holds one medium: one naming two is kept whole, as it came, on every decode, and
// encodes back as it was.
func TestItemWithTwoMedia(t *testing.T) {
	c := codecT(t)
	body := []byte(`{"model":"qwen-vl-max","input":{"messages":[{"role":"user","content":[` +
		`{"image":"https://example.com/a.png","audio":"https://example.com/a.wav"},{"text":"what is this?"}]}]}}`)
	for i := 0; i < 20; i++ {
		r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if p := r.Messages[0].Parts[0]; p.Type != neutral.PartOpaque {
			t.Fatalf("decode %d: %s part", i, p.Type)
		}
	}
	dialecttest.RequestRoundTrip(t, c, &wire.Inbound{Method: "POST", Body: body}, nil)
}
