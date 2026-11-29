package crosstest

import (
	"testing"

	"github.com/Bowl42/modelwire/dialect"
)

// A member named twice in one object is read as a decoder reads it: the last holds, a null too. So for
// the usage, the end, the stop, an error and the model, in streams and in whole answers. (An event's
// type is read from its first member where it is first: an event naming it twice is no case here.)
func TestDuplicateKeysLastHolds(t *testing.T) {
	sse := func(events ...string) []byte {
		var b []byte
		for _, e := range events {
			b = append(b, "data: "+e+"\n\n"...)
		}
		return b
	}
	anthropic := func(delta string) []byte {
		return []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\"," +
			"\"model\":\"x\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n" +
			"event: message_delta\ndata: " + delta + "\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}
	for _, c := range []struct {
		name, dialect string
		body          []byte
		in, out       int
		complete      bool // Complete or Terminal
		stop          string
		failed        bool
	}{
		{"anthropic usage twice", "anthropic.messages",
			anthropic(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7},"usage":{"output_tokens":900}}`),
			5, 900, true, "end", false},
		{"anthropic usage then null", "anthropic.messages",
			anthropic(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7},"usage":null}`),
			5, 1, true, "end", false},
		{"chat usage twice", "openai.chat_completions", sse(
			`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`,
			`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3},`+
				`"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`, `[DONE]`),
			10, 20, true, "end", false},
		{"chat choices twice", "openai.chat_completions", sse(
			`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],` +
				`"choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}]}`),
			0, 0, false, "", false},
		{"chat finish_reason twice", "openai.chat_completions", sse(
			`{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"stop","finish_reason":null}]}`),
			0, 0, false, "", false},
		{"gemini error then null", "google.generate_content", sse(
			`{"error":{"code":500},"error":null,"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP","index":0}],` +
				`"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4,"totalTokenCount":7}}`),
			3, 4, true, "end", false},
		{"gemini candidates twice", "google.generate_content", sse(
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP","index":0}],` +
				`"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"index":0}]}`),
			0, 0, false, "", false},
		{"gemini finishReason then null", "google.generate_content", sse(
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP","finishReason":null,"index":0}]}`),
			0, 0, false, "", false},
	} {
		raw, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		rs := raw.ReadRaw(upstream(c.body))
		complete, failed, stop := false, false, ""
		for rs.Next() {
			f := rs.Facts()
			complete, failed = complete || f.Complete || f.Terminal, failed || f.Error != nil
			if f.Stop != "" {
				stop = string(f.Stop)
			}
		}
		u := rs.Usage()
		if u.InputTokens != c.in || u.OutputTokens != c.out || complete != c.complete || stop != c.stop || failed != c.failed {
			t.Errorf("%s: usage %d/%d complete %v stop %q failed %v; want %d/%d %v %q %v", c.name, u.InputTokens, u.OutputTokens,
				complete, stop, failed, c.in, c.out, c.complete, c.stop, c.failed)
		}
	}

	// whole answers: the usage and the model are the last ones named
	for _, c := range []struct{ dialect, body, model string }{
		{"openai.chat_completions", `{"id":"c","object":"chat.completion","model":"a","model":"b","choices":[{"index":0,"message":{"role":"assistant","content":"x"},` +
			`"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3},"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`, "b"},
		{"anthropic.messages", `{"id":"m","type":"message","role":"assistant","model":"a","content":[{"type":"text","text":"x"}],"stop_reason":"end_turn",` +
			`"usage":{"input_tokens":1,"output_tokens":2},"model":"b","usage":{"input_tokens":10,"output_tokens":20}}`, "b"},
	} {
		raw, err := dialect.Lookup[interface {
			ScanResponse(body []byte, opts ...dialect.ReadOption) (*dialect.RawResponse, error)
		}](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		r, err := raw.ScanResponse([]byte(c.body))
		if err != nil {
			t.Fatalf("%s: %v", c.dialect, err)
		}
		if u := r.Usage(); u.InputTokens != 10 || u.OutputTokens != 20 || string(r.Model()) != c.model {
			t.Errorf("%s: usage %d/%d model %s", c.dialect, u.InputTokens, u.OutputTokens, r.Model())
		}
	}
}
