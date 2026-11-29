package completions

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/streamq"
	"github.com/Bowl42/modelwire/neutral"
)

// A stream is a series of text_completion objects, each a data: event, ended by data: [DONE]. Only the
// first choice (index 0) is read; its text is one text part. The usage comes on the chunk with the
// finish_reason (DeepSeek) or on a chunk of its own with no choices after it (OpenAI's include_usage),
// so the end event is sent at [DONE]; input that ends after a finish_reason without [DONE] ends cleanly
// too, and anything else is a truncated stream.

type decoder struct {
	r       *sse.Reader
	q       streamq.Queue
	started bool
	open    bool
	clean   bool
	done    bool
	ended   bool
	err     error
	stop    *neutral.Response
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *decoder) Close() { d.r.Close() }

func newDecoder(r io.Reader, b wire.Buffers) *decoder { return &decoder{r: sse.NewReader(r, b)} }

func (d *decoder) Raw() wire.RawEvent { return d.q.Raw() }

func (d *decoder) Next() (neutral.Event, error) {
	for d.q.Len() == 0 {
		if err := d.step(); err != nil {
			return neutral.Event{}, err
		}
	}
	return d.q.Pop(), nil
}

// step reads the next wire event (or the end of input) and queues the events it decodes; an error is the
// one Next returns.
func (d *decoder) step() error {
	if d.err != nil {
		return d.err
	}
	if d.done {
		return io.EOF
	}
	ev, err := d.r.Next()
	if err == io.EOF {
		if !d.clean {
			d.err = wire.Truncated(Name, "[DONE] or a finish_reason")
			return nil
		}
		d.q.Cur = wire.RawEvent{}
		d.finish()
		return nil
	}
	if err != nil {
		return err
	}
	d.q.Cur = ev.Raw()
	if ev.Comment {
		d.q.Emit(neutral.Event{Type: neutral.EventHeartbeat})
		return nil
	}
	if err := d.handle(ev); err != nil {
		if d.r.Partial() {
			err = wire.Truncated(Name, "[DONE] or a finish_reason")
		}
		d.err = err
	}
	return nil
}

// Ready reports whether Next returns without reading: an event is queued, or the reader has a complete
// wire event buffered (decoded here, so that one yielding no event is not mistaken for one that does).
func (d *decoder) Ready() bool {
	for d.q.Len() == 0 {
		if !d.r.Ready() {
			return false
		}
		if d.step() != nil {
			return true
		}
	}
	return true
}

type chunk struct {
	ID                string          `json:"id"`
	Model             string          `json:"model"`
	Created           json.RawMessage `json:"created"`
	SystemFingerprint json.RawMessage `json:"system_fingerprint"`
	Choices           []struct {
		Index        int     `json:"index"`
		Text         string  `json:"text"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
	Error json.RawMessage `json:"error"`
}

func (d *decoder) handle(ev sse.Event) error {
	if string(ev.Data) == "[DONE]" {
		d.finish()
		return nil
	}
	var c chunk
	if err := json.Unmarshal(ev.Data, &c); err != nil {
		return fmt.Errorf("%s stream: %w", Name, err)
	}
	if len(c.Error) > 0 && string(c.Error) != "null" {
		d.q.Emit(neutral.Event{Type: neutral.EventError, Error: apierror.Event(Name, ev.Data)})
		d.clean, d.ended = true, true
		return nil
	}
	if !d.started {
		d.started = true
		r := &neutral.Response{ID: c.ID, Model: c.Model, Origin: Name}
		if c.Created != nil {
			r.Extra.Set(Name, "created", c.Created)
		}
		if c.SystemFingerprint != nil {
			r.Extra.Set(Name, "system_fingerprint", c.SystemFingerprint)
		}
		d.q.Emit(neutral.Event{Type: neutral.EventStart, Response: r})
	}
	for _, ch := range c.Choices {
		if ch.Index != 0 {
			continue
		}
		if !d.open && d.stop == nil {
			d.open = true
			d.q.Emit(neutral.Event{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartText}})
		}
		if ch.Text != "" && d.open {
			d.q.Emit(neutral.Event{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: ch.Text}})
		}
		if ch.FinishReason != nil {
			d.closePart()
			d.stop = &neutral.Response{StopReason: stopReason(*ch.FinishReason), StopDetail: *ch.FinishReason}
			d.clean = true
		}
	}
	if len(c.Usage) > 0 && string(c.Usage) != "null" {
		u, err := decodeUsage(c.Usage)
		if err != nil {
			return fmt.Errorf("%s stream usage: %w", Name, err)
		}
		u.Raw = c.Usage
		d.q.Emit(neutral.Event{Type: neutral.EventUsage, Usage: u})
	}
	return nil
}

func (d *decoder) closePart() {
	if d.open {
		d.open = false
		d.q.Emit(neutral.Event{Type: neutral.EventPartEnd, Index: 0})
	}
}

// finish closes what is open and ends the response, at [DONE] or at a clean end of input.
func (d *decoder) finish() {
	d.done = true
	if !d.started || d.ended {
		return
	}
	d.ended = true
	d.closePart()
	end := d.stop
	if end == nil {
		end = &neutral.Response{}
	}
	d.q.Emit(neutral.Event{Type: neutral.EventEnd, Response: end})
}

// ---------------------------------------------------------------- encode

type encoder struct {
	w       *sse.Writer
	started bool
	id      string
	model   string
	created json.RawMessage
	clock   int64 // ResponseOptions.Created
	fp      json.RawMessage
	usage   *neutral.Usage
	closed  bool
	kinds   map[int]neutral.PartType // the type of each part, by event index
	sent    map[int]int              // the bytes of each text part written
}

func newEncoder(w io.Writer) *encoder { return &encoder{w: sse.NewWriter(w), sent: map[int]int{}} }

func (s *encoder) start(r *neutral.Response) {
	if s.started {
		return
	}
	s.started = true
	if r != nil {
		s.id, s.model = r.ID, r.Model
		if r.Origin == Name {
			x := r.Extra.Of(Name)
			s.created, s.fp = x["created"], x["system_fingerprint"]
		}
	}
	if s.created == nil && s.clock != 0 {
		s.created = json.RawMessage(fmt.Sprint(s.clock)) // the caller's clock (WithCreated); the encoder reads none
	}
}

// send writes one chunk; finish nil leaves the choice unfinished, choices false writes none.
func (s *encoder) send(text string, finish *string, choices bool, usage json.RawMessage) error {
	m := map[string]any{"id": s.id, "object": "text_completion", "model": s.model}
	if s.created != nil {
		m["created"] = s.created
	}
	if s.fp != nil {
		m["system_fingerprint"] = s.fp
	}
	cs := []any{}
	if choices {
		cs = append(cs, map[string]any{"text": text, "index": 0, "logprobs": nil, "finish_reason": finish})
	}
	m["choices"] = cs
	if usage != nil {
		m["usage"] = usage
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.w.Write("", b)
}

func (s *encoder) Write(e neutral.Event) error {
	switch e.Type {
	case neutral.EventHeartbeat:
		return s.w.Comment("") // a comment line: the format's own heartbeat
	case neutral.EventStart:
		s.start(e.Response)
	case neutral.EventPartStart:
		s.start(nil)
		if e.Part != nil {
			if s.kinds == nil {
				s.kinds = map[int]neutral.PartType{}
			}
			s.kinds[e.Index] = e.Part.Type
			if e.Part.Type == neutral.PartText && e.Part.Text != "" {
				s.sent[e.Index] += len(e.Part.Text)
				return s.send(e.Part.Text, nil, true, nil)
			}
		}
	case neutral.EventDelta:
		s.start(nil)
		// a completion is the text: the deltas of other parts (reasoning, tool arguments) are not written
		if e.Delta != nil && e.Delta.Text != "" && s.kinds[e.Index] == neutral.PartText {
			s.sent[e.Index] += len(e.Delta.Text)
			return s.send(e.Delta.Text, nil, true, nil)
		}
	case neutral.EventPartEnd:
		s.start(nil)
		if e.Part != nil && e.Part.Type == neutral.PartText && len(e.Part.Text) > s.sent[e.Index] {
			// text that came complete rather than as deltas
			rest := e.Part.Text[s.sent[e.Index]:]
			s.sent[e.Index] = len(e.Part.Text)
			return s.send(rest, nil, true, nil)
		}
	case neutral.EventUsage:
		s.usage = e.Usage
	case neutral.EventEnd:
		s.start(nil)
		var stop neutral.StopReason
		var detail string
		if e.Response != nil {
			stop, detail = e.Response.StopReason, e.Response.StopDetail
			if e.Response.Usage != nil {
				s.usage = e.Response.Usage // the end event's usage is the last word
			}
		}
		if stop == "" {
			stop = neutral.StopEnd
		}
		fr := wireStop(stop, detail)
		if err := s.send("", &fr, true, nil); err != nil {
			return err
		}
		if s.usage != nil {
			u, err := encodeUsage(s.usage, wire.ResponseOptions{}) // losses: wire.ReportLost
			if err != nil {
				return err
			}
			return s.send("", nil, false, u)
		}
	case neutral.EventError:
		if e.Error == nil {
			return nil
		}
		_, b := apierror.Encode(Name, e.Error)
		return s.w.Write("", b)
	}
	return nil
}

func (s *encoder) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.w.Write("", []byte("[DONE]"))
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *decoder) Buffered() int { return d.r.Buffered() + d.q.Len() }
