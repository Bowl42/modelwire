package interactions

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/streamq"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- decode

// The stream is interaction.created, steps (step.start, step.delta..., step.stop), status updates and
// interaction.completed, then "done" with data [DONE]. A long decode may hold several hops, each with
// its own created and completed events. A model_output step may hold several content blocks: each
// becomes its own part (consecutive text blocks one part); every other step is one part. Every part
// is closed with its complete form.

type streamDecoder struct {
	r     *sse.Reader
	q     streamq.Queue
	next  int // next neutral part index
	steps map[int]*stepState
	nstep int // steps seen, across hops: the Group of the next step's parts
	usage *neutral.Usage
	done  bool // [DONE] or an error event came
	// complete: the last hop's interaction.completed came, with no hop after it
	complete bool
	err      error
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *streamDecoder) Close() { d.r.Close() }

type stepState struct {
	typ   string
	group string // the Group of the step's parts
	// model_output: the open text part
	text     int
	textPart *neutral.Part
	// other steps: the part, and for built-in tool and opaque steps the step as received so far
	index int
	part  *neutral.Part
	raw   map[string]json.RawMessage
	args  int
	// thought: the summary blocks as received, and whether a block other than text came yet
	items   []json.RawMessage
	nonText bool
}

func newStreamDecoder(r io.Reader, b wire.Buffers) *streamDecoder {
	return &streamDecoder{r: sse.NewReader(r, b), steps: map[int]*stepState{}}
}

// terminal names the events that end a stream.
const terminal = "interaction.completed"

// Next returns the next event. The stream ends at [DONE], or with the connection after an
// interaction.completed that no new hop follows, or after an error event; input that ends before is a
// truncated stream.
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
		d.err = io.EOF
		return nil
	}
	ev, err := d.r.Next()
	switch {
	case err == io.EOF && d.complete:
		d.err = io.EOF
	case err == io.EOF:
		d.err = wire.Truncated(Name, terminal)
	case err != nil:
		d.err = err
	default:
		d.q.Cur = ev.Raw()
		if ev.Comment {
			d.emit(neutral.Event{Type: neutral.EventHeartbeat})
			return nil
		}
		if err := d.handle(ev); err != nil {
			if d.r.Partial() {
				err = wire.Truncated(Name, terminal)
			}
			d.err = err
		}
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

// clonePart copies a part deeply enough that later changes to the decoder's own copy do not show.
func clonePart(p neutral.Part) *neutral.Part {
	c := p
	c.Citations = append([]neutral.Citation(nil), p.Citations...)
	if p.Media != nil {
		m := *p.Media
		c.Media = &m
	}
	if p.Reasoning != nil {
		r := *p.Reasoning
		c.Reasoning = &r
	}
	if p.ToolCall != nil {
		t := *p.ToolCall
		t.Arguments = append(json.RawMessage(nil), t.Arguments...)
		c.ToolCall = &t
	}
	if p.ServerToolCall != nil {
		t := *p.ServerToolCall
		t.Input = append(json.RawMessage(nil), t.Input...)
		c.ServerToolCall = &t
	}
	if p.ServerToolResult != nil {
		t := *p.ServerToolResult
		c.ServerToolResult = &t
	}
	if p.Extra != nil {
		c.Extra = neutral.Extra{}
		for d, fields := range p.Extra {
			c.Extra[d] = map[string]json.RawMessage{}
			for k, v := range fields {
				c.Extra[d][k] = v
			}
		}
	}
	return &c
}

func (d *streamDecoder) handle(ev sse.Event) error {
	if string(ev.Data) == "[DONE]" {
		d.done = true
		return nil
	}
	var head struct {
		EventType string          `json:"event_type"`
		Index     int             `json:"index"`
		Step      json.RawMessage `json:"step"`
		Delta     json.RawMessage `json:"delta"`
		Usage     json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(ev.Data, &head); err != nil {
		return fmt.Errorf("%s event: %w", ev.Name, err)
	}
	typ := head.EventType
	if typ == "" {
		typ = ev.Name
	}
	switch typ {
	case "interaction.created":
		var m struct {
			Interaction struct {
				ID          string          `json:"id"`
				Model       string          `json:"model"`
				ServiceTier json.RawMessage `json:"service_tier"`
			} `json:"interaction"`
		}
		if err := json.Unmarshal(ev.Data, &m); err != nil {
			return err
		}
		d.steps = map[int]*stepState{}
		d.complete = false
		d.emit(neutral.Event{Type: neutral.EventStart, Response: &neutral.Response{ID: m.Interaction.ID,
			Model: m.Interaction.Model, Origin: Name, ServiceMode: serviceMode(m.Interaction.ServiceTier)}})
	case "interaction.status_update":
		return d.usageEvent(head.Usage)
	case "step.start":
		return d.stepStart(head.Index, head.Step)
	case "step.delta":
		return d.stepDelta(head.Index, head.Delta)
	case "step.stop":
		d.stepStop(head.Index)
		return d.usageEvent(head.Usage)
	case "interaction.completed":
		var m struct {
			Interaction struct {
				Status      string          `json:"status"`
				Usage       json.RawMessage `json:"usage"`
				ServiceTier json.RawMessage `json:"service_tier"`
				Errors      json.RawMessage `json:"errors"`
			} `json:"interaction"`
		}
		if err := json.Unmarshal(ev.Data, &m); err != nil {
			return err
		}
		var open []int
		for i := range d.steps {
			open = append(open, i)
		}
		sort.Ints(open)
		for _, i := range open {
			d.stepStop(i)
		}
		if m.Interaction.Usage != nil {
			u, err := decodeUsage(m.Interaction.Usage)
			if err != nil {
				return err
			}
			if u != nil {
				u.Raw = m.Interaction.Usage
			}
			d.usage = u
		}
		st := m.Interaction.Status
		d.emit(neutral.Event{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: stopReason(st, m.Interaction.Errors),
			StopDetail: st, Usage: d.usage, ServiceMode: serviceMode(m.Interaction.ServiceTier)}})
		d.complete = true
	case "error":
		var m struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(ev.Data, &m)
		e := neutralError(m.Error, 0)
		if e.Kind == "" {
			e.Kind = neutral.ErrOther
		}
		d.emit(neutral.Event{Type: neutral.EventError, Error: e})
		d.done = true
	}
	return nil
}

func (d *streamDecoder) usageEvent(raw json.RawMessage) error {
	if raw == nil {
		return nil
	}
	u, err := decodeUsage(raw)
	if err != nil {
		return err
	}
	if u != nil {
		u.Raw = raw
	}
	d.usage = u
	d.emit(neutral.Event{Type: neutral.EventUsage, Usage: u})
	return nil
}

func (d *streamDecoder) stepStart(i int, raw json.RawMessage) error {
	o := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &o); err != nil {
		return fmt.Errorf("step.start %d: %w", i, err)
	}
	var typ string
	_ = json.Unmarshal(o["type"], &typ)
	st := &stepState{typ: typ, text: -1, index: -1, group: stepGroup(d.nstep)}
	d.nstep++
	d.steps[i] = st
	switch typ {
	case "model_output":
		if c, ok := o["content"]; ok {
			parts, err := decodeContentList(c)
			if err != nil {
				return err
			}
			for _, p := range parts {
				d.content(st, p)
			}
		}
	case "thought":
		p := neutral.Part{Type: neutral.PartReasoning, Origin: Name, Reasoning: &neutral.Reasoning{}, Group: st.group}
		_ = json.Unmarshal(o["signature"], &p.Signature)
		d.open(st, p)
		if s, ok := o["summary"]; ok {
			var items []json.RawMessage
			if err := json.Unmarshal(s, &items); err != nil {
				return fmt.Errorf("thought summary: %w", err)
			}
			for _, it := range items {
				d.summaryItem(st, it)
			}
		}
	case "function_call":
		var c struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Signature string `json:"signature"`
		}
		_ = json.Unmarshal(raw, &c)
		p := neutral.Part{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: c.ID, Name: c.Name}, Group: st.group,
			Signature: c.Signature}
		if p.Signature != "" {
			p.Origin = Name
		}
		d.open(st, p)
		// a function call's arguments arrive as deltas; the start holds an empty placeholder
		if a := o["arguments"]; len(a) > 0 && string(a) != "{}" {
			d.args(st, string(a))
		}
	default:
		st.raw = o
		_, _, parts, _, err := decodeStep(raw, st.group, true)
		if err != nil {
			return err
		}
		d.open(st, parts[0])
	}
	return nil
}

// open starts the one part of a step.
func (d *streamDecoder) open(st *stepState, p neutral.Part) {
	st.index, st.part = d.next, &p
	d.next++
	d.emit(neutral.Event{Type: neutral.EventPartStart, Index: st.index, Part: clonePart(p)})
}

// summaryItem adds a thought summary block. Text streams as deltas until a block of another kind
// (an image) comes; from then on the summary arrives with the complete part, which keeps the order.
func (d *streamDecoder) summaryItem(st *stepState, item json.RawMessage) {
	// kept with its fields in one order, so the same block read twice is the same bytes
	var fields map[string]json.RawMessage
	if json.Unmarshal(item, &fields) == nil {
		item = mustJSON(fields)
	}
	st.items = append(st.items, append(json.RawMessage(nil), item...))
	var h struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(item, &h)
	if h.Type != "text" {
		st.nonText = true
		return
	}
	if !st.nonText && h.Text != "" {
		st.part.Reasoning.Text += h.Text
		st.part.Reasoning.Summary = true
		d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: &neutral.Delta{Text: h.Text}})
	}
}

func (d *streamDecoder) args(st *stepState, s string) {
	st.args += len(s)
	st.part.ToolCall.Arguments = append(st.part.ToolCall.Arguments, s...)
	d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: &neutral.Delta{Text: s}})
}

// content adds a content block to a model_output step.
func (d *streamDecoder) content(st *stepState, p neutral.Part) {
	mark := func(p *neutral.Part) { p.Group = st.group }
	if p.Type == neutral.PartText {
		if st.text < 0 {
			// the dialect's own text block, as the whole answer reads it: the annotations that may follow
			// are its own
			tp := neutral.Part{Type: neutral.PartText, Origin: Name}
			mark(&tp)
			st.text, st.textPart = d.next, &tp
			d.next++
			d.emit(neutral.Event{Type: neutral.EventPartStart, Index: st.text, Part: clonePart(tp)})
		}
		if p.Text != "" {
			st.textPart.Text += p.Text
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.text, Delta: &neutral.Delta{Text: p.Text}})
		}
		for _, c := range p.Citations {
			d.citation(st, c)
		}
		return
	}
	d.closeText(st)
	mark(&p)
	i := d.next
	d.next++
	d.emit(neutral.Event{Type: neutral.EventPartStart, Index: i, Part: clonePart(p)})
	d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: i, Part: clonePart(p)})
}

func (d *streamDecoder) citation(st *stepState, c neutral.Citation) {
	st.textPart.Citations = append(st.textPart.Citations, c)
	cc := c
	d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.text, Delta: &neutral.Delta{Citation: &cc}})
}

func (d *streamDecoder) closeText(st *stepState) {
	if st.text >= 0 {
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: st.text, Part: clonePart(*st.textPart)})
		st.text, st.textPart = -1, nil
	}
}

func (d *streamDecoder) stepDelta(i int, raw json.RawMessage) error {
	st, ok := d.steps[i]
	if !ok {
		return fmt.Errorf("step.delta for step %d before its start", i)
	}
	var dl struct {
		Type        string            `json:"type"`
		Text        string            `json:"text"`
		Arguments   json.RawMessage   `json:"arguments"`
		Signature   string            `json:"signature"`
		Content     json.RawMessage   `json:"content"`
		Annotations []json.RawMessage `json:"annotations"`
	}
	if err := json.Unmarshal(raw, &dl); err != nil {
		return fmt.Errorf("step.delta %d: %w", i, err)
	}
	switch st.typ {
	case "model_output":
		switch dl.Type {
		case "text_annotation_delta":
			if st.text < 0 {
				d.content(st, neutral.Part{Type: neutral.PartText})
			}
			for _, a := range dl.Annotations {
				d.citation(st, decodeAnnotation(a))
			}
		default:
			// a content delta has its block's shape; one of an unknown type is an opaque block
			p, err := decodeContent(raw)
			if err != nil {
				return err
			}
			d.content(st, p)
		}
	case "thought":
		switch dl.Type {
		case "thought_summary":
			if dl.Content != nil {
				d.summaryItem(st, dl.Content)
			}
		case "thought_signature":
			st.part.Signature = dl.Signature
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: &neutral.Delta{Signature: dl.Signature}})
		}
	case "function_call":
		if dl.Type == "arguments_delta" {
			var s string
			if err := json.Unmarshal(dl.Arguments, &s); err != nil {
				return fmt.Errorf("arguments_delta: %w", err)
			}
			d.args(st, s)
		}
		// the docs put no signature on function calls; one that comes, in any delta, is kept
		if dl.Signature != "" {
			st.part.Signature, st.part.Origin = dl.Signature, Name
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: &neutral.Delta{Signature: dl.Signature}})
		}
	default:
		// built-in tool steps send their fields whole in a delta of the step's own type
		if dl.Type != st.typ || st.raw == nil {
			return nil
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		for k, v := range fields {
			st.raw[k] = v
		}
	}
	return nil
}

func (d *streamDecoder) stepStop(i int) {
	st, ok := d.steps[i]
	if !ok {
		return
	}
	delete(d.steps, i)
	switch {
	case st.typ == "model_output":
		d.closeText(st)
	case st.typ == "function_call":
		if st.args == 0 {
			d.args(st, "{}")
		}
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: st.index, Part: clonePart(*st.part)})
	case st.typ == "thought":
		// the complete thought, read as a whole step: summary blocks other than text stay as they came
		step := map[string]any{"type": "thought"}
		if st.part.Signature != "" {
			step["signature"] = st.part.Signature
		}
		if st.items != nil {
			step["summary"] = st.items
		}
		b, _ := json.Marshal(step)
		if _, _, parts, _, err := decodeStep(b, st.group, true); err == nil {
			st.part = &parts[0]
		}
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: st.index, Part: clonePart(*st.part)})
	case st.raw != nil:
		b, _ := json.Marshal(st.raw)
		if _, _, parts, _, err := decodeStep(b, st.group, true); err == nil {
			st.part = &parts[0]
		}
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: st.index, Part: clonePart(*st.part)})
	default:
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: st.index, Part: clonePart(*st.part)})
	}
}

// ---------------------------------------------------------------- encode

type streamEncoder struct {
	w      *sse.Writer
	next   int    // next step index
	output int    // step index of the open model_output step, -1 when none is open
	group  string // Group of the open model_output step's parts
	open   map[int]*openPart
	usage  *neutral.Usage
	id     string
	model  string
}

type openPart struct {
	part    neutral.Part
	kind    string // content, thought, call, whole (sent complete at its end), skip
	step    int
	written int // bytes of text or arguments already sent
	cites   int // citations already sent
	sig     bool
}

func newStreamEncoder(w io.Writer) *streamEncoder {
	return &streamEncoder{w: sse.NewWriter(w), output: -1, open: map[int]*openPart{}}
}

func (s *streamEncoder) send(v map[string]any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.w.Write(v["event_type"].(string), b)
}

func (s *streamEncoder) startStep(step any) (int, error) {
	i := s.next
	s.next++
	return i, s.send(map[string]any{"event_type": "step.start", "index": i, "step": step})
}

func (s *streamEncoder) stopStep(i int) error {
	return s.send(map[string]any{"event_type": "step.stop", "index": i})
}

func (s *streamEncoder) delta(i int, delta any) error {
	return s.send(map[string]any{"event_type": "step.delta", "index": i, "delta": delta})
}

func (s *streamEncoder) closeOutput() error {
	if s.output < 0 {
		return nil
	}
	i := s.output
	s.output = -1
	return s.stopStep(i)
}

func (s *streamEncoder) Write(e neutral.Event) error {
	switch e.Type {
	case neutral.EventHeartbeat:
		return s.w.Comment("") // a comment line: the format's own heartbeat
	case neutral.EventStart:
		r := e.Response
		if r == nil {
			r = &neutral.Response{}
		}
		s.id, s.model = r.ID, r.Model
		in := map[string]any{"id": r.ID, "status": "in_progress", "object": "interaction"}
		if r.Model != "" {
			in["model"] = r.Model
		}
		return s.send(map[string]any{"event_type": "interaction.created", "interaction": in})
	case neutral.EventPartStart:
		return s.partStart(e.Index, *e.Part)
	case neutral.EventDelta:
		op, ok := s.open[e.Index]
		if !ok {
			return fmt.Errorf("delta for part %d before its start", e.Index)
		}
		return s.applyDelta(op, e.Delta)
	case neutral.EventPartEnd:
		return s.partEnd(e.Index, e.Part)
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
		var idx []int
		for i := range s.open {
			idx = append(idx, i)
		}
		sort.Ints(idx)
		for _, i := range idx {
			if err := s.partEnd(i, nil); err != nil {
				return err
			}
		}
		if err := s.closeOutput(); err != nil {
			return err
		}
		in := map[string]any{"id": s.id, "status": wireStatus(r.StopReason, r.StopDetail), "object": "interaction"}
		if s.model != "" {
			in["model"] = s.model
		}
		if s.usage != nil {
			in["usage"] = encodeUsage(s.usage)
		}
		if r.ServiceMode != "" {
			in["service_tier"] = r.ServiceMode
		}
		if err := s.send(map[string]any{"event_type": "interaction.completed", "interaction": in}); err != nil {
			return err
		}
		return s.w.Write("done", []byte("[DONE]"))
	case neutral.EventError:
		return s.send(map[string]any{"event_type": "error", "error": errorObject(e.Error)})
	}
	return nil
}

func (s *streamEncoder) Close() error { return nil }

func (s *streamEncoder) partStart(i int, p neutral.Part) error {
	op := &openPart{part: p, kind: "skip", step: -1}
	op.part.Citations = nil
	s.open[i] = op
	mine := p.Origin == Name
	switch {
	case isContent(p):
		if p.Type == neutral.PartOpaque && !mine {
			return nil // a content block of another API
		}
		if s.output < 0 || p.Group != "" && p.Group != s.group {
			if err := s.closeOutput(); err != nil {
				return err
			}
			step, err := s.startStep(map[string]any{"type": "model_output"})
			if err != nil {
				return err
			}
			s.output, s.group = step, p.Group
		}
		op.kind, op.step = "content", s.output
		if p.Type == neutral.PartOpaque {
			// an unknown block is sent as a delta of its own shape, as content deltas are
			op.written = 1
			return s.delta(op.step, p.Raw)
		}
		if p.Type == neutral.PartAudio && (p.Media == nil || p.Media.Data == nil && p.Media.URL == "" && p.Media.FileID == "") {
			// audio streamed in pieces (Delta.Audio): the content block is written whole at the part's end
			op.kind = "media"
			if p.Media != nil {
				m := *p.Media
				op.part.Media = &m
			}
			return nil
		}
		if p.Type != neutral.PartText && p.Type != neutral.PartRefusal {
			// media arrive whole: the delta is the content block
			c, err := (&encoder{}).content("part", p)
			if err != nil || c == nil {
				return err
			}
			op.written = 1
			return s.delta(op.step, c)
		}
		return s.flushComplete(op, p)
	}
	if err := s.closeOutput(); err != nil {
		return err
	}
	switch p.Type {
	case neutral.PartReasoning:
		if !mine && p.Reasoning != nil && p.Reasoning.Encrypted != "" {
			return nil // encrypted reasoning of another API: nothing to show
		}
		step, err := s.startStep(map[string]any{"type": "thought"})
		if err != nil {
			return err
		}
		op.kind, op.step = "thought", step
		return s.flushComplete(op, p)
	case neutral.PartToolCall:
		if p.ToolCall.Freeform {
			return nil // the Interactions API has no freeform tools
		}
		step, err := s.startStep(map[string]any{"type": "function_call", "id": p.ToolCall.ID, "name": p.ToolCall.Name, "arguments": map[string]any{}})
		if err != nil {
			return err
		}
		op.kind, op.step = "call", step
		op.part.ToolCall = &neutral.ToolCall{ID: p.ToolCall.ID, Name: p.ToolCall.Name}
		return s.flushComplete(op, p)
	default:
		op.kind = "whole"
	}
	return nil
}

func (s *streamEncoder) applyDelta(op *openPart, d *neutral.Delta) error {
	if d == nil {
		return nil
	}
	switch op.kind {
	case "content":
		if d.Text != "" {
			op.written += len(d.Text)
			op.part.Text += d.Text
			if err := s.delta(op.step, map[string]any{"type": "text", "text": d.Text}); err != nil {
				return err
			}
		}
		if d.Citation != nil && d.Citation.Raw != nil && op.part.Origin == Name {
			op.cites++
			return s.delta(op.step, map[string]any{"type": "text_annotation_delta", "annotations": []json.RawMessage{d.Citation.Raw}})
		}
	case "thought":
		if d.Text != "" {
			op.written += len(d.Text)
			if err := s.delta(op.step, map[string]any{"type": "thought_summary", "content": textBlock(d.Text)}); err != nil {
				return err
			}
		}
		if d.Signature != "" && op.part.Origin == Name {
			op.sig = true
			return s.delta(op.step, map[string]any{"type": "thought_signature", "signature": d.Signature})
		}
	case "call":
		if d.Text != "" {
			op.written += len(d.Text)
			return s.delta(op.step, map[string]any{"type": "arguments_delta", "arguments": d.Text})
		}
	case "media":
		p := &op.part
		if d.Media != nil && len(d.Media.Data) > 0 {
			if p.Media == nil {
				p.Media = &neutral.Media{}
			}
			p.Media.Data = append(p.Media.Data, d.Media.Data...)
		}
		if d.Text != "" {
			a := neutral.SpokenAudio{}
			if p.Audio != nil {
				a = *p.Audio
			}
			a.Transcript += d.Text
			p.Audio = &a
		}
	case "whole":
		p := &op.part
		if d.Text != "" && p.ServerToolCall != nil {
			p.ServerToolCall.Input = append(p.ServerToolCall.Input, d.Text...)
		}
		if d.Signature != "" {
			p.Signature = d.Signature
		}
	}
	return nil
}

// flushComplete sends what a complete part holds beyond what deltas already sent.
func (s *streamEncoder) flushComplete(op *openPart, p neutral.Part) error {
	var text string
	switch op.kind {
	case "content":
		text = p.Text
	case "thought":
		if p.Reasoning != nil {
			text = p.Reasoning.Text
			if kept, ok := p.Extra.Of(Name)["summary"]; ok && p.Origin == Name && summaryText(kept) == text {
				if err := s.summaryItems(op, kept); err != nil {
					return err
				}
				text = ""
			}
		}
	case "call":
		if p.ToolCall != nil {
			text = string(p.ToolCall.Arguments)
		}
	default:
		return nil
	}
	if len(text) > op.written {
		if err := s.applyDelta(op, &neutral.Delta{Text: text[op.written:]}); err != nil {
			return err
		}
	}
	if op.kind == "thought" && p.Signature != "" && !op.sig && p.Origin == Name {
		if err := s.applyDelta(op, &neutral.Delta{Signature: p.Signature}); err != nil {
			return err
		}
	}
	// a function call's signature (which the docs do not show) is sent once the complete part says it
	// is this dialect's, as a thought step sends its own
	if op.kind == "call" && p.Signature != "" && !op.sig && p.Origin == Name {
		op.sig = true
		if err := s.delta(op.step, map[string]any{"type": "thought_signature", "signature": p.Signature}); err != nil {
			return err
		}
	}
	// a citation delta does not say which dialect it came from; citations are sent once the part
	// itself says it is this dialect's
	if op.kind == "content" && p.Origin == Name && len(p.Citations) > op.cites {
		op.part.Origin = p.Origin
		for _, c := range p.Citations[op.cites:] {
			c := c
			if err := s.applyDelta(op, &neutral.Delta{Citation: &c}); err != nil {
				return err
			}
		}
	}
	return nil
}

// textBlock is a text content block, its fields in the API's order.
func textBlock(s string) json.RawMessage {
	return mustJSON(struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{"text", s})
}

// summaryItems sends a thought summary kept as it came (with blocks other than text) beyond the text
// already sent: the leading text blocks that text covers are skipped, the rest sent block by block.
func (s *streamEncoder) summaryItems(op *openPart, kept json.RawMessage) error {
	var items []json.RawMessage
	if err := json.Unmarshal(kept, &items); err != nil {
		return err
	}
	sent := op.written
	for _, it := range items {
		var h struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(it, &h)
		content := it
		if h.Type == "text" && sent > 0 {
			if sent >= len(h.Text) {
				sent -= len(h.Text)
				continue
			}
			content = textBlock(h.Text[sent:])
			sent = 0
		}
		if err := s.delta(op.step, map[string]any{"type": "thought_summary", "content": content}); err != nil {
			return err
		}
		op.written += len(h.Text)
	}
	return nil
}

func (s *streamEncoder) partEnd(i int, complete *neutral.Part) error {
	op, ok := s.open[i]
	if !ok {
		return fmt.Errorf("end of part %d before its start", i)
	}
	delete(s.open, i)
	if complete != nil {
		if op.kind == "whole" || op.kind == "media" {
			op.part = *complete
		} else if err := s.flushComplete(op, *complete); err != nil {
			return err
		}
	}
	switch op.kind {
	case "media":
		c, err := (&encoder{}).content("part", op.part)
		if err != nil || c == nil {
			return err
		}
		return s.delta(op.step, c)
	case "thought", "call":
		return s.stopStep(op.step)
	case "whole":
		var steps []json.RawMessage
		if err := (&encoder{}).steps("part", []neutral.Part{op.part}, "model_output", nil, &steps); err != nil {
			return err
		}
		for _, st := range steps {
			step, err := s.startStep(st)
			if err != nil {
				return err
			}
			if err := s.stopStep(step); err != nil {
				return err
			}
		}
	}
	return nil
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *streamDecoder) Buffered() int { return d.r.Buffered() + d.q.Len() }
