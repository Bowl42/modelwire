package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"

	"github.com/Bowl42/modelwire/internal/wire"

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
	d := &streamDecoder{parts: map[int]neutral.PartType{}, argsLen: map[int]int{}}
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

func (f *feed) Terminal() string { return "message_stop" }

type streamDecoder struct {
	r       *sse.Reader
	q       streamq.Queue
	usage   *neutral.Usage
	mode    string
	stop    *neutral.Response
	parts   map[int]neutral.PartType
	argsLen map[int]int
	done    bool // message_stop or an error event came
	err     error
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *streamDecoder) Close() { d.r.Close() }

func newStreamDecoder(r io.Reader, b wire.Buffers) *streamDecoder {
	return &streamDecoder{r: sse.NewReader(r, b), parts: map[int]neutral.PartType{}, argsLen: map[int]int{}}
}

// Next returns the next event. The stream ends at message_stop, or after an error event; input that
// ends before either is a truncated stream.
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
		d.err = wire.Truncated(Name, "message_stop")
	case err != nil:
		d.err = err
	default:
		d.q.Cur = ev.Raw()
		if err := d.handle(ev); err != nil {
			if d.r.Partial() {
				err = wire.Truncated(Name, "message_stop")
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

func (d *streamDecoder) handle(ev sse.Event) error {
	if ev.Comment {
		d.emit(neutral.Event{Type: neutral.EventHeartbeat})
		return nil
	}
	var head struct {
		Type  string `json:"type"`
		Index int    `json:"index"`
	}
	if err := json.Unmarshal(ev.Data, &head); err != nil {
		return fmt.Errorf("%s event: %w", ev.Name, err)
	}
	switch head.Type {
	case "ping":
		d.emit(neutral.Event{Type: neutral.EventHeartbeat})
	case "message_start":
		var m struct {
			Message struct {
				ID    string          `json:"id"`
				Model string          `json:"model"`
				Usage json.RawMessage `json:"usage"`
			} `json:"message"`
		}
		if err := json.Unmarshal(ev.Data, &m); err != nil {
			return err
		}
		start := &neutral.Response{ID: m.Message.ID, Model: m.Message.Model, Origin: Name}
		var all struct {
			Message map[string]json.RawMessage `json:"message"`
		}
		_ = json.Unmarshal(ev.Data, &all)
		for k, v := range all.Message {
			switch k {
			case "id", "type", "role", "model", "content", "stop_reason", "stop_sequence", "usage":
			default:
				start.Extra.Set(Name, k, v) // the message's other fields (container, ...)
			}
		}
		// the message's usage is the start's too (a writer writes message_start with it), and the
		// stream's usage so far
		if m.Message.Usage != nil {
			u, mode, err := decodeUsage(m.Message.Usage)
			if err != nil {
				return err
			}
			u.Raw = m.Message.Usage
			d.usage, d.mode = u, mode
			start.Usage, start.ServiceMode = u, mode
		}
		d.emit(neutral.Event{Type: neutral.EventStart, Response: start})
		if d.usage != nil {
			d.emit(neutral.Event{Type: neutral.EventUsage, Usage: d.usage})
		}
	case "content_block_start":
		var m struct {
			Block json.RawMessage `json:"content_block"`
		}
		if err := json.Unmarshal(ev.Data, &m); err != nil {
			return err
		}
		p, err := decodeBlock(m.Block)
		if err != nil {
			return err
		}
		// a tool call's input arrives as deltas; the start block holds an empty placeholder
		if p.ToolCall != nil {
			p.ToolCall.Arguments = nil
		}
		if p.ServerToolCall != nil && string(p.ServerToolCall.Input) == "{}" {
			p.ServerToolCall.Input = nil
		}
		d.parts[head.Index] = p.Type
		d.emit(neutral.Event{Type: neutral.EventPartStart, Index: head.Index, Part: &p})
	case "content_block_delta":
		var m struct {
			Delta struct {
				Type        string          `json:"type"`
				Text        string          `json:"text"`
				PartialJSON string          `json:"partial_json"`
				Thinking    string          `json:"thinking"`
				Signature   string          `json:"signature"`
				Citation    json.RawMessage `json:"citation"`
			} `json:"delta"`
		}
		if err := json.Unmarshal(ev.Data, &m); err != nil {
			return err
		}
		dl := &neutral.Delta{}
		switch m.Delta.Type {
		case "text_delta":
			dl.Text = m.Delta.Text
		case "input_json_delta":
			dl.Text = m.Delta.PartialJSON
			d.argsLen[head.Index] += len(dl.Text)
		case "thinking_delta":
			dl.Text = m.Delta.Thinking
		case "signature_delta":
			dl.Signature = m.Delta.Signature
		case "citations_delta":
			c := decodeCitation(m.Delta.Citation)
			dl.Citation = &c
		default:
			return nil // a delta this package does not know
		}
		d.emit(neutral.Event{Type: neutral.EventDelta, Index: head.Index, Delta: dl})
	case "content_block_stop":
		if t := d.parts[head.Index]; (t == neutral.PartToolCall || t == neutral.PartServerToolCall) && d.argsLen[head.Index] == 0 {
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: head.Index, Delta: &neutral.Delta{Text: "{}"}})
		}
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: head.Index})
	case "message_delta":
		var m struct {
			Delta struct {
				StopReason   string `json:"stop_reason"`
				StopSequence string `json:"stop_sequence"`
			} `json:"delta"`
			Usage json.RawMessage `json:"usage"`
		}
		if err := json.Unmarshal(ev.Data, &m); err != nil {
			return err
		}
		d.stop = &neutral.Response{StopReason: stopReason(m.Delta.StopReason), StopDetail: m.Delta.StopReason,
			StopSequence: m.Delta.StopSequence}
		var all struct {
			Delta map[string]json.RawMessage `json:"delta"`
		}
		_ = json.Unmarshal(ev.Data, &all)
		for k, v := range all.Delta {
			if k != "stop_reason" && k != "stop_sequence" {
				d.stop.Extra.Set(Name, k, v) // the delta's other fields (container, ...)
			}
		}
		if m.Usage != nil {
			u, mode, err := decodeUsage(m.Usage)
			if err != nil {
				return err
			}
			u.Raw = m.Usage // the event's own object: the final output count, not the input message_start gave
			// cumulative counts, a count left out unchanged
			// (https://platform.claude.com/docs/en/build-with-claude/streaming, "The token counts shown in
			// the usage field of the message_delta event are cumulative"): neutral.Merge, which keeps the
			// uncached input message_start stated where the delta states only cache counts
			d.usage = neutral.Merge(d.usage, u)
			if mode != "" {
				d.mode = mode
			}
			d.emit(neutral.Event{Type: neutral.EventUsage, Usage: d.usage})
		}
	case "message_stop":
		r := d.stop
		if r == nil {
			r = &neutral.Response{}
		}
		r.Usage, r.ServiceMode = d.usage, d.mode
		d.emit(neutral.Event{Type: neutral.EventEnd, Response: r})
		d.done = true
	case "error":
		var m struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(ev.Data, &m)
		e := &neutral.Error{Origin: Name}
		errorObject(e, m.Error)
		wire.KeepMembers(e, ev.Data, wire.BodyMember, "type", "error")
		if e.Kind == "" {
			e.Kind = neutral.ErrOther
		}
		d.emit(neutral.Event{Type: neutral.EventError, Error: e})
		d.done = true
	}
	return nil
}

// ---------------------------------------------------------------- encode

type streamEncoder struct {
	w     *sse.Writer
	index map[int]int // neutral index -> wire index
	open  map[int]*openPart
	next  int
	usage *neutral.Usage
	mode  string               // the service mode, from the start or end event
	own   bool                 // the answer is of this dialect (its Origin, from the start event): encodeUsage's own
	opt   wire.ResponseOptions // the caller's, for message_start's usage (wire.UsageUnstated)
	// startUsage and startMode are the usage and the service mode message_start wrote: what of the
	// message's usage message_delta has no member for (lost)
	startUsage *neutral.Usage
	startMode  string
	ubuf       []byte // the usage objects are written in, each sent before the next is
	started    bool
}

type openPart struct {
	part    neutral.Part
	written int // bytes of text or arguments already sent
	sig     bool
}

func newStreamEncoder(w io.Writer, opt wire.ResponseOptions) *streamEncoder {
	return &streamEncoder{w: sse.NewWriter(w), index: map[int]int{}, open: map[int]*openPart{}, opt: opt}
}

func (s *streamEncoder) send(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.w.Write(name, b)
}

func (s *streamEncoder) Write(e neutral.Event) error {
	switch e.Type {
	case neutral.EventStart:
		r := e.Response
		if r == nil {
			r = &neutral.Response{}
		}
		s.started = true
		s.mode = r.ServiceMode
		s.own = r.Origin == Name
		if r.Usage != nil {
			s.usage = r.Usage
		}
		// message_start's usage: the start's (its input is known at the start), else the usage so far;
		// where neither states input_tokens and output_tokens, which a Message's usage requires, they
		// are left out and reported, the event refused unless the caller allows it (never {} nor 0): a
		// usage not known yet is no answer's own usage
		usage, err := appendUsage(s.ubuf[:0], s.usage, s.mode, s.own && s.usage != nil, false, s.opt)
		s.ubuf = usage
		if err != nil {
			return err
		}
		s.startUsage, s.startMode = s.usage, s.mode
		msg := map[string]any{"id": r.ID, "type": "message", "role": "assistant", "model": r.Model, "content": []any{},
			"stop_reason": nil, "stop_sequence": nil, "usage": json.RawMessage(usage)}
		for k, v := range r.Extra.Of(Name) {
			if _, set := msg[k]; !set && !wirejson.Private(k) {
				msg[k] = v
			}
		}
		return s.send("message_start", map[string]any{"type": "message_start", "message": msg})
	case neutral.EventPartStart:
		p := *e.Part
		wi := s.next
		s.next++
		s.index[e.Index] = wi
		op := &openPart{part: p}
		op.part.Citations = nil
		s.open[e.Index] = op
		block, err := startBlock(p)
		if err != nil || block == nil {
			delete(s.index, e.Index)
			s.next--
			return err
		}
		if err := s.send("content_block_start", map[string]any{"type": "content_block_start", "index": wi, "content_block": block}); err != nil {
			return err
		}
		return s.flushComplete(e.Index, p)
	case neutral.EventDelta:
		op, ok := s.open[e.Index]
		if !ok {
			return fmt.Errorf("delta for part %d before its start", e.Index)
		}
		if _, ok := s.index[e.Index]; !ok {
			return nil // a part this dialect does not stream
		}
		return s.delta(e.Index, op, e.Delta)
	case neutral.EventPartEnd:
		op, ok := s.open[e.Index]
		if !ok {
			return fmt.Errorf("end of part %d before its start", e.Index)
		}
		wi, ok := s.index[e.Index]
		if !ok {
			return nil
		}
		if e.Part != nil {
			if err := s.flushComplete(e.Index, *e.Part); err != nil {
				return err
			}
		}
		if (op.part.Type == neutral.PartToolCall || op.part.Type == neutral.PartServerToolCall) && op.written == 0 {
			if err := s.send("content_block_delta", map[string]any{"type": "content_block_delta", "index": wi,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": ""}}); err != nil {
				return err
			}
		}
		delete(s.open, e.Index)
		return s.send("content_block_stop", map[string]any{"type": "content_block_stop", "index": wi})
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
		if r.ServiceMode != "" {
			s.mode = r.ServiceMode
		}
		// parts left open are closed, in index order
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
		var stopSeq any
		if r.StopSequence != "" {
			stopSeq = r.StopSequence
		}
		u := s.usage
		if u == nil {
			u = &neutral.Usage{}
		}
		delta := map[string]any{"stop_reason": wireStop(r.StopReason, r.StopDetail), "stop_sequence": stopSeq}
		for k, v := range r.Extra.Of(Name) {
			if _, set := delta[k]; !set && !wirejson.Private(k) {
				delta[k] = v
			}
		}
		if err := s.send("message_delta", map[string]any{"type": "message_delta", "delta": delta,
			"usage": s.deltaUsage(u)}); err != nil {
			return err
		}
		return s.send("message_stop", map[string]any{"type": "message_stop"})
	case neutral.EventHeartbeat:
		return s.send("ping", map[string]any{"type": "ping"})
	case neutral.EventError:
		return s.send("error", wire.Merge(map[string]any{"type": "error", "error": errorBody(e.Error)},
			wire.KeptMembers(e.Error, Name, wire.BodyMember)))
	}
	return nil
}

func (s *streamEncoder) Close() error { return nil }

// lost reports what a stream loses of its answer r that the whole answer would not (wire.ReportLost's
// streamOnly): message_delta's usage has no member for the cache writes by lifetime, the message's other
// usage members (inference_geo, service_tier, speed, ...) nor its service mode, which only message_start
// writes, so each the answer's usage has that message_start did not write as it is, is lost.
func (s *streamEncoder) lost(r *neutral.Response, opt wire.ResponseOptions) {
	u := r.Usage
	if u == nil {
		return
	}
	var start neutral.Usage
	if s.startUsage != nil {
		start = *s.startUsage
	}
	summed := false
	for _, k := range [...]string{"5m", "1h"} {
		n, ok := u.CacheWriteTokens[k]
		if m, was := start.CacheWriteTokens[k]; ok && (!was || m != n) {
			opt.Lost("usage_field", "usage.cache_write_tokens["+k+"]", "a stream's message_delta has no cache writes by lifetime; they are in its total")
			summed = true
		}
	}
	if _, ok := u.CacheWriteTokens[""]; ok && summed {
		opt.Lost("usage_field", "usage.cache_write_tokens[]", "a stream's message_delta's total of cache writes reads back as the writes of no lifetime")
	}
	kept, startKept := u.Extra.Of(Name), start.Extra.Of(Name)
	unwritten := func(k string) bool {
		return !wirejson.Private(k) && !deltaMember(k) && !bytes.Equal(kept[k], startKept[k])
	}
	for k := range kept {
		if unwritten(k) { // rare: then each, by name
			for _, k := range wire.SortedKeys(kept) {
				if unwritten(k) {
					opt.Lost("usage_field", "usage.extra["+Name+"]["+k+"]", "a stream's message_delta has no %s; only message_start writes it", k)
				}
			}
			break
		}
	}
	if usageMode(r.ServiceMode) && r.ServiceMode != s.startMode {
		opt.Lost("service_mode", "service_mode", "a stream says its service mode in message_start's usage only")
	}
}

// deltaUsage is message_delta's usage (encodeUsage): its losses are the whole answer's, which
// wire.ReportLost reports and refuses at the end of the stream.
func (s *streamEncoder) deltaUsage(u *neutral.Usage) json.RawMessage {
	s.ubuf, _ = appendUsage(s.ubuf[:0], u, "", s.own, true, wire.ResponseOptions{})
	return s.ubuf
}

// startBlock is a part's content_block_start block: its kind and ids, with empty content.
func startBlock(p neutral.Part) (json.RawMessage, error) {
	mine := p.Origin == Name
	var b wirejson.Builder
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal:
		b.Set("type", "text")
		b.Set("text", "")
	case neutral.PartReasoning:
		if !mine && p.Reasoning != nil && p.Reasoning.Encrypted != "" {
			return nil, nil
		}
		if p.Reasoning != nil && p.Reasoning.Encrypted != "" {
			b.Set("type", "redacted_thinking")
			b.Set("data", p.Reasoning.Encrypted)
		} else {
			b.Set("type", "thinking")
			b.Set("thinking", "")
			b.Set("signature", "")
		}
	case neutral.PartToolCall:
		b.Set("type", "tool_use")
		b.Set("id", p.ToolCall.ID)
		b.Set("name", p.ToolCall.Name)
		b.Set("input", map[string]any{})
	case neutral.PartServerToolCall:
		if !mine {
			return nil, nil
		}
		b.Set("type", "server_tool_use")
		b.Set("id", p.ServerToolCall.ID)
		b.Set("name", p.ServerToolCall.Name)
		b.Set("input", map[string]any{})
	default:
		// complete blocks (server tool results, opaque blocks) are sent whole at their start
		e := &encoder{}
		return e.block("part", p)
	}
	return b.Bytes(), nil
}

// flushComplete sends content a part carries whole (a dialect that sends parts complete, not as deltas)
// beyond what deltas already sent.
func (s *streamEncoder) flushComplete(i int, p neutral.Part) error {
	op := s.open[i]
	var text string
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal:
		text = p.Text
	case neutral.PartReasoning:
		if p.Reasoning != nil && p.Reasoning.Encrypted == "" {
			text = p.Reasoning.Text
		}
	case neutral.PartToolCall:
		text = string(p.ToolCall.Arguments)
	case neutral.PartServerToolCall:
		text = string(p.ServerToolCall.Input)
	}
	if len(text) > op.written {
		if err := s.delta(i, op, &neutral.Delta{Text: text[op.written:]}); err != nil {
			return err
		}
	}
	if p.Signature != "" && !op.sig && p.Origin == Name {
		if err := s.delta(i, op, &neutral.Delta{Signature: p.Signature}); err != nil {
			return err
		}
	}
	if len(p.Citations) > 0 && op.part.Type == neutral.PartText {
		// citations arrive complete only with the part; send those not yet sent
		for _, c := range p.Citations[len(op.part.Citations):] {
			c := c
			if err := s.delta(i, op, &neutral.Delta{Citation: &c}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *streamEncoder) delta(i int, op *openPart, d *neutral.Delta) error {
	wi := s.index[i]
	send := func(delta map[string]any) error {
		return s.send("content_block_delta", map[string]any{"type": "content_block_delta", "index": wi, "delta": delta})
	}
	if d.Text != "" {
		op.written += len(d.Text)
		switch op.part.Type {
		case neutral.PartToolCall, neutral.PartServerToolCall:
			if err := send(map[string]any{"type": "input_json_delta", "partial_json": d.Text}); err != nil {
				return err
			}
		case neutral.PartReasoning:
			if err := send(map[string]any{"type": "thinking_delta", "thinking": d.Text}); err != nil {
				return err
			}
		default:
			if err := send(map[string]any{"type": "text_delta", "text": d.Text}); err != nil {
				return err
			}
		}
	}
	if d.Signature != "" && op.part.Type == neutral.PartReasoning {
		op.sig = true
		if err := send(map[string]any{"type": "signature_delta", "signature": d.Signature}); err != nil {
			return err
		}
	}
	if d.Citation != nil && d.Citation.Raw != nil {
		op.part.Citations = append(op.part.Citations, *d.Citation)
		if err := send(map[string]any{"type": "citations_delta", "citation": d.Citation.Raw}); err != nil {
			return err
		}
	}
	return nil
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *streamDecoder) Buffered() int { return d.r.Buffered() + d.q.Len() }
