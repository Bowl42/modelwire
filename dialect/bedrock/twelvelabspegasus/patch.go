package twelvelabspegasus

import (
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.BodyPatcher): the response is a message and a finish reason; it reports no usage and
// names no model.
var spec = &patch.Spec{
	Body: patch.Obj(patch.KindResponse, []string{"message", "finishReason"}, nil),
	// both members of every answer (model-parameters-pegasus.html, the response)
	Identity: []patch.Ident{patch.Is("message"), patch.Is("finishReason")},
	BodyStop: patch.BodyStopAt(stopWord, "finishReason"),
}

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }

// stopWord reads a stop reason's text as stopReason does, allocating nothing.
func stopWord(b []byte) neutral.StopReason { return stopReason(string(b)) }
