package bedrock

import (
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher) of Anthropic Messages bodies on Bedrock: the Messages API's shapes, with the
// invocation metrics Bedrock adds to message_stop; streams are chunk events.

// messages is the Messages API's codec, whose bodies and events Claude on Bedrock's are.
var messages = wire.MustCodec[interface {
	wire.Codec
	wire.Patcher
	wire.UsageDecoder
	NewSpec(stopMembers ...string) *patch.Spec
	BuiltinName(builtin, typ string) string
}](anthropic.Name)

var invokeSpec = messages.NewSpec(metricsField)

func (invoke) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return invokeSpec.PatchBody(dst, body, p, add)
}

// DecodeUsage reads a usage object as the Messages API's codec does (wire.UsageDecoder).
func (invoke) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	return messages.DecodeUsage(raw)
}

func (invoke) ScanBody(body []byte) (wire.BodyScan, error) {
	return invokeSpec.ScanBody(body)
}

func (invoke) ReportsModel() bool { return invokeSpec.ReportsModel() }

func (invoke) BodyReasoning(body []byte) (bool, error) { return invokeSpec.BodyReasoning(body) }

func (invoke) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	if ev.Name != "chunk" {
		return wire.Patched{}, nil // an exception
	}
	return invokeSpec.PatchEvent(dst, ev, p, add, spans)
}

func (invoke) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	if ev.Name != "chunk" {
		info.Failed, info.Terminal = true, true
		return nil
	}
	return messages.ScanEvent(ev, usage, info)
}

func (invoke) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return runtime.NewRawChunks(AnthropicMessagesName, r, buf)
}

func (invoke) NewRawWriter(w io.Writer) wire.Writer {
	return &runtime.RawWriter{W: w, Chunks: true}
}
