package transcriptions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/transcript"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Event types.
const (
	eventDelta   = "transcript.text.delta"
	eventSegment = "transcript.text.segment"
	eventDone    = "transcript.text.done"
)

// StreamContentType is text/event-stream.
func (transcriber) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

// NewEventDecoder reads the stream; ctx.Request (a *neutral.TranscriptionRequest) gives the start event's
// model where the events name none.
func (t transcriber) NewEventDecoder(r io.Reader, ctx wire.StreamContext) wire.EventDecoder[neutral.TranscriptionEvent] {
	d := &decoder{c: t.codec, r: sse.NewFrameReader(r, ctx.Buffers())}
	if req, ok := ctx.Request.(*neutral.TranscriptionRequest); ok && req != nil {
		d.model = req.Model
	}
	return d
}

type decoder struct {
	c       codec
	r       *sse.Reader
	q       transcript.Queue
	model   string
	started bool
	done    bool
}

func (d *decoder) Next() (neutral.TranscriptionEvent, error) {
	for d.q.Len() == 0 {
		if d.done {
			d.r.Close()
			return neutral.TranscriptionEvent{}, io.EOF
		}
		if err := d.step(); err != nil {
			d.r.Close()
			return neutral.TranscriptionEvent{}, err
		}
	}
	return d.q.Pop(), nil
}

func (d *decoder) Raw() wire.RawEvent { return d.q.Raw() }

// Close gives up the reader's buffer.
func (d *decoder) Close() { d.r.Close() }

// isDone reports whether an event's data is the [DONE] line.
func isDone(data []byte) bool { return bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) }

func (d *decoder) step() error {
	name := d.c.Name()
	ev, err := d.r.Next()
	if err == io.EOF {
		return wire.Truncated(name, eventDone)
	}
	if err != nil {
		return err
	}
	data := ev.Data
	if !d.started {
		d.started = true
		model := d.model
		if !ev.Comment && !isDone(data) {
			if v, ok := jsonscan.Find(data, "model"); ok {
				if s, ok := jsonscan.String(v); ok && s != "" {
					model = s
				}
			}
		}
		d.q.Cur = wire.RawEvent{}
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, Model: model, TextSource: neutral.TextFromText})
		d.model = model
	}
	d.q.Cur = ev.Raw()
	if ev.Comment {
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptHeartbeat})
		return nil
	}
	if isDone(data) {
		// [DONE] before transcript.text.done (Zhipu's terminator): the end states nothing
		d.done = true
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptEnd})
		return nil
	}
	tv, _ := jsonscan.Find(data, "type")
	switch typ, _ := jsonscan.String(tv); typ {
	case eventDelta:
		v, ok := jsonscan.Find(data, "delta")
		text, sok := jsonscan.String(v)
		if !ok || !sok {
			return fmt.Errorf("%s: %s without a delta", name, eventDelta)
		}
		e := neutral.TranscriptionEvent{Type: neutral.TranscriptDelta, Text: text}
		if v, ok := jsonscan.Find(data, "segment_id"); ok {
			if id, ok := jsonscan.String(v); ok && id != "" {
				e.Segment = &neutral.Segment{ID: id}
			}
		}
		d.q.Emit(e)
	case eventSegment:
		s := &neutral.Segment{Final: true}
		var err error
		s.ID, _ = str(data, "id")
		s.Text, _ = str(data, "text")
		s.Speaker, _ = str(data, "speaker")
		if s.Start, err = num(data, "start"); err != nil {
			return fmt.Errorf("%s: %s: %w", name, eventSegment, err)
		}
		if s.End, err = num(data, "end"); err != nil {
			return fmt.Errorf("%s: %s: %w", name, eventSegment, err)
		}
		d.q.Emit(neutral.TranscriptionEvent{Type: neutral.TranscriptSegment, Segment: s})
	case eventDone:
		d.done = true
		o, err := wirejson.Parse(data)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", name, eventDone, err)
		}
		delete(o, "type")
		_, stated := o["text"]
		r := &neutral.TranscriptionResponse{Origin: name}
		if err := d.c.decodeFields(o, r); err != nil {
			return fmt.Errorf("%s: %s: %w", name, eventDone, err)
		}
		if r.Model == "" {
			r.Model = d.model
		}
		e := neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Usage: r.Usage}
		if stated {
			e.Response = r // the done event states the whole text
		}
		d.q.Emit(e)
	default:
		// an event type the page does not list: nothing of it is read
	}
	return nil
}

func str(data []byte, k string) (string, bool) {
	v, ok := jsonscan.Find(data, k)
	if !ok {
		return "", false
	}
	return jsonscan.String(v)
}

func num(data []byte, k string) (float64, error) {
	v, ok := jsonscan.Find(data, k)
	if !ok {
		return 0, nil
	}
	return strconv.ParseFloat(string(bytes.TrimSpace(v)), 64)
}

// ---------------------------------------------------------------- encode

// NewEventEncoder writes the stream through the transcript writer of opt's policy.
func (t transcriber) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, _ wire.StreamDescriptor) wire.EventEncoder[neutral.TranscriptionEvent] {
	return transcript.NewWriter(&sink{w: sse.NewWriter(w), opt: opt}, opt)
}

// sink writes the events as data lines, the type in the data.
type sink struct {
	w     *sse.Writer
	opt   wire.ResponseOptions
	b     []byte
	langs []string
}

func (s *sink) CheckDelta(string) error { return nil }

func (s *sink) Delta(text, segment string) error {
	b := append(s.b[:0], `{"type":"`+eventDelta+`","delta":`...)
	b = transcript.AppendString(b, text)
	if segment != "" {
		b = transcript.AppendString(append(b, `,"segment_id":`...), segment)
	}
	s.b = append(b, '}')
	return s.w.Write("", s.b)
}

func (s *sink) CheckSegment(seg *neutral.Segment, words []neutral.Word) error {
	return transcript.CheckSegmentFields(s.opt, seg, words)
}

func (s *sink) Segment(seg *neutral.Segment, _ []neutral.Word) error {
	b := append(s.b[:0], `{"type":"`+eventSegment+`","id":`...)
	b = transcript.AppendString(b, seg.ID)
	b = transcript.AppendFloat(append(b, `,"start":`...), seg.Start)
	b = transcript.AppendFloat(append(b, `,"end":`...), seg.End)
	b = transcript.AppendString(append(b, `,"text":`...), seg.Text)
	b = transcript.AppendString(append(b, `,"speaker":`...), seg.Speaker)
	s.b = append(b, '}')
	return s.w.Write("", s.b)
}

// Language keeps the languages for the done event, the only one that carries them.
func (s *sink) Language(langs []string) error {
	s.langs = append(s.langs[:0], langs...)
	return nil
}

func (s *sink) CheckDone(d *transcript.Done) error {
	if u := d.Usage; u != nil {
		if len(u.Units) > 0 {
			if err := transcript.Lose(s.opt, "usage_field", "usage.units", "the done event's usage counts tokens only"); err != nil {
				return err
			}
		}
		if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) || u.States(neutral.CountOf(neutral.UsageReasoningTokens)) || len(u.OutputByModality) > 0 || len(u.CacheWriteTokens) > 0 || u.Cost != nil {
			if err := transcript.Lose(s.opt, "usage_field", "usage", "the done event's usage has no place for cache, reasoning, output modality counts or a cost"); err != nil {
				return err
			}
		}
	}
	if r := d.Response; r != nil {
		for _, f := range [...]struct {
			set  bool
			path string
		}{{r.Seconds != nil, "seconds"}, {len(r.Segments) > 0, "segments"}, {len(r.Words) > 0, "words"},
			{len(mediawire.Wire(r.Extra, Name)) > 0, "extra"}} {
			if f.set {
				if err := transcript.Lose(s.opt, "response_field", f.path, "the done event carries only the text, languages and usage"); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *sink) Done(d *transcript.Done) error {
	b := append(s.b[:0], `{"type":"`+eventDone+`","text":`...)
	b = transcript.AppendString(b, d.Text)
	langs := d.Languages
	if len(langs) == 0 {
		langs = s.langs
	}
	if len(langs) > 0 {
		b = append(b, `,"languages":[`...)
		for i, l := range langs {
			if i > 0 {
				b = append(b, ',')
			}
			b = transcript.AppendString(append(b, `{"code":`...), l)
			b = append(b, '}')
		}
		b = append(b, ']')
	}
	if u := d.Usage; u != nil {
		// a count the usage does not state is not written: one unread is written as it came (kept in
		// Extra), else left out; the total only of counts both stated, nothing unread, else as it came
		kept := u.Extra.Of(Name)
		in, out := u.States(neutral.CountOf(neutral.UsageInputTokens)), u.States(neutral.CountOf(neutral.UsageOutputTokens))
		inRaw, outRaw := unstatedRaw(u, kept, "input_tokens", in, neutral.UsageInputTokens), unstatedRaw(u, kept, "output_tokens", out, neutral.UsageOutputTokens)
		total := kept["total_tokens"] != nil || in && out && len(u.Unread) == 0
		if in || out || inRaw != nil || outRaw != nil {
			// the tokens kind's required members (requiredUsage) it cannot write are reported; refused,
			// nothing of the event is written
			has := func(m string) bool {
				switch m {
				case "input_tokens":
					return in || inRaw != nil
				case "output_tokens":
					return out || outRaw != nil
				}
				return total
			}
			if err := unstated(s.opt, kept, u.Marks, Name, `"tokens"`, has); err != nil {
				return err
			}
			b = append(b, `,"usage":{"type":"tokens"`...)
			switch {
			case in:
				b = strconv.AppendInt(append(b, `,"input_tokens":`...), int64(u.InputTokens), 10)
			case inRaw != nil:
				b = append(append(b, `,"input_tokens":`...), inRaw...)
			}
			audio, hasAudio := u.InputByModality["audio"]
			text, hasText := u.InputByModality["text"]
			if hasAudio || hasText {
				b = append(b, `,"input_token_details":{`...)
				if hasText {
					b = strconv.AppendInt(append(b, `"text_tokens":`...), int64(text), 10)
				}
				if hasAudio {
					if hasText {
						b = append(b, ',')
					}
					b = strconv.AppendInt(append(b, `"audio_tokens":`...), int64(audio), 10)
				}
				b = append(b, '}')
			}
			switch {
			case out:
				b = strconv.AppendInt(append(b, `,"output_tokens":`...), int64(u.OutputTokens), 10)
			case outRaw != nil:
				b = append(append(b, `,"output_tokens":`...), outRaw...)
			}
			if t := kept["total_tokens"]; t != nil {
				b = append(append(b, `,"total_tokens":`...), t...)
			} else if in && out && len(u.Unread) == 0 {
				b = strconv.AppendInt(append(b, `,"total_tokens":`...), int64(u.InputTokens+u.OutputTokens), 10)
			}
			b = append(b, '}')
		}
	}
	s.b = append(b, '}')
	return s.w.Write("", s.b)
}

// unstatedRaw is the value, as it came, of a count of the done event's usage the usage does not state
// (stated false) and could not read (Unstated): kept in Extra under name; nil where there is none.
func unstatedRaw(u *neutral.Usage, kept map[string]json.RawMessage, name string, stated bool, f neutral.UsageFields) json.RawMessage {
	if stated || !u.Unstated(neutral.CountOf(f)) {
		return nil
	}
	return kept[name]
}

func (s *sink) Heartbeat() error { return s.w.Comment("") }

func (s *sink) Error(*neutral.Error) error {
	return transcript.Lose(s.opt, "stream_error", "error", "the stream has no error event")
}
