package dschat

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/streamq"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- decode

// A stream is a series of "result" events, each a whole response object ({request_id, output, usage}),
// ended by the event whose finish_reason is set (not null, and not the string "null"), or by an "error"
// event. With incremental_output each event carries what was added; without it, everything so far. The
// decoder tells the two apart by the first content that comes twice: an event whose text extends the text
// so far is cumulative. Reasoning, content, each tool call (by its index, else its place in the list) and
// each image are parts of their own; usage, which every event carries so far, is reported at the end.

type streamDecoder struct {
	c        *Codec
	r        *sse.Reader
	q        streamq.Queue
	started  bool
	done     bool
	err      error
	mode     int // 0 unknown, 1 incremental, 2 cumulative
	next     int
	open     map[int]bool
	textPart *streamPart
	rc       *streamPart
	calls    map[int]*streamPart
	images   map[string]bool
	usage    *neutral.Usage
	// usageRaw is the usage the last event carried (each carries the usage so far; the event's own bytes,
	// which the reader does not reuse), decoded once, when the stream ends
	usageRaw []byte
	output   map[string]json.RawMessage // the rest of output, for the end
	sawUsed  bool
	textFmt  bool
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *streamDecoder) Close() { d.r.Close() }

type streamPart struct {
	index int
	acc   string
	args  string
}

const (
	modeUnknown = iota
	modeIncremental
	modeCumulative
)

func newStreamDecoder(c *Codec, r io.Reader, b wire.Buffers) *streamDecoder {
	return &streamDecoder{c: c, r: sse.NewReader(r, b), open: map[int]bool{}, calls: map[int]*streamPart{},
		images: map[string]bool{}}
}

func (d *streamDecoder) Next() (neutral.Event, error) {
	for d.q.Len() == 0 {
		if err := d.step(); err != nil {
			return neutral.Event{}, err
		}
	}
	return d.q.Pop(), nil
}

// step reads the next wire event (or the end of input) and queues the events it decodes; an error is the
// one Next returns.
func (d *streamDecoder) step() error {
	if d.err != nil {
		return d.err
	}
	if d.done {
		return io.EOF
	}
	ev, err := d.r.Next()
	if err == io.EOF {
		d.err = wire.Truncated(d.c.name, "a finish_reason")
		d.q.Cur = wire.RawEvent{}
		if err := d.decodeUsage(); err != nil {
			d.err = err
			return nil
		}
		if d.usage != nil && !d.sawUsed {
			d.sawUsed = true
			d.q.Emit(neutral.Event{Type: neutral.EventUsage, Usage: d.usage})
		}
		return nil
	}
	if err != nil {
		return err
	}
	d.q.Cur = ev.Raw()
	if ev.Comment {
		d.emit(neutral.Event{Type: neutral.EventHeartbeat})
		return nil
	}
	if d.r.Partial() {
		d.err = wire.Truncated(d.c.name, "a finish_reason")
		return nil
	}
	if err := d.handle(ev); err != nil {
		d.err = err
	}
	return nil
}

// Ready reports whether Next returns without reading: an event is queued, or the reader has a complete
// wire event buffered (decoded here, so that one yielding no event is not mistaken for one that does).
func (d *streamDecoder) Ready() bool {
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

func (d *streamDecoder) Raw() wire.RawEvent { return d.q.Raw() }

func (d *streamDecoder) emit(e neutral.Event) { d.q.Emit(e) }

func (d *streamDecoder) handle(ev sse.Event) error {
	if ev.Name == dsapi.ErrorEvent {
		d.emit(neutral.Event{Type: neutral.EventError, Error: dsapi.StreamError(d.c.name, ev.Data)})
		d.done = true
		return nil
	}
	o, err := wirejson.Parse(ev.Data)
	if err != nil {
		return fmt.Errorf("%s event: %w", d.c.name, err)
	}
	if !d.started {
		d.started = true
		d.emit(neutral.Event{Type: neutral.EventStart, Response: &neutral.Response{ID: o.String("request_id"),
			Origin: d.c.name}})
	}
	if raw, ok := o.TakeRaw("usage"); ok && string(raw) != "null" && string(raw) != "{}" {
		d.usageRaw = raw
	}
	outRaw, ok := o.TakeRaw("output")
	if !ok {
		return nil
	}
	out, err := wirejson.Parse(outRaw)
	if err != nil {
		return fmt.Errorf("%s output: %w", d.c.name, err)
	}
	var choices []json.RawMessage
	if _, err := out.Take("choices", &choices); err != nil {
		return err
	}
	finish := ""
	if len(choices) > 0 {
		ch, err := wirejson.Parse(choices[0])
		if err != nil {
			return err
		}
		finish = ch.String("finish_reason")
		mo, err := wirejson.Parse(ch["message"])
		if err != nil {
			return fmt.Errorf("%s message: %w", d.c.name, err)
		}
		var rc string
		_, _ = mo.Take("reasoning_content", &rc)
		if rc != "" {
			if d.rc == nil {
				d.rc = d.openPart(neutral.Part{Type: neutral.PartReasoning, Origin: d.c.name, Reasoning: &neutral.Reasoning{}})
			}
			d.delta(d.rc, &d.rc.acc, rc, finish)
		}
		if err := d.content(mo["content"], finish); err != nil {
			return err
		}
		if raw, ok := mo["tool_calls"]; ok && string(raw) != "null" {
			if err := d.toolCalls(raw, finish); err != nil {
				return err
			}
		}
	} else if t, ok := out.TakeRaw("text"); ok {
		d.textFmt = true
		var s string
		_ = json.Unmarshal(t, &s)
		if err := d.text(s, finish); err != nil {
			return err
		}
		finish = out.String("finish_reason")
	}
	delete(out, "text")
	delete(out, "finish_reason")
	for k, v := range out {
		if d.output == nil {
			d.output = map[string]json.RawMessage{}
		}
		if _, seen := d.output[k]; !seen {
			d.output[k] = v
		}
	}
	if finished(finish) {
		if err := d.decodeUsage(); err != nil {
			return err
		}
		d.finish(finish)
	}
	return nil
}

// decodeUsage decodes the usage the last event carried.
func (d *streamDecoder) decodeUsage() error {
	if len(d.usageRaw) == 0 {
		return nil
	}
	u, err := d.c.decodeUsage(d.usageRaw)
	if err != nil {
		return err
	}
	u.Raw = d.usageRaw
	d.usage, d.usageRaw = u, nil
	return nil
}

func (d *streamDecoder) openPart(p neutral.Part) *streamPart {
	i := d.next
	d.next++
	d.open[i] = true
	d.emit(neutral.Event{Type: neutral.EventPartStart, Index: i, Part: &p})
	return &streamPart{index: i}
}

// delta adds chunk to a field whose text so far is acc, deciding the stream's form on the first chunk
// that follows text.
func (d *streamDecoder) delta(sp *streamPart, acc *string, chunk, finish string) {
	add := d.added(acc, chunk, finish)
	if add != "" {
		d.emit(neutral.Event{Type: neutral.EventDelta, Index: sp.index, Delta: &neutral.Delta{Text: add}})
	}
}

func (d *streamDecoder) added(acc *string, chunk, finish string) string {
	if chunk == "" {
		return ""
	}
	if d.mode == modeUnknown && *acc != "" {
		switch {
		case strings.HasPrefix(chunk, *acc) && len(chunk) > len(*acc):
			d.mode = modeCumulative
		case chunk == *acc && finished(finish):
			d.mode = modeCumulative // the last event of a cumulative stream repeats the whole text
		default:
			d.mode = modeIncremental
		}
	}
	switch d.mode {
	case modeCumulative:
		add := strings.TrimPrefix(chunk, *acc)
		*acc = chunk
		return add
	case modeUnknown:
		*acc = chunk // the first chunk: what a cumulative stream's next one starts with
	}
	// an incremental stream keeps no text: the chunk is what was added
	return chunk
}

func (d *streamDecoder) text(s, finish string) error {
	if s == "" {
		return nil
	}
	if d.textPart == nil {
		d.textPart = d.openPart(neutral.Part{Type: neutral.PartText})
	}
	d.delta(d.textPart, &d.textPart.acc, s, finish)
	return nil
}

func (d *streamDecoder) content(raw json.RawMessage, finish string) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return d.text(s, finish)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return fmt.Errorf("%s content: %w", d.c.name, err)
	}
	var sb strings.Builder
	for i, it := range items {
		ps, err := d.c.decodeItem(it, i)
		if err != nil {
			return err
		}
		for _, p := range ps {
			switch {
			case p.Type == neutral.PartText:
				sb.WriteString(p.Text)
			case p.Media != nil:
				key := dataurl.Of(*p.Media)
				if d.images[key] {
					continue
				}
				d.images[key] = true
				sp := d.openPart(p)
				d.closePart(sp.index, &p)
			}
		}
	}
	return d.text(sb.String(), finish)
}

func (d *streamDecoder) toolCalls(raw json.RawMessage, finish string) error {
	var calls []struct {
		Index    *int   `json:"index"`
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &calls); err != nil {
		return fmt.Errorf("%s tool_calls: %w", d.c.name, err)
	}
	for pos, tc := range calls {
		key := pos
		if tc.Index != nil {
			key = *tc.Index
		}
		sp, ok := d.calls[key]
		if !ok {
			sp = d.openPart(neutral.Part{Type: neutral.PartToolCall, Origin: d.c.name,
				ToolCall: &neutral.ToolCall{ID: tc.ID, Name: tc.Function.Name}})
			d.calls[key] = sp
		}
		d.delta(sp, &sp.args, tc.Function.Arguments, finish)
	}
	return nil
}

func (d *streamDecoder) closePart(i int, p *neutral.Part) {
	d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: i, Part: p})
	delete(d.open, i)
}

func (d *streamDecoder) finish(reason string) {
	var idx []int
	for i := range d.open {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		d.closePart(i, nil)
	}
	r := &neutral.Response{StopReason: stopReason(reason), StopDetail: reason, Usage: d.usage}
	if d.textFmt {
		d.c.setMark(&r.Extra, "text_format", "1")
	}
	if d.output != nil {
		r.Extra.Set(d.c.name, "@output", mediawire.JSON(d.output))
	}
	if d.usage != nil {
		d.sawUsed = true
		d.emit(neutral.Event{Type: neutral.EventUsage, Usage: d.usage})
	}
	d.emit(neutral.Event{Type: neutral.EventEnd, Response: r})
	d.done = true
}

// ---------------------------------------------------------------- encode

// The encoder writes an incremental stream: one result event per delta, each a response object whose
// finish_reason is "null" until the last.
type streamEncoder struct {
	c        *Codec
	w        *dsapi.Writer
	id       string
	textFmt  bool
	parts    map[int]*encPart
	calls    int
	usage    *neutral.Usage
	finished bool
	outRest  map[string]json.RawMessage // the rest of output, written with the last event
}

type encPart struct {
	typ     neutral.PartType
	call    int
	written int
	skip    bool
}

func newStreamEncoder(c *Codec, w io.Writer) *streamEncoder {
	return &streamEncoder{c: c, w: dsapi.NewWriter(w), parts: map[int]*encPart{}}
}

// send writes one event with the message fields given (role and content are always written).
func (s *streamEncoder) send(msg map[string]any, finish string) error {
	var m wirejson.Builder
	if s.textFmt {
		var out wirejson.Builder
		text, _ := msg["content"].(string)
		out.Set("text", text)
		out.Set("finish_reason", finish)
		m.Set("output", json.RawMessage(out.Bytes()))
	} else {
		var mb wirejson.Builder
		c, ok := msg["content"].(string)
		if !ok {
			c = ""
		}
		if img, ok := msg["image"]; ok {
			mb.Set("content", []any{img})
		} else if s.c.multimodal {
			if c == "" {
				mb.Set("content", []any{})
			} else {
				mb.Set("content", []any{map[string]string{"text": c}})
			}
		} else {
			mb.Set("content", c)
		}
		for _, k := range []string{"reasoning_content", "tool_calls"} {
			if v, ok := msg[k]; ok {
				mb.Set(k, v)
			}
		}
		mb.Set("role", "assistant")
		var ch wirejson.Builder
		ch.Set("message", json.RawMessage(mb.Bytes()))
		ch.Set("finish_reason", finish)
		var out wirejson.Builder
		out.Set("choices", []json.RawMessage{ch.Bytes()})
		out.Merge(s.outRest)
		m.Set("output", json.RawMessage(out.Bytes()))
	}
	if s.usage != nil {
		m.Set("usage", s.c.encodeUsage(s.usage))
	}
	if s.id != "" {
		m.Set("request_id", s.id)
	}
	return s.w.Write("result", 200, m.Bytes())
}

func (s *streamEncoder) Write(e neutral.Event) error {
	switch e.Type {
	case neutral.EventHeartbeat:
		return s.w.Comment("") // a comment line: the format's own heartbeat
	case neutral.EventStart:
		if e.Response != nil {
			s.id = e.Response.ID
			s.textFmt = e.Response.Origin == s.c.name && s.c.mark(e.Response.Extra, "text_format") != ""
		}
	case neutral.EventPartStart:
		p := *e.Part
		op := &encPart{typ: p.Type}
		s.parts[e.Index] = op
		switch p.Type {
		case neutral.PartText, neutral.PartReasoning:
		case neutral.PartToolCall:
			op.call = s.calls
			s.calls++
			if err := s.send(map[string]any{"tool_calls": []any{map[string]any{"index": op.call, "id": p.ToolCall.ID,
				"type": "function", "function": map[string]any{"name": p.ToolCall.Name, "arguments": ""}}}}, "null"); err != nil {
				return err
			}
		case neutral.PartImage:
			if !s.c.multimodal {
				op.skip = true
				return nil
			}
		default:
			op.skip = true
			return nil
		}
		return s.flush(op, p)
	case neutral.EventDelta:
		op, ok := s.parts[e.Index]
		if !ok {
			return fmt.Errorf("delta for part %d before its start", e.Index)
		}
		if op.skip || e.Delta == nil || e.Delta.Text == "" {
			return nil
		}
		return s.text(op, e.Delta.Text)
	case neutral.EventPartEnd:
		op, ok := s.parts[e.Index]
		if !ok {
			return fmt.Errorf("end of part %d before its start", e.Index)
		}
		if op.skip || e.Part == nil {
			return nil
		}
		return s.flush(op, *e.Part)
	case neutral.EventUsage:
		s.usage = e.Usage
	case neutral.EventEnd:
		r := e.Response
		if r == nil {
			r = &neutral.Response{}
		}
		if r.Usage != nil {
			s.usage = r.Usage
		}
		s.finished = true
		if r.Origin == s.c.name || r.Origin == "" {
			if raw := r.Extra.Of(s.c.name)["@output"]; raw != nil {
				_ = json.Unmarshal(raw, &s.outRest)
			}
		}
		return s.send(map[string]any{}, wireStop(r.StopReason, r.StopDetail))
	case neutral.EventError:
		return s.w.Write(dsapi.ErrorEvent, dsapiStatus(s.c.name, e.Error), dsapi.ErrorBody(s.c.name, e.Error))
	}
	return nil
}

func dsapiStatus(name string, e *neutral.Error) int { return dsapi.EncodeError(name, e).Status }

// flush sends what a complete part carries beyond what deltas sent.
func (s *streamEncoder) flush(op *encPart, p neutral.Part) error {
	var text string
	switch p.Type {
	case neutral.PartText:
		text = p.Text
	case neutral.PartReasoning:
		if p.Reasoning != nil {
			text = p.Reasoning.Text
		}
	case neutral.PartToolCall:
		if p.ToolCall != nil && len(p.ToolCall.Arguments) > 0 && string(p.ToolCall.Arguments) != "null" {
			text = string(p.ToolCall.Arguments)
		}
	case neutral.PartImage:
		if p.Media == nil || op.written > 0 {
			return nil
		}
		op.written = 1
		return s.send(map[string]any{"image": map[string]string{"image": dataurl.Of(*p.Media)}}, "null")
	}
	if len(text) > op.written {
		return s.text(op, text[op.written:])
	}
	return nil
}

func (s *streamEncoder) text(op *encPart, t string) error {
	op.written += len(t)
	switch op.typ {
	case neutral.PartReasoning:
		return s.send(map[string]any{"reasoning_content": t}, "null")
	case neutral.PartToolCall:
		return s.send(map[string]any{"tool_calls": []any{map[string]any{"index": op.call, "id": "",
			"type": "function", "function": map[string]any{"arguments": t}}}}, "null")
	}
	return s.send(map[string]any{"content": t}, "null")
}

// Close ends the stream: the last event already ended it.
func (s *streamEncoder) Close() error { return nil }

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *streamDecoder) Buffered() int { return d.r.Buffered() + d.q.Len() }
