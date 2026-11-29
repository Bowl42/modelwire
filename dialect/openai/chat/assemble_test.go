package chat

import (
	"errors"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

func assemble(t *testing.T, chunks ...string) (*dialect.RawResponse, error) {
	t.Helper()
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString("data: " + c + "\n\n")
	}
	return Completions.AssembleRaw(Completions.NewRawStream(strings.NewReader(b.String())))
}

// Chunks assemble into one chat completion: members in the order they first came, each the last value
// a chunk gave it (not a later null or empty string), object chat.completion, obfuscation left out;
// choices by index whatever order their chunks come in; texts joined as written; tool calls by index,
// interleaved, their arguments joined and their index left out; logprobs' arrays joined; members the
// library does not know kept.
func TestAssembledChunks(t *testing.T) {
	r, err := assemble(t,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","system_fingerprint":null,"choices":[{"index":1,"delta":{"role":"assistant","content":"B"},"logprobs":null,"finish_reason":null}],"usage":null,"obfuscation":"abc"}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","system_fingerprint":"fp_1","choices":[{"index":0,"delta":{"role":"assistant","content":null,"refusal":null},"logprobs":{"content":[{"token":"a","logprob":-0.1}],"refusal":null},"finish_reason":null}],"usage":null,"obfuscation":"de"}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"café \"q\""},"logprobs":{"content":[{"token":"b","logprob":-0.2}]},"finish_reason":null,"later":"x"}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"f","arguments":""}}]}}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"g","arguments":"{\"y\":"}}]}}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"","function":{"arguments":"{\"x\":1}"}}]}}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"2}"}}]}},{"index":1,"delta":{"content":"👋"},"finish_reason":"stop"}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"later_member":true}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`,
		`[DONE]`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"c1","object":"chat.completion","created":1,"model":"m","system_fingerprint":"fp_1","choices":[` +
		`{"index":0,"message":{"role":"assistant","content":"café \"q\"","refusal":null,"tool_calls":[` +
		`{"id":"call_a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}},` +
		`{"id":"call_b","type":"function","function":{"name":"g","arguments":"{\"y\":2}"}}]},` +
		`"logprobs":{"content":[{"token":"a","logprob":-0.1},{"token":"b","logprob":-0.2}],"refusal":null},"finish_reason":"tool_calls","later":"x"},` +
		`{"index":1,"message":{"role":"assistant","content":"B👋"},"logprobs":null,"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7},"later_member":true}`
	if string(r.Body()) != want {
		t.Errorf("assembled:\n%s\nwant:\n%s", r.Body(), want)
	}
	if u := r.Usage(); u.InputTokens != 3 || u.OutputTokens != 4 {
		t.Errorf("usage %+v", u)
	}
}

// reasoning_details continue the block of their index, else of their id, else the last of their type;
// their text joined, their other members the last given.
func TestAssembledReasoningDetails(t *testing.T) {
	r, err := assemble(t,
		`{"id":"g","choices":[{"index":0,"delta":{"role":"assistant","reasoning_details":[{"type":"reasoning.text","text":"a","signature":null}]}}]}`,
		`{"id":"g","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.text","text":"b","signature":"s"}]}}]}`,
		`{"id":"g","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.encrypted","id":"e1","data":"x"}]}}]}`,
		`{"id":"g","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.summary","id":"e2","summary":"c"}]}}]}`,
		`{"id":"g","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.summary","id":"e2","summary":"d"}]}}]}`,
		`{"id":"g","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"g","choices":[{"index":0,"message":{"role":"assistant","reasoning_details":[` +
		`{"type":"reasoning.text","text":"ab","signature":"s"},{"type":"reasoning.encrypted","id":"e1","data":"x"},` +
		`{"type":"reasoning.summary","id":"e2","summary":"cd"}],"content":"ok"},"finish_reason":"stop"}],"object":"chat.completion"}`
	if string(r.Body()) != want {
		t.Errorf("assembled:\n%s\nwant:\n%s", r.Body(), want)
	}
}

// A stream that ends after a finish_reason without [DONE] is whole; one cut before is not; an error
// chunk is the stream's error.
func TestAssembledEnds(t *testing.T) {
	if _, err := assemble(t, `{"id":"c","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"stop"}]}`); err != nil {
		t.Errorf("no [DONE]: %v", err)
	}
	if _, err := assemble(t, `{"id":"c","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}]}`); !errors.Is(err, dialect.ErrTruncated) {
		t.Errorf("cut: %v", err)
	}
	var ne *neutral.Error
	if _, err := assemble(t, `{"id":"c","choices":[{"index":0,"delta":{"content":"x"}}]}`,
		`{"id":"c","error":{"code":429,"message":"Rate limit exceeded"},"choices":[{"index":0,"delta":{"content":""},"finish_reason":"error"}]}`); !errors.As(err, &ne) || ne.Status != 429 {
		t.Errorf("error chunk: %v", err)
	}
}

// Chunks without an object member (as some compatible APIs send) still assemble into a chat.completion
// object, the member added after the chunks' own.
func TestAssembledObjectWhereChunksHaveNone(t *testing.T) {
	r, err := assemble(t, `{"id":"c","model":"m","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"stop"}]}`, `[DONE]`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"c","model":"m","choices":[{"index":0,"message":{"content":"x"},"finish_reason":"stop"}],"object":"chat.completion"}`
	if string(r.Body()) != want {
		t.Errorf("assembled:\n%s\nwant:\n%s", r.Body(), want)
	}
}

// A member named with other escapes in a later chunk is the same member: the message's text, a tool
// call's arguments and a legacy function_call's arguments are joined whatever the spelling of their
// keys, and written with the first.
func TestAssembledKeySpellings(t *testing.T) {
	r, err := assemble(t,
		`{"id":"c","choices":[{"index":0,"delta":{"role":"assistant","content":"A"}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"\u0063ontent":"B"}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"content":"C"}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"cont\u0065nt":"D"}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"f","arguments":"{\"x\""}}]}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"\u0061rguments":":1"}}]}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":"ABCD","tool_calls":[` +
		`{"id":"call_a","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]},"finish_reason":"tool_calls"}],"object":"chat.completion"}`
	if string(r.Body()) != want {
		t.Errorf("assembled:\n%s\nwant:\n%s", r.Body(), want)
	}
}

// The legacy single call (delta.function_call) is merged as tool calls are: its name from the first
// chunk, its arguments joined across chunks.
func TestAssembledFunctionCall(t *testing.T) {
	r, err := assemble(t,
		`{"id":"c","choices":[{"index":0,"delta":{"role":"assistant","content":null,"function_call":{"name":"get_weather","arguments":""}}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"function_call":{"arguments":"{\"city\":"}}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{"function_call":{"\u0061rguments":"\"Oslo\"}"}}}]}`,
		`{"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"function_call"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":null,` +
		`"function_call":{"name":"get_weather","arguments":"{\"city\":\"Oslo\"}"}},"finish_reason":"function_call"}],"object":"chat.completion"}`
	if string(r.Body()) != want {
		t.Errorf("assembled:\n%s\nwant:\n%s", r.Body(), want)
	}
}
