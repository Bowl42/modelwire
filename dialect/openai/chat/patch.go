package chat

import (
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher): the members of the chat completion object and the chunk object
// (https://platform.openai.com/docs/api-reference/chat/object,
// https://platform.openai.com/docs/api-reference/chat-streaming, checked 2026-11-19), with the members
// this codec reads from compatible APIs (reasoning_content, reasoning, reasoning_details, DeepSeek's cache
// counts, a reported cost).

var spec = patch.ChatLike(nil, nil, nil, decodeUsage).WithStop(patch.BodyStopAt(StopReason, "choices", "[0]", "finish_reason"))

// DecodeUsage decodes a Chat Completions usage object (wire.UsageDecoder), also for the dialects whose
// bodies carry it. Chat Completions states its service tier outside the usage object.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	return spec.PatchEvent(dst, ev, p, add, spans)
}

func (codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	return scanEvent(ev, usage, info)
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, nil)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }

// ReuseRawReader reads r with old, a reader NewRawReader made (wire.RawReaderReuser).
func (codec) ReuseRawReader(old wire.RawReader, r io.Reader, buf wire.Buffers, sc wire.StreamContext) bool {
	e, ok := old.(*sse.RawEvents)
	if ok {
		e.Reuse(r, buf)
	}
	return ok
}

// contentMembers are the delta members whose non-empty value is content.
var contentMembers = []string{"content", "refusal", "tool_calls", fieldReasoningContent, fieldReasoning, fieldDetails, "audio"}

// ContentMember reports whether a delta member is one whose value is content, for the dialects whose
// chunks share Chat Completions' delta.
func (codec) ContentMember(k []byte) bool { return contentMember(k) }

func contentMember(k []byte) bool {
	for _, c := range contentMembers {
		if string(k) == c {
			return true
		}
	}
	return false
}

// scanEvent tells what a chunk is (patch.ScanChat).
func scanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	return patch.ScanChat(ev, decodeUsage, StopReason, "delta", contentMember, info)
}
