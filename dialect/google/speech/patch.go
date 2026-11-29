package speech

import (
	"io"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

// Passthrough (wire.Patcher): the members of GenerateContentResponse, its candidate and usageMetadata, as
// the reference names them; a candidate's content is kept whole (its audio is never rewritten).

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"promptTokenCount": patch.Leaf, "cachedContentTokenCount": patch.Leaf, "candidatesTokenCount": patch.Leaf,
	"toolUsePromptTokenCount": patch.Leaf, "thoughtsTokenCount": patch.Leaf, "totalTokenCount": patch.Leaf,
	"promptTokensDetails": patch.Leaf, "cacheTokensDetails": patch.Leaf, "candidatesTokensDetails": patch.Leaf,
	"toolUsePromptTokensDetails": patch.Leaf, "serviceTier": patch.Leaf,
}}

var candidateShape = patch.Obj("", []string{"content", "finishReason", "finishMessage", "safetyRatings", "citationMetadata",
	"tokenCount", "groundingAttributions", "groundingMetadata", "avgLogprobs", "logprobsResult", "urlContextMetadata", "index"}, nil)

var responseShape = patch.Obj(patch.KindResponse, []string{"promptFeedback", "modelStatus", "error"},
	map[string]*patch.Shape{"candidates": patch.List(candidateShape), "usageMetadata": usageShape,
		"modelVersion": {Role: patch.Model}, "responseId": {Role: patch.ID}})

var spec = &patch.Spec{
	Body:    responseShape,
	Event:   func(wire.RawEvent) *patch.Shape { return responseShape },
	UsageAt: "usageMetadata",
	// a GenerateContentResponse, as google.generate_content identifies it: its candidates, or, for a
	// blocked prompt, only promptFeedback
	Identity: []patch.Ident{patch.AnyOf("candidates", "promptFeedback")},
	DecodeUsage: func(raw []byte) (*neutral.Usage, error) {
		u, _, err := gc.ReadUsage(Name, raw)
		return u, err
	},
}

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

// BodyReasoning is false: a speech answer carries audio only.
func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	return spec.PatchEvent(dst, ev, p, add, spans)
}

// ScanEvent tells what a chunk is, in one pass over it: an error chunk fails and ends the stream; a chunk
// with audio is content, its first inlineData's data spanned as Media (base64); a chunk with a
// finishReason (or a blocked prompt) may be the last (Complete), and its usageMetadata the final usage.
func (codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, sc *wire.Scan) error {
	if ev.Comment {
		sc.Heartbeat = true
		return nil
	}
	if isError(ev.Data) {
		sc.Failed, sc.Terminal = true, true
		return nil
	}
	var one [1]audioPart
	c := chunk{audio: one[:0]}
	if err := scanChunk(ev.Data, &c); err != nil {
		return err
	}
	if c.model != nil {
		sc.ModelAt = c.modelAt
	}
	if len(c.audio) > 0 {
		sc.Content = true
		sc.Media, sc.MediaEncoding = c.audio[0].at, "base64"
	}
	if c.usage != nil && c.finish {
		u, _, err := gc.ReadUsage(Name, c.usage)
		sc.TakeUsage(ev.Data, c.usage, u, err) // unreadable, it is the event's UsageErr
		sc.FinalUsage = true
	}
	sc.Complete = c.finish
	return nil
}

// NewRawReader reads either framing (gc.Frames); NewRawWriter writes server-sent events.
func (codec) NewRawReader(r io.Reader, buf wire.Buffers, _ wire.StreamContext) wire.RawReader {
	return gc.RawFrames{F: gc.NewRawFrames(r, buf)}
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }
