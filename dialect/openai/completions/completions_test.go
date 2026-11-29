package completions

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// Test data, from the publishers' references (checked 2026-11-18):
//   - request_openai.json, response_reference.json, response_openai.json: the examples of
//     https://developers.openai.com/api/reference/resources/completions/methods/create; stream_openai.sse
//     is its streaming chunk example followed by a finishing chunk, an include_usage chunk carrying the
//     usage of the non-streaming example, and [DONE] (assembled).
//   - response_deepseek.json and stream_deepseek.sse: the examples of
//     https://api-docs.deepseek.com/api/create-completion; request_deepseek_fim.json is the request of
//     https://api-docs.deepseek.com/guides/fim_completion with stop, stream and stream_options added
//     as that reference documents them (assembled).
//   - request_prompts.json: a list of prompts with echo, logprobs and stop sequences, as the OpenAI
//     reference documents them (assembled).

func c() wire.Codec {
	x, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		panic(err)
	}
	return x
}

func wireRequest(body []byte) *wire.Inbound {
	return &wire.Inbound{Method: "POST", Path: Path, Body: body}
}

func TestRequests(t *testing.T) {
	r := dialecttest.RequestRoundTrip(t, c(), wireRequest(dialecttest.Read(t, "testdata/request_openai.json")), nil)
	if len(r.Messages) != 1 || r.Messages[0].Parts[0].Text != "This is a test." || *r.MaxOutputTokens != 16 || r.User != "user-1234" {
		t.Errorf("%+v", r)
	}
	if string(r.Extra.Of(Name)["suffix"]) != `"test."` {
		t.Errorf("suffix %s", r.Extra.Of(Name)["suffix"])
	}
	r = dialecttest.RequestRoundTrip(t, c(), wireRequest(dialecttest.Read(t, "testdata/request_deepseek_fim.json")), nil)
	if !r.Stream || len(r.Stop) != 1 || r.Stop[0] != "\n\n" {
		t.Errorf("%+v", r)
	}
	p, err := c().Peek(wireRequest(dialecttest.Read(t, "testdata/request_deepseek_fim.json")))
	if err != nil || p.Model != "deepseek-flash" || !p.Stream {
		t.Errorf("%+v %v", p, err)
	}
	// a list of prompts stays whole
	r = dialecttest.RequestRoundTrip(t, c(), wireRequest(dialecttest.Read(t, "testdata/request_prompts.json")), nil)
	if len(r.Messages) != 0 || len(r.Stop) != 2 {
		t.Errorf("%+v", r)
	}
}

func TestPromptAndSuffix(t *testing.T) {
	r := Prompt("deepseek-flash", "def fib(a):")
	Suffix(r, "    return fib(a-1) + fib(a-2)")
	n := 128
	r.MaxOutputTokens = &n
	d := &wire.Diagnosis{Check: true}
	c().CheckRequest(r, wire.EncodeOptions{}, d)
	w, err := c().EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || len(d.Issues) > 0 {
		t.Fatal(err, d.Issues)
	}
	jsontest.Same(t, "fim", []byte(`{"model":"deepseek-flash","prompt":"def fib(a):","suffix":"    return fib(a-1) + fib(a-2)","max_tokens":128}`), w.Body.Flat())
	if w.Path != Path || w.Method != "POST" {
		t.Errorf("%+v", w)
	}
}

func TestResponses(t *testing.T) {
	r := dialecttest.ResponseRoundTrip(t, c(), dialecttest.Read(t, "testdata/response_openai.json"), nil)
	if r.StopReason != neutral.StopMaxTokens || r.Parts[0].Text != "\n\nThis is indeed a test" || r.Usage.InputTokens != 5 || r.Usage.OutputTokens != 7 {
		t.Errorf("%+v", r)
	}
	r = dialecttest.ResponseRoundTrip(t, c(), dialecttest.Read(t, "testdata/response_reference.json"), nil)
	if r.StopReason != neutral.StopEnd || r.Extra.Of(Name)["@choice"] == nil {
		t.Errorf("%+v", r)
	}
	r = dialecttest.ResponseRoundTrip(t, c(), dialecttest.Read(t, "testdata/response_deepseek.json"), nil)
	if r.Usage.InputTokens != 12 || r.Usage.CacheReadTokens != 0 || r.Usage.OutputTokens != 4 {
		t.Errorf("%+v", r.Usage)
	}
	// DeepSeek's own finish reasons map to other and come back as they were
	body := bytes.Replace(dialecttest.Read(t, "testdata/response_deepseek.json"), []byte(`"stop"`), []byte(`"insufficient_system_resource"`), 1)
	r = dialecttest.ResponseRoundTrip(t, c(), body, nil)
	if r.StopReason != neutral.StopOther || r.StopDetail != "insufficient_system_resource" {
		t.Errorf("%+v", r)
	}
}

func TestStreams(t *testing.T) {
	for _, f := range []string{"testdata/stream_deepseek.sse", "testdata/stream_openai.sse"} {
		stream := dialecttest.Read(t, f)
		r := dialecttest.StreamRoundTrip(t, c(), stream)
		if r.Usage == nil || r.StopReason == "" || len(r.Parts) != 1 {
			t.Errorf("%s: %+v", f, r)
		}
		for _, cut := range dialecttest.Cuts(stream, 3) {
			if bytes.Contains(cut, []byte(`"finish_reason":"`)) {
				continue // ends cleanly after the finish reason
			}
			dialecttest.Truncated(t, c(), cut)
		}
	}
	r := dialecttest.Accumulate(t, dialecttest.Events(t, c(), bytes.NewReader(dialecttest.Read(t, "testdata/stream_deepseek.sse"))))
	if r.Parts[0].Text != "return a + b" || r.Usage.InputTokens != 12 || r.StopReason != neutral.StopEnd || r.ID != "79323126-3e6a-4fb3-8d99-71fb50f801fc" {
		t.Errorf("%+v", r)
	}
	// an error chunk ends the stream
	es := dialecttest.Events(t, c(), strings.NewReader("data: {\"error\":{\"message\":\"busy\",\"type\":\"server_error\"}}\n\n"))
	if len(es) != 1 || es[0].Type != neutral.EventError || es[0].Error.Message != "busy" {
		t.Errorf("%+v", es)
	}
}

func TestForeignRequests(t *testing.T) {
	// a conversation has no prompt
	a, err := wire.CodecOf[wire.Codec](anthropic.Name)
	if err != nil {
		t.Fatal(err)
	}
	r, err := a.DecodeRequest(&wire.Inbound{Method: "POST", Path: "v1/messages",
		Body: dialecttest.Read(t, "../../anthropic/testdata/request_tools.json")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c().EncodeRequest(r, wire.EncodeOptions{}); err == nil {
		t.Error("a conversation encoded as a prompt")
	}
	if d := (&wire.Diagnosis{}); true {
		c().CheckRequest(r, wire.EncodeOptions{}, d)
		if !dialecttest.Has(d, "messages", "prompt_invalid") {
			t.Errorf("a conversation: %v", d.Issues)
		}
	}
	// one user message with settings the API does not take: issues
	p := Prompt("gpt-3.5-turbo-instruct", "Say this is a test")
	p.Tools = []neutral.Tool{{Name: "f", Parameters: json.RawMessage(`{"type":"object"}`)}}
	p.Thinking = &neutral.Thinking{Mode: "enabled"}
	p.Extra.Set(anthropic.Name, "container", json.RawMessage(`"x"`))
	w, diag := dialecttest.Encode(t, c(), p, wire.EncodeOptions{})
	if len(diag.Issues) != 3 || !dialecttest.Has(diag, "tools", "field_unrepresentable") || !dialecttest.Has(diag, "extra[anthropic.messages][container]", "foreign_field") {
		t.Fatal(diag.Issues)
	}
	jsontest.Same(t, "foreign", []byte(`{"model":"gpt-3.5-turbo-instruct","prompt":"Say this is a test"}`), w.Body.Flat())
	// images are not a prompt
	p.Messages[0].Parts = append(p.Messages[0].Parts, neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{URL: "https://example.com/a.png"}})
	if _, err := c().EncodeRequest(p, wire.EncodeOptions{}); err == nil {
		t.Error("an image encoded as a prompt")
	}
	if _, d := dialecttest.Fix(t, c(), p, wire.EncodeOptions{}); !dialecttest.Has(d, "messages[0].parts[1]", "prompt_invalid") {
		t.Errorf("an image: %v", d.Issues)
	}
	// a chat response written as a completion
	cr := &neutral.Response{ID: "x", Model: "m", Parts: []neutral.Part{{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Text: "hm"}},
		{Type: neutral.PartText, Text: "hi"}}, StopReason: neutral.StopToolCall, Origin: anthropic.Name,
		Usage: &neutral.Usage{InputTokens: 3, OutputTokens: 1, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}}
	out, err := c().EncodeResponse(cr, wire.ResponseOptions{Created: 1795000000}) // the caller's clock
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Choices []struct {
			Text         string `json:"text"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			Prompt int `json:"prompt_tokens"`
		} `json:"usage"`
		Created int64 `json:"created"`
	}
	if err := json.Unmarshal(out.Body, &back); err != nil || back.Choices[0].Text != "hi" || back.Choices[0].FinishReason != "stop" ||
		back.Usage.Prompt != 3 || back.Created != 1795000000 {
		t.Errorf("%s", out.Body)
	}
}

func TestErrors(t *testing.T) {
	body := []byte(`{"error":{"message":"Insufficient Balance","type":"unknown_error","param":null,"code":"invalid_request_error"}}`)
	e := c().DecodeError(wire.JSONError(402, body))
	if e.Message != "Insufficient Balance" || e.Status != 402 || e.Origin != Name {
		t.Errorf("%+v", e)
	}
	out := c().EncodeError(e)
	if out.Status != 402 {
		t.Errorf("%d", out.Status)
	}
	if _, err := c().DecodeResponse(wire.JSONError(429, body)); err == nil {
		t.Error("an error status decoded as a response")
	}
}

// a prompt kept in Extra leaves no place for messages: the action removes them
func TestKeptPromptAndMessages(t *testing.T) {
	p := Prompt("m", "ignored")
	p.Extra.Set(Name, "prompt", json.RawMessage(`["a","b"]`))
	w, d := dialecttest.Encode(t, c(), p, wire.EncodeOptions{})
	if !dialecttest.Has(d, "messages", "messages_unrepresentable") {
		t.Errorf("issues %v", d.Issues)
	}
	jsontest.Same(t, "kept prompt", []byte(`{"model":"m","prompt":["a","b"]}`), w.Body.Flat())
}
