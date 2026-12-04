// Package sse reads and writes server-sent events, as the HTML Living Standard defines the
// text/event-stream format (https://html.spec.whatwg.org/multipage/server-sent-events.html): a UTF-8 byte
// order mark at the start is skipped; lines end with CRLF, LF or a lone CR; data lines join with newlines;
// the last event line wins; fields the format does not define are ignored. Comment lines are returned as
// events of their own (Comment) where they come outside an event, since APIs send them as heartbeats.
//
// The reader cuts events out of one buffer it owns, without copying them: an event's Frame is the bytes it
// came in (its lines and the blank line that ends it), Name, ID and Data are read from them, and Data is a
// subslice of Frame. A frame a lax client could read otherwise than the standard does (more than one data,
// event or id line, a field the standard does not define, a lone CR line end) is rewritten into a canonical
// frame of one line per field, so that every byte a client parses is a byte the reader has read too.
package sse

import (
	"bytes"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
)

// Event is one server-sent event.
type Event struct {
	Name string // the event: field; empty when absent
	Data []byte // data: lines joined by newlines; a comment's text
	ID   []byte // the id: field; nil when absent
	// Comment marks a comment line (one starting with a colon) that came outside any event: Data holds its
	// text after the colon and one leading space. Comment lines inside an event are ignored.
	Comment bool
	// Frame is the event's bytes as they are to be written: as they came, or the canonical frame of an
	// event that came in another form.
	Frame []byte
}

// Raw is the event as a wire.RawEvent.
func (e Event) Raw() wire.RawEvent {
	return wire.RawEvent{Name: e.Name, Data: e.Data, ID: e.ID, Comment: e.Comment, Frame: e.Frame}
}

// Buffer sizes: a reader starts with initialBuffer bytes and doubles its buffer as an event needs, up to
// the maximum event size. It keeps the largest buffer it grew (the high-water mark) while the stream runs,
// with no shrink in the middle of a stream (which would regrow it for every large event of a stream that
// alternates large and small ones), and gives it up at the end of input, at a read error, or at Close,
// whichever comes first. With L the largest event, the buffer's capacity is under 2L (at least 1 KB);
// during a growth the old and the new buffer both exist, under 3L; it grows ceil(log2(L/1 KB)) times.
const (
	initialBuffer = 1 << 10
	// DefaultMaxEvent is the largest event a reader accepts when not told otherwise.
	DefaultMaxEvent = wire.DefaultMaxEvent
)

// maxEmptyReads is how many reads in a row may return nothing before the reader gives up.
const maxEmptyReads = 100

// Reader reads events from a stream.
type Reader struct {
	r     io.Reader
	buf   []byte               // lease.B
	lease wire.Lease           // the buffer, lent by pool while it holds bytes not consumed
	probe [wire.ProbeSize]byte // what a read waiting with nothing buffered reads into (wire.ReadParked)
	// buf[off:end] is read and not yet consumed; the search for the end of the event at off resumes at
	// scan, the start of a line not yet looked at
	off, end, scan int
	// lines counts the lines of the event at off seen so far (blank lines before it are consumed)
	lines   int
	max     int
	pool    wire.Buffers // where its buffers come from and go back to
	err     error        // the read error, reported once the events before it are consumed
	started bool         // the byte order mark was looked for
	partial bool
	leave   bool // Next leaves a read with nothing buffered to its caller (wire.Parker)
	// own: an event's Data is copied out for the caller to keep (decoders); otherwise it is valid until
	// the next call
	own bool
	// lastLarge: the event returned last was read as a skeleton
	lastLarge bool
	known     *Names // the event names of the API read, given by its codec
	canon     []byte // the canonical frame of the event returned last, when it needed one
	// cutN is where the event at off ends when Ready found it complete (0: not looked for since)
	cutN int
	// ln are the lines of the event at off that cut has found, relative to off (its first lines, up to
	// maxLines): parse reads them without searching the frame again
	ln [maxLines]line
	// grows counts the buffer's growths and transient is the largest old + new buffer size during one (both
	// exist for the copy): for the package's tests of the buffer policy
	grows, transient int
	// large has events over its threshold read as skeletons (enableLarge; nil: none), by lg, made with the
	// first such event (large.go)
	large *wire.LargeEvents
	lg    *largeRead
}

// line is a line of an event: its bytes are [start, end), the next line starts at next.
type line struct{ start, end, next int32 }

// maxLines is the number of an event's lines a reader keeps where cut found them; an event with more is
// read again by parse.
const maxLines = 8

// NewReader reads events whose Data the caller may keep: each is copied out of the reader's buffer.
// Frame is valid until the next call. An event larger than b.MaxEvent bytes (0: DefaultMaxEvent) is an
// error wrapping wire.ErrEventTooLarge; the reader's buffers come from b.
func NewReader(r io.Reader, b wire.Buffers) *Reader {
	s := NewFrameReader(r, b)
	s.own = true
	return s
}

// NewFrameReader reads events without copying them: an event (Frame, Data, ID) is valid until the next
// call. An event larger than b.MaxEvent bytes (0: DefaultMaxEvent; wire.Unbounded: none) is an error
// wrapping wire.ErrEventTooLarge; the reader's buffers come from b.
func NewFrameReader(r io.Reader, b wire.Buffers) *Reader {
	return &Reader{r: r, max: wire.MaxEventOf(b.MaxEvent), pool: b}
}

// Partial reports whether the event Next returned last was cut by the end of input: its lines did not
// end with the blank line that closes an event.
func (s *Reader) Partial() bool { return s.partial }

// Buffered is the number of bytes read from the input and not yet consumed.
func (s *Reader) Buffered() int { return s.end - s.off }

// Ready reports whether Next returns without reading: a complete event is buffered, or the input has
// ended or failed. It reads nothing.
func (s *Reader) Ready() bool {
	if s.cutN > 0 || s.err != nil {
		return true
	}
	if s.lg != nil && s.lg.active {
		return false // a large event's end is not looked for ahead of Next
	}
	if !s.started {
		if s.end-s.off < len(bom) {
			return false
		}
		s.started = true
		if bytes.HasPrefix(s.buf[s.off:s.end], bom) {
			s.off += len(bom)
			s.scan = s.off
		}
	}
	n, _, ok := s.cut(false)
	if ok {
		s.cutN = n
	}
	return ok
}

var bom = []byte("\xEF\xBB\xBF")

// fill reads more input after what is buffered, compacting or growing the buffer as needed; it returns
// false once the input has ended or failed (s.err).
func (s *Reader) fill() bool {
	if s.err != nil {
		return false
	}
	if s.off == s.end {
		s.off, s.end, s.scan = 0, 0, 0
		if s.lg != nil && s.lg.active && len(s.buf) > 0 {
			return s.read() // inside a large event: its buffer, of the threshold's size, is kept
		}
		// nothing read and not consumed: the read, which may wait for the upstream, holds no buffer
		return s.fillParked()
	}
	if s.end == len(s.buf) {
		switch {
		case s.off > 0:
			n := copy(s.buf, s.buf[s.off:s.end])
			s.scan -= s.off
			s.off, s.end = 0, n
		default:
			if s.end-s.off >= s.max {
				s.err = fmt.Errorf("sse: an event is over %d bytes: %w", s.max, wire.ErrEventTooLarge)
				return false
			}
			size := min(2*len(s.buf), s.max+initialBuffer)
			if s.large != nil {
				if at := s.largeAt(); len(s.buf) < at {
					size = min(size, at) // an event past the threshold is read as a skeleton
				}
			}
			nb := s.pool.Lend(size)
			copy(nb.B, s.buf[:s.end])
			s.transient = max(s.transient, len(s.buf)+len(nb.B))
			s.lease.Return()
			s.lease, s.buf = nb, nb.B
			s.grows++
		}
	}
	return s.read()
}

// read reads into the buffer after what is buffered; false once the input has ended or failed (s.err).
func (s *Reader) read() bool {
	for range maxEmptyReads {
		n, err := s.r.Read(s.buf[s.end:])
		s.end += n
		if err != nil {
			s.err = err
			return n > 0
		}
		if n > 0 {
			return true
		}
	}
	s.err = io.ErrNoProgress
	return false
}

// fillParked reads with nothing buffered: into the probe, its buffer given back (wire.ReadParked), then
// into a buffer lent again; false once the input has ended or failed (s.err).
func (s *Reader) fillParked() bool {
	for range maxEmptyReads {
		n, err := wire.ReadParked(s.r, &s.lease, s.probe[:])
		s.buf = nil
		if n > 0 {
			s.lease = s.pool.Lend(initialBuffer)
			s.buf = s.lease.B
			s.end = copy(s.buf, s.probe[:n])
		}
		if err != nil {
			s.err = err
			return n > 0
		}
		if n > 0 {
			return true
		}
	}
	s.err = io.ErrNoProgress
	return false
}

// lineAt finds the line that starts at b[p]: its end (without the line end) and where the next line
// starts; ok is false when the line is not complete yet (eof: the input has ended, and the rest is the
// last line).
func lineAt(b []byte, p int, eof bool) (end, next int, ok bool) {
	j := bytes.IndexByte(b[p:], '\n')
	seg := b[p:]
	if j >= 0 {
		seg = b[p : p+j]
	}
	if k := bytes.IndexByte(seg, '\r'); k >= 0 {
		switch {
		case p+k+1 < len(b) && b[p+k+1] == '\n':
			return p + k, p + k + 2, true
		case p+k+1 < len(b) || eof:
			return p + k, p + k + 1, true
		}
		return 0, 0, false // a CR at the end of what is read: a CRLF may follow
	}
	if j >= 0 {
		return p + j, p + j + 1, true
	}
	if eof && p < len(b) {
		return len(b), len(b), true
	}
	return 0, 0, false
}

// cut finds the end of the event at s.off in what is buffered: the index just past the blank line that
// ends it (or past a comment line that is an event of its own); complete is false for an event the end of
// input cut short. Blank lines before an event are consumed. ok is false when more input is needed.
func (s *Reader) cut(eof bool) (n int, complete, ok bool) {
	b := s.buf[:s.end]
	for {
		end, next, ok := lineAt(b, s.scan, eof)
		if !ok {
			if eof && s.lines > 0 {
				s.scan = s.end
				return s.end, false, true
			}
			return 0, false, false
		}
		switch {
		case end == s.scan && s.lines == 0: // a blank line before any field: nothing to dispatch
			s.off, s.scan = next, next
			continue
		case end == s.scan: // the blank line that ends the event
			s.scan = next
			return next, true, true
		case s.lines == 0 && b[s.scan] == ':': // a comment outside an event: an event of its own
			s.scan = next
			if next == end && s.err != io.EOF {
				return s.scan, false, true // cut by a failed read, not ended: not one
			}
			if e, n, ok := lineAt(b, next, false); ok && e == next { // with the blank line after it
				s.scan = n
			}
			return s.scan, true, true
		}
		if s.lines < maxLines {
			s.ln[s.lines] = line{int32(s.scan - s.off), int32(end - s.off), int32(next - s.off)}
		}
		s.lines++
		s.scan = next
	}
}

// Next returns the next event with fields, or a comment, or io.EOF at the end.
func (s *Reader) Next() (Event, error) {
	s.partial, s.lastLarge = false, false
	for {
		if s.lg != nil && s.lg.active {
			ev, done, err := s.nextLarge()
			if done || err != nil {
				return ev, err
			}
			if s.leave && s.off == s.end {
				return Event{}, wire.ErrPark
			}
			s.fill()
			continue
		}
		if !s.started && s.end-s.off >= len(bom) {
			s.started = true
			if bytes.HasPrefix(s.buf[s.off:s.end], bom) {
				s.off += len(bom)
				s.scan = s.off
			}
		}
		eof := s.err != nil
		if s.cutN > 0 {
			n, nl := s.cutN, s.lines
			s.cutN = 0
			if err := s.bound(n); err != nil {
				return Event{}, err
			}
			frame := s.buf[s.off:n:n]
			s.off, s.lines = n, 0
			return s.parse(frame, nl)
		}
		if s.started || eof {
			if n, complete, ok := s.cut(eof); ok {
				if err := s.bound(n); err != nil {
					return Event{}, err
				}
				nl := s.lines
				frame := s.buf[s.off:n:n]
				s.off, s.lines = n, 0
				if !complete {
					if s.err != io.EOF {
						s.release()
						return Event{}, s.err // half an event before a failed read is not an event
					}
					s.partial = true
				}
				return s.parse(frame, nl)
			}
			if eof {
				s.release() // nothing but blank lines was left: the stream is over
				return Event{}, s.err
			}
			if s.large != nil && s.end-s.off >= s.largeAt() {
				s.startLarge() // the event is read on as a skeleton, from its start
				s.scan, s.lines, s.cutN = s.off, 0, 0
				continue
			}
		}
		if s.leave && s.off == s.end {
			return Event{}, wire.ErrPark
		}
		s.fill()
	}
}

// bound refuses an event that ends at n and is over the reader's maximum: one the buffer held whole all
// the same (the maximum is checked as the buffer grows, and again on each event).
func (s *Reader) bound(n int) error {
	if n-s.off > s.max {
		s.err = fmt.Errorf("sse: an event is over %d bytes: %w", s.max, wire.ErrEventTooLarge)
		s.release()
		return s.err
	}
	return nil
}

// LeaveWaits has Next leave a read with nothing buffered to its caller, who calls Park (wire.Parker).
func (s *Reader) LeaveWaits() { s.leave = true }

// Park reads with nothing buffered, holding no buffer while it waits (wire.ReadParked); a failed read is
// Next's to report.
func (s *Reader) Park() {
	if s.err == nil && s.off == s.end {
		if s.lg != nil && s.lg.active && len(s.buf) > 0 {
			s.fill() // inside a large event: read into its buffer, kept
			return
		}
		s.off, s.end, s.scan = 0, 0, 0
		s.fillParked()
	}
}

// nextLarge goes on with the large event being read: done once the event is complete (or the input
// ended), with the event; else every byte buffered was taken, and more input is needed.
func (s *Reader) nextLarge() (Event, bool, error) {
	eof := s.err != nil
	n, done, err := s.feed(s.buf[s.off:s.end])
	s.off += n
	s.scan = s.off
	if err != nil {
		s.abortLarge()
		s.err = err
		s.release()
		return Event{}, true, err
	}
	if !done && !eof {
		return Event{}, false, nil
	}
	g := s.lg
	// a comment outside an event is complete with its line, ended or not (as cut reads it)
	complete := done || g.endCR || g.afterComment || g.comment
	if !complete && (s.err != io.EOF || g.lines == 0 && g.lineLen == 0) {
		// half an event before a failed read is not an event; nothing but blank lines left: the end
		s.abortLarge()
		err := s.err
		s.release()
		return Event{}, true, err
	}
	frame, err := s.stopLarge()
	if err != nil {
		s.err = err
		s.release()
		return Event{}, true, err
	}
	s.partial, s.lastLarge = !complete, true
	ev, err := s.parse(frame, maxLines+1)
	return ev, true, err
}

// Large is the skeleton of the event Next returned last, nil where it was read whole.
func (s *Reader) Large() *wire.Large {
	if !s.lastLarge {
		return nil
	}
	return &s.lg.info
}

// parse reads an event's fields from its frame, rewriting the frame into its canonical form where it is
// not one already; nl is the number of its lines cut found (kept in ln up to maxLines).
func (s *Reader) parse(frame []byte, nl int) (Event, error) {
	var ev Event
	if frame[0] == ':' {
		end, _, _ := lineAt(frame, 0, true)
		text := frame[1:end]
		if len(text) > 0 && text[0] == ' ' {
			text = text[1:]
		}
		ev.Comment, ev.Data, ev.Frame = true, text, frame
		if s.own {
			ev.Data = append([]byte{}, text...)
		}
		return ev, nil
	}
	var (
		name, data         []byte
		events, ids, datas int
		odd, hasName       bool
	)
	kept := nl <= maxLines
	for i, p := 0, 0; p < len(frame); i++ {
		var end, next int
		if kept && i < nl {
			l := s.ln[i]
			end, next = int(l.end), int(l.next)
		} else {
			end, next, _ = lineAt(frame, p, true)
		}
		line := frame[p:end]
		if next == end+1 && frame[end] == '\r' {
			odd = true // a lone CR
		}
		p = next
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		field, value := splitField(line)
		switch string(field) {
		case "event":
			name, hasName = value, true
			events++
		case "data":
			if datas == 0 {
				data = value
			}
			datas++
		case "id":
			ev.ID = value
			ids++
		case "retry":
		default:
			odd = true // a field a lax client might read
		}
	}
	if hasName {
		ev.Name = s.name(name)
	}
	if odd || events > 1 || ids > 1 || datas > 1 {
		ev = s.canonical(frame, ev, datas)
	} else {
		ev.Frame = frame
		ev.Data = data
		if data == nil {
			ev.Data = frame[len(frame):]
		}
	}
	if s.own {
		ev.Data = append([]byte{}, ev.Data...)
		if ev.ID != nil {
			ev.ID = append([]byte{}, ev.ID...)
		}
	}
	return ev, nil
}

// splitField splits a line into its field name and its value (without the one space after the colon).
func splitField(line []byte) (field, value []byte) {
	i := bytes.IndexByte(line, ':')
	if i < 0 {
		return line, line[len(line):]
	}
	field, value = line[:i], line[i+1:]
	if len(value) > 0 && value[0] == ' ' {
		value = value[1:]
	}
	return field, value
}

// canonical builds the frame of an event in one line per field: its event and id, then its data, the
// data lines joined by newlines as the standard joins them (and written back as as many data lines).
// The joined data goes first in the reader's buffer, the frame after it.
func (s *Reader) canonical(frame []byte, ev Event, datas int) Event {
	b := s.canon[:0]
	n := 0
	for p := 0; p < len(frame); {
		end, next, _ := lineAt(frame, p, true)
		line := frame[p:end]
		p = next
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		if field, value := splitField(line); string(field) == "data" {
			if n > 0 {
				b = append(b, '\n')
			}
			b = append(b, value...)
			n++
		}
	}
	joined := len(b)
	at := joined
	if ev.Name != "" {
		b = append(append(append(b, "event: "...), ev.Name...), '\n')
	}
	idAt := len(b) + len("id: ")
	if ev.ID != nil {
		b = append(append(append(b, "id: "...), ev.ID...), '\n')
	}
	dataAt := len(b) + len("data: ")
	for from := 0; ; {
		i := bytes.IndexByte(b[from:joined], '\n')
		if i < 0 {
			b = append(append(append(b, "data: "...), b[from:joined]...), '\n')
			break
		}
		b = append(append(append(b, "data: "...), b[from:from+i]...), '\n')
		from += i + 1
	}
	b = append(b, '\n')
	s.canon = b
	if ev.ID != nil {
		ev.ID = b[idAt : idAt+len(ev.ID)]
	}
	ev.Frame = b[at:]
	switch datas {
	case 1:
		ev.Data = b[dataAt : dataAt+joined]
	default:
		ev.Data = b[:joined:joined]
	}
	return ev
}

// Names are the event names an API sends, so that reading them allocates nothing.
type Names struct{ m map[string]string }

// NewNames makes a set of event names, once per codec.
func NewNames(names ...string) *Names {
	n := &Names{m: make(map[string]string, len(names))}
	for _, s := range names {
		n.m[s] = s
	}
	return n
}

// Known has the reader take event names from known (its API's) before allocating for one.
func (s *Reader) Known(known *Names) { s.known = known }

// name returns an event name as a string: one of the API's known names, else from the process's cache of
// names (jsonscan.Intern), allocated once while it stays there.
func (s *Reader) name(b []byte) string {
	if s.known != nil {
		if n, ok := s.known.m[string(b)]; ok {
			return n
		}
	}
	return jsonscan.Intern(b)
}

// FirstByte returns the first byte of the input that is not white space, without consuming it; io.EOF
// when the input holds none.
func (s *Reader) FirstByte() (byte, error) {
	for {
		for s.off < s.end {
			c := s.buf[s.off]
			if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
				return c, nil
			}
			s.off++
			s.scan = s.off
		}
		if !s.fill() && s.off == s.end {
			return 0, s.err
		}
	}
}

// Rest is the input from what the reader has buffered and not consumed on, for reading it otherwise than
// as events; the reader is not to be used after (its buffer goes with the input returned, and is not given
// back to a pool).
func (s *Reader) Rest() io.Reader {
	rest := bytes.NewReader(s.buf[s.off:s.end])
	if s.err != nil {
		if s.err == io.EOF {
			return rest
		}
		return io.MultiReader(rest, errReader{s.err})
	}
	return io.MultiReader(rest, s.r)
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// Close gives up the reader's buffer.
func (s *Reader) Close() { s.release() }

// release gives up the reader's buffers (its read buffer back to its pool), at the end of the stream or at
// Close.
func (s *Reader) release() {
	s.lease.Return()
	s.buf, s.canon, s.off, s.end, s.scan, s.cutN = nil, nil, 0, 0, 0, 0
	if g := s.lg; g != nil { // a large event's skeleton too: the event is no longer valid
		g.skel, g.info.Pieces = nil, nil
		g.sp.Abort() // a piece open when the stream is closed inside a large event
		g.sp.Release()
	}
}

// Writer writes events, through one buffer it reuses. It never flushes: the caller decides when.
type Writer struct {
	w   io.Writer
	buf []byte
}

func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

// Write writes one event; data may hold newlines.
func (s *Writer) Write(name string, data []byte) error {
	return s.event(name, nil, data)
}

func (s *Writer) event(name string, id, data []byte) error {
	s.buf = AppendEvent(s.buf[:0], name, id, data)
	_, err := s.w.Write(s.buf)
	return err
}

// AppendEvent appends an event's frame to b: its event and id lines, a data line per line of data, and
// the blank line that ends it. A line of data ends as a reader ends it: at CRLF, CR or LF (a CR in data
// read from elsewhere, JSON whitespace in a Bedrock chunk's event, would else end a data line early);
// the reader joins the lines with LF.
func AppendEvent(b []byte, name string, id, data []byte) []byte {
	if name != "" {
		b = append(append(append(b, "event: "...), name...), '\n')
	}
	if id != nil {
		b = append(append(append(b, "id: "...), id...), '\n')
	}
	cr := bytes.IndexByte(data, '\r') >= 0
	for {
		i := bytes.IndexByte(data, '\n')
		if cr {
			i = bytes.IndexAny(data, "\r\n")
		}
		if i < 0 {
			b = append(append(append(b, "data: "...), data...), '\n')
			break
		}
		b = append(append(append(b, "data: "...), data[:i]...), '\n')
		if data[i] == '\r' && i+1 < len(data) && data[i+1] == '\n' {
			i++
		}
		data = data[i+1:]
	}
	return append(b, '\n')
}

// Comment writes a comment line (a heartbeat); text may not hold line ends.
func (s *Writer) Comment(text string) error {
	b := append(s.buf[:0], ':')
	if text != "" {
		b = append(append(b, ' '), text...)
	}
	b = append(b, "\n\n"...)
	s.buf = b
	_, err := s.w.Write(b)
	return err
}

// RawWriter writes wire events as server-sent events (a wire.Writer): an event's Frame as it is,
// else the event framed from its name, id and data.
type RawWriter struct{ w Writer }

func NewRawWriter(w io.Writer) *RawWriter { return &RawWriter{w: Writer{w: w}} }

// Write writes a wire event: its frame, or a comment, or an event with its name, id and data. A frame
// the end of its input cut inside its last line (wire.Buffers.EOFTail) is ended with the blank line it
// lacks, so that what follows it is an event of its own.
func (r *RawWriter) Write(ev wire.RawEvent) error {
	switch {
	case ev.Frame != nil:
		_, err := r.w.w.Write(ev.Frame)
		if f := ev.Frame; err == nil && len(f) > 0 && f[len(f)-1] != '\n' && f[len(f)-1] != '\r' {
			_, err = io.WriteString(r.w.w, "\n\n")
		}
		return err
	case ev.Comment:
		return r.w.Comment(string(ev.Data))
	}
	return r.w.event(ev.Name, ev.ID, ev.Data)
}

// RawEvents reads a stream's events as dialect.RawEvents (a wire.RawReader), without copying them: an
// event is valid until the next call.
type RawEvents struct{ r Reader }

// NewRawEvents reads events of at most b.MaxEvent bytes each (0: DefaultMaxEvent) in buffers b gives,
// named as known names them (nil: names are allocated once per stream).
func NewRawEvents(r io.Reader, b wire.Buffers, known *Names) *RawEvents {
	e := &RawEvents{r: *NewFrameReader(r, b)}
	e.r.known = known
	e.r.enableLarge(b.Large)
	return e
}

// Reuse has r, closed, read in as NewRawEvents makes a reader with the same names (its known).
func (r *RawEvents) Reuse(in io.Reader, b wire.Buffers) {
	known := r.r.known
	r.r = Reader{r: in, max: wire.MaxEventOf(b.MaxEvent), pool: b, known: known}
	r.r.enableLarge(b.Large)
}

// Large is the skeleton of the event Next returned last (wire.LargeReader).
func (r *RawEvents) Large() *wire.Large { return r.r.Large() }

// Next returns the next event. An event the end of input cut inside a line is not one: the input
// ends before it (io.EOF), for the caller to tell a truncation, unless Buffers.EOFTail takes the line
// for whole (only at the input's clean end: a failed read gives no partial event); one whose lines are
// whole but that lacks the blank line after them is returned (servers that end a stream without it are
// common).
func (r *RawEvents) Next() (wire.RawEvent, error) {
	ev, err := r.r.Next()
	if err == wire.ErrPark {
		return wire.RawEvent{}, err
	}
	if err == nil && r.r.Partial() && !r.r.pool.EOFTail {
		if f := ev.Frame; len(f) == 0 || f[len(f)-1] != '\n' && f[len(f)-1] != '\r' {
			return wire.RawEvent{}, io.EOF
		}
	}
	return ev.Raw(), err
}

// Buffered is the number of bytes read from the input and not yet consumed.
func (r *RawEvents) Buffered() int { return r.r.Buffered() }

// LeaveWaits and Park leave the read that may wait to the caller (wire.Parker).
func (r *RawEvents) LeaveWaits() { r.r.LeaveWaits() }
func (r *RawEvents) Park()       { r.r.Park() }

// Ready reports whether Next returns without reading.
func (r *RawEvents) Ready() bool { return r.r.Ready() }

// Reframe completes the frame of an event whose data changed (wire.Reframer).
func (r *RawEvents) Reframe(frame []byte, ev wire.RawEvent) []byte { return Reframe(frame, ev) }

// Reframe completes the frame of an event whose data changed: frame holds the event's frame up to its
// data and then the new data, the rest of the frame (the data line's end and the blank line) follows.
func Reframe(frame []byte, ev wire.RawEvent) []byte {
	end := cap(ev.Frame) - cap(ev.Data) + len(ev.Data)
	return append(frame, ev.Frame[end:]...)
}

// Close gives up the reader's buffer.
func (r *RawEvents) Close() { r.r.Close() }
