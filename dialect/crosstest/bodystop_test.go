package crosstest

import (
	"net/http"
	"os"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// A whole answer's stop, read from its bytes (RawResponse.Stop), is its decoding's, on every response
// sample of every chat dialect.
func TestBodyStop(t *testing.T) {
	for _, d := range chats(t) {
		raw, err := dialect.Lookup[interface {
			ScanResponse(body []byte, opts ...dialect.ReadOption) (*dialect.RawResponse, error)
		}](d.name)
		if err != nil {
			continue
		}
		a := chatAPI(t, d.name)
		for _, f := range d.responses {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			want, err := a.DecodeResponse(http.Header{}, b)
			if err != nil {
				t.Fatalf("%s %s: %v", d.name, f, err)
			}
			r, err := raw.ScanResponse(b)
			if err != nil {
				t.Fatalf("%s %s: %v", d.name, f, err)
			}
			if r.Stop() != want.StopReason || want.StopDetail != "" && string(r.StopDetail()) != want.StopDetail && r.StopDetail() != nil {
				t.Errorf("%s %s: stop %q %q, decoded %q %q", d.name, f, r.Stop(), r.StopDetail(), want.StopReason, want.StopDetail)
			}
		}
	}
}

// The stops a decoder reads from more than one member, or from what is not the answer's, read from a
// body's bytes as the decoder reads them.
func TestBodyStopEdges(t *testing.T) {
	cases := []struct{ dialect, body string }{
		{"google.generate_content", `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get","args":{}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`},
		{"google.generate_content", `{"promptFeedback":{"blockReason":"OTHER"},"usageMetadata":{"promptTokenCount":1,"totalTokenCount":1}}`},
		{"google.generate_content", `{"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]},"finishReason":"MAX_TOKENS"},{"content":{"role":"model","parts":[{"text":"b"}]},"finishReason":"STOP"}]}`},
		{"openai.responses", `{"id":"r","object":"response","created_at":1,"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"model":"m","output":[{"id":"m1","type":"message","status":"incomplete","role":"assistant","content":[{"type":"output_text","text":"a","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
		{"openai.responses", `{"id":"r","object":"response","created_at":1,"status":"completed","model":"m","output":[{"id":"m1","type":"message","status":"completed","role":"assistant","content":[{"type":"refusal","refusal":"no"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`},
		{"openai.chat_completions", `{"id":"c","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"a"},"finish_reason":"length"},{"index":1,"message":{"role":"assistant","content":"b"},"finish_reason":"stop"}]}`},
		{"openai.responses", `{"id":"r","object":"response","created_at":1,"status":"completed","model":"m","output":[{"id":"m1","role":"assistant","content":[{"type":"refusal","refusal":"no"}]}]}`},
		{"google.generate_content", `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}},"functionCall":{"name":"g","args":{}}}]},"finishReason":"STOP"}]}`},
		{"dashscope.text_generation", `{"output":{"text":"a","finish_reason":"length"},"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2},"request_id":"r"}`},
		{"dashscope.text_generation", `{"output":{"finish_reason":"length","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"a"}}]},"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2},"request_id":"r"}`},
		{"google.interactions", `{"id":"i","object":"interaction","model":"m","status":"failed","errors":[{"code":"safety","message":"x"}],"steps":[]}`},
	}
	for _, c := range cases {
		raw, err := dialect.Lookup[interface {
			ScanResponse(body []byte, opts ...dialect.ReadOption) (*dialect.RawResponse, error)
		}](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		want, err := chatAPI(t, c.dialect).DecodeResponse(http.Header{}, []byte(c.body))
		if err != nil {
			t.Fatalf("%s %s: %v", c.dialect, c.body, err)
		}
		r, err := raw.ScanResponse([]byte(c.body))
		if err != nil {
			t.Fatalf("%s %s: %v", c.dialect, c.body, err)
		}
		if r.Stop() != want.StopReason {
			t.Errorf("%s %.60s: stop %q %q, decoded %q %q", c.dialect, c.body, r.Stop(), r.StopDetail(), want.StopReason, want.StopDetail)
		}
	}
}

// A stop word written with escapes is the word, and a Gemini part with two data members is no call, as
// the decoder reads them, in a body and in a stream alike.
func TestStopEscapedAndOpaque(t *testing.T) {
	bodies := []struct{ dialect, body string }{
		{"openai.chat_completions", `{"id":"c","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"a"},"finish_reason":"le\u006egth"}]}`},
		{"anthropic.messages", `{"id":"m","type":"message","role":"assistant","model":"x","content":[{"type":"text","text":"a"}],"stop_reason":"max\u005ftokens","usage":{"input_tokens":1,"output_tokens":1}}`},
		{"google.generate_content", `{"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]},"finishReason":"MAX\u005fTOKENS"}]}`},
		{"google.generate_content", `{"candidates":[{"content":{"role":"model","parts":[{"text":"a","functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}]}`},
		{"dashscope.text_generation", `{"output":{"text":"a","finish_reason":"le\u006egth"},"request_id":"r"}`},
	}
	for _, c := range bodies {
		raw, err := dialect.Lookup[interface {
			ScanResponse(body []byte, opts ...dialect.ReadOption) (*dialect.RawResponse, error)
		}](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		want, err := chatAPI(t, c.dialect).DecodeResponse(http.Header{}, []byte(c.body))
		if err != nil {
			t.Fatal(err)
		}
		if r, err := raw.ScanResponse([]byte(c.body)); err != nil || r.Stop() != want.StopReason {
			t.Errorf("%s %.70s: stop %v (%v), decoded %q", c.dialect, c.body, r.Stop(), err, want.StopReason)
		}
	}
	gem := func(b string) string { return "data: " + b + "\n\n" }
	streams := []struct{ dialect, stream string }{
		{"openai.chat_completions", `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"le\u006egth"}]}` + "\n\ndata: [DONE]\n\n"},
		{"google.generate_content", gem(`{"candidates":[{"content":{"role":"model","parts":[{"text":"a","functionCall":{"name":"f","args":{}}}]},"finishReason":"STOP"}]}`)},
		{"google.generate_content", gem(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"f","args":{}},"functionCall":{"name":"g","args":{}}}]},"finishReason":"STOP"}]}`)},
		{"openai.responses", "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":0,\"response\":{\"id\":\"r\",\"object\":\"response\",\"created_at\":1,\"status\":\"completed\",\"model\":\"m\",\"output\":[{\"id\":\"m1\",\"role\":\"assistant\",\"content\":[{\"type\":\"refusal\",\"refusal\":\"no\"}]}]}}\n\n"},
	}
	for _, c := range streams {
		raw, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		want := accumulated(t, chatAPI(t, c.dialect), []byte(c.stream))
		facts, rs := rawFacts(raw, []byte(c.stream))
		var stop neutral.StopReason
		calls := false
		for _, f := range facts {
			if f.Stop != "" {
				stop = f.Stop
			}
			calls = calls || f.ToolCall
		}
		wantCalls := false
		for _, p := range want.Parts {
			wantCalls = wantCalls || p.Type == neutral.PartToolCall
		}
		if rs.Err() != nil || stop != want.StopReason || calls != wantCalls {
			t.Errorf("%s: stop %q, calls %v (%v); decoded %q", c.dialect, stop, calls, rs.Err(), want.StopReason)
		}
	}
}
