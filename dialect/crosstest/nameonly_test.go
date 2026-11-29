package crosstest

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
)

// A tool call's start is Visible by its name, NameOnly where nothing else of it is seen yet: its
// arguments come later, or come with it.
func TestToolCallNameOnly(t *testing.T) {
	sse := func(evs ...string) string { return strings.Join(evs, "") }
	cases := []struct {
		dialect, stream string
		want            []bool // per event: ToolCall, NameOnly
	}{
		{"anthropic.messages", sse(
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"get\",\"input\":{}}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"a\\\":1}\"}}\n\n"),
			[]bool{true, true, false, false}},
		{"openai.chat_completions", sse(
			`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get","arguments":""}}]},"finish_reason":null}]}`+"\n\n",
			`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get","arguments":"{\"a\":1}"}}]},"finish_reason":null}]}`+"\n\n",
			`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":" "}}]},"finish_reason":null}]}`+"\n\n"),
			[]bool{true, true, true, false, false, false}},
		{"openai.responses", sse(
			"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_1\",\"name\":\"get\",\"arguments\":\"\"}}\n\n",
			"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"fc_1\",\"output_index\":0,\"delta\":\"{\\\"a\\\"\"}\n\n"),
			[]bool{true, true, false, false}},
		{"google.generate_content", sse(
			`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get","args":{}}}]}}]}`+"\n\n",
			`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get","args":{"a":1}}}]}}]}`+"\n\n"),
			[]bool{true, true, true, false}},
	}
	for _, c := range cases {
		a, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		raw := a.NewRawStream(strings.NewReader(c.stream))
		i := 0
		for raw.Next() {
			f := raw.Facts()
			if 2*i+1 >= len(c.want) {
				t.Fatalf("%s: more events than expected", c.dialect)
			}
			if f.ToolCall != c.want[2*i] || f.NameOnly != c.want[2*i+1] || f.NameOnly && !f.Visible {
				t.Errorf("%s event %d: tool call %v name only %v visible %v, want %v %v", c.dialect, i, f.ToolCall, f.NameOnly, f.Visible, c.want[2*i], c.want[2*i+1])
			}
			i++
		}
		if 2*i != len(c.want) {
			t.Errorf("%s: %d events (%v)", c.dialect, i, raw.Err())
		}
	}
}
