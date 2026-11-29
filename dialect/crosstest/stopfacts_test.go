package crosstest

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A stream's Facts say why its answer stopped and where its tool calls start as its decoding does: the
// last stop an event gives is the accumulated response's StopReason, and events are marked ToolCall where it has tool calls, one event for one call or more. Read on every sample of
// every chat dialect and on the fixture, with each stop reason, encoded as each dialect's stream.
func TestStopFacts(t *testing.T) {
	cs := chats(t)
	sources := map[string][]neutral.Event{}
	fixture := richResponse()
	fixture.Job = nil
	var plain neutral.Response // the fixture without its freeform tool call, which not every dialect has
	plain = *fixture
	plain.Parts = nil
	for _, p := range fixture.Parts {
		if p.ToolCall == nil || !p.ToolCall.Freeform {
			plain.Parts = append(plain.Parts, p)
		}
	}
	text := plain
	text.Parts = nil
	for _, p := range plain.Parts {
		if p.ToolCall == nil && p.Type == neutral.PartText {
			text.Parts = append(text.Parts, p)
		}
	}
	sources["fixture tool_call"] = streamOf(&plain)
	for _, r := range []neutral.StopReason{neutral.StopEnd, neutral.StopMaxTokens, neutral.StopContentFilter} {
		x := text
		x.StopReason, x.StopDetail = r, ""
		sources["fixture "+string(r)] = streamOf(&x)
	}
	for _, from := range cs {
		for _, s := range from.chatDialect.streams {
			es, err := events(from.streams.NewEventDecoder(bytes.NewReader(streamBytes(t, s)), wire.StreamContext{}))
			if err != nil {
				t.Fatal(err)
			}
			sources[from.name+" "+s.file] = es
		}
	}
	for _, to := range cs {
		if to.streams == nil {
			continue
		}
		raw, err := dialect.Lookup[rawReading](to.name)
		if err != nil {
			continue // a dialect read whole only
		}
		a := chatAPI(t, to.name)
		check := func(src string, b []byte) {
			t.Helper()
			want := accumulated(t, a, b)
			facts, rs := rawFacts(raw, b)
			if err := rs.Err(); errors.Is(err, errors.ErrUnsupported) {
				return // a dialect whose streams are not forwarded
			} else if err != nil {
				t.Errorf("%s <- %s: %v", to.name, src, err)
				return
			}
			var stop neutral.StopReason
			calls := 0
			for _, f := range facts {
				if f.Stop != "" {
					stop = f.Stop
				}
				if f.ToolCall {
					calls++
				}
			}
			wantCalls := 0
			for _, p := range want.Parts {
				if p.Type == neutral.PartToolCall {
					wantCalls++
				}
			}
			if stop != want.StopReason || (calls > 0) != (wantCalls > 0) || calls > wantCalls {
				t.Errorf("%s <- %s: stop %q, %d tool calls; decoded %q, %d", to.name, src, stop, calls, want.StopReason, wantCalls)
			}
		}
		for _, s := range to.chatDialect.streams {
			check(s.file, streamBytes(t, s))
		}
		for src, es := range sources {
			var buf bytes.Buffer
			enc := to.streams.NewEventEncoder(&buf, wire.ResponseOptions{Model: model(t, to.model, to.name)}, wire.Events)
			failed := false
			for _, e := range es {
				failed = failed || enc.Write(e) != nil
			}
			if failed || enc.Close() != nil {
				continue
			}
			check(src, buf.Bytes())
		}
	}
}

// The stops a decoder takes where a stream gives more than one, or gives one with what is not the
// answer's: the last stop the events give, and their tool calls, are the decoding's.
func TestStopFactsEdges(t *testing.T) {
	chunk := func(choices string) string {
		return `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[` + choices + `]}` + "\n\n"
	}
	gem := func(body string) string { return "data: " + body + "\n\n" }
	ds := func(output string) string {
		return "id:1\nevent:result\n:HTTP_STATUS/200\ndata:{\"output\":" + output + `,"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2},"request_id":"r"}` + "\n\n"
	}
	cases := []struct{ dialect, name, stream string }{
		{"openai.chat_completions", "tool calls, then stop", chunk(`{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get","arguments":"{}"}}]},"finish_reason":null}`) +
			chunk(`{"index":0,"delta":{},"finish_reason":"stop"}`) + "data: [DONE]\n\n"},
		{"openai.chat_completions", "another choice's stop first", chunk(`{"index":0,"delta":{"role":"assistant","content":"a"},"finish_reason":null},{"index":1,"delta":{"role":"assistant","content":"b"},"finish_reason":null}`) +
			chunk(`{"index":1,"delta":{},"finish_reason":"length"}`) + chunk(`{"index":0,"delta":{},"finish_reason":"stop"}`) + "data: [DONE]\n\n"},
		{"openai.chat_completions", "another choice's call", chunk(`{"index":0,"delta":{"role":"assistant","content":"a"},"finish_reason":null},{"index":1,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get","arguments":"{}"}}]},"finish_reason":null}`) +
			chunk(`{"index":0,"delta":{},"finish_reason":"stop"},{"index":1,"delta":{},"finish_reason":"tool_calls"}`) + "data: [DONE]\n\n"},
		{"openai.chat_completions", "chunks of another choice remembered", chunk(`{"index":0,"delta":{"content":"hi"},"finish_reason":null}`) +
			strings.Repeat(chunk(`{"index":1,"delta":{"tool_calls":[{"index":0,"id":"c","type":"function","function":{"name":"get","arguments":"a"}}]},"finish_reason":null}`), 10) +
			chunk(`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c","type":"function","function":{"name":"get","arguments":"b"}}]},"finish_reason":null}`) +
			strings.Repeat(chunk(`{"index":1,"delta":{},"finish_reason":"length"}`), 3) + chunk(`{"index":0,"delta":{},"finish_reason":"length"}`) + "data: [DONE]\n\n"},
		{"google.generate_content", "another candidate's finish", gem(`{"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]},"index":0},{"finishReason":"MAX_TOKENS","index":1}]}`) +
			gem(`{"candidates":[{"content":{"role":"model","parts":[{"text":"b"}]},"finishReason":"STOP","index":0}]}`)},
		{"google.generate_content", "a block and a finish in one chunk", gem(`{"promptFeedback":{"blockReason":"OTHER"},"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]},"finishReason":"STOP"}]}`)},
		{"google.generate_content", "a block, then a finish", gem(`{"promptFeedback":{"blockReason":"OTHER"}}`) +
			gem(`{"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]},"finishReason":"STOP"}]}`)},
		{"google.generate_content", "a call after the finish in the chunk", gem(`{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"name":"get","args":{"a":1}}}]}}]}`)},
		{"google.generate_content", "a finish, then a call", gem(`{"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]},"finishReason":"STOP","index":0}]}`) +
			gem(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get","args":{}}}]},"index":0}]}`)},
		{"google.generate_content", "a call, then a finish", gem(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get","args":{"a":1}}}]}}]}`) +
			gem(`{"candidates":[{"content":{"role":"model","parts":[{"text":""}]},"finishReason":"STOP"}]}`)},
		{"dashscope.multimodal_generation", "another choice's stop", ds(`{"choices":[{"finish_reason":"null","message":{"role":"assistant","content":"a"}},{"finish_reason":"length","message":{"role":"assistant","content":"b"}}]}`) +
			ds(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"c"}}]}`)},
		{"dashscope.text_generation", "the output's stop with choices", ds(`{"finish_reason":"length","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"a"}}]}`)},
		{"openai.responses", "a text that says refusal",
			"event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"r\",\"object\":\"response\",\"created_at\":1,\"status\":\"in_progress\",\"model\":\"m\",\"output\":[]}}\n\n" +
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":1,\"response\":{\"id\":\"r\",\"object\":\"response\",\"created_at\":1,\"status\":\"completed\",\"model\":\"m\",\"output\":[{\"id\":\"m1\",\"type\":\"message\",\"status\":\"completed\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"refusal\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n"},
		{"google.interactions", "a completion without a status",
			"event: interaction.created\ndata: {\"interaction\":{\"id\":\"i\",\"status\":\"in_progress\",\"object\":\"interaction\",\"model\":\"m\"},\"event_type\":\"interaction.created\"}\n\n" +
				"event: interaction.completed\ndata: {\"interaction\":{\"id\":\"i\",\"object\":\"interaction\",\"model\":\"m\"},\"event_type\":\"interaction.completed\"}\n\n"},
	}
	for _, c := range cases {
		raw, err := dialect.Lookup[rawReading](c.dialect)
		if err != nil {
			t.Fatal(err)
		}
		want := accumulated(t, chatAPI(t, c.dialect), []byte(c.stream))
		facts, rs := rawFacts(raw, []byte(c.stream))
		if err := rs.Err(); err != nil {
			t.Errorf("%s %s: %v", c.dialect, c.name, err)
			continue
		}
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
		if stop != want.StopReason || calls != wantCalls {
			t.Errorf("%s %s: stop %q, tool calls %v; decoded %q, %v", c.dialect, c.name, stop, calls, want.StopReason, wantCalls)
		}
	}
}
