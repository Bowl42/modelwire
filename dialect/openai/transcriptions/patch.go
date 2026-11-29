package transcriptions

import (
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher; translations, which do not stream, wire.BodyPatcher): a JSON answer and the done
// event carry the usage object, a Zhipu answer and its events the model; a text answer (text, srt, vtt) is
// passed as it came.

var answerShape = &patch.Shape{Kind: patch.KindResponse, Open: true, Members: map[string]*patch.Shape{
	"model": {Role: patch.Model},
	"usage": {Role: patch.Usage},
}}

func (c codec) spec() *patch.Spec {
	return patch.Cached(c.Name(), func() *patch.Spec {
		return &patch.Spec{Body: answerShape, Event: func(wire.RawEvent) *patch.Shape { return answerShape }, UsageAt: "usage",
			DecodeUsage: c.decodeUsage,
			// text, which every JSON answer carries (json, verbose_json, diarized_json, Zhipu's)
			Identity: []patch.Ident{patch.Is("text")}}
	})
}

// jsonBody reports whether a body is a JSON object.
func jsonBody(b []byte) bool {
	i := jsonscan.SkipSpace(b, 0)
	return i < len(b) && b[i] == '{'
}

func (c codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	if !jsonBody(body) {
		return body, nil
	}
	return c.spec().PatchBody(dst, body, p, add)
}

// ScanBody reads a JSON answer's usage and model, and tells it by its text; a text answer (text, srt,
// vtt) is any text but markup: a body that begins with '<' is a page (HTML, XML), not a transcript.
func (c codec) ScanBody(body []byte) (wire.BodyScan, error) {
	if !jsonBody(body) {
		if i := jsonscan.SkipSpace(body, 0); i < len(body) && body[i] == '<' {
			return wire.BodyScan{}, fmt.Errorf("%w: markup, not a transcript", wire.ErrNotDialectBody)
		}
		return wire.BodyScan{}, nil
	}
	bs, err := c.spec().ScanBody(body)
	if err != nil {
		return bs, err
	}
	// the audio's length (Seconds), as the decoder reads it (a key written twice: the last): spanned
	// where it is a length; one that is no length is unread, the usage's counts kept
	var d wire.Span
	_, _ = jsonscan.Each(body, 0, func(m jsonscan.Member) bool {
		if m.Is("duration") {
			d = wire.Span{Start: m.Start, End: m.End}
		}
		return true
	})
	if v := body[d.Start:d.End]; d.End > d.Start && !jsonscan.IsNull(v) {
		if _, ok := seconds(v); ok {
			bs.Seconds = d
		} else {
			bs.AddUnread("duration", v, neutral.CountIn(neutral.UsageUnits, UnitAudioIn))
		}
	}
	return bs, nil
}

// ReportsModel: OpenAI's answers name no model (Zhipu's do, and are spanned where they do).
func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (t transcriber) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	return t.spec().PatchEvent(dst, ev, p, add, spans)
}

// ScanEvent tells what an event is: a delta is content (its text spanned), a segment an annotation, the
// done event (or [DONE]) the end, the done event with the final usage.
func (t transcriber) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	if ev.Comment {
		sc.Heartbeat = true
		return nil
	}
	d := ev.Data
	if isDone(d) {
		sc.Terminal, sc.Complete = true, true
		return nil
	}
	if v, ok := jsonscan.Find(d, "model"); ok {
		if sp := wire.SubSpan(d, v); sp.End > sp.Start {
			sc.SetModel(d, sp.Start, sp.End)
		}
	}
	tv, _ := jsonscan.Find(d, "type")
	switch typ, _ := jsonscan.String(tv); typ {
	case eventDelta:
		sc.Content, sc.Answer = true, true
		if v, ok := jsonscan.Find(d, "delta"); ok {
			at := wire.SubSpan(d, v)
			if sp := wire.StringSpan(d, at.Start, at.End); sp.End > 0 {
				sc.AddText(sp.Start, sp.End, false)
			}
		}
	case eventSegment:
		sc.Content = true
		t, _ := jsonscan.Find(d, "text")
		sc.Shows = patch.Shown(t)
	case eventDone:
		sc.Terminal, sc.Complete = true, true
		if raw, ok := jsonscan.Find(d, "usage"); ok && !jsonscan.IsNull(raw) {
			u, err := t.decodeUsage(raw)
			sc.TakeUsage(d, raw, u, err) // unreadable, it is the event's UsageErr
			sc.FinalUsage = true
		}
	}
	return nil
}

func (transcriber) NewRawReader(r io.Reader, buf wire.Buffers, _ wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, nil)
}

func (transcriber) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }
