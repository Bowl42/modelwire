package generatecontent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/streamq"
	"github.com/Bowl42/modelwire/neutral"
)

// The stream (streamGenerateContent?alt=sse) is a series of server-sent events, each a whole
// GenerateContentResponse. Text arrives in pieces, successive chunks continuing the same part; a
// function call, code and media arrive whole; usage comes with the last chunks. There is no closing
// event: the stream ends with the connection, after a chunk with a finishReason.

// ---------------------------------------------------------------- decode

type streamDecoder struct {
	usageRaw []byte // the usageMetadata decoded last
	r        *gc.Frames
	q        streamq.Queue
	started  bool
	errored  bool // an error chunk came
	err      error
	next     int
	open     *openText
	usage    *neutral.Usage
	mode     string
	stop     string
	blocked  bool // stop is the prompt's blockReason
	// feedback is the last promptFeedback a chunk stated, kept in the response's Extra as the body's
	// decoder keeps it
	feedback json.RawMessage
	calls    bool
	queries  map[string]bool
	chunks   []json.RawMessage
	// kept holds the first candidate's fields the events do not carry (groundingMetadata,
	// safetyRatings, index, its content but for the parts, ...), the last value of each: what a whole
	// body's decoder keeps of its candidate.
	kept map[string]json.RawMessage
	// types are the types of the parts opened so far, by index: the answer's parts as a body has them,
	// which grounding supports and citation sources address.
	types []neutral.PartType
	// contentBuf is where a chunk's content but for its parts is written, reused
	contentBuf []byte
	// rawParts lists a chunk's parts as they came, reused
	rawParts []json.RawMessage
	// partBuf holds a chunk's parts, decoded, reused. pending, in the chunk that finishes the answer, are
	// the types of the parts its parts open, the first of them at index pendingFrom (pendingBuf reused).
	partBuf     []neutral.Part
	pending     []neutral.PartType
	pendingBuf  []neutral.PartType
	pendingFrom int
}

// openText is the text or thought part that later chunks continue.
type openText struct {
	index     int
	reasoning bool
	signed    bool
}

func newStreamDecoder(r io.Reader, b wire.Buffers) *streamDecoder {
	return &streamDecoder{r: gc.NewFrames(r, b), queries: map[string]bool{}, kept: map[string]json.RawMessage{}}
}

// Next returns the next event. The stream has no closing event: it ends with the connection, cleanly
// once a candidate gave a finishReason (or the prompt was blocked), or after an error chunk; input
// that ends before is a truncated stream.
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
	ev, err := d.r.Next()
	switch {
	case err == io.EOF && (d.stop != "" || d.errored):
		d.q.Cur = wire.RawEvent{}
		d.finish()
		d.err = io.EOF
	case err == io.EOF:
		d.err = wire.Truncated(Name, "a finishReason")
	case err != nil:
		d.err = err
	default:
		d.q.Cur = ev.Raw()
		if ev.Comment {
			d.emit(neutral.Event{Type: neutral.EventHeartbeat})
			return nil
		}
		if err := d.handle(ev.Data); err != nil {
			if d.r.Partial() {
				err = wire.Truncated(Name, "a finishReason")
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

func (d *streamDecoder) handle(data []byte) error {
	o, err := parse(data)
	if err != nil {
		return fmt.Errorf("stream chunk: %w", err)
	}
	if _, ok := o["error"]; ok {
		d.emit(neutral.Event{Type: neutral.EventError, Error: gc.DecodeError(Name, 0, data)})
		d.errored = true
		return nil
	}
	if !d.started {
		d.started = true
		r := &neutral.Response{Origin: Name}
		_ = json.Unmarshal(o["responseId"], &r.ID)
		_ = json.Unmarshal(o["modelVersion"], &r.Model)
		d.emit(neutral.Event{Type: neutral.EventStart, Response: r})
	}
	var cands []json.RawMessage
	if raw, ok := o["candidates"]; ok {
		if err := json.Unmarshal(raw, &cands); err != nil {
			return fmt.Errorf("stream chunk candidates: %w", err)
		}
	}
	if len(cands) > 0 {
		if err := d.candidate(cands[0]); err != nil {
			return err
		}
	}
	if fb, ok := o["promptFeedback"]; ok {
		d.feedback = append(d.feedback[:0], fb...)
		if br := blockReason(fb); br != "" && d.stop == "" {
			d.stop, d.blocked = br, true
		}
	}
	if raw, ok := o["usageMetadata"]; ok && !bytes.Equal(raw, d.usageRaw) {
		// every chunk repeats the usage so far: it is decoded, and reported, when it changed
		d.usageRaw = append(d.usageRaw[:0], raw...)
		u, mode, err := decodeUsage(raw)
		if err != nil {
			return fmt.Errorf("usageMetadata: %w", err)
		}
		u.ToolUses = d.toolUses()
		u.Raw = raw // the chunk's own bytes, not usageRaw (reused)
		d.usage = u
		if mode != "" {
			d.mode = mode
		}
		d.emit(neutral.Event{Type: neutral.EventUsage, Usage: u})
	}
	return nil
}

// candidate reads the first candidate of a chunk: its fields first (the grounding and citations a text
// part closed by this chunk's parts is cited by come with them), then its parts.
func (d *streamDecoder) candidate(raw json.RawMessage) error {
	c, err := parse(raw)
	if err != nil {
		return fmt.Errorf("stream chunk candidate: %w", err)
	}
	var parts []json.RawMessage
	if cr, ok := c.TakeRaw("content"); ok {
		if parts, err = d.content(cr); err != nil {
			return err
		}
	}
	fr := c.String("finishReason")
	if fr != "" {
		d.stop, d.blocked = fr, false
	}
	if g, ok := c["groundingMetadata"]; ok {
		var gm struct {
			Queries []string          `json:"webSearchQueries"`
			Chunks  []json.RawMessage `json:"groundingChunks"`
		}
		_ = json.Unmarshal(g, &gm)
		for _, q := range gm.Queries {
			if q != "" {
				d.queries[q] = true
			}
		}
		d.chunks = append(d.chunks, gm.Chunks...)
		c["groundingMetadata"] = mergeGrounding(d.kept["groundingMetadata"], g)
	}
	for k, v := range c {
		d.kept[k] = v
	}
	// the parts decoded first, so that a chunk that finishes the answer states its parts' types before a
	// text part it closes is cited (closeOpen): the types are then the whole answer's
	ps := d.partBuf[:0]
	for _, pr := range parts {
		p, err := decodePart(pr)
		if err != nil {
			return fmt.Errorf("stream part: %w", err)
		}
		ps = append(ps, p)
	}
	if fr != "" && len(ps) > 0 {
		d.pending, d.pendingFrom = d.pendingTypes(ps), len(d.types)
	}
	for i := range ps {
		d.part(ps[i])
	}
	clear(ps)
	d.partBuf, d.pending = ps[:0], nil
	return nil
}

// pendingTypes are the types of the parts a chunk's parts open, in order, as part opens them: a text or
// thought piece continuing the open part of its kind opens none. They are written into a buffer the
// decoder reuses.
func (d *streamDecoder) pendingTypes(ps []neutral.Part) []neutral.PartType {
	out := d.pendingBuf[:0]
	open, reasoning, signed := d.open != nil, d.open != nil && d.open.reasoning, d.open != nil && d.open.signed
	for _, p := range ps {
		if (p.Type == neutral.PartText || p.Type == neutral.PartReasoning) && p.Extra == nil {
			r := p.Type == neutral.PartReasoning
			if !open || reasoning != r || signed && p.Signature != "" {
				out = append(out, p.Type)
				open, reasoning, signed = true, r, false
			}
			signed = signed || p.Signature != ""
			continue
		}
		out = append(out, p.Type)
		open = false
	}
	d.pendingBuf = out
	return out
}

// content reads a chunk's content in one pass: its parts, as they came, and what it holds but for them,
// kept as the stream's content where it changed (Extra "content"). The parts are spans of cr, which is
// the chunk's own copy of its candidate (decoded from the chunk, never reused), so they stay valid as
// long as anything decoded from them; the list itself is the decoder's, valid until the next chunk. A
// content that is not an object, or parts that are not a list, are an error.
func (d *streamDecoder) content(cr json.RawMessage) ([]json.RawMessage, error) {
	parts := d.rawParts[:0]
	var perr error
	b := append(d.contentBuf[:0], '{')
	_, err := jsonscan.Each(cr, 0, func(m jsonscan.Member) bool {
		v := cr[m.Start:m.End]
		if m.Is("parts") {
			parts = parts[:0] // the last of a member named twice, as encoding/json reads it
			if jsonscan.IsNull(v) {
				return true
			}
			_, perr = jsonscan.Elements(v, 0, func(s, e int) bool {
				parts = append(parts, v[s:e:e])
				return true
			})
			return perr == nil
		}
		if len(b) > 1 {
			b = append(b, ',')
		}
		b = append(append(append(append(b, '"'), m.Key...), '"', ':'), v...)
		return true
	})
	if err == nil {
		err = perr
	}
	if err != nil {
		return nil, fmt.Errorf("stream chunk content: %w", err)
	}
	d.rawParts = parts
	b = append(b, '}')
	d.contentBuf = b
	if !bytes.Equal(b, d.kept["content"]) {
		d.kept["content"] = append(json.RawMessage(nil), b...)
	}
	return parts, nil
}

// mergeGrounding folds a chunk's groundingMetadata into the stream's so far: a chunk carries only the
// grounding chunks not sent before, and supports index the chunks of the whole stream, so both lists
// are appended; other fields take the chunk's value. Members keep their order (the earlier chunks' first)
// and every value its bytes as they came, as an assembled body has them.
func mergeGrounding(prev, next json.RawMessage) json.RawMessage {
	if prev == nil {
		return next
	}
	type member struct {
		key   []byte
		value []byte
	}
	var nm []member
	if _, err := jsonscan.Each(next, 0, func(m jsonscan.Member) bool {
		nm = append(nm, member{m.Key, next[m.Start:m.End]})
		return true
	}); err != nil {
		return next
	}
	out := []byte{'{'}
	write := func(key, value []byte) {
		if len(out) > 1 {
			out = append(out, ',')
		}
		out = append(append(append(append(out, '"'), key...), '"', ':'), value...)
	}
	used := make([]bool, len(nm))
	if _, err := jsonscan.Each(prev, 0, func(m jsonscan.Member) bool {
		v := prev[m.Start:m.End]
		for i, n := range nm {
			if !used[i] && bytes.Equal(n.key, m.Key) {
				used[i] = true
				if m.Is("groundingChunks") || m.Is("groundingSupports") {
					v = joinArrays(v, n.value)
				} else {
					v = n.value
				}
				break
			}
		}
		write(m.Key, v)
		return true
	}); err != nil {
		return next
	}
	for i, n := range nm {
		if !used[i] {
			write(n.key, n.value)
		}
	}
	return append(out, '}')
}

// joinArrays is the elements of two JSON arrays, as written, in one array; a value that is not an array
// gives way to the other.
func joinArrays(a, b []byte) []byte {
	a, b = bytes.TrimSpace(a), bytes.TrimSpace(b)
	switch {
	case len(b) < 2 || b[0] != '[':
		return a
	case len(a) < 2 || a[0] != '[':
		return b
	}
	ai, bi := bytes.TrimSpace(a[1:len(a)-1]), bytes.TrimSpace(b[1:len(b)-1])
	out := append([]byte{'['}, ai...)
	if len(ai) > 0 && len(bi) > 0 {
		out = append(out, ',')
	}
	return append(append(out, bi...), ']')
}

// toolUses counts grounding over the whole stream so far.
func (d *streamDecoder) toolUses() map[string]int {
	if len(d.chunks) == 0 && len(d.queries) == 0 {
		return nil
	}
	g := mustJSON(map[string]any{"groundingChunks": d.chunks})
	seen := map[string]bool{}
	for q := range d.queries {
		seen[q] = true
	}
	return groundingUses(g, seen)
}

func (d *streamDecoder) part(p neutral.Part) {
	switch {
	case (p.Type == neutral.PartText || p.Type == neutral.PartReasoning) && p.Extra == nil:
		reasoning := p.Type == neutral.PartReasoning
		text := p.Text
		if reasoning {
			text = p.Reasoning.Text
		}
		// a chunk continues the open part of its kind, unless both carry a signature
		if o := d.open; o == nil || o.reasoning != reasoning || o.signed && p.Signature != "" {
			d.closeOpen(false)
			start := neutral.Part{Type: p.Type, Origin: Name}
			if reasoning {
				start.Reasoning = &neutral.Reasoning{Summary: true}
			}
			d.open = &openText{index: d.next, reasoning: reasoning}
			d.types = append(d.types, p.Type)
			d.next++
			d.emit(neutral.Event{Type: neutral.EventPartStart, Index: d.open.index, Part: &start})
		}
		if text != "" {
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: d.open.index, Delta: &neutral.Delta{Text: text}})
		}
		if p.Signature != "" {
			d.open.signed = true
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: d.open.index, Delta: &neutral.Delta{Signature: p.Signature}})
		}
	case p.Type == neutral.PartToolCall:
		d.closeOpen(false)
		d.calls = true
		i := d.next
		d.types = append(d.types, p.Type)
		d.next++
		start := p
		start.ToolCall = &neutral.ToolCall{ID: p.ToolCall.ID, Name: p.ToolCall.Name}
		start.Signature = ""
		d.emit(neutral.Event{Type: neutral.EventPartStart, Index: i, Part: &start})
		if len(p.ToolCall.Arguments) > 0 {
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &neutral.Delta{Text: string(p.ToolCall.Arguments)}})
		}
		if p.Signature != "" {
			d.emit(neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &neutral.Delta{Signature: p.Signature}})
		}
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: i})
	default:
		// parts that arrive whole: media, code and its result, server tool calls, unknown parts
		d.closeOpen(false)
		i := d.next
		d.types = append(d.types, p.Type)
		d.next++
		whole := p
		d.emit(neutral.Event{Type: neutral.EventPartStart, Index: i, Part: &p})
		d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: i, Part: &whole})
	}
}

// closeOpen closes the open text or thought part. A text part is first given the citations the grounding
// and citation sources so far give it, read as a whole body's decoder reads them (citations): the
// stream's grounding comes with the text it supports, in the chunks up to the one whose parts close it,
// and a part's citations cannot be added once it is closed. A part closed within the chunk that finishes
// the answer (its finishReason) is read as at the end, against the types of every part the answer has
// (pending). Before that (final false) only a
// support naming its part (segment.partIndex) is placed: a support naming none, and a citation source,
// go to the answer's one text part, which only the end tells (a later text part makes the answer
// several, and then they go to none, as in a body). A part closed before the end therefore misses them
// even where it stays the answer's one text part; they remain in the end's candidate (Extra).
func (d *streamDecoder) closeOpen(final bool) {
	if d.open == nil {
		return
	}
	if i := d.open.index; !d.open.reasoning {
		grounding, cited := d.kept["groundingMetadata"], d.kept["citationMetadata"]
		if grounding != nil || cited != nil {
			types := d.types
			if d.pending != nil { // the chunk that finishes the answer: the rest of its parts' types
				final = true
				if n := len(d.types) - d.pendingFrom; n < len(d.pending) {
					types = append(types[:len(types):len(types)], d.pending[n:]...)
				}
			}
			ps := make([]neutral.Part, len(types))
			for j, t := range types {
				ps[j].Type = t
			}
			citations(ps, grounding, cited, final)
			for j := range ps[i].Citations {
				d.emit(neutral.Event{Type: neutral.EventDelta, Index: i, Delta: &neutral.Delta{Citation: &ps[i].Citations[j]}})
			}
		}
	}
	d.emit(neutral.Event{Type: neutral.EventPartEnd, Index: d.open.index})
	d.open = nil
}

// finish closes the stream when the connection ends.
func (d *streamDecoder) finish() {
	if !d.started {
		return
	}
	d.closeOpen(true)
	if d.usage != nil {
		u := *d.usage
		u.ToolUses = d.toolUses() // grounding may come in a chunk whose usage did not change
		d.usage = &u
	}
	r := &neutral.Response{StopReason: stopReason(d.stop, d.calls), StopDetail: d.stop, Usage: d.usage,
		ServiceMode: d.mode}
	if d.stop != "" && d.calls && r.StopReason == neutral.StopEnd {
		r.StopReason = neutral.StopToolCall
	}
	if d.blocked {
		r.StopReason = neutral.StopContentFilter // a blocked prompt, whatever its reason
	}
	if len(d.kept) > 0 {
		r.Extra.Set(Name, "candidates", mustJSON([]any{d.kept}))
	}
	if d.feedback != nil {
		r.Extra.Set(Name, "promptFeedback", append(json.RawMessage(nil), d.feedback...))
	}
	d.emit(neutral.Event{Type: neutral.EventEnd, Response: r})
}

// ---------------------------------------------------------------- encode

type streamEncoder struct {
	w     gc.ChunkWriter
	id    string
	model string
	open  map[int]*encPart
	usage *neutral.Usage
	// last is the last text or thought part closed: a part of the same kind after a signed one is held
	// back until its own signature, so that a decoder does not take it as a continuation.
	last *encPart
	// parts is whether a chunk carried parts: a blocked prompt's stream carries none, nor a candidate
	parts bool
	// feedback is the promptFeedback the final chunk carries (the end event's Extra)
	feedback json.RawMessage
}

type encPart struct {
	part    neutral.Part
	written int
	sig     bool
	hold    bool
	held    string
	text    bool // a text or thought part, streamed as it comes
	dropped bool
}

func newStreamEncoder(w io.Writer, array bool) *streamEncoder {
	return &streamEncoder{w: gc.NewChunkWriter(w, array), open: map[int]*encPart{}}
}

func (s *streamEncoder) Write(e neutral.Event) error {
	switch e.Type {
	case neutral.EventHeartbeat:
		return s.w.Comment("") // a comment line: the format's own heartbeat
	case neutral.EventStart:
		if r := e.Response; r != nil {
			s.id, s.model = r.ID, r.Model
		}
	case neutral.EventPartStart:
		if e.Part == nil {
			return fmt.Errorf("part_start %d without a part", e.Index)
		}
		p := *e.Part
		ep := &encPart{part: p}
		switch p.Type {
		case neutral.PartText, neutral.PartRefusal, neutral.PartReasoning:
			ep.text = true
			if p.Type == neutral.PartReasoning && (p.Reasoning == nil || p.Reasoning.Encrypted != "" && p.Reasoning.Text == "") {
				ep.dropped = p.Origin != Name // encrypted reasoning of another API cannot be shown
			}
			if l := s.last; l != nil && l.sig && isThought(l.part) == isThought(p) {
				ep.hold = true
			}
			s.open[e.Index] = ep
			return s.flushText(ep, p)
		case neutral.PartToolCall:
			if p.ToolCall != nil {
				tc := *p.ToolCall
				tc.Arguments = append(json.RawMessage(nil), tc.Arguments...)
				ep.part.ToolCall = &tc
			}
		}
		s.open[e.Index] = ep
	case neutral.EventDelta:
		ep, ok := s.open[e.Index]
		if !ok {
			return fmt.Errorf("delta for part %d before its start", e.Index)
		}
		if e.Delta == nil {
			return nil
		}
		if ep.text {
			return s.textDelta(ep, e.Delta)
		}
		switch {
		case ep.part.ToolCall != nil:
			ep.part.ToolCall.Arguments = append(ep.part.ToolCall.Arguments, e.Delta.Text...)
		case ep.part.ServerToolCall != nil:
			sc := *ep.part.ServerToolCall
			sc.Input = append(append(json.RawMessage(nil), sc.Input...), e.Delta.Text...)
			ep.part.ServerToolCall = &sc
		}
		if e.Delta.Signature != "" {
			ep.part.Signature = e.Delta.Signature
		}
	case neutral.EventPartEnd:
		ep, ok := s.open[e.Index]
		if !ok {
			return fmt.Errorf("end of part %d before its start", e.Index)
		}
		delete(s.open, e.Index)
		if ep.text {
			if e.Part != nil {
				if err := s.flushText(ep, *e.Part); err != nil {
					return err
				}
			}
			if ep.hold && !ep.dropped && (ep.held != "" || ep.written == 0) {
				if err := s.textChunk(ep, ep.held, ""); err != nil {
					return err
				}
			}
			s.last = ep
			return nil
		}
		p := ep.part
		if e.Part != nil {
			p = *e.Part
		}
		enc := &encoder{response: true}
		b, err := enc.part("part", p)
		if err != nil || b == nil {
			return err
		}
		s.last = nil
		return s.chunk([]json.RawMessage{b}, "", nil, nil)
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
			if err := s.Write(neutral.Event{Type: neutral.EventPartEnd, Index: i}); err != nil {
				return err
			}
		}
		finish := ""
		var kept json.RawMessage
		var list []json.RawMessage
		if json.Unmarshal(r.Extra.Of(Name)["candidates"], &list) == nil && len(list) > 0 {
			kept = list[0]
		}
		// a blocked prompt (promptFeedback.blockReason, no parts, no candidate kept) has no candidate,
		// as the body's encoder writes it
		s.feedback = r.Extra.Of(Name)["promptFeedback"]
		blocked := kept == nil && !s.parts && blockReason(s.feedback) != ""
		if r.StopReason != "" && !blocked {
			finish = wireStop(r.StopReason, r.StopDetail, r.StopReason == neutral.StopToolCall)
		}
		var usage json.RawMessage
		if s.usage != nil {
			usage = encodeUsage(s.usage, r.ServiceMode)
		}
		return s.chunk(nil, finish, kept, usage)
	case neutral.EventError:
		_, b := gc.EncodeError(Name, e.Error)
		return s.w.Write("", b)
	}
	return nil
}

func (s *streamEncoder) Close() error { return gc.CloseChunks(s.w) }

func isThought(p neutral.Part) bool { return p.Type == neutral.PartReasoning }

func partText(p neutral.Part) string {
	if p.Type == neutral.PartReasoning {
		if p.Reasoning == nil {
			return ""
		}
		return p.Reasoning.Text
	}
	return p.Text
}

// flushText sends what a part carries whole beyond what deltas sent (dialects that send parts complete).
func (s *streamEncoder) flushText(ep *encPart, p neutral.Part) error {
	d := &neutral.Delta{}
	if t := partText(p); len(t) > ep.written+len(ep.held) {
		d.Text = t[ep.written+len(ep.held):]
	}
	if p.Signature != "" && !ep.sig {
		d.Signature = p.Signature
	}
	if d.Text == "" && d.Signature == "" {
		return nil
	}
	return s.textDelta(ep, d)
}

func (s *streamEncoder) textDelta(ep *encPart, d *neutral.Delta) error {
	if ep.dropped {
		return nil
	}
	sig := ""
	if d.Signature != "" && ep.part.Origin == Name && !ep.sig {
		sig = d.Signature
	}
	if ep.hold {
		ep.held += d.Text
		if sig == "" {
			return nil
		}
		text := ep.held
		ep.held, ep.hold = "", false
		return s.textChunk(ep, text, sig)
	}
	if d.Text == "" && sig == "" {
		return nil
	}
	return s.textChunk(ep, d.Text, sig)
}

// textChunk sends a piece of a text or thought part, with its signature when it comes.
func (s *streamEncoder) textChunk(ep *encPart, text, sig string) error {
	var b obj
	b.set("text", text)
	if isThought(ep.part) {
		b.set("thought", true)
	}
	if sig != "" {
		b.set("thoughtSignature", sig)
		ep.sig = true
	}
	ep.written += len(text)
	return s.chunk([]json.RawMessage{b.bytes()}, "", nil, nil)
}

// chunk writes one GenerateContentResponse event.
func (s *streamEncoder) chunk(parts []json.RawMessage, finish string, kept, usage json.RawMessage) error {
	var c obj
	if len(parts) > 0 {
		s.parts = true
		c.set("content", map[string]any{"parts": parts, "role": "model"})
	}
	if finish != "" {
		c.set("finishReason", finish)
	}
	c.merge(kept)
	var b obj
	if !c.empty() {
		b.set("candidates", []json.RawMessage{c.bytes()})
	}
	if s.feedback != nil {
		b.set("promptFeedback", s.feedback)
	}
	if usage != nil {
		b.set("usageMetadata", usage)
	}
	if s.model != "" {
		b.set("modelVersion", s.model)
	}
	if s.id != "" {
		b.set("responseId", s.id)
	}
	return s.w.Write("", b.bytes())
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *streamDecoder) Buffered() int { return d.r.Buffered() + d.q.Len() }

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *streamDecoder) Close() { d.r.Close() }
