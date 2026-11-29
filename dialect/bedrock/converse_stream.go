package bedrock

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/eventstream"
	"github.com/Bowl42/modelwire/internal/streamq"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ConverseStream sends AWS event-stream messages, each an event named by :event-type with a JSON
// payload: messageStart, contentBlockStart (tool use only), contentBlockDelta, contentBlockStop,
// messageStop, metadata (usage, metrics). A text or reasoning block has no start event: its first
// delta opens it. Payloads may carry a "p" field, padding, which is ignored. The stream is whole only
// after both messageStop and metadata. An exception message (:message-type exception) ends it with an
// error.

// ---------------------------------------------------------------- decode

type converseDecoder struct {
	r       *eventstream.Decoder
	q       streamq.Queue
	parts   map[int]*blockState // contentBlockIndex -> state
	next    int
	stop    *neutral.Response
	usage   *neutral.Usage
	meta    map[string]json.RawMessage
	mode    string
	stopped bool // messageStop seen
	metaed  bool // metadata seen
	done    bool
	err     error // what every later step returns
}

type blockState struct {
	index int
	typ   neutral.PartType
	args  int
}

func newConverseDecoder(r io.Reader, b wire.Buffers) *converseDecoder {
	d := eventstream.NewDecoder(r)
	d.Max, d.Buffers = b.MaxEvent, b
	d.Copy = true // the decoder keeps parts of messages (a stop's additional fields)
	return &converseDecoder{r: d, parts: map[int]*blockState{}}
}

func (d *converseDecoder) Raw() wire.RawEvent { return d.q.Raw() }

func (d *converseDecoder) Next() (neutral.Event, error) {
	for d.q.Len() == 0 {
		if err := d.step(); err != nil {
			return neutral.Event{}, err
		}
	}
	return d.q.Pop(), nil
}

// step reads the next wire event (or the end of input) and queues the events it decodes; an error is the
// one Next returns.
func (d *converseDecoder) step() error {
	switch {
	case d.err != nil:
		return d.err
	case d.done:
		d.err = io.EOF
		return d.err
	}
	m, err := d.r.Next()
	switch {
	case err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF):
		missing := "messageStop"
		if d.stopped {
			missing = "metadata"
		}
		d.err = wire.Truncated(ConverseName, missing)
	case err != nil:
		d.err = err
	default:
		d.err = d.handle(m)
	}
	return d.err
}

// Ready reports whether Next returns without reading: an event is queued, or the reader has a complete
// wire event buffered (decoded here, so that one yielding no event is not mistaken for one that does).
func (d *converseDecoder) Ready() bool {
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

func (d *converseDecoder) emit(e neutral.Event) { d.q.Emit(e) }

func (d *converseDecoder) handle(m eventstream.Message) error {
	if e, ok := runtime.FrameError(ConverseName, m); ok {
		d.q.Cur = wire.RawEvent{Name: e.Type, Data: m.Payload}
		d.emit(neutral.Event{Type: neutral.EventError, Error: e})
		d.done = true
		return nil
	}
	typ := m.Header(":event-type")
	d.q.Cur = wire.RawEvent{Name: typ, Data: m.Payload}
	o, err := wirejson.Parse(m.Payload)
	if err != nil {
		return fmt.Errorf("%s event: %w", typ, err)
	}
	delete(o, "p")
	var bi int
	_, _ = o.Take("contentBlockIndex", &bi)
	switch typ {
	case "messageStart":
		d.emit(neutral.Event{Type: neutral.EventStart, Response: &neutral.Response{Origin: ConverseName}})
	case "contentBlockStart":
		var start map[string]json.RawMessage
		_, _ = o.Take("start", &start)
		if tu, ok := start["toolUse"]; ok && len(start) == 1 {
			t, err := wirejson.Parse(tu)
			if err != nil {
				return err
			}
			c := &neutral.ToolCall{ID: t.String("toolUseId"), Name: t.String("name")}
			if t.Rest() == nil {
				d.open(bi, neutral.Part{Type: neutral.PartToolCall, ToolCall: c})
				return nil
			}
		}
		// a start this package does not model: the block is opaque, its deltas are dropped
		d.open(bi, neutral.Part{Type: neutral.PartOpaque, Origin: ConverseName, Raw: runtime.MustJSON(start)})
	case "contentBlockDelta":
		var delta map[string]json.RawMessage
		_, _ = o.Take("delta", &delta)
		return d.delta(bi, delta)
	case "contentBlockStop":
		st, ok := d.parts[bi]
		if !ok {
			return nil
		}
		if st.typ == neutral.PartToolCall && st.args == 0 {
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: &neutral.Delta{Text: "{}"}})
		}
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: st.index})
		delete(d.parts, bi)
	case "messageStop":
		sr := o.String("stopReason")
		d.stop = &neutral.Response{StopReason: stopReason(sr), StopDetail: sr}
		for k, v := range o.Rest() {
			d.stop.Extra.Set(ConverseName, k, v) // additionalModelResponseFields
		}
		d.stopped = true
		d.end()
	case "metadata":
		if raw, ok := o.TakeRaw("usage"); ok {
			u, err := decodeUsage(raw)
			if err != nil {
				return fmt.Errorf("metadata usage: %w", err)
			}
			u.Raw = raw
			d.usage = u
			d.emit(neutral.Event{Type: neutral.EventUsage, Usage: u})
		}
		if raw, ok := o.TakeRaw("serviceTier"); ok {
			if m := tierMode(raw); m != "" {
				d.mode = m
			} else {
				o["serviceTier"] = raw
			}
		}
		d.meta = o.Rest()
		d.metaed = true
		d.end()
	}
	return nil
}

func (d *converseDecoder) open(bi int, p neutral.Part) *blockState {
	st := &blockState{index: d.next, typ: p.Type}
	d.next++
	d.parts[bi] = st
	d.emit(neutral.Event{Type: neutral.EventPartStart, Index: st.index, Part: &p})
	return st
}

func (d *converseDecoder) delta(bi int, delta map[string]json.RawMessage) error {
	st := d.parts[bi]
	str := func(raw json.RawMessage) string {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	// a delta's members in a fixed order: one event per member, the same order on every decode
	for _, kind := range deltaKinds {
		v, ok := delta[kind]
		if !ok {
			continue
		}
		switch kind {
		case "text":
			if st == nil {
				st = d.open(bi, neutral.Part{Type: neutral.PartText, Origin: ConverseName})
			}
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: &neutral.Delta{Text: str(v)}})
		case "toolUse":
			if st == nil || st.typ != neutral.PartToolCall {
				return nil
			}
			var tu struct {
				Input string `json:"input"`
			}
			_ = json.Unmarshal(v, &tu)
			if tu.Input != "" {
				st.args += len(tu.Input)
				d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: &neutral.Delta{Text: tu.Input}})
			}
		case "reasoningContent":
			if st == nil {
				st = d.open(bi, neutral.Part{Type: neutral.PartReasoning, Origin: ConverseName, Reasoning: &neutral.Reasoning{}})
			}
			var rc map[string]json.RawMessage
			_ = json.Unmarshal(v, &rc)
			dl := &neutral.Delta{}
			if t, ok := rc["text"]; ok {
				dl.Text = str(t)
			}
			if s, ok := rc["signature"]; ok {
				dl.Signature = str(s)
			}
			if r, ok := rc["redactedContent"]; ok {
				dl.Encrypted = str(r)
			}
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: dl})
		case "citation":
			if st == nil {
				st = d.open(bi, neutral.Part{Type: neutral.PartText, Origin: ConverseName})
			}
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index,
				Delta: &neutral.Delta{Citation: &neutral.Citation{Type: "document", Raw: append(json.RawMessage(nil), v...)}}})
		}
	}
	return nil
}

// deltaKinds are the members of a contentBlockDelta the decoder reads, in the order it reads them.
var deltaKinds = []string{"text", "toolUse", "reasoningContent", "citation"}

// end sends the end event once both messageStop and metadata came.
func (d *converseDecoder) end() {
	if !d.stopped || !d.metaed {
		return
	}
	var open []int
	for bi := range d.parts {
		open = append(open, bi)
	}
	sort.Ints(open)
	for _, bi := range open {
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: d.parts[bi].index})
		delete(d.parts, bi)
	}
	r := d.stop
	r.Usage, r.ServiceMode = d.usage, d.mode
	for k, v := range d.meta {
		r.Extra.Set(ConverseName, k, v) // metrics, trace, performanceConfig: top-level fields of a Converse response
	}
	d.emit(neutral.Event{Type: neutral.EventEnd, Response: r})
	d.done = true
}

// ---------------------------------------------------------------- encode

type converseEncoder struct {
	w       io.Writer
	started bool
	open    map[int]*openBlock
	next    int // next wire block index
	usage   *neutral.Usage
	ended   bool
}

type openBlock struct {
	part    neutral.Part
	wire    int // -1 until the block is on the wire
	written int
	sig     bool
	skip    bool
}

func newConverseEncoder(w io.Writer) *converseEncoder {
	return &converseEncoder{w: w, open: map[int]*openBlock{}}
}

func (s *converseEncoder) send(typ string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return eventstream.Write(s.w, runtime.EventFrame(typ, b))
}

func (s *converseEncoder) start() error {
	if s.started {
		return nil
	}
	s.started = true
	return s.send("messageStart", map[string]string{"role": "assistant"})
}

func (s *converseEncoder) Write(e neutral.Event) error {
	switch e.Type {
	case neutral.EventStart:
		return s.start()
	case neutral.EventPartStart:
		if err := s.start(); err != nil {
			return err
		}
		p := *e.Part
		ob := &openBlock{part: p, wire: -1}
		s.open[e.Index] = ob
		switch p.Type {
		case neutral.PartText, neutral.PartRefusal:
		case neutral.PartReasoning:
			if p.Origin != ConverseName && (p.Origin != "" || p.Signature != "" || (p.Reasoning != nil && p.Reasoning.Encrypted != "")) {
				ob.skip = true
				return nil
			}
		case neutral.PartToolCall:
			if p.ToolCall.Freeform {
				ob.skip = true
				return nil
			}
			ob.wire = s.next
			s.next++
			if err := s.send("contentBlockStart", map[string]any{"contentBlockIndex": ob.wire,
				"start": map[string]any{"toolUse": map[string]string{"toolUseId": p.ToolCall.ID, "name": p.ToolCall.Name}}}); err != nil {
				return err
			}
		default:
			ob.skip = true // tool results, other APIs' parts and opaque blocks have no stream form here
			return nil
		}
		return s.flushComplete(ob, p)
	case neutral.EventDelta:
		ob, ok := s.open[e.Index]
		if !ok {
			return fmt.Errorf("delta for part %d before its start", e.Index)
		}
		if ob.skip || e.Delta == nil {
			return nil
		}
		return s.delta(ob, e.Delta)
	case neutral.EventPartEnd:
		ob, ok := s.open[e.Index]
		if !ok {
			return fmt.Errorf("end of part %d before its start", e.Index)
		}
		delete(s.open, e.Index)
		if ob.skip {
			return nil
		}
		if e.Part != nil {
			if err := s.flushComplete(ob, *e.Part); err != nil {
				return err
			}
		}
		if ob.wire < 0 {
			return nil // nothing was sent for it
		}
		return s.send("contentBlockStop", map[string]int{"contentBlockIndex": ob.wire})
	case neutral.EventUsage:
		s.usage = e.Usage
	case neutral.EventEnd:
		if err := s.start(); err != nil {
			return err
		}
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
			if err := s.Write(neutral.Event{Type: neutral.EventPartEnd, Index: i}); err != nil {
				return err
			}
		}
		extra := r.Extra.Of(ConverseName)
		var stop wirejson.Builder
		stop.Set("stopReason", wireStop(r.StopReason, r.StopDetail))
		meta := map[string]json.RawMessage{}
		for k, v := range extra {
			switch {
			case wirejson.Private(k):
			case k == "additionalModelResponseFields":
				stop.Set(k, v)
			default:
				meta[k] = v
			}
		}
		if err := eventstream.Write(s.w, runtime.EventFrame("messageStop", json.RawMessage(stop.Bytes()))); err != nil {
			return err
		}
		var md wirejson.Builder
		u, _ := encodeUsage(s.usage, wire.ResponseOptions{}) // the losses: streamLost and the whole answer's (wire.ReportLost)
		md.Set("usage", u)
		if r.ServiceMode == "priority" || r.ServiceMode == "flex" {
			if _, kept := meta["serviceTier"]; !kept {
				md.Set("serviceTier", map[string]string{"type": r.ServiceMode})
			}
		}
		md.Merge(meta)
		s.ended = true
		return eventstream.Write(s.w, runtime.EventFrame("metadata", json.RawMessage(md.Bytes())))
	case neutral.EventError:
		return eventstream.Write(s.w, runtime.ExceptionFrame(ConverseName, e.Error))
	}
	return nil
}

func (s *converseEncoder) Close() error { return nil }

// flushComplete sends what a part carries whole beyond what deltas already sent.
func (s *converseEncoder) flushComplete(ob *openBlock, p neutral.Part) error {
	var text string
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal:
		text = p.Text
	case neutral.PartReasoning:
		if p.Reasoning != nil {
			text = p.Reasoning.Text
			if p.Reasoning.Encrypted != "" && ob.written == 0 {
				return s.delta(ob, &neutral.Delta{Encrypted: p.Reasoning.Encrypted})
			}
		}
	case neutral.PartToolCall:
		text = string(p.ToolCall.Arguments)
	}
	if len(text) > ob.written {
		if err := s.delta(ob, &neutral.Delta{Text: text[ob.written:]}); err != nil {
			return err
		}
	}
	if p.Signature != "" && !ob.sig && p.Type == neutral.PartReasoning {
		return s.delta(ob, &neutral.Delta{Signature: p.Signature})
	}
	return nil
}

func (s *converseEncoder) delta(ob *openBlock, d *neutral.Delta) error {
	send := func(delta any) error {
		if ob.wire < 0 {
			ob.wire = s.next
			s.next++
		}
		return s.send("contentBlockDelta", map[string]any{"contentBlockIndex": ob.wire, "delta": delta})
	}
	t := ob.part.Type
	if d.Text != "" {
		ob.written += len(d.Text)
		var err error
		switch t {
		case neutral.PartToolCall:
			err = send(map[string]any{"toolUse": map[string]string{"input": d.Text}})
		case neutral.PartReasoning:
			err = send(map[string]any{"reasoningContent": map[string]string{"text": d.Text}})
		default:
			err = send(map[string]string{"text": d.Text})
		}
		if err != nil {
			return err
		}
	}
	if d.Signature != "" && t == neutral.PartReasoning {
		ob.sig = true
		if err := send(map[string]any{"reasoningContent": map[string]string{"signature": d.Signature}}); err != nil {
			return err
		}
	}
	if d.Encrypted != "" && t == neutral.PartReasoning {
		ob.written++
		if err := send(map[string]any{"reasoningContent": map[string]string{"redactedContent": d.Encrypted}}); err != nil {
			return err
		}
	}
	if d.Citation != nil && d.Citation.Raw != nil && t == neutral.PartText && ob.part.Origin == ConverseName {
		if err := send(map[string]json.RawMessage{"citation": d.Citation.Raw}); err != nil {
			return err
		}
	}
	return nil
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *converseDecoder) Buffered() int { return d.r.Buffered() + d.q.Len() }

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *converseDecoder) Close() { d.r.Close() }
