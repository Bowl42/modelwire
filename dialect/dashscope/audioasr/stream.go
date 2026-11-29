package audioasr

import (
	"bytes"
	"fmt"
	"io"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsasr"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/transcript"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

// StreamContentType: server-sent events.
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

// NewEventDecoder reads the stream (see the package doc); ctx.Request (a *neutral.TranscriptionRequest)
// gives the start event's model.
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
	// text is the last snapshot's text; stable whether it was declared stable whole; ended whether the
	// last event's sentences had all ended
	text   string
	stable bool
	ended  bool
	usage  *neutral.Usage
	segs   map[string]*segState
}

type segState struct {
	revision int
	final    bool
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

func (d *decoder) step() error {
	if !d.started {
		d.started = true
		d.q.Cur = wire.RawEvent{}
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, Model: d.model, TextSource: neutral.TextFromText})
		return nil
	}
	ev, err := d.r.Next()
	if err == io.EOF {
		d.r.Close()
		if !d.ended {
			return wire.Truncated(Name, "an event whose sentences have all ended")
		}
		d.q.Cur = wire.RawEvent{}
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Usage: d.usage,
			Response: &neutral.TranscriptionResponse{Model: d.model, Text: d.text, Usage: d.usage, Origin: Name}})
		d.done = true
		return nil
	}
	if err != nil {
		return err
	}
	d.q.Cur = ev.Raw()
	if ev.Comment {
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptHeartbeat})
		return nil
	}
	if ev.Name == dsapi.ErrorEvent {
		d.done = true
		d.r.Close()
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptError, Error: dsaudio.StreamError(Name, ev.Data)})
		return nil
	}
	c, err := scanEvent(ev.Data, nil)
	if err != nil {
		return err
	}
	if c.failed {
		d.done = true
		d.r.Close()
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptError, Error: dsaudio.StreamError(Name, ev.Data)})
		return nil
	}
	list := c.sentences
	if list == nil && c.sentence != nil {
		list = [][]byte{c.sentence}
	}
	ended := len(list) > 0 && (c.sentence == nil || c.sentenceEnded)
	segs := make([]neutral.Segment, len(list))
	words := make([][]neutral.Word, len(list))
	for i, raw := range list {
		if segs[i], words[i], err = sentence(raw); err != nil {
			return err
		}
		ended = ended && segs[i].Final
	}
	d.ended = ended
	if c.hasText {
		t, ok := jsonscan.String(c.text)
		if !ok {
			return fmt.Errorf("%s: output.text is not a string", Name)
		}
		if t != d.text || ended && !d.stable {
			e := neutral.TranscriptionEvent{Type: neutral.TranscriptSnapshot, Text: t}
			if ended {
				e.Stable = len(t)
			}
			d.text, d.stable = t, ended
			d.q.Emit(e)
		}
	}
	for i := range segs {
		d.segment(&segs[i], words[i])
	}
	if c.usage != nil {
		o, err := wirejson.Parse(c.usage)
		if err != nil {
			return fmt.Errorf("%s: usage: %w", Name, err)
		}
		d.usage = dsasr.SecondsUsage(Name, seconds, o, append([]byte(nil), c.usage...))
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptUsage, Usage: d.usage})
	}
	return nil
}

// segment emits the next version of a sentence's segment, unless it was read final.
func (d *decoder) segment(s *neutral.Segment, words []neutral.Word) {
	st := d.segs[s.ID]
	if st != nil && st.final {
		return
	}
	if st == nil {
		if d.segs == nil {
			d.segs = map[string]*segState{}
		}
		st = &segState{revision: -1}
		d.segs[s.ID] = st
	}
	st.revision++
	st.final = s.Final
	s.Revision = st.revision
	seg := *s
	d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptSegment, Segment: &seg, Words: words})
}

// event is what one scan of an event tells: the spans of output.text, sentence, sentences and usage.
type event struct {
	text          []byte // output.text as written (a JSON string)
	hasText       bool
	textAt        wire.Span
	sentence      []byte
	sentenceEnded bool
	sentences     [][]byte
	usage         []byte
	failed        bool
}

// scanEvent reads an event's members in one pass; with sc, the text of output.text is spanned.
// sentenceShown reports whether a sentence's text is seen (wire.Facts.Visible).
func sentenceShown(s []byte) bool {
	t, _ := jsonscan.Find(s, "text")
	return patch.Shown(t)
}

func scanEvent(d []byte, sc *wire.Scan) (event, error) {
	var e event
	var top, out jsonscan.Cursor
	top.Reset(d, jsonscan.SkipSpace(d, 0))
	for {
		k, at, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.Is(k, "output"):
			// of an output named twice the last holds, as a decoder reads it
			e.sentence, e.sentenceEnded, e.sentences = nil, false, nil
			if d[at] != '{' {
				top.Skip()
				break
			}
			out.Reset(d, at)
			for {
				ok2, os, ok := out.Next()
				if !ok {
					break
				}
				end := out.Skip()
				v := d[os:end]
				switch {
				case jsonscan.Is(ok2, "text"):
					if v[0] == '"' {
						e.text, e.hasText, e.textAt = v, true, wire.Span{Start: os, End: end}
						if sc != nil {
							patch.Text(sc, d, os, end, false)
						}
					}
				case jsonscan.Is(ok2, "sentence"):
					if v[0] == '{' {
						e.sentence = v
						if x, ok := jsonscan.Find(v, "sentence_end"); ok {
							e.sentenceEnded = string(bytes.TrimSpace(x)) == "true"
						}
					}
				case jsonscan.Is(ok2, "sentences"):
					if v[0] == '[' {
						e.sentences = [][]byte{}
						if _, err := jsonscan.Elements(v, 0, func(s, t int) bool {
							e.sentences = append(e.sentences, v[s:t])
							return true
						}); err != nil {
							return e, err
						}
					}
				}
			}
			if err := out.Err(); err != nil {
				return e, err
			}
			top.Past(out.End())
		case jsonscan.Is(k, "usage"):
			e.usage = d[at:top.Skip()] // of one named twice the last, as a decoder reads it
			if jsonscan.IsNull(e.usage) {
				e.usage = nil
			}
		case jsonscan.Is(k, "code"):
			v := d[at:top.Skip()]
			e.failed = len(v) > 2 && v[0] == '"'
		default:
			top.Skip()
		}
	}
	if err := top.Err(); err != nil {
		return e, fmt.Errorf("%s: %w", Name, err)
	}
	return e, nil
}

// ---------------------------------------------------------------- writing

// NewEventEncoder writes the stream as the dialect's events (see the package doc).
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, _ wire.StreamDescriptor) wire.EventEncoder[neutral.TranscriptionEvent] {
	return &encoder{w: dsaudio.NewWriter(w), opt: opt}
}

type encoder struct {
	w       *dsaudio.Writer
	opt     wire.ResponseOptions
	err     error
	started bool
	done    bool
	fold    []byte
	b       []byte
	usage   *neutral.Usage
	// last is the last segment version written, its words; open the segments seen and not final, by
	// first appearance
	last      *neutral.Segment
	lastWords []neutral.Word
	open      []string
}

func (e *encoder) Write(ev neutral.TranscriptionEvent) error {
	if e.err != nil {
		return e.err
	}
	if err := e.write(&ev); err != nil {
		e.err = err
		return err
	}
	return nil
}

func (e *encoder) write(ev *neutral.TranscriptionEvent) error {
	if e.done {
		if ev.Type == neutral.TranscriptHeartbeat {
			return nil
		}
		return fmt.Errorf("%s: a %s event after the end", Name, ev.Type)
	}
	if !e.started && ev.Type != neutral.TranscriptStart && ev.Type != neutral.TranscriptHeartbeat && ev.Type != neutral.TranscriptError {
		return &neutral.TranscriptProtocolError{Code: "start_event", Message: fmt.Sprintf("a %s event before the start event", ev.Type)}
	}
	switch ev.Type {
	case neutral.TranscriptStart:
		if e.started {
			return &neutral.TranscriptProtocolError{Code: "start_event", Message: "a second start event"}
		}
		e.started = true
	case neutral.TranscriptDelta:
		e.fold = append(e.fold, ev.Text...)
		return e.frame(nil, nil, false)
	case neutral.TranscriptSnapshot:
		e.fold = append(e.fold[:0], ev.Text...)
		return e.frame(nil, nil, false)
	case neutral.TranscriptSegment:
		s := ev.Segment
		if s == nil {
			return fmt.Errorf("%s: a segment event without a segment", Name)
		}
		if _, err := strconv.Atoi(s.ID); err != nil {
			return transcript.Lose(e.opt, "transcript_segment", "segments["+s.ID+"]", "a sentence_id is a whole number")
		}
		if err := e.checkSegment(s); err != nil {
			return err
		}
		e.track(s)
		seg := *s
		e.last, e.lastWords = &seg, append(e.lastWords[:0], ev.Words...)
		return e.frame(&seg, e.lastWords, false)
	case neutral.TranscriptLanguage:
		return transcript.Lose(e.opt, "response_field", "languages", "the dialect's stream has no language field")
	case neutral.TranscriptUsage:
		if ev.Usage != nil {
			if err := e.checkUsage(ev.Usage); err != nil {
				return err
			}
			e.usage = ev.Usage
		}
	case neutral.TranscriptEnd:
		return e.end(ev)
	case neutral.TranscriptError:
		if ev.Error == nil {
			return fmt.Errorf("%s: an error event without an error", Name)
		}
		e.done = true
		return e.w.Error(Name, ev.Error)
	case neutral.TranscriptHeartbeat:
		return e.w.Comment()
	default:
		return fmt.Errorf("%s: unknown transcription event %q", Name, ev.Type)
	}
	return nil
}

// checkSegment reports what of a segment a sentence has no member for.
func (e *encoder) checkSegment(s *neutral.Segment) error {
	if s.Speaker != "" {
		if _, err := strconv.Atoi(s.Speaker); err != nil {
			if err := transcript.Lose(e.opt, "segment_field", "segments["+s.ID+"].speaker", "a speaker_id is a whole number"); err != nil {
				return err
			}
		}
	}
	if s.Language != "" {
		if err := transcript.Lose(e.opt, "segment_field", "segments["+s.ID+"].language", "a sentence has no language"); err != nil {
			return err
		}
	}
	if s.Emotion != "" {
		if err := transcript.Lose(e.opt, "segment_field", "segments["+s.ID+"].emotion", "a sentence has no emotion"); err != nil {
			return err
		}
	}
	return nil
}

func (e *encoder) checkUsage(u *neutral.Usage) error {
	for k := range u.Units {
		if k != "audio_in_duration" {
			return transcript.Lose(e.opt, "usage_field", "usage.units."+k, "the usage counts audio seconds and tokens only")
		}
	}
	if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) || u.States(neutral.CountOf(neutral.UsageReasoningTokens)) || len(u.CacheWriteTokens) > 0 || len(u.InputByModality) > 0 || len(u.OutputByModality) > 0 {
		return transcript.Lose(e.opt, "usage_field", "usage", "the usage has no place for cache, reasoning or modality counts")
	}
	return nil
}

// track keeps the segments not final, in order of first appearance.
func (e *encoder) track(s *neutral.Segment) {
	at := -1
	for i, id := range e.open {
		if id == s.ID {
			at = i
			break
		}
	}
	switch {
	case at < 0 && !s.Final:
		e.open = append(e.open, s.ID)
	case at >= 0 && s.Final:
		e.open = append(e.open[:at], e.open[at+1:]...)
	}
}

// frame writes an event of the text so far, with a sentence where given (ended forces it ended), and the
// usage where the sentence has ended.
func (e *encoder) frame(s *neutral.Segment, words []neutral.Word, ended bool) error {
	b := append(e.b[:0], `{"output":{"text":`...)
	b = transcript.AppendString(b, string(e.fold))
	end := false
	if s != nil {
		b = append(b, `,"sentence":`...)
		b, _ = appendSentence(b, s, words, ended)
		end = s.Final || ended
	}
	b = append(b, '}')
	if end && e.usage != nil {
		b = append(b, `,"usage":`...)
		b = dsasr.AppendSecondsUsage(b, Name, seconds, e.usage)
	}
	e.b = append(b, '}')
	return e.w.Result(e.b)
}

// end writes the last event: the end's text, the last segment ended.
func (e *encoder) end(ev *neutral.TranscriptionEvent) error {
	if u := ev.Usage; u != nil {
		if err := e.checkUsage(u); err != nil {
			return err
		}
		e.usage = u
	}
	if r := ev.Response; r != nil {
		if r.Usage != nil {
			if err := e.checkUsage(r.Usage); err != nil {
				return err
			}
			e.usage = r.Usage
		}
		if len(r.Languages) > 0 {
			if err := transcript.Lose(e.opt, "response_field", "languages", "the dialect's stream has no language field"); err != nil {
				return err
			}
		}
		if r.Seconds != nil {
			if err := transcript.Lose(e.opt, "response_field", "seconds", "the dialect's stream states no audio length beside the usage"); err != nil {
				return err
			}
		}
		e.fold = append(e.fold[:0], r.Text...)
	}
	for _, id := range e.open {
		if err := transcript.Lose(e.opt, wire.LossSegmentNotFinal, "segments["+id+"]", "the segment had no final version; it is written ended"); err != nil {
			return err
		}
	}
	e.done = true
	s, words := e.last, e.lastWords
	if s == nil {
		s = &neutral.Segment{ID: "1", Text: string(e.fold)}
	}
	return e.frame(s, words, true)
}

// Close ends the stream as the end event does, if none came.
func (e *encoder) Close() error {
	if e.err != nil || e.done {
		return e.err
	}
	return e.end(&neutral.TranscriptionEvent{Type: neutral.TranscriptEnd})
}

// ---------------------------------------------------------------- passthrough

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"duration": patch.Leaf, "input_tokens": patch.Leaf, "output_tokens": patch.Leaf, "total_tokens": patch.Leaf,
}}

var responseShape = patch.Obj(patch.KindResponse, []string{"request_id", "status_code", "code", "message"}, map[string]*patch.Shape{
	"output": patch.Obj("", []string{"text", "sentence", "sentences"}, nil),
	"usage":  usageShape,
})

func spec() *patch.Spec {
	return patch.Cached(Name, func() *patch.Spec {
		return &patch.Spec{
			Body:    responseShape,
			Event:   func(wire.RawEvent) *patch.Shape { return responseShape },
			UsageAt: "usage",
			// output, which every DashScope answer carries ({request_id, output, usage}); an error body has none
			Identity: []patch.Ident{patch.Is("output")},
			DecodeUsage: func(raw []byte) (*neutral.Usage, error) {
				o, err := wirejson.Parse(raw)
				if err != nil {
					return nil, err
				}
				u := dsasr.SecondsUsage(Name, seconds, o, raw)
				u.Extra = nil
				return u, nil
			},
		}
	})
}

func (codec) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return spec().PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec().ScanBody(body) }

// ReportsModel: the answers name no model.
func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	if ev.Name == dsapi.ErrorEvent || ev.Comment {
		return wire.Patched{}, nil
	}
	return spec().PatchEvent(dst, ev, p, add, spans)
}

// ScanEvent tells what an event is, in one scan: its text (the transcript so far, spanned as Text), its
// usage (each event carrying usage reports the usage so far); an event whose sentences have all ended may
// be the last (Complete: the dialect has no terminal event); an error event fails and ends the stream.
func (codec) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	switch {
	case ev.Comment:
		sc.Heartbeat = true
		return nil
	case ev.Name == dsapi.ErrorEvent:
		sc.Failed, sc.Terminal = true, true
		return nil
	}
	e, err := scanEvent(ev.Data, sc)
	if err != nil {
		return err
	}
	if e.failed {
		sc.Failed, sc.Terminal = true, true
		return nil
	}
	sc.Content = sc.Texts > 0 || e.sentence != nil || e.sentences != nil
	sc.Shows = sentenceShown(e.sentence)
	for _, s := range e.sentences {
		sc.Shows = sc.Shows || sentenceShown(s)
	}
	ended := e.sentence != nil && e.sentenceEnded || e.sentence == nil && len(e.sentences) > 0
	for _, s := range e.sentences {
		x, _ := jsonscan.Find(s, "sentence_end")
		ended = ended && string(bytes.TrimSpace(x)) == "true"
	}
	sc.Complete = ended
	if e.usage != nil {
		// not an object, the usage is the event's UsageErr: the event is whole
		var usage *neutral.Usage
		o, err := wirejson.Parse(e.usage)
		if err == nil {
			usage = dsasr.SecondsUsage(Name, seconds, o, e.usage)
			usage.Extra = nil
		}
		sc.TakeUsage(ev.Data, e.usage, usage, err)
		sc.FinalUsage = ended
	}
	return nil
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, _ wire.StreamContext) wire.RawReader {
	return dsaudio.NewRawReader(r, buf)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return dsaudio.NewRawWriter(w) }
