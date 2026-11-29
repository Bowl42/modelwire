package crosstest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/patch"
)

// deltaStream is a stream of a dialect as its API sends it, with n text deltas, each its own: Responses'
// deltas carry their sequence_number and an obfuscation string of random length, as OpenAI's do; the
// Messages deltas their text.
func deltaStream(name string, n int) []byte {
	var b strings.Builder
	ev := func(typ, data string) { fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", typ, data) }
	switch name {
	case "openai.responses":
		resp := `{"id":"resp_1","object":"response","created_at":1,"status":"in_progress","model":"gpt-6-sol","output":[],"usage":null}`
		ev("response.created", `{"type":"response.created","sequence_number":0,"response":`+resp+`}`)
		ev("response.in_progress", `{"type":"response.in_progress","sequence_number":1,"response":`+resp+`}`)
		ev("response.output_item.added", `{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"msg_1","type":"message","status":"in_progress","content":[],"role":"assistant"}}`)
		ev("response.content_part.added", `{"type":"response.content_part.added","sequence_number":3,"item_id":"msg_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":""}}`)
		seq := 4
		for i := range n {
			ev("response.output_text.delta", fmt.Sprintf(`{"type":"response.output_text.delta","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"word%d\\n\\u4f60 ","logprobs":[],"obfuscation":"%s"}`,
				seq, i, strings.Repeat("x", 3+i%11)))
			seq++
		}
		ev("response.output_text.done", fmt.Sprintf(`{"type":"response.output_text.done","sequence_number":%d,"item_id":"msg_1","output_index":0,"content_index":0,"text":"...","logprobs":[]}`, seq))
		ev("response.output_item.done", fmt.Sprintf(`{"type":"response.output_item.done","sequence_number":%d,"output_index":0,"item":{"id":"msg_1","type":"message","status":"completed","content":[],"role":"assistant"}}`, seq+1))
		ev("response.completed", fmt.Sprintf(`{"type":"response.completed","sequence_number":%d,"response":{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-6-sol","output":[],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":%d,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":%d}}}`, seq+2, n, n+10))
	case "openai.responses/mixed":
		// a reasoning item, a message and a function call, each with OpenAI's long ids, their deltas
		// interleaved as items follow one another
		resp := `{"id":"resp_0d9fa8a3f6e4c2b80068a1b2c3d4e5f6a7b8c9d0e1f2a3b4","object":"response","created_at":1,"status":"in_progress","model":"gpt-6-sol","output":[],"usage":null}`
		ev("response.created", `{"type":"response.created","sequence_number":0,"response":`+resp+`}`)
		seq := 1
		items := []struct{ id, typ, delta, added string }{
			{"rs_0d9fa8a3f6e4c2b80068a1b2c3d4e5f6a7b8c9d0e1f2a3b4", "reasoning", "response.reasoning_summary_text.delta", `{"id":"%s","type":"reasoning","summary":[]}`},
			{"msg_0d9fa8a3f6e4c2b80068a1b2c3d4e5f6a7b8c9d0e1f2a3b5", "message", "response.output_text.delta", `{"id":"%s","type":"message","status":"in_progress","content":[],"role":"assistant"}`},
			{"fc_0d9fa8a3f6e4c2b80068a1b2c3d4e5f6a7b8c9d0e1f2a3b6", "function_call", "response.function_call_arguments.delta", `{"id":"%s","type":"function_call","status":"in_progress","arguments":"","call_id":"call_x","name":"f"}`},
		}
		for k, it := range items {
			ev("response.output_item.added", fmt.Sprintf(`{"type":"response.output_item.added","sequence_number":%d,"output_index":%d,"item":`+it.added+`}`, seq, k, it.id))
			seq++
			for i := range n / 3 {
				extra := `,"content_index":0,"logprobs":[]`
				if it.typ == "reasoning" {
					extra = `,"summary_index":0`
				}
				if it.typ == "function_call" {
					extra = ""
				}
				ev(it.delta, fmt.Sprintf(`{"type":"%s","sequence_number":%d,"item_id":"%s","output_index":%d%s,"delta":"w%d \"q\"\n","obfuscation":"%s"}`,
					it.delta, seq, it.id, k, extra, i, strings.Repeat("Ab", 1+i%7)))
				seq++
			}
			ev("response.output_item.done", fmt.Sprintf(`{"type":"response.output_item.done","sequence_number":%d,"output_index":%d,"item":`+it.added+`}`, seq, k, it.id))
			seq++
		}
		ev("response.completed", fmt.Sprintf(`{"type":"response.completed","sequence_number":%d,"response":{"id":"resp_1","object":"response","created_at":1,"status":"completed","model":"gpt-6-sol","output":[],"usage":{"input_tokens":10,"output_tokens":%d,"total_tokens":%d}}}`, seq, n, n+10))
	case "anthropic.messages":
		ev("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-8","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`)
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		for i := range n {
			ev("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"word%d\\n\\u4f60 "}}`, i))
		}
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
		ev("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":%d}}`, n))
		ev("message_stop", `{"type":"message_stop"}`)
	}
	return []byte(b.String())
}

// prefixIDs maps every id to itself with a prefix, as a gateway giving answers ids of its own does.
type prefixIDs struct{}

func (prefixIDs) Map(dst, id []byte) []byte { return append(append(dst, "gw-"...), id...) }

// deltaPatches are the patches a gateway forwards streams with: none, its model name, its own ids.
var deltaPatches = []struct {
	name string
	p    *patch.Patch
}{{"plain", nil}, {"model", benchPatch}, {"model+ids", patch.New(patch.Model("served-model"), patch.ID(prefixIDs{}))}}

// The streams as their APIs send them, 1000 text deltas each (deltaStream): Responses (one message, and
// a reasoning item, a message and a function call with OpenAI's long ids, deltas with sequence numbers,
// escapes and obfuscation) beside Messages.
var deltaStreams = []struct{ name, dialect string }{{"anthropic.messages", "anthropic.messages"},
	{"openai.responses", "openai.responses"}, {"openai.responses/mixed", "openai.responses"}}

func BenchmarkDeltaStreams(b *testing.B) {
	for _, d := range deltaStreams {
		a := chatAPI(b, d.dialect)
		stream := deltaStream(d.name, 1000)
		up := newReplay(stream)
		for _, p := range deltaPatches {
			b.Run(d.name+"/"+p.name, func(b *testing.B) {
				b.SetBytes(int64(len(stream)))
				b.ReportAllocs()
				for b.Loop() {
					if err := passthrough(a, up, p.p); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// budgetDeltaStreams: forwarding 1000 deltas allocates what the stream's start and end do, never per
// delta: a Responses stream, whose deltas name their item and carry a sequence number and obfuscation,
// at most a few allocations more than a Messages stream, with or without a patch rewriting its ids.
func budgetDeltaStreams(t *testing.T) {
	const budget = 16.0
	for _, d := range deltaStreams {
		a := chatAPI(t, d.dialect)
		up := newReplay(deltaStream(d.name, 1000))
		for _, p := range deltaPatches {
			if err := passthrough(a, up, p.p); err != nil {
				t.Fatal(err)
			}
			if n := testing.AllocsPerRun(5, func() { _ = passthrough(a, up, p.p) }); n > budget {
				t.Errorf("%s (%s): %.0f allocations for 1000 deltas; budget %.0f", d.name, p.name, n, budget)
			}
		}
	}
}
