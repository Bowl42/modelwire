package responses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/apierror"
	wpatch "github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/streamq"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- decode

// feed decodes events handed over one at a time (wire.EventFeed): the stream decoder without its reader,
// each event handled as the reader's would be.
type feed struct{ d *streamDecoder }

// NewEventFeed starts a stream whose events the caller hands over one at a time (wire.EventFeeder).
func (codec) NewEventFeed() wire.EventFeed[neutral.Event] {
	d := &streamDecoder{items: map[int]*itemState{}}
	d.ids.ids = d.ids.buf[:0]
	return &feed{d}
}

func (f *feed) Feed(name string, data []byte) ([]neutral.Event, error) {
	d := f.d
	err := d.handle(sse.Event{Name: name, Data: data})
	var out []neutral.Event
	for d.q.Len() > 0 {
		out = append(out, d.q.Pop())
	}
	return out, err
}

func (f *feed) Done() bool { return f.d.done }

func (f *feed) Terminal() string { return terminal }

// The stream gives each output item an output_index and each content part of a message a
// content_index; every item other than a message, and every content part, becomes one neutral part.
// Items arrive complete in response.output_item.done, which closes their parts with the whole part.

type streamDecoder struct {
	r       *sse.Reader
	q       streamq.Queue
	next    int // next neutral index
	items   map[int]*itemState
	ids     streamScanner // the ids of the items announced (response.output_item.added), as the passthrough keeps them
	started bool
	done    bool // a terminal response event or an error event came
	err     error
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *streamDecoder) Close() { d.r.Close() }

type itemState struct {
	typ     string
	index   int         // neutral index of an item that is not a message
	content map[int]int // content_index -> neutral index, for a message
	started bool
}

func newStreamDecoder(r io.Reader, b wire.Buffers) *streamDecoder {
	d := &streamDecoder{r: sse.NewReader(r, b), items: map[int]*itemState{}}
	d.ids.ids = d.ids.buf[:0]
	return d
}

// terminal names the events that end a stream.
const terminal = "response.completed, response.incomplete or response.failed"

// Next returns the next event. The stream ends at response.completed, response.incomplete or
// response.failed, or after an error event; input that ends before is a truncated stream.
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
	case err == io.EOF:
		d.err = wire.Truncated(Name, terminal)
	case err != nil:
		d.err = err
	default:
		d.q.Cur = ev.Raw()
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

func (d *streamDecoder) open(p neutral.Part) int {
	i := d.next
	d.next++
	d.emit(neutral.Event{Type: neutral.EventPartStart, Index: i, Part: &p})
	return i
}

func (d *streamDecoder) handle(ev sse.Event) error {
	if ev.Comment {
		d.emit(neutral.Event{Type: neutral.EventHeartbeat})
		return nil
	}
	if string(ev.Data) == "[DONE]" {
		return nil
	}
	var h struct {
		Type         string          `json:"type"`
		OutputIndex  int             `json:"output_index"`
		ContentIndex int             `json:"content_index"`
		SummaryIndex int             `json:"summary_index"`
		ItemID       string          `json:"item_id"`
		Delta        json.RawMessage `json:"delta"`
		Item         json.RawMessage `json:"item"`
		Part         json.RawMessage `json:"part"`
		Annotation   json.RawMessage `json:"annotation"`
		Response     json.RawMessage `json:"response"`
		Code         json.RawMessage `json:"code"`
		Message      string          `json:"message"`
		Param        json.RawMessage `json:"param"`
	}
	if err := json.Unmarshal(ev.Data, &h); err != nil {
		return fmt.Errorf("%s event: %w", ev.Name, err)
	}
	st := d.items[h.OutputIndex]
	delta := rawString(h.Delta)
	if strings.HasSuffix(h.Type, ".delta") && emptyDelta(h.Delta) {
		// an empty delta naming an item the stream never announced belongs to no item: a relay's
		// keepalive, as the passthrough reads it (scanEvent); one naming no item is only not content
		if id := wpatch.Word(ev.Data, "item_id"); id != nil && !d.ids.announced(id) {
			d.emit(neutral.Event{Type: neutral.EventHeartbeat})
			return nil
		}
	}
	switch h.Type {
	case "response.created", "response.in_progress", "response.queued":
		if d.started {
			return nil
		}
		d.started = true
		var r struct {
			ID    string `json:"id"`
			Model string `json:"model"`
		}
		_ = json.Unmarshal(h.Response, &r)
		d.emit(neutral.Event{Type: neutral.EventStart, Response: &neutral.Response{ID: r.ID, Model: r.Model, Origin: Name}})
	case "response.output_item.added":
		o, err := wirejson.Parse(h.Item)
		if err != nil {
			return err
		}
		st = &itemState{typ: rawString(o["type"]), content: map[int]int{}}
		d.items[h.OutputIndex] = st
		d.ids.announce(wpatch.Word(h.Item, "id"))
		if st.typ == "message" {
			return nil // its content parts open one by one
		}
		ps, err := decodeOutputItem(h.Item)
		if err != nil {
			return err
		}
		p := ps[0]
		if p.ToolCall != nil && (st.typ == "function_call" || p.ToolCall.Freeform) {
			p.ToolCall.Arguments, p.ToolCall.Input = nil, "" // arguments and input arrive as deltas
		}
		if p.Reasoning != nil {
			// the summary arrives as deltas (the text a reasoning item shows is its summary, as the
			// whole item reads); encrypted_content may be partial
			p.Reasoning = &neutral.Reasoning{Summary: true}
		}
		st.index, st.started = d.open(p), true
	case "response.content_part.added":
		if st == nil {
			return nil
		}
		p, err := decodeContentPart(h.Part, "assistant")
		if err != nil {
			return err
		}
		p.Text, p.Citations = "", nil
		if h.ItemID != "" {
			p.ID, p.Origin = h.ItemID, Name
		}
		st.content[h.ContentIndex] = d.open(p)
	case "response.output_text.delta", "response.refusal.delta":
		i, ok := d.contentIndex(st, h.ContentIndex)
		switch {
		case ok:
		case delta == "":
			return nil // a delta of nothing (one of an item never announced is a heartbeat, above)
		default:
			// text of a part never announced: kept, in a part of its own
			if st == nil {
				st = &itemState{typ: "message", content: map[int]int{}}
				d.items[h.OutputIndex] = st
			}
			p := neutral.Part{Type: neutral.PartText}
			if h.Type == "response.refusal.delta" {
				p.Type = neutral.PartRefusal
			}
			if h.ItemID != "" {
				p.ID, p.Origin = h.ItemID, Name
			}
			i = d.open(p)
			st.content[h.ContentIndex] = i
		}
		d.emit(neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &neutral.Delta{Text: delta}})
	case "response.output_text.annotation.added":
		if i, ok := d.contentIndex(st, h.ContentIndex); ok {
			c := decodeAnnotation(h.Annotation)
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &neutral.Delta{Citation: &c}})
		}
	case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta", "response.reasoning_summary_text.delta":
		switch {
		case st != nil && st.started:
		case st == nil && delta == "":
			return nil // a delta of nothing (one of an item never announced is a heartbeat, above)
		case delta == "":
			return nil
		default:
			// a delta of an item never announced: kept, in a part of the item's kind
			var p neutral.Part
			switch h.Type {
			case "response.reasoning_summary_text.delta":
				p = neutral.Part{Type: neutral.PartReasoning, Reasoning: &neutral.Reasoning{Summary: true}}
			default:
				p = neutral.Part{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{
					Freeform: h.Type == "response.custom_tool_call_input.delta"}}
			}
			if h.ItemID != "" {
				p.ID, p.Origin = h.ItemID, Name
			}
			if st == nil {
				st = &itemState{content: map[int]int{}}
				d.items[h.OutputIndex] = st
			}
			st.index, st.started = d.open(p), true
		}
		d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: &neutral.Delta{Text: delta}})
	case "response.reasoning_summary_part.added":
		if st != nil && st.started && h.SummaryIndex > 0 {
			// summaries join with a blank line, as the decoded reasoning text does
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: st.index, Delta: &neutral.Delta{Text: "\n\n"}})
		}
	case "response.output_item.done":
		return d.itemDone(h.OutputIndex, st, h.Item)
	case "response.completed", "response.incomplete", "response.failed":
		o, err := wirejson.Parse(h.Response)
		if err != nil {
			return err
		}
		r, err := decodeResponse(o)
		if err != nil {
			return err
		}
		if h.Type == "response.failed" {
			if raw := r.Extra.Of(Name)["error"]; raw != nil && string(raw) != "null" {
				e := streamError(raw)
				// OpenRouter's Responses skin names the precise cause in a top-level error_type
				var et string
				if json.Unmarshal(r.Extra.Of(Name)["error_type"], &et) == nil {
					if reason, ok := apierror.RouterReason(et); ok {
						e.Reason = reason
					}
				}
				d.emit(neutral.Event{Type: neutral.EventError, Error: e})
			}
		}
		if r.Usage != nil {
			d.emit(neutral.Event{Type: neutral.EventUsage, Usage: r.Usage})
		}
		d.emit(neutral.Event{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: r.StopReason,
			StopDetail: r.StopDetail, Usage: r.Usage, ServiceMode: r.ServiceMode, Origin: Name, Extra: r.Extra}})
		d.done = true
	case "error":
		d.emit(neutral.Event{Type: neutral.EventError, Error: streamError(ev.Data, "type", "sequence_number")})
		d.done = true
	}
	return nil
}

// emptyDelta reports whether a delta member carries nothing: absent, null or "".
func emptyDelta(raw json.RawMessage) bool {
	s := bytes.TrimSpace(raw)
	return len(s) == 0 || string(s) == "null" || string(s) == `""`
}

func (d *streamDecoder) contentIndex(st *itemState, ci int) (int, bool) {
	if st == nil {
		return 0, false
	}
	i, ok := st.content[ci]
	return i, ok
}

// itemDone closes an item's parts with the parts of the complete item.
func (d *streamDecoder) itemDone(oi int, st *itemState, item json.RawMessage) error {
	ps, err := decodeOutputItem(item)
	if err != nil {
		return err
	}
	if st == nil {
		st = &itemState{content: map[int]int{}}
		d.items[oi] = st
	}
	o, _ := wirejson.Parse(item)
	if typ := rawString(o["type"]); typ == "message" && isContent(ps[0]) {
		for k := range ps {
			i, ok := st.content[k]
			if !ok {
				i = d.open(ps[k])
			}
			d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: i, Part: &ps[k]})
		}
		return nil
	}
	if !st.started {
		st.index, st.started = d.open(ps[0]), true
	}
	d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: st.index, Part: &ps[0]})
	return nil
}

// streamCodes are error codes a stream reports, by kind.
var streamCodes = map[neutral.ErrorKind]string{
	neutral.ErrRateLimit: "rate_limit_exceeded", neutral.ErrServer: "server_error",
	neutral.ErrOverloaded: "server_is_overloaded", neutral.ErrInvalidRequest: "invalid_prompt",
}

// streamError reads the error object of a failed response, or an error event (without its members
// skip): the code classifies (the documented stream codes), then internal/apierror adds the reason.
func streamError(raw json.RawMessage, skip ...string) *neutral.Error {
	if len(skip) > 0 {
		var o map[string]json.RawMessage
		if json.Unmarshal(raw, &o) == nil {
			for _, k := range skip {
				delete(o, k)
			}
			raw, _ = json.Marshal(o)
		}
	}
	e := apierror.Object(Name, 0, raw)
	k, ok := errorKinds[e.Code]
	if !ok {
		for kind, c := range streamCodes {
			if c == e.Code {
				k, ok = kind, true
			}
		}
	}
	if ok {
		e.Kind = k
	}
	return apierror.Classify(e)
}

// ---------------------------------------------------------------- encode

type streamEncoder struct {
	w     *sse.Writer
	seq   int
	start neutral.Response
	usage *neutral.Usage
	open  map[int]*openPart
	// closed are the parts ended before their end event came (a message item closes its parts when an
	// item of another kind starts)
	closed map[int]bool
	items  []json.RawMessage // output items by output index; done ones are set
	msg    *openMsg
	enc    *encoder
}

type openPart struct {
	index   int // the part's event index
	part    neutral.Part
	skip    bool
	content bool
	out     int    // output index
	ci      int    // content index, for message content
	itemID  string // id of the item the part is in
	sent    int    // bytes of text or arguments sent as deltas
	cites   int    // citations sent
	summary bool   // a reasoning summary part was opened
}

type openMsg struct {
	out   int
	id    string
	mine  bool
	x     map[string]json.RawMessage
	parts []*openPart
}

func newStreamEncoder(w io.Writer) *streamEncoder {
	return &streamEncoder{w: sse.NewWriter(w), open: map[int]*openPart{}, closed: map[int]bool{}, enc: &encoder{resp: true}}
}

func (s *streamEncoder) send(typ string, fields map[string]any) error {
	var b wirejson.Builder
	b.Set("type", typ)
	for _, k := range sortedKeys(fields) {
		b.Set(k, fields[k])
	}
	b.Set("sequence_number", s.seq)
	s.seq++
	return s.w.Write(typ, b.Bytes())
}

func (s *streamEncoder) nextOut() int {
	s.items = append(s.items, nil)
	return len(s.items) - 1
}

func (s *streamEncoder) Write(e neutral.Event) error {
	switch e.Type {
	case neutral.EventHeartbeat:
		return s.w.Comment("") // a comment line: the format's own heartbeat
	case neutral.EventStart:
		if e.Response != nil {
			s.start = *e.Response
		}
		r := map[string]any{"id": s.start.ID, "object": "response", "status": "in_progress", "model": s.start.Model,
			"output": []any{}, "usage": nil}
		if err := s.send("response.created", map[string]any{"response": r}); err != nil {
			return err
		}
		return s.send("response.in_progress", map[string]any{"response": r})
	case neutral.EventPartStart:
		if e.Part == nil {
			return fmt.Errorf("part_start %d without a part", e.Index)
		}
		return s.partStart(e.Index, *e.Part)
	case neutral.EventDelta:
		op, ok := s.open[e.Index]
		if !ok {
			return fmt.Errorf("delta for part %d before its start", e.Index)
		}
		if op.skip || e.Delta == nil {
			return nil
		}
		applyDelta(&op.part, e.Delta)
		return s.flush(op)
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
		if err := s.closeMsg(); err != nil {
			return err
		}
		resp := &neutral.Response{ID: s.start.ID, Model: s.start.Model, ServiceMode: r.ServiceMode, Origin: r.Origin, Extra: r.Extra}
		items := []json.RawMessage{}
		for _, it := range s.items {
			if it != nil {
				items = append(items, it)
			}
		}
		b := s.enc.responseObject(resp, r.StopReason, r.StopDetail, s.usage, items, wire.ResponseOptions{}) // what it loses, wire.ReportLost reports
		status, _ := wireStatus(r.StopReason, r.StopDetail)
		name := "response.completed"
		switch status {
		case "incomplete":
			name = "response.incomplete"
		case "failed":
			name = "response.failed"
		}
		return s.send(name, map[string]any{"response": b})
	case neutral.EventError:
		er := e.Error
		code := er.Code
		if er.Origin != Name || code == "" {
			code = streamCodes[er.Kind]
			if code == "" {
				code = "server_error"
			}
		}
		var param any
		if er.Origin == Name && er.Param != "" {
			param = er.Param
		}
		return s.send("error", wire.Merge(map[string]any{"code": code, "message": er.Message, "param": param},
			wire.KeptMembers(er, Name, "")))
	}
	return nil
}

func (s *streamEncoder) Close() error { return nil }

func (s *streamEncoder) partStart(i int, p neutral.Part) error {
	op := &openPart{index: i, part: clonePart(p)}
	s.open[i] = op
	if isContent(p) {
		if p.Type != neutral.PartText && p.Type != neutral.PartRefusal {
			op.skip = true // an answer's images and files have no place in output messages
			return nil
		}
		mine := p.Origin == Name && p.ID != ""
		ix := p.Extra.Of(Name)[itemKey]
		if s.msg == nil || ix != nil || mine != s.msg.mine || mine && p.ID != s.msg.id {
			if err := s.closeMsg(); err != nil {
				return err
			}
			if err := s.openMsg(p, mine, ix); err != nil {
				return err
			}
		}
		op.content, op.out, op.ci, op.itemID = true, s.msg.out, len(s.msg.parts), s.msg.id
		s.msg.parts = append(s.msg.parts, op)
		empty := clonePart(p)
		empty.Text, empty.Citations = "", nil
		cp, err := s.enc.contentPart("part", empty, "assistant")
		if err != nil {
			return err
		}
		if err := s.send("response.content_part.added", map[string]any{"item_id": op.itemID, "output_index": op.out,
			"content_index": op.ci, "part": cp}); err != nil {
			return err
		}
		return s.flush(op)
	}
	if err := s.closeMsg(); err != nil {
		return err
	}
	if p.Type == neutral.PartReasoning && p.Origin != Name && p.Reasoning != nil && p.Reasoning.Encrypted != "" && p.Reasoning.Text == "" {
		op.skip = true // encrypted reasoning of another API
		return nil
	}
	op.out = s.nextOut()
	start := clonePart(p)
	if start.ToolCall != nil {
		start.ToolCall.Arguments, start.ToolCall.Input = nil, ""
	}
	if start.Reasoning != nil {
		start.Reasoning = &neutral.Reasoning{}
	}
	item, err := s.render(op.out, start)
	if err != nil || item == nil {
		op.skip = true
		s.items = s.items[:len(s.items)-1]
		return err
	}
	if start.ToolCall != nil && !start.ToolCall.Freeform && rawString(fields(start)["type"]) == "" {
		item = patch(item, "arguments", "")
	}
	var head struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(item, &head)
	op.itemID = head.ID
	if err := s.send("response.output_item.added", map[string]any{"output_index": op.out, "item": item}); err != nil {
		return err
	}
	return s.flush(op)
}

// render renders an output item at an output index. Reasoning of another API is shown by its text only.
func (s *streamEncoder) render(out int, p neutral.Part) (json.RawMessage, error) {
	if p.Type == neutral.PartReasoning && p.Origin != Name {
		p = neutral.Part{Type: neutral.PartReasoning, Origin: Name, ID: fmt.Sprintf("rs_%d", out),
			Reasoning: &neutral.Reasoning{Text: p.Reasoning.Text, Summary: true}}
	}
	s.enc.n = out
	return s.enc.item("part", p)
}

func (s *streamEncoder) openMsg(p neutral.Part, mine bool, ix json.RawMessage) error {
	m := &openMsg{out: s.nextOut(), mine: mine}
	m.id = fmt.Sprintf("msg_%d", m.out)
	if mine {
		m.id = p.ID
	}
	if ix != nil {
		_ = json.Unmarshal(ix, &m.x)
	}
	s.msg = m
	return s.send("response.output_item.added", map[string]any{"output_index": m.out, "item": map[string]any{
		"id": m.id, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}})
}

func (s *streamEncoder) closeMsg() error {
	m := s.msg
	if m == nil {
		return nil
	}
	// the message's parts end in the order they opened, on every run
	var ends []int
	for i, op := range s.open {
		if op.content && op.out == m.out {
			ends = append(ends, i)
		}
	}
	sort.Ints(ends)
	for _, i := range ends {
		if err := s.partEnd(i, nil); err != nil {
			return err
		}
	}
	s.msg = nil
	c := &pending{role: "assistant", mine: m.mine, x: m.x}
	if m.mine {
		c.id = m.id
	}
	for _, op := range m.parts {
		c.parts, c.paths = append(c.parts, op.part), append(c.paths, fmt.Sprintf("parts[%d]", op.index))
	}
	if len(c.parts) > 0 {
		// the item's fields arrive with its complete parts
		if ix := c.parts[0].Extra.Of(Name)[itemKey]; ix != nil {
			c.x = nil
			_ = json.Unmarshal(ix, &c.x)
		}
	}
	s.enc.n = m.out
	item, err := s.enc.messageItem(c)
	if err != nil {
		return err
	}
	s.items[m.out] = item
	return s.send("response.output_item.done", map[string]any{"output_index": m.out, "item": item})
}

// flush sends what a part holds beyond what its deltas sent.
func (s *streamEncoder) flush(op *openPart) error {
	p := op.part
	switch {
	case op.content:
		if len(p.Text) > op.sent {
			typ := "response.output_text.delta"
			if p.Type == neutral.PartRefusal {
				typ = "response.refusal.delta"
			}
			if err := s.send(typ, map[string]any{"item_id": op.itemID, "output_index": op.out,
				"content_index": op.ci, "delta": p.Text[op.sent:]}); err != nil {
				return err
			}
			op.sent = len(p.Text)
		}
		for ; op.cites < len(p.Citations); op.cites++ {
			c := p.Citations[op.cites]
			if p.Origin != Name || c.Raw == nil {
				continue // citations of another API have another shape
			}
			if err := s.send("response.output_text.annotation.added", map[string]any{"item_id": op.itemID,
				"output_index": op.out, "content_index": op.ci, "annotation_index": op.cites, "annotation": c.Raw}); err != nil {
				return err
			}
		}
	case p.Type == neutral.PartReasoning && p.Reasoning != nil:
		if len(p.Reasoning.Text) > op.sent {
			if !op.summary {
				op.summary = true
				if err := s.send("response.reasoning_summary_part.added", map[string]any{"item_id": op.itemID,
					"output_index": op.out, "summary_index": 0, "part": map[string]string{"type": "summary_text", "text": ""}}); err != nil {
					return err
				}
			}
			if err := s.send("response.reasoning_summary_text.delta", map[string]any{"item_id": op.itemID,
				"output_index": op.out, "summary_index": 0, "delta": p.Reasoning.Text[op.sent:]}); err != nil {
				return err
			}
			op.sent = len(p.Reasoning.Text)
		}
	case p.Type == neutral.PartToolCall && p.ToolCall.Freeform:
		in := p.ToolCall.Input
		if in == "" {
			in = string(p.ToolCall.Arguments)
		}
		if len(in) > op.sent {
			if err := s.send("response.custom_tool_call_input.delta", map[string]any{"item_id": op.itemID,
				"output_index": op.out, "delta": in[op.sent:]}); err != nil {
				return err
			}
			op.sent = len(in)
		}
	case p.Type == neutral.PartToolCall && rawString(fields(p)["type"]) == "":
		if len(p.ToolCall.Arguments) > op.sent {
			if err := s.send("response.function_call_arguments.delta", map[string]any{"item_id": op.itemID,
				"output_index": op.out, "delta": string(p.ToolCall.Arguments[op.sent:])}); err != nil {
				return err
			}
			op.sent = len(p.ToolCall.Arguments)
		}
	}
	return nil
}

func (s *streamEncoder) partEnd(i int, complete *neutral.Part) error {
	op, ok := s.open[i]
	if !ok {
		if s.closed[i] {
			return nil // closed with its message item when a part of another item started
		}
		return fmt.Errorf("end of part %d before its start", i)
	}
	delete(s.open, i)
	s.closed[i] = true
	if op.skip {
		return nil
	}
	if complete != nil {
		c := clonePart(*complete)
		if op.content && c.Origin != Name {
			c.Citations = nil
		}
		op.part = c
		if err := s.flush(op); err != nil {
			return err
		}
	}
	p := op.part
	if op.content {
		if p.Type == neutral.PartRefusal {
			if err := s.send("response.refusal.done", map[string]any{"item_id": op.itemID, "output_index": op.out,
				"content_index": op.ci, "refusal": p.Text}); err != nil {
				return err
			}
		} else if err := s.send("response.output_text.done", map[string]any{"item_id": op.itemID, "output_index": op.out,
			"content_index": op.ci, "text": p.Text}); err != nil {
			return err
		}
		cp, err := s.enc.contentPart("part", p, "assistant")
		if err != nil {
			return err
		}
		return s.send("response.content_part.done", map[string]any{"item_id": op.itemID, "output_index": op.out,
			"content_index": op.ci, "part": cp})
	}
	switch {
	case p.Type == neutral.PartReasoning && op.summary:
		if err := s.send("response.reasoning_summary_text.done", map[string]any{"item_id": op.itemID,
			"output_index": op.out, "summary_index": 0, "text": p.Reasoning.Text}); err != nil {
			return err
		}
		if err := s.send("response.reasoning_summary_part.done", map[string]any{"item_id": op.itemID,
			"output_index": op.out, "summary_index": 0, "part": map[string]string{"type": "summary_text", "text": p.Reasoning.Text}}); err != nil {
			return err
		}
	case p.Type == neutral.PartToolCall && p.ToolCall.Freeform:
		in := p.ToolCall.Input
		if in == "" {
			in = string(p.ToolCall.Arguments)
		}
		if err := s.send("response.custom_tool_call_input.done", map[string]any{"item_id": op.itemID,
			"output_index": op.out, "input": in}); err != nil {
			return err
		}
	case p.Type == neutral.PartToolCall && rawString(fields(p)["type"]) == "":
		args := string(p.ToolCall.Arguments)
		if args == "" {
			args = "{}"
		}
		if err := s.send("response.function_call_arguments.done", map[string]any{"item_id": op.itemID,
			"output_index": op.out, "arguments": args}); err != nil {
			return err
		}
	}
	item, err := s.render(op.out, p)
	if err != nil {
		return err
	}
	if item == nil {
		return nil
	}
	s.items[op.out] = item
	return s.send("response.output_item.done", map[string]any{"output_index": op.out, "item": item})
}

// patch sets one field of a JSON object.
func patch(obj json.RawMessage, key string, v any) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(obj, &m) != nil {
		return obj
	}
	m[key] = mustJSON(v)
	return mustJSON(m)
}

// applyDelta adds a delta to a part, as neutral.Accumulator does.
func applyDelta(p *neutral.Part, d *neutral.Delta) {
	if d.Text != "" {
		switch p.Type {
		case neutral.PartReasoning:
			if p.Reasoning == nil {
				p.Reasoning = &neutral.Reasoning{}
			}
			p.Reasoning.Text += d.Text
		case neutral.PartToolCall:
			p.ToolCall.Arguments = append(p.ToolCall.Arguments, d.Text...)
		case neutral.PartServerToolCall:
			p.ServerToolCall.Input = append(p.ServerToolCall.Input, d.Text...)
		default:
			p.Text += d.Text
		}
	}
	if d.Signature != "" {
		p.Signature = d.Signature
	}
	if d.Encrypted != "" {
		if p.Reasoning == nil {
			p.Reasoning = &neutral.Reasoning{}
		}
		p.Reasoning.Encrypted = d.Encrypted
	}
	if d.Citation != nil {
		p.Citations = append(p.Citations, *d.Citation)
	}
}

func clonePart(p neutral.Part) neutral.Part {
	if p.ToolCall != nil {
		c := *p.ToolCall
		c.Arguments = append(json.RawMessage(nil), c.Arguments...)
		p.ToolCall = &c
	}
	if p.ServerToolCall != nil {
		c := *p.ServerToolCall
		c.Input = append(json.RawMessage(nil), c.Input...)
		p.ServerToolCall = &c
	}
	if p.Reasoning != nil {
		c := *p.Reasoning
		p.Reasoning = &c
	}
	p.Citations = append([]neutral.Citation(nil), p.Citations...)
	return p
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *streamDecoder) Buffered() int { return d.r.Buffered() + d.q.Len() }
