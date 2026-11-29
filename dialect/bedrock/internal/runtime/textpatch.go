package runtime

import (
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/neutral"
)

// TextShapes are the patch shapes of a text family: the body, and a stream chunk.
type TextShapes struct {
	Body, Chunk *patch.Shape
	// Usage decodes a body's usage; nil for a family whose bodies report none.
	Usage func(body []byte) (*neutral.Usage, error)
	// Identity are the top-level members every body of the family carries (patch.Spec.Identity).
	Identity []patch.Ident
	// StopAt is the path of a body's stop word (patch.BodyStopAt), read by Stop (the family's own Stop
	// of the word's text, allocating nothing).
	StopAt []string
	Stop   func([]byte) neutral.StopReason
}

// TextPatcher implements wire.Patcher for a text family.
type TextPatcher struct {
	F TextFamily
	S TextShapes
}

func (p TextPatcher) spec() *patch.Spec {
	return patch.Cached(p.F.Name, func() *patch.Spec { return p.S.spec() })
}

// spec is the patch spec of the family's bodies and chunks, made once (TextPatcher.spec caches it).
func (sh TextShapes) spec() *patch.Spec {
	chunk := sh.Chunk
	s := &patch.Spec{Body: sh.Body, Event: func(wire.RawEvent) *patch.Shape { return chunk }, BodyUsage: sh.Usage,
		Identity: sh.Identity}
	if sh.StopAt != nil {
		s.BodyStop = patch.BodyStopAt(sh.Stop, sh.StopAt...)
	}
	return s
}

func (p TextPatcher) PatchBody(dst, body []byte, pt *patch.Patch, add []patch.Member) ([]byte, error) {
	return p.spec().PatchBody(dst, body, pt, add)
}

func (p TextPatcher) ScanBody(body []byte) (wire.BodyScan, error) {
	return p.spec().ScanBody(body)
}

func (p TextPatcher) ReportsModel() bool { return p.spec().ReportsModel() }

func (p TextPatcher) BodyReasoning(body []byte) (bool, error) { return p.spec().BodyReasoning(body) }

func (p TextPatcher) PatchEvent(dst []byte, ev wire.RawEvent, pt *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	if ev.Name != "chunk" {
		return wire.Patched{}, nil
	}
	return p.spec().PatchEvent(dst, ev, pt, add, spans)
}

// ScanEvent reads a chunk as the family does: its text is content, its stop reason ends the stream with
// the final usage (the chunk's counts, else Bedrock's invocation metrics).
func (p TextPatcher) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	if ev.Name != "chunk" {
		info.Failed, info.Terminal = true, true
		return nil
	}
	c, err := p.F.Parse(ev.Data)
	if err != nil {
		return err
	}
	info.Content = c.Text != ""
	info.Answer = info.Content
	info.Shows = wire.VisibleString(c.Text) // the text as the family's parse decoded it, not spanned
	info.UsageCountErr = nil
	if c.Usage != nil {
		info.Usage = mergeCounts(usage, c.Usage, ev.Data) // a count unread stays so till a chunk reads it again
		info.UsageCountErr = c.Usage.UnreadErr()          // the chunk's own counts
	}
	if c.Stop != "" {
		info.Terminal = true
		info.StopAs(nil, 0, 0, p.F.Stop(c.Stop)) // read by the family's parse: no detail spanned
		// the metrics are the usage where the chunks state no counts, as the decoder reads them
		if m := patch.Raw(ev.Data, MetricsField); m != nil && info.Usage == nil && usage == nil {
			u, err := metricsUsage(m)
			if err != nil || u != nil {
				info.TakeUsage(ev.Data, m, u, err) // metrics that are no object: the event's UsageErr
			}
		}
		if info.Usage == nil && info.UsageErr == nil {
			info.Usage = usage
		}
		info.FinalUsage = info.Usage != nil || info.UsageErr != nil
	}
	return nil
}

func (p TextPatcher) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return NewRawChunks(p.F.Name, r, buf)
}

func (p TextPatcher) NewRawWriter(w io.Writer) wire.Writer {
	return &RawWriter{W: w, Chunks: true}
}
