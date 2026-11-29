package tts

import (
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/jsonobjects"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

// The shape of an object, for patches: usage is the usage object, where members are added.
var spec = func() *patch.Spec {
	usage := patch.Obj("", []string{"text_words"}, nil)
	usage.Role = patch.Usage
	sentence := patch.Obj("", []string{"text", "words", "phonemes"}, nil)
	o := patch.Obj(patch.KindResponse, []string{"code", "message", "data"}, map[string]*patch.Shape{"sentence": sentence, "usage": usage})
	return &patch.Spec{
		Body:        o,
		Event:       func(wire.RawEvent) *patch.Shape { return o },
		UsageAt:     "usage",
		DecodeUsage: readUsage,
	}
}()

// PatchBody patches a whole answer object by object; an unchanged answer comes back as body.
func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	out := dst[:0]
	changed := false
	at := 0
	err := eachObject(body, func(start int, o []byte) error {
		q, err := spec.PatchBody(nil, o, p, add)
		if err != nil {
			return err
		}
		if &q[0] != &o[0] || len(q) != len(o) {
			if !changed {
				out = append(out, body[:start]...)
				changed = true
			} else {
				out = append(out, body[at:start]...)
			}
			out = append(out, q...)
			at = start + len(o)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return body, nil
	}
	return append(out, body[at:]...), nil
}

// ScanBody reads a whole answer's usage: the end object's. A body that does not begin with an object, an
// object without a code (every object of the dialect has one) and a body whose first object reports an
// error (the dialect's error body) are not answers.
func (codec) ScanBody(body []byte) (wire.BodyScan, error) {
	if i := jsonscan.SkipSpace(body, 0); i >= len(body) || body[i] != '{' {
		return wire.BodyScan{}, fmt.Errorf("%w: not JSON objects", wire.ErrNotDialectBody)
	}
	var out wire.BodyScan
	first := true
	err := eachObject(body, func(_ int, o []byte) error {
		s, err := scan(o)
		switch {
		case err != nil:
			return err
		case !s.hasCode:
			return fmt.Errorf("%w: an object without a code", wire.ErrNotDialectBody)
		case first && s.failed(""):
			return fmt.Errorf("%w: an error object, code %d", wire.ErrNotDialectBody, s.code)
		}
		first = false
		if s.code != vsapi.Success || s.usage == nil {
			return nil
		}
		// a usage that cannot be read is the body's UsageErr, never its error
		if u, err := readUsage(s.usage); err != nil {
			out.Usage, out.UsageErr, out.UnreadUsage = nil, err, s.usage
		} else {
			out.Usage, out.UsageErr, out.UnreadUsage = u, nil, nil
		}
		return nil
	})
	return out, err
}

func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	return spec.PatchEvent(dst, ev, p, add, spans)
}

// NewRawReader reads the stream in its framing (see framing; without one, the first byte's).
func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return &rawFrames{f: newFrames(r, sc, buf)}
}

// NewRawWriter writes each event in the framing it came in: a server-sent event's frame (or one framed
// from its name and data, a comment as a comment), an object read from JSON objects (no frame, no name)
// as the object and a line end.
func (codec) NewRawWriter(w io.Writer) wire.Writer {
	return &rawWriter{sse: sse.NewRawWriter(w), jo: jsonobjects.Writer{W: w}}
}

type rawWriter struct {
	sse *sse.RawWriter
	jo  jsonobjects.Writer
}

func (w *rawWriter) Write(ev wire.RawEvent) error {
	if ev.Frame != nil || ev.Comment || ev.Name != "" || ev.ID != nil {
		return w.sse.Write(ev)
	}
	return w.jo.Write(ev)
}

// rawFrames reads the events of either framing as wire events.
type rawFrames struct{ f *frames }

func (r *rawFrames) Next() (wire.RawEvent, error) {
	if err := r.f.open(); err != nil {
		return wire.RawEvent{}, err
	}
	if r.f.sse != nil {
		ev, err := r.f.sse.Next()
		if err == nil && r.f.sse.Partial() {
			if fr := ev.Frame; len(fr) == 0 || fr[len(fr)-1] != '\n' && fr[len(fr)-1] != '\r' {
				return wire.RawEvent{}, io.EOF // cut inside a line: the caller tells a truncation
			}
		}
		return ev.Raw(), err
	}
	return r.f.jo.Next()
}

// Buffered is the number of bytes read from the input and not yet consumed (0 before the framing is
// known).
func (r *rawFrames) Buffered() int {
	switch {
	case r.f.sse != nil:
		return r.f.sse.Buffered()
	case r.f.jo != nil:
		return r.f.jo.Buffered()
	}
	return 0
}

// Ready reports whether Next returns without reading (false before the framing is known).
func (r *rawFrames) Ready() bool {
	switch {
	case r.f.sse != nil:
		return r.f.sse.Ready()
	case r.f.jo != nil:
		return r.f.jo.Ready()
	}
	return false
}

// Reframe completes the frame of a server-sent event whose data changed (wire.Reframer); objects have no
// frame.
func (r *rawFrames) Reframe(frame []byte, ev wire.RawEvent) []byte { return sse.Reframe(frame, ev) }

// Close gives up the reader's buffer.
func (r *rawFrames) Close() { r.f.close() }

var _ wire.Reframer = (*rawFrames)(nil)

// ScanEvent: an audio object is content with its base64 spanned as Media; a sentence is content; the
// object of code 20000000 ends the stream and carries the final usage; an error code (or a 153 or 151
// event) is an error.
func (codec) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	if ev.Comment {
		sc.Heartbeat = true
		return nil
	}
	o, err := scan(ev.Data)
	if err != nil {
		return err
	}
	switch {
	case o.failed(ev.Name):
		sc.Failed, sc.Terminal = true, true
	case o.code == vsapi.Success:
		sc.Terminal = true
		if o.usage != nil {
			u, err := readUsage(o.usage)
			sc.TakeUsage(ev.Data, o.usage, u, err) // unreadable, it is the event's UsageErr
			sc.FinalUsage = true
		}
	case o.audio != nil:
		sc.Content = true
		sc.Media, sc.MediaEncoding = o.audioAt, "base64"
	case o.sentence != nil:
		sc.Content = true
	default:
		sc.Heartbeat = true
	}
	return nil
}
