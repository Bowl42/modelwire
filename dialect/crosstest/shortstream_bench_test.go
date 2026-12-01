package crosstest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openrouter"
	"github.com/Bowl42/modelwire/patch"
)

// shortStream is a short answer's stream as OpenRouter sends it (synthetic text): for Chat Completions,
// an opening chunk, three of reasoning, 44 of text, the finish and the usage with its cost; for the
// Messages API, a text block of 45 deltas and a message_delta with the usage and its cost.
func shortStream(name string) []byte {
	var b strings.Builder
	switch name {
	case "openai.chat_completions":
		chunk := func(delta, finish, choices, usage string) {
			if choices == "" {
				choices = `[{"index":0,"delta":` + delta + `,"finish_reason":` + finish + `,"native_finish_reason":` + finish + `,"logprobs":null}]`
			}
			u := ""
			if usage != "" {
				u = `,"usage":` + usage
			}
			fmt.Fprintf(&b, `data: {"id":"gen-1764547200-Ab3dE5fG7hJ9kL1mN3pQ","provider":"OpenAI","model":"openai/gpt-6-sol","object":"chat.completion.chunk","created":1764547200,"choices":%s%s}`+"\n\n", choices, u)
		}
		chunk(`{"role":"assistant","content":""}`, "null", "", "")
		for i := range 3 {
			chunk(fmt.Sprintf(`{"role":"assistant","content":"","reasoning":"thinking step %d about it"}`, i), "null", "", "")
		}
		for i := range 44 {
			chunk(fmt.Sprintf(`{"role":"assistant","content":"word%d more"}`, i), "null", "", "")
		}
		chunk(`{"role":"assistant","content":""}`, `"stop"`, "", "")
		chunk("", "", "[]", `{"prompt_tokens":812,"completion_tokens":96,"total_tokens":908,"cost":0.00123,"is_byok":false,"prompt_tokens_details":{"cached_tokens":512,"audio_tokens":0},"cost_details":{"upstream_inference_cost":null,"upstream_inference_prompt_cost":0.0004,"upstream_inference_completions_cost":0.0008},"completion_tokens_details":{"reasoning_tokens":12,"image_tokens":0}}`)
		b.WriteString("data: [DONE]\n\n")
	case "anthropic.messages":
		ev := func(typ, data string) { fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", typ, data) }
		ev("message_start", `{"type":"message_start","message":{"id":"gen-1764547200-Ab3dE5fG7hJ9kL1mN3pQ","type":"message","role":"assistant","container":null,"content":[],"model":"claude-opus-5-5","stop_reason":null,"stop_sequence":null,"provider":"Anthropic","usage":{"input_tokens":812,"output_tokens":1,"cache_creation_input_tokens":0,"cache_read_input_tokens":512}}}`)
		ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		for i := range 45 {
			ev("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"word%d more"}}`, i))
		}
		ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
		ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"input_tokens":812,"output_tokens":96,"cache_creation_input_tokens":0,"cache_read_input_tokens":512,"cost":0.00123,"is_byok":false,"cost_details":{"upstream_inference_cost":null,"upstream_inference_prompt_cost":0.0004,"upstream_inference_completions_cost":0.0008}}}`)
		ev("message_stop", `{"type":"message_stop"}`)
	}
	return []byte(b.String())
}

// spill is a SpillStore no event of a short stream reaches.
type spill struct{}

func (spill) Spill() (io.WriteCloser, uint64, error) { return nil, 0, errors.New("no") }
func (spill) Open(uint64) (io.ReadCloser, error)     { return nil, errors.New("no") }

// compiled is a route's patch, compiled once: OpenRouter's marks out, its ids mapped, its usage's cost
// members deleted.
func compiled(prefix string) *patch.Patch {
	opts := []patch.Option{openrouter.Unstamp(), patch.ID(openrouter.IDs{Prefix: prefix})}
	for _, k := range []string{"cost", "cost_details", "is_byok", "billing"} {
		opts = append(opts, patch.Delete(patch.Usage, k))
	}
	return patch.New(opts...)
}

// BenchmarkShortStreams reads short streams as a gateway relaying OpenRouter does, each through a
// RawStream with the patch that takes OpenRouter's marks out and maps its ids, bound to the client's
// model: the cost per stream of a short answer, which the per-event costs dominate.
func BenchmarkShortStreams(b *testing.B) {
	for _, c := range []struct{ name, prefix string }{{"openai.chat_completions", "chatcmpl-"}, {"anthropic.messages", "gen-"}} {
		a, err := dialect.Lookup[*dialect.Chat](c.name)
		if err != nil {
			b.Fatal(err)
		}
		stream := shortStream(c.name)
		route := compiled(c.prefix)
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			for b.Loop() {
				raw := a.NewRawStream(bytes.NewReader(stream), dialect.WithPatch(route.WithModel("client-model")),
					dialect.WithMaxEvent(2<<20), dialect.WithLargeEvents(spill{}, 1<<20, 64<<10), dialect.WithSkipBadEvents(func(*dialect.SkippedEvent) {}))
				n := 0
				for raw.Next() {
					n++
				}
				if err := raw.Err(); err != nil || n < 50 {
					b.Fatal(n, err)
				}
				raw.Close()
			}
		})
	}
}
