package chatasync

import (
	openaichat "github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// chatUsage decodes a Chat Completions usage object, as the bodies carry it.
var chatUsage = wire.MustCodec[wire.UsageDecoder](openaichat.Name)

// DecodeUsage reads a usage object as the Chat Completions codec does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	return chatUsage.DecodeUsage(raw)
}

// Patching (wire.BodyPatcher): an async result is a chat completion with the task's request_id and task_status.
// A body of the dialect is the task (task_status, no choices yet: the submission's answer and a poll's
// before the task succeeds) or the completion (choices), so either identifies it.
var spec = func() *patch.Spec {
	s := patch.ChatLike([]string{"request_id", "task_status"}, nil, nil, wire.UsageCounts(chatUsage)).WithStop(patch.BodyStopAt(openaichat.StopReason, "choices", "[0]", "finish_reason"))
	s.Identity = []patch.Ident{patch.AnyOf("choices", "task_status")}
	return s
}()

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }
