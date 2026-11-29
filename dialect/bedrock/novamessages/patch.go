package novamessages

import (
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/neutral"
)

// conv is Converse's codec, whose response bodies and stream events Nova's on InvokeModel are.
var conv = wire.MustCodec[interface {
	ConverseBody() *patch.Shape
	ConverseReasoning() []patch.Mark
	ConverseStop(body []byte) (neutral.StopReason, wire.Span)
	ConverseEvents() map[string]*patch.Shape
	ConverseEvent(name []byte) string
	wire.UsageDecoder
	ScanConverse(typ string, data []byte, sc *wire.Scan) error
}](bedrock.ConverseName)

// Patching (wire.Patcher): the response is Converse's; each chunk holds one Converse stream event
// under its type, the last one with Bedrock's invocation metrics.

var chunkShape = func() *patch.Shape {
	m := map[string]*patch.Shape{}
	for k, v := range conv.ConverseEvents() {
		m[k] = v
	}
	return patch.Obj("", []string{runtime.MetricsField}, m)
}()

var spec = &patch.Spec{
	Body:    conv.ConverseBody(),
	Event:   func(ev wire.RawEvent) *patch.Shape { return chunkShape },
	UsageAt: "usage",
	// output and stopReason, which every answer carries, as Converse's (invoke.html, the response)
	Identity:    []patch.Ident{patch.Is("output"), patch.Is("stopReason")},
	Reasoning:   conv.ConverseReasoning(),
	DecodeUsage: wire.UsageCounts(conv),
	BodyStop:    conv.ConverseStop,
}

// DecodeUsage reads a usage object as Converse's codec does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) { return conv.DecodeUsage(raw) }

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	if ev.Name != "chunk" {
		return wire.Patched{}, nil
	}
	return spec.PatchEvent(dst, ev, p, add, spans)
}

func (codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	if ev.Name != "chunk" {
		info.Failed, info.Terminal = true, true
		return nil
	}
	// a chunk is one ConverseStream event, named by its one member
	it := jsonscan.Open(ev.Data)
	scanned := false
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		typ := conv.ConverseEvent(m.Key)
		if typ == "" {
			continue
		}
		if !scanned {
			// the one event a chunk carries (the common case): scanned in place, its spans moved by
			// where the event is in the chunk
			scanned = true
			if err := conv.ScanConverse(typ, ev.Data[m.Start:m.End], info); err != nil {
				return err
			}
			shift(info, m.Start)
			continue
		}
		i := new(wire.Scan)
		if err := conv.ScanConverse(typ, ev.Data[m.Start:m.End], i); err != nil {
			return err
		}
		shift(i, m.Start)
		info.Content = info.Content || i.Content
		info.Answer = info.Answer || i.Answer
		info.ReasoningStart = info.ReasoningStart || i.ReasoningStart
		info.Shows = info.Shows || i.Shows
		info.ToolCall = info.ToolCall || i.ToolCall
		if i.Stop != "" || typ == "messageStop" {
			// of stops given twice, the last (as a decoder reads it), none too
			info.Stop, info.StopAt = i.Stop, i.StopAt
		}
		if typ == "messageStop" {
			info.Complete = i.Complete
		} else {
			info.Complete = info.Complete || i.Complete
		}
		for _, sp := range i.TextSpans() {
			info.AddText(sp.Start, sp.End, sp.Reasoning)
		}
		for _, sp := range i.Noise[:i.Noises] {
			info.AddNoise(sp.Start, sp.End)
		}
		if i.Usage != nil || i.UsageErr != nil || typ == "metadata" {
			// a later metadata's usage holds, none too (a member named twice: the last)
			info.Usage, info.UsageErr, info.UsageCountErr, info.FinalUsage, info.UsageAt = i.Usage, i.UsageErr, i.UsageCountErr, i.FinalUsage, i.UsageAt
		}
	}
	return it.Err()
}

// shift moves the spans of a scan of part of an event, which starts at off in the event.
func shift(sc *wire.Scan, off int) {
	for i := range sc.Texts {
		sc.Text[i].Start += off
		sc.Text[i].End += off
	}
	for i := range sc.MoreText {
		sc.MoreText[i].Start += off
		sc.MoreText[i].End += off
	}
	for i := range sc.Noises {
		sc.Noise[i].Start += off
		sc.Noise[i].End += off
	}
	if sc.ModelAt.End > 0 {
		sc.ModelAt.Start += off
		sc.ModelAt.End += off
	}
	if sc.UsageAt.End > 0 {
		sc.UsageAt.Start += off
		sc.UsageAt.End += off
	}
	if sc.StopAt.End > 0 {
		sc.StopAt.Start += off
		sc.StopAt.End += off
	}
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return runtime.NewRawChunks(Name, r, buf)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer {
	return &runtime.RawWriter{W: w, Chunks: true}
}
