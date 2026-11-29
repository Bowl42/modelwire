package mistralchat

import (
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.BodyPatcher): Mistral AI chat completion bodies on Bedrock are chat completions with a
// stop_reason in the choice and no usage: the response body AWS documents has choices only
// (https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-mistral-chat-completion.html,
// the Response tab, checked 2026-11-20), and DecodeResponse reads none.
var spec = patch.ChatLike(nil, []string{"stop_reason"}, nil, nil).WithStop(patch.BodyStopAt(stopWord, "choices", "[0]", "stop_reason"))

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }

// stopWord reads a stop reason's text as stopReason does, allocating nothing.
func stopWord(b []byte) neutral.StopReason { return stopReason(string(b)) }
