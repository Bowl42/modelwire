package completions

import (
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher): the completion object and its chunks
// (https://platform.openai.com/docs/api-reference/completions/object, checked 2026-11-19) are Chat
// Completions-shaped, with the text in the choice.

func decodeUsageBytes(raw []byte) (*neutral.Usage, error) { return decodeUsage(raw) }

var spec = patch.ChatLike(nil, []string{"text"}, nil, decodeUsageBytes).WithStop(patch.BodyStopAt(stopWord, "choices", "[0]", "finish_reason"))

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
	return patch.ScanChat(ev, decodeUsageBytes, stopWord, "", func(k []byte) bool { return string(k) == "text" }, info)
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, nil)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }

// stopWord reads a stop reason's text as stopReason does, allocating nothing.
func stopWord(b []byte) neutral.StopReason { return stopReason(string(b)) }
