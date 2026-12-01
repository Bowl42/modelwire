package dialect

import (
	"bytes"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The shapes of a stream's events. Most events of a stream are content deltas of a few shapes, each
// the same bytes as the last of its shape but for the text of its one text delta, a number or two (an
// index, a sequence number) and the noise its codec names (an obfuscation padding). A RawStream
// remembers the last few such events it scanned in full and takes an event that matches one for what that
// one was: the same facts, and when patched, the remembered patched bytes around the event's own holes,
// built in one copy without scanning or walking the event.
//
// An event matches a shape when its name is the shape's and its data is the shape's fixed bytes in order,
// each hole between them filled: the text and a noise hole by a string's text, up to the first quote not
// escaped (the text not empty); a number hole by a run of digits. What follows each hole is matched as
// the fixed bytes it must be, so structure smuggled into a string ("a","error":{...) cannot pass for
// text. No fact depends on what the holes hold but Escaped (WithKeyFacts), read in the string holes of
// each event (shape.keys), and no patch changes them.

const (
	// maxShapes is the number of shapes a stream remembers.
	maxShapes = 4
	// maxHoles is the number of holes a shape has at most; numbers past it are fixed bytes.
	maxHoles = 8
)

type holeKind uint8

const (
	holeText holeKind = iota
	holeString
	holeNumber
)

// A hole is a span of a remembered event's data that may differ in an event of its shape: where it is in
// the data as it came, and in the data as patched.
type hole struct {
	start, end   int32
	pstart, pend int32
	kind         holeKind
}

// memorable reports whether an event's shape may be remembered: it carries one text span or none, no
// usage (whose counts would be holes), error or end, no media payload (a shape would keep a copy of
// audio, which is no cheaper to match than to scan), and what its scan tells depends on nothing before it.
func memorable(ev *wire.RawEvent, sc *wire.Scan) bool {
	f := &sc.Facts
	if ev.Comment || sc.Stateful || f.Usage || f.UsageErr != nil || sc.Failed || f.Terminal || len(ev.Data) == 0 || f.MediaEncoding != "" {
		return false
	}
	switch f.Texts {
	case 0:
		return true
	case 1:
		return f.Text[0].Start > 0 && f.Text[0].End < len(ev.Data)
	}
	return false
}

// findHoles lists an event's holes in order: its text, its noise, and the integers it holds outside
// strings, up to maxHoles.
func findHoles(d []byte, sc *wire.Scan, out *[maxHoles]hole) int {
	n := 0
	add := func(start, end int, k holeKind) {
		// in order of position: noise and text are given apart from the numbers found in the scan
		i := n
		for i > 0 && int(out[i-1].start) > start {
			out[i] = out[i-1]
			i--
		}
		out[i] = hole{start: int32(start), end: int32(end), kind: k}
		n++
	}
	text := wire.Span{Start: -1, End: -1}
	if sc.Texts == 1 {
		text = sc.Text[0]
		add(text.Start, text.End, holeText)
	}
	for _, x := range sc.Noise[:sc.Noises] {
		if n < maxHoles && x.Start >= 0 && x.End <= len(d) && x.Start <= x.End && (x.End <= text.Start || x.Start >= text.End) {
			add(x.Start, x.End, holeString)
		}
	}
	// the integers outside strings, text and noise: a run of digits after ':', '[' or ',' that the
	// value ends
	in := false
	for i := 0; i < len(d) && n < maxHoles; i++ {
		c := d[i]
		switch {
		case c == '"':
			if !in || !oddBackslashes(d[:i]) {
				in = !in
			}
		case in || !digit(c):
		default:
			j := i
			for j < len(d) && digit(d[j]) {
				j++
			}
			p := i - 1
			for p >= 0 && space(d[p]) {
				p--
			}
			fixed := i >= sc.Fixed.Start && i < sc.Fixed.End
			if !fixed && p >= 0 && (d[p] == ':' || d[p] == '[' || d[p] == ',') && j < len(d) && (d[j] == ',' || d[j] == '}' || d[j] == ']' || space(d[j])) {
				add(i, j, holeNumber)
			}
			i = j - 1
		}
	}
	return n
}

func space(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

func digit(c byte) bool { return '0' <= c && c <= '9' }

// closingQuote is the index of the quote that closes the string whose text starts at d[i]: the first
// not escaped; -1 when there is none.
func closingQuote(d []byte, i int) int {
	for {
		k := bytes.IndexByte(d[i:], '"')
		if k < 0 {
			return -1
		}
		if !oddBackslashes(d[i : i+k]) {
			return i + k
		}
		i += k + 1
	}
}

// oddBackslashes reports whether b ends in an odd number of backslashes (the last escaping what follows).
func oddBackslashes(b []byte) bool {
	n := 0
	for i := len(b) - 1; i >= 0 && b[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// A shape is an event remembered: its name, its data as it came and as patched, its holes and its facts.
type shape struct {
	name    string
	raw     []byte
	pat     []byte // nil when the patch left the event as it was
	holes   [maxHoles]hole
	n       int
	text    int // the index of the text hole; -1 when the event has no text
	facts   shapeFacts
	got     *[maxHoles]wire.Span // the holes of the event matched last (the memo's, shared)
	buf     []byte               // raw and pat are cut from it
	changes bool
	// changed marks the fixed segments the patch changed, by index (segment k ends at hole k; the last
	// follows the last hole): the others are copied from the event itself, runs of them in one copy
	changed uint16
}

// shapeFacts are the facts of a remembered event: an event worth remembering carries no usage, error or
// end, and one text span at most, whose place is the event's own (only whether it is reasoning is kept): what is seen of
// it (Facts.Visible) is decided again on its own text.
type shapeFacts struct {
	heartbeat, content, answer, complete, reasoning, reasoningStart, shows, toolCall bool
	// keysKnown, escaped, usageKey: what decides Facts.KeysKnown, Escaped and UsageKey for an event of the
	// shape (keysOf): escaped of its bytes outside the holes
	keysKnown, escaped, usageKey bool
	texts                        uint8
	model, stopDetail            [2]int32
	stop                         neutral.StopReason
}

func compactFacts(f *wire.Scan) shapeFacts {
	c := shapeFacts{heartbeat: f.Heartbeat, content: f.Content, answer: f.Answer, complete: f.Complete, reasoningStart: f.ReasoningStart,
		shows: f.Shows, toolCall: f.ToolCall, texts: uint8(f.Texts), model: [2]int32{int32(f.ModelAt.Start), int32(f.ModelAt.End)},
		stopDetail: [2]int32{int32(f.StopAt.Start), int32(f.StopAt.End)}, stop: f.Stop}
	if f.Texts > 0 {
		c.reasoning = f.Text[0].Reasoning
	}
	return c
}

// into sets f to the remembered event's facts, its text span to be placed (written field by field: an
// event of a remembered shape is the common case).
func (c *shapeFacts) into(f *wire.Scan) {
	f.Heartbeat, f.Content, f.Answer, f.Complete, f.ReasoningStart = c.heartbeat, c.content, c.answer, c.complete, c.reasoningStart
	f.Stop, f.ToolCall = c.stop, c.toolCall
	f.Shows = c.shows // Visible depends on the event's own text too: EventScanner.next sets it
	f.Facts.Usage, f.FinalUsage, f.Failed, f.Terminal = false, false, false, false
	f.RawUsage, f.UsageAt, f.UsageErr, f.UsageCountErr, f.UsageAtEnd = nil, wire.Span{}, nil, nil, false
	if f.Texts > 1 {
		f.Text = [wire.MaxTextSpans]wire.Span{} // the spans past the first left by the event before
	}
	f.Texts, f.MoreText = int(c.texts), nil
	f.Text[0] = wire.Span{Reasoning: c.reasoning} // placed by apply where the event has text
}

// model is the model the remembered event names, in its bytes kept (which an event of the shape has the
// same); nil where it names none.
func (sh *shape) model() []byte {
	if m := sh.facts.model; m[1] > m[0] {
		return sh.raw[m[0]:m[1]:m[1]]
	}
	return nil
}

// stopDetail is the stop the remembered event gives, in its bytes kept; nil where it gives none.
func (sh *shape) stopDetail() []byte {
	if m := sh.facts.stopDetail; m[1] > m[0] {
		return sh.raw[m[0]:m[1]:m[1]]
	}
	return nil
}

// memo holds a stream's shapes in two sets, each replaced in turn: the shapes of events with a text
// delta, of which a stream has few and many events of each, and the shapes of its other events, of
// which it has many and few events of each (an event repeated as it is but for its numbers and noise:
// a keep-alive ping, a lifecycle event of each item), so that these never push out the others. A
// stream makes its memo, in one allocation, once it has had memoStart events: a stream shorter than that
// has too few to repeat, and pays nothing for it.
type memo struct {
	holes       [maxHoles]hole // the holes of the event a stream keeps the shape of, while it keeps it
	text, other shapeSet
	all         [2 * maxShapes]shape
	room        wire.Lease // the other events' shapes' bytes, lent by the library's pool once one is kept
	got         [maxHoles]wire.Span
	// kept and hits count the other events' shapes kept and matched: where they are not matched at
	// least as often as kept (a stream whose other events do not repeat within the set's room), the
	// stream stops remembering them, the time finding and keeping them spent for nothing
	kept, hits int
}

// maxKeptShape is the largest buffer a text shape keeps when its memo goes back to the pool.
const maxKeptShape = 2 << 10

// reset empties a memo for another stream: its shapes forgotten, the text shapes' buffers kept where
// small (the other shapes' bytes, in the memo's room, go back to the pool).
func (m *memo) reset() {
	for i := range m.all {
		b := m.all[i].buf
		if i >= maxShapes || cap(b) > maxKeptShape {
			b = nil
		}
		m.all[i] = shape{buf: b[:0]}
	}
	m.room.Return()
	m.text, m.other, m.kept, m.hits = shapeSet{}, shapeSet{}, 0, 0
}

// othersPay reports whether remembering the shapes of events without text pays: always for the first
// few, then while they are matched at least half as often as kept.
func (m *memo) othersPay() bool { return m.kept < 2*maxShapes || 2*m.hits >= m.kept }

// memoStart is the number of events a stream reads before it remembers shapes.
const memoStart = 8

// shapeRoom is the room each shape of the other events has in the set's one buffer for its event as it
// came and as patched; a larger event is not remembered (an item's whole body, once per item).
const shapeRoom = 512

// keep remembers an event's shape in its set. The other events' shapes keep their events in one buffer,
// made with the set, of bounded room (a text shape's buffer is its own, as large as its events, which
// are many).
func (m *memo) keep(raw, ev wire.RawEvent, holes []hole, f *wire.Scan, empty bool) {
	if f.Texts > 0 {
		if m.text.shapes == nil {
			m.text.make(m.all[:maxShapes], &m.got, nil)
		}
		m.text.keep(raw, ev, holes, f, empty)
		return
	}
	if m.other.shapes == nil {
		m.room = wire.Buffers{}.Lend(maxShapes * shapeRoom)
		m.other.make(m.all[maxShapes:], &m.got, m.room.B)
	}
	m.kept++
	m.other.keep(raw, ev, holes, f, empty)
}

// match returns the shape an event has, its holes found; nil when it has none it remembers (or when off).
func (m *memo) match(ev *wire.RawEvent, off bool) *shape {
	if off || ev.Comment {
		return nil
	}
	if sh := m.text.match(ev); sh != nil {
		return sh
	}
	if !m.othersPay() {
		return nil
	}
	sh := m.other.match(ev)
	if sh != nil {
		m.hits++
	}
	return sh
}

// shapeSet holds shapes, replaced in turn.
type shapeSet struct {
	shapes []shape
	// room bounds the bytes a shape keeps (its event as it came and as patched): a larger event is not
	// remembered; 0: no bound, a shape's buffer growing to its events
	room int
	used int
	last int // the shape matched or kept last, tried first
	next int // the shape a new one replaces
}

// make makes the set of shapes, sharing got; with buf, each shape's bytes are bounded to an equal part
// of it.
func (m *shapeSet) make(shapes []shape, got *[maxHoles]wire.Span, buf []byte) {
	m.shapes = shapes
	room := len(buf) / len(shapes)
	m.room = room
	for i := range m.shapes {
		m.shapes[i].got = got
		if room > 0 {
			m.shapes[i].buf = buf[i*room : i*room : (i+1)*room]
		}
	}
}

// keep remembers an event's shape: raw as it came, ev as patched, with its holes (in both) and facts (the
// text span where it is in ev). An event whose holes the patch did not leave as they were is not kept.
func (m *shapeSet) keep(raw, ev wire.RawEvent, holes []hole, f *wire.Scan, empty bool) {
	changes := !empty && (len(ev.Data) != len(raw.Data) || &ev.Data[0] != &raw.Data[0])
	if m.room > 0 && len(raw.Data)+len(ev.Data) > m.room {
		return
	}
	text := -1
	for i, h := range holes {
		if h.kind == holeText {
			text = i
		}
		if changes && (h.pend-h.pstart != h.end-h.start || h.pstart < 0 || int(h.pend) > len(ev.Data) ||
			!bytes.Equal(ev.Data[h.pstart:h.pend], raw.Data[h.start:h.end])) {
			return
		}
	}
	sh := &m.shapes[m.next]
	m.last, m.next = m.next, (m.next+1)%maxShapes
	m.used = min(m.used+1, maxShapes)
	sh.name, sh.n, sh.text, sh.facts, sh.changes = raw.Name, len(holes), text, compactFacts(f), changes
	sh.facts.keysKnown, sh.facts.escaped, sh.facts.usageKey = keysOf(raw.Data, holes, f)
	copy(sh.holes[:], holes)
	n := len(raw.Data)
	if changes {
		n += len(ev.Data)
	}
	if cap(sh.buf) < n {
		sh.buf = make([]byte, 0, max(n, 2*cap(sh.buf), 256))
	}
	buf := append(sh.buf[:0], raw.Data...)
	sh.raw, sh.pat, sh.changed = buf, nil, 0
	if changes {
		buf = append(buf, ev.Data...)
		sh.pat = buf[len(raw.Data):]
		prev, pprev := 0, 0
		for k := 0; k <= sh.n; k++ {
			end, pend := len(sh.raw), len(sh.pat)
			if k < sh.n {
				end, pend = int(sh.holes[k].start), int(sh.holes[k].pstart)
			}
			if !bytes.Equal(sh.raw[prev:end], sh.pat[pprev:pend]) {
				sh.changed |= 1 << k
			}
			if k < sh.n {
				prev, pprev = int(sh.holes[k].end), int(sh.holes[k].pend)
			}
		}
	}
}

// match returns the shape of the set an event has, its holes found; nil when it has none.
func (m *shapeSet) match(ev *wire.RawEvent) *shape {
	for k := 0; k < m.used; k++ {
		i := (m.last + k) % m.used
		if sh := &m.shapes[i]; sh.name == ev.Name && sh.match(ev.Data) {
			m.last = i
			return sh
		}
	}
	return nil
}

// match reports whether data has the shape, noting where its holes are.
func (sh *shape) match(d []byte) bool {
	pos, prev := 0, 0
	for i := range sh.n {
		h := &sh.holes[i]
		seg := sh.raw[prev:h.start]
		if len(d)-pos < len(seg) || !bytes.Equal(d[pos:pos+len(seg)], seg) {
			return false
		}
		pos += len(seg)
		end := pos
		switch h.kind {
		case holeNumber:
			for end < len(d) && digit(d[end]) {
				end++
			}
			if end == pos {
				return false
			}
		default:
			if end = closingQuote(d, pos); end < 0 || end == pos && h.kind == holeText {
				return false
			}
		}
		sh.got[i] = wire.Span{Start: pos, End: end}
		pos, prev = end, int(h.end)
	}
	return bytes.Equal(d[pos:], sh.raw[prev:])
}

// apply makes an event of the shape what its remembered one was made: its facts' text span set, and when
// the patch changed the remembered one, the patched bytes around its holes built in the stream's buffer.
func (sh *shape) apply(s *EventScanner, ev wire.RawEvent, f *wire.Facts) wire.RawEvent {
	if !sh.changes {
		if sh.text >= 0 {
			t := sh.got[sh.text]
			f.Text[0].Start, f.Text[0].End = t.Start, t.End
		}
		return ev
	}
	off, inFrame := s.dataOffset(ev)
	out := s.buf.room(len(ev.Frame) + len(ev.Data) + len(sh.pat))
	if inFrame {
		out = append(out, ev.Frame[:off]...)
	}
	start := len(out)
	d := ev.Data
	from := 0 // d[from:] is not in out yet
	for k := 0; k <= sh.n; k++ {
		if sh.changed&(1<<k) != 0 {
			// the segment as patched, in place of the event's
			segStart, segEnd := 0, len(d)
			if k > 0 {
				segStart = sh.got[k-1].End
			}
			if k < sh.n {
				segEnd = sh.got[k].Start
			}
			pprev, pend := 0, len(sh.pat)
			if k > 0 {
				pprev = int(sh.holes[k-1].pend)
			}
			if k < sh.n {
				pend = int(sh.holes[k].pstart)
			}
			out = append(out, d[from:segStart]...)
			out = append(out, sh.pat[pprev:pend]...)
			from = segEnd
		}
		if k == sh.text {
			g := sh.got[k]
			at := len(out) - start + g.Start - from
			f.Text[0].Start, f.Text[0].End = at, at+g.End-g.Start
		}
	}
	out = append(out, d[from:]...)
	n := len(out)
	if inFrame {
		out = s.rf.Reframe(out, ev)
		l := len(out)
		ev.Frame, ev.Data = out[:l:l], out[start:n:l]
	} else {
		ev.Frame, ev.Data = nil, out[start:n:n]
	}
	s.buf.keep(out)
	return ev
}
