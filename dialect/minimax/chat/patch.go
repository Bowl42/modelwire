package chat

import (
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

// chatUsage decodes a Chat Completions usage object, as the bodies carry it.
var chatUsage = wire.MustCodec[wire.UsageDecoder](chat.Name)

// DecodeUsage reads a usage object as the Chat Completions codec does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	return chatUsage.DecodeUsage(raw)
}

// chatContent reports whether a Chat Completions delta member is one whose value is content.
var chatContent = wire.MustCodec[interface{ ContentMember(k []byte) bool }](chat.Name).ContentMember

// Patching (wire.Patcher): ChatCompletion v2 bodies and chunks are Chat Completions-shaped with
// members of their own (https://platform.minimax.io/docs/api-reference/text-post, checked 2026-11-19):
// the sensitivity flags and base_resp; the last chunk carries the whole message and the usage.

var spec = patch.ChatLike(
	[]string{"input_sensitive", "output_sensitive", "input_sensitive_type", "output_sensitive_type", "output_sensitive_int", "base_resp"},
	[]string{"message"}, []string{"total_characters"}, wire.UsageCounts(chatUsage)).WithStop(patch.BodyStopAt(chat.StopReason, "choices", "[0]", "finish_reason"))

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	return spec.PatchEvent(dst, ev, p, add, spans)
}

// ScanEvent reads a chunk as Chat Completions does; the chunk with base_resp ends the stream. A stream
// may not end at a finish reason as a Chat Completions stream may: the chunk with the whole message, the
// usage and base_resp comes after it (https://platform.minimax.io/docs/api-reference/text-post.md, the
// stream example, checked 2026-11-22), and input that ends before it is cut, as the decoder reads it.
func (codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	err := patch.ScanChat(ev, wire.UsageCounts(chatUsage), chat.StopReason, "delta", chatContent, info)
	info.Complete = false
	if !ev.Comment && patch.Has(ev.Data, "base_resp") {
		info.Terminal = true
	}
	return err
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, nil)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }
