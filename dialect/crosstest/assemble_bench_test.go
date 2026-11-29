package crosstest

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/eventstream"
	"github.com/Bowl42/modelwire/neutral"
)

// longStreams are streams of 1000 text deltas in each dialect that assembles, shaped as its upstreams
// send them.
func longStreams() map[string][]byte {
	const n = 1000
	piece := func(i int) string { return fmt.Sprintf(" word%d \\\"q\\\"", i) }
	full := func() string {
		var b strings.Builder
		for i := range n {
			b.WriteString(piece(i))
		}
		return b.String()
	}

	var an strings.Builder
	an.WriteString("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_01\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":25,\"cache_creation_input_tokens\":0,\"cache_read_input_tokens\":0,\"output_tokens\":1}}}\n\n")
	an.WriteString("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
	for i := range n {
		fmt.Fprintf(&an, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"%s\"}}\n\n", piece(i))
	}
	an.WriteString("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
	an.WriteString("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":2000}}\n\n")
	an.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")

	var ch strings.Builder
	const head = `{"id":"chatcmpl-B9MBs8CjcvOU2jLn4n570S5qMJKcT","object":"chat.completion.chunk","created":1741569952,"model":"gpt-6-sol","system_fingerprint":"fp_44709d6fcb","service_tier":"default","choices":[{"index":0,`
	ch.WriteString("data: " + head + `"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}],"usage":null,"obfuscation":"r4N7"}` + "\n\n")
	for i := range n {
		ch.WriteString("data: " + head + `"delta":{"content":"` + piece(i) + `"},"logprobs":null,"finish_reason":null}],"usage":null,"obfuscation":"a1b` + fmt.Sprint(i%7) + `"}` + "\n\n")
	}
	ch.WriteString("data: " + head + `"delta":{},"logprobs":null,"finish_reason":"stop"}],"usage":null}` + "\n\n")
	ch.WriteString(`data: {"id":"chatcmpl-B9MBs8CjcvOU2jLn4n570S5qMJKcT","object":"chat.completion.chunk","created":1741569952,"model":"gpt-6-sol","system_fingerprint":"fp_44709d6fcb","service_tier":"default","choices":[],"usage":{"prompt_tokens":25,"completion_tokens":2000,"total_tokens":2025}}` + "\n\ndata: [DONE]\n\n")

	var rs strings.Builder
	resp := func(status, output, usage string) string {
		return `{"id":"resp_01","object":"response","created_at":1756319905,"status":"` + status + `","error":null,"incomplete_details":null,"model":"gpt-6-sol","output":[` + output + `],"usage":` + usage + `}`
	}
	rs.WriteString("event: response.created\ndata: {\"type\":\"response.created\",\"response\":" + resp("in_progress", "", "null") + ",\"sequence_number\":0}\n\n")
	rs.WriteString(`event: response.output_item.added` + "\n" + `data: {"type":"response.output_item.added","output_index":0,"item":{"id":"msg_01","type":"message","status":"in_progress","role":"assistant","content":[]},"sequence_number":1}` + "\n\n")
	for i := range n {
		fmt.Fprintf(&rs, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_01\",\"output_index\":0,\"content_index\":0,\"delta\":\"%s\",\"logprobs\":[],\"obfuscation\":\"a1b%d\",\"sequence_number\":%d}\n\n", piece(i), i%7, i+2)
	}
	item := `{"id":"msg_01","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[],"logprobs":[],"text":"` + full() + `"}]}`
	rs.WriteString("event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":" + item + ",\"sequence_number\":2000}\n\n")
	rs.WriteString("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + resp("completed", item, `{"input_tokens":25,"output_tokens":2000,"total_tokens":2025}`) + ",\"sequence_number\":2001}\n\n")

	var gc strings.Builder
	const gusage = `"usageMetadata":{"promptTokenCount":25,"totalTokenCount":25,"promptTokensDetails":[{"modality":"TEXT","tokenCount":25}]},"modelVersion":"gemini-3.6-flash","responseId":"x2Uh7aBcD"}`
	for i := range n {
		gc.WriteString(`data: {"candidates":[{"content":{"parts":[{"text":"` + piece(i) + `"}],"role":"model"},"index":0}],` + gusage + "\n\n")
	}
	gc.WriteString(`data: {"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":25,"candidatesTokenCount":2000,"totalTokenCount":2025},"modelVersion":"gemini-3.6-flash","responseId":"x2Uh7aBcD"}` + "\n\n")

	var cv bytes.Buffer
	event := func(typ, payload string) {
		if err := eventstream.Write(&cv, eventstream.Message{Headers: []eventstream.Header{
			{Name: ":event-type", Value: eventstream.StringValue(typ)},
			{Name: ":content-type", Value: eventstream.StringValue("application/json")},
			{Name: ":message-type", Value: eventstream.StringValue("event")},
		}, Payload: []byte(payload)}); err != nil {
			panic(err)
		}
	}
	event("messageStart", `{"p":"abcdefghijk","role":"assistant"}`)
	for i := range n {
		event("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"`+piece(i)+`"},"p":"abcdefghijklmn"}`)
	}
	event("contentBlockStop", `{"contentBlockIndex":0,"p":"abcdefghij"}`)
	event("messageStop", `{"stopReason":"end_turn","p":"abcdefghijklmnopqrstuvw"}`)
	event("metadata", `{"usage":{"inputTokens":25,"outputTokens":2000,"totalTokens":2025},"metrics":{"latencyMs":1275},"p":"abcdefghijklmnopqrstuvwxyzABCDEF"}`)

	return map[string][]byte{
		"anthropic.messages":      []byte(an.String()),
		"bedrock.converse":        cv.Bytes(),
		"google.generate_content": []byte(gc.String()),
		"openai.chat_completions": []byte(ch.String()),
		"openai.responses":        []byte(rs.String()),
	}
}

// The long streams assemble as they accumulate, too.
func TestAssembledLongStreams(t *testing.T) {
	for name, b := range longStreams() {
		t.Run(name, func(t *testing.T) { assembledAgrees(t, chatAPI(t, name), name, b) })
	}
}

// Assembling a 1000-delta stream into a whole body: raw (AssembleRaw: the events' bytes joined, no
// decoding) against the decoding path (ReadStream, the Accumulator, EncodeResponse).
func BenchmarkAssemble(b *testing.B) {
	for name, stream := range longStreams() {
		a := chatAPI(b, name)
		up := newReplay(stream)
		b.Run(name+"/raw", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(stream)))
			for range b.N {
				raw := a.ReadRaw(up.next())
				if _, err := a.AssembleRaw(raw); err != nil {
					b.Fatal(err)
				}
				raw.Close()
			}
		})
		b.Run(name+"/decoded", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(stream)))
			for range b.N {
				s := a.ReadStream(up.next())
				var acc neutral.Accumulator
				for s.Next() {
					if err := acc.Add(s.Event()); err != nil {
						b.Fatal(err)
					}
				}
				if err := s.Err(); err != nil {
					b.Fatal(err)
				}
				r, _ := acc.Response()
				if _, _, err := a.EncodeResponse(http.Header{}, r, allLoss); err != nil {
					b.Fatal(err)
				}
				s.Close()
			}
		})
	}
}

// AssembleRaw's allocations do not grow with the number of deltas: one arena and the tree's slices,
// grown by doubling, and the body.
func TestAssembleAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("counts allocations: the race detector has sync.Pool drop what it is given")
	}
	for name, stream := range longStreams() {
		a := chatAPI(t, name)
		up := newReplay(stream)
		allocs := testing.AllocsPerRun(20, func() {
			raw := a.ReadRaw(up.next())
			if _, err := a.AssembleRaw(raw); err != nil {
				t.Fatal(err)
			}
			raw.Close()
		})
		t.Logf("%s: %.0f allocations", name, allocs)
		if allocs > 60 {
			t.Errorf("%s: %.0f allocations assembling a 1000-delta stream, want at most 60", name, allocs)
		}
	}
}
