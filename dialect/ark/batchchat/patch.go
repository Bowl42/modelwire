package batchchat

import (
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// chatUsage decodes a Chat Completions usage object, as the bodies carry it.
var chatUsage = wire.MustCodec[wire.UsageDecoder](chat.Name)

// DecodeUsage reads a usage object as the Chat Completions codec does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	return chatUsage.DecodeUsage(raw)
}

// Patching (wire.BodyPatcher): a batch chat completion is a chat completion.
var spec = patch.ChatLike(nil, nil, nil, wire.UsageCounts(chatUsage)).WithStop(patch.BodyStopAt(chat.StopReason, "choices", "[0]", "finish_reason"))

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }
