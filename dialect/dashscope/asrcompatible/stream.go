package asrcompatible

import (
	"bytes"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/transcript"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

func encodeError(e *neutral.Error) *wire.Response {
	status, b := apierror.Encode(Name, e)
	return wire.JSONError(status, b)
}

// StreamContentType: server-sent events.
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

// NewEventDecoder reads the stream (see the package doc); ctx.Request (a *neutral.TranscriptionRequest)
// gives the start event's model where the first chunk names none.
func (codec) NewEventDecoder(r io.Reader, ctx wire.StreamContext) wire.EventDecoder[neutral.TranscriptionEvent] {
	d := &decoder{r: sse.NewFrameReader(r, ctx.Buffers())}
	if req, ok := ctx.Request.(*neutral.TranscriptionRequest); ok && req != nil {
		d.model = req.Model
	}
	return d
}

type decoder struct {
	r       *sse.Reader
	q       transcript.Queue
	model   string
	started bool
	done    bool
	lang    string
	usage   *neutral.Usage
}

func (d *decoder) Next() (neutral.TranscriptionEvent, error) {
	for d.q.Len() == 0 {
		if d.done {
			return neutral.TranscriptionEvent{}, io.EOF
		}
		if err := d.step(); err != nil {
			return neutral.TranscriptionEvent{}, err
		}
	}
	return d.q.Pop(), nil
}

func (d *decoder) Raw() wire.RawEvent { return d.q.Raw() }

// Close gives the reader's buffer up.
func (d *decoder) Close() { d.r.Close() }

func (d *decoder) start(model string) {
	if d.started {
		return
	}
	d.started = true
	if model == "" {
		model = d.model
	}
	cur := d.q.Cur
	d.q.Cur = wire.RawEvent{}
	d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, Model: model, TextSource: neutral.TextFromText})
	d.q.Cur = cur
}

func (d *decoder) step() error {
	ev, err := d.r.Next()
	if err == io.EOF {
		d.r.Close()
		return wire.Truncated(Name, "data: [DONE]")
	}
	if err != nil {
		return err
	}
	d.q.Cur = ev.Raw()
	if ev.Comment {
		if !d.started {
			cur := d.q.Cur
			d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptHeartbeat})
			d.q.Cur = cur
			return nil
		}
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptHeartbeat})
		return nil
	}
	data := bytes.TrimSpace(ev.Data)
	if string(data) == "[DONE]" {
		d.start("")
		d.done = true
		d.r.Close()
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Usage: d.usage})
		return nil
	}
	c, err := scanChunk(data)
	if err != nil {
		return err
	}
	if c.err != nil {
		d.start("")
		d.done = true
		d.r.Close()
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptError, Error: apierror.Event(Name, data)})
		return nil
	}
	model, _ := jsonscan.String(c.model)
	d.start(model)
	if c.content != nil {
		s, ok := jsonscan.String(c.content)
		if !ok {
			return fmt.Errorf("%s: delta.content is not a string", Name)
		}
		if s != "" {
			d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptDelta, Text: s})
		}
	}
	if c.annotations != nil {
		if ls := annotationLanguages(c.annotations); len(ls) > 0 && ls[0] != d.lang {
			d.lang = ls[0]
			d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptLanguage, Languages: ls})
		}
	}
	if c.usage != nil {
		u, err := decodeUsage(append([]byte(nil), c.usage...), true)
		if err != nil {
			return err
		}
		d.usage = u
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptUsage, Usage: u})
	}
	return nil
}

// chunk is what one scan of a chunk tells: the spans of its model, the first choice's delta content and
// annotations, its usage, its error.
type chunk struct {
	model, content, annotations, usage, err []byte
}

func scanChunk(d []byte) (chunk, error) {
	var c chunk
	var top, arr, ch, dl jsonscan.Cursor
	top.Reset(d, 0)
	for {
		k, at, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.Is(k, "model"):
			c.model = d[at:top.Skip()]
		case jsonscan.Is(k, "usage"):
			if v := d[at:top.Skip()]; !jsonscan.IsNull(v) {
				c.usage = v
			}
		case jsonscan.Is(k, "error"):
			if v := d[at:top.Skip()]; !jsonscan.IsNull(v) {
				c.err = v
			}
		case jsonscan.Is(k, "choices") && d[at] == '[':
			arr.Reset(d, at)
			first := true
			for {
				_, cs, ok := arr.Next()
				if !ok {
					break
				}
				if !first || d[cs] != '{' {
					arr.Skip()
					continue
				}
				first = false
				ch.Reset(d, cs)
				for {
					ck, vs, ok := ch.Next()
					if !ok {
						break
					}
					if !jsonscan.Is(ck, "delta") || d[vs] != '{' {
						ch.Skip()
						continue
					}
					dl.Reset(d, vs)
					for {
						dk, ds, ok := dl.Next()
						if !ok {
							break
						}
						end := dl.Skip()
						switch {
						case jsonscan.Is(dk, "content") && !jsonscan.IsNull(d[ds:end]):
							c.content = d[ds:end]
						case jsonscan.Is(dk, "annotations") && !jsonscan.IsNull(d[ds:end]):
							c.annotations = d[ds:end]
						}
					}
					if err := dl.Err(); err != nil {
						return c, err
					}
					ch.Past(dl.End())
				}
				if err := ch.Err(); err != nil {
					return c, err
				}
				arr.Past(ch.End())
			}
			if err := arr.Err(); err != nil {
				return c, err
			}
			top.Past(arr.End())
		default:
			top.Skip()
		}
	}
	if err := top.Err(); err != nil {
		return c, fmt.Errorf("%s: %w", Name, err)
	}
	return c, nil
}

// ---------------------------------------------------------------- writing

// NewEventEncoder writes the stream through the transcript writer of opt's policy (see the package doc).
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, _ wire.StreamDescriptor) wire.EventEncoder[neutral.TranscriptionEvent] {
	s := &sink{w: sse.NewWriter(w), opt: opt}
	return &encoder{s: s, w: transcript.NewWriter(s, opt)}
}

// encoder gives the sink the start event's model, which the writer keeps to itself.
type encoder struct {
	s *sink
	w *transcript.Writer
}

func (e *encoder) Write(ev neutral.TranscriptionEvent) error {
	if ev.Type == neutral.TranscriptStart && e.s.model == "" {
		e.s.model = ev.Model
	}
	return e.w.Write(ev)
}

func (e *encoder) Close() error { return e.w.Close() }

type sink struct {
	w     *sse.Writer
	opt   wire.ResponseOptions
	model string
	langs []string
	b     []byte
}

func (s *sink) head(b []byte) []byte {
	b = append(b, '{')
	if s.model != "" {
		b = append(append(b, `"model":`...), transcript.AppendString(nil, s.model)...)
		b = append(b, ',')
	}
	return append(b, `"object":"chat.completion.chunk","choices":[`...)
}

func (s *sink) appendAnnotations(b []byte) []byte {
	if len(s.langs) == 0 {
		return b
	}
	b = append(b, `"annotations":[{"type":"audio_info","language":`...)
	b = transcript.AppendString(b, s.langs[0])
	return append(b, `}],`...)
}

func (s *sink) CheckDelta(string) error { return nil }

func (s *sink) Delta(text, _ string) error {
	b := s.head(s.b[:0])
	b = append(b, `{"index":0,"delta":{`...)
	b = s.appendAnnotations(b)
	b = transcript.AppendString(append(b, `"content":`...), text)
	s.b = append(b, `}}]}`...)
	return s.w.Write("", s.b)
}

func (s *sink) CheckSegment(seg *neutral.Segment, _ []neutral.Word) error {
	return transcript.Lose(s.opt, "transcript_segment", "segments["+seg.ID+"]", "the dialect's stream carries no segments")
}

func (s *sink) Segment(*neutral.Segment, []neutral.Word) error { return nil }

func (s *sink) Language(langs []string) error {
	s.langs = append(s.langs[:0], langs...)
	return nil
}

func (s *sink) CheckDone(d *transcript.Done) error {
	if u := d.Usage; u != nil {
		for k := range u.Units {
			if k != "audio_in_duration" {
				return transcript.Lose(s.opt, "usage_field", "usage.units."+k, "the usage counts tokens and audio seconds only")
			}
		}
		if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) || u.States(neutral.CountOf(neutral.UsageReasoningTokens)) || len(u.CacheWriteTokens) > 0 {
			return transcript.Lose(s.opt, "usage_field", "usage", "the usage has no place for cache or reasoning counts")
		}
	}
	if r := d.Response; r != nil && r.Seconds != nil {
		return transcript.Lose(s.opt, "response_field", "seconds", "the stream states no audio length beside the usage")
	}
	return nil
}

func (s *sink) Done(d *transcript.Done) error {
	if len(d.Languages) > 0 {
		s.langs = append(s.langs[:0], d.Languages...)
	}
	if s.model == "" {
		s.model = d.Model
	}
	b := s.head(s.b[:0])
	b = append(b, `{"index":0,"delta":{`...)
	b = s.appendAnnotations(b)
	if b[len(b)-1] == ',' {
		b = b[:len(b)-1]
	}
	b = append(b, `},"finish_reason":"stop"}]}`...)
	s.b = b
	if err := s.w.Write("", s.b); err != nil {
		return err
	}
	if d.Usage != nil {
		b = s.head(s.b[:0])
		b = append(b, `],"usage":`...)
		b = appendUsage(b, d.Usage)
		s.b = append(b, '}')
		if err := s.w.Write("", s.b); err != nil {
			return err
		}
	}
	return s.w.Write("", []byte("[DONE]"))
}

func (s *sink) Heartbeat() error { return s.w.Comment("") }

func (s *sink) Error(e *neutral.Error) error {
	_, b := apierror.Encode(Name, e)
	return s.w.Write("", b)
}

// ---------------------------------------------------------------- passthrough

func spec() *patch.Spec {
	return patch.Cached(Name, func() *patch.Spec {
		return patch.ChatLike(nil, nil, []string{"seconds"}, func(raw []byte) (*neutral.Usage, error) {
			return decodeUsage(raw, false)
		})
	})
}

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return spec().PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec().ScanBody(body) }

// ReportsModel: the answers name the model.
func (codec) ReportsModel() bool { return true }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	if ev.Comment || string(bytes.TrimSpace(ev.Data)) == "[DONE]" {
		return wire.Patched{}, nil
	}
	return spec().PatchEvent(dst, ev, p, add, spans)
}

// ScanEvent: a Chat Completions chunk (patch.ScanChat): its content spanned as Text, [DONE] ends the
// stream, the usage chunk carries the final usage.
func (codec) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	return patch.ScanChat(ev, func(raw []byte) (*neutral.Usage, error) { return decodeUsage(raw, false) }, nil, "delta",
		func(k []byte) bool { return jsonscan.Is(k, "content") }, sc)
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, _ wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, nil)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }
