package metallama

import (
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher): the counts are members of the body and of each chunk itself, which are
// therefore the usage objects (Meta Llama request and response, Bedrock user guide, checked 2026-11-19).

// DecodeUsage reads a usage object as the stream decoder does (wire.UsageDecoder): the invocation
// metrics of a stream whose chunks carry no counts.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	return runtime.MetricsUsage(raw)
}

var patcher = runtime.TextPatcher{F: family, S: runtime.TextShapes{
	Body:  &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{"generation": nil, "prompt_token_count": nil, "generation_token_count": nil, "stop_reason": nil}},
	Chunk: &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{"generation": nil, "prompt_token_count": nil, "generation_token_count": nil, "stop_reason": nil, runtime.MetricsField: nil}},
	Usage: func(body []byte) (*neutral.Usage, error) {
		r, err := codec{}.DecodeResponse(&wire.Response{Body: body})
		if err != nil {
			return nil, err
		}
		return r.Usage, nil
	},
	// generation, which every answer carries
	Identity: []patch.Ident{patch.Is("generation")},
	StopAt:   []string{"stop_reason"},
	Stop:     stopWord,
}}

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return patcher.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) {
	return patcher.ScanBody(body)
}

func (codec) ReportsModel() bool { return patcher.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return patcher.BodyReasoning(body) }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	return patcher.PatchEvent(dst, ev, p, add, spans)
}

func (codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	return patcher.ScanEvent(ev, usage, info)
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return patcher.NewRawReader(r, buf, sc)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return patcher.NewRawWriter(w) }

// stopWord reads a stop reason's text as stopReason does, allocating nothing.
func stopWord(b []byte) neutral.StopReason { return stopReason(string(b)) }
