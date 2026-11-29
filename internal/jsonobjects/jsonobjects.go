// Package jsonobjects reads and writes a body that is JSON objects one after another (Doubao Speech's TTS
// over HTTP chunked transfer: one object per chunk, each on a line of its own): each object is one wire
// event whose Data is the object's bytes as they came. White space between objects (the line ends) is
// passed over; anything else between them is an error. NewArrayReader reads one JSON array of objects
// written as they come (Google's streamGenerateContent without alt=sse) the same way: its brackets and
// commas are passed over, and the closing bracket ends it.
//
// The reader cuts objects out of one buffer it owns, without copying them, under the buffer policy of
// the module's stream readers: the buffer starts at 1 KB and doubles to fit the largest object, up to the
// event bound; it is kept while the stream runs (no shrink in the middle of a stream) and given up at the
// end of input, at a read error, or at Close.
package jsonobjects

import (
	"bytes"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/wire"
)

const (
	initialBuffer = 1 << 10
	maxEmptyReads = 100
)

// Reader reads objects as raw events (a wire.RawReader).
type Reader struct {
	r     io.Reader
	buf   []byte               // lease.B
	lease wire.Lease           // the buffer, lent while it holds bytes not consumed
	probe [wire.ProbeSize]byte // what a read waiting with nothing buffered reads into (wire.ReadParked)
	// buf[off:end] is read and not consumed; the object at off (open) is scanned up to scan, with depth
	// brackets open and inStr/esc the string state at scan
	off, end, scan int
	open           bool
	depth          int
	inStr, esc     bool
	// cut is where the object at off ends when Ready found it complete (0: not found since)
	cut int
	// array: the objects are the elements of one array, whose reading is at state
	array bool
	state arrayState
	max   int
	pool  wire.Buffers
	err   error
	// grows counts the buffer's growths and transient is the largest old + new buffer size during one:
	// for the package's tests of the buffer policy
	grows, transient int
}

// NewReader reads objects of at most b.MaxEvent bytes each (0: wire.DefaultMaxEvent), in buffers b
// gives; a larger one is an error wrapping wire.ErrEventTooLarge.
func NewReader(r io.Reader, b wire.Buffers) *Reader {
	return &Reader{r: r, max: wire.MaxEventOf(b.MaxEvent), pool: b}
}

// NewArrayReader reads the objects of one JSON array as NewReader reads objects one after another; the
// array's closing bracket is the end of input (io.EOF), and an array cut before it ends at io.EOF too.
func NewArrayReader(r io.Reader, b wire.Buffers) *Reader {
	rd := NewReader(r, b)
	rd.array = true
	return rd
}

// arrayState is where an array reader is between its elements.
type arrayState uint8

const (
	arrayOpen  arrayState = iota // before the opening bracket
	arrayFirst                   // after it: an element or the closing bracket
	arrayNext                    // after an element: a comma or the closing bracket
	arrayElem                    // after a comma: an element
	arrayDone                    // after the closing bracket
)

// between passes over what comes before the next object, from off: white space, and in an array its
// brackets and commas; io.EOF past an array's closing bracket.
func (r *Reader) between() error {
	for {
		for r.off < r.end && space(r.buf[r.off]) {
			r.off++
		}
		if r.off == r.end {
			return nil
		}
		c := r.buf[r.off]
		switch {
		case !r.array:
			return nil
		case r.state == arrayOpen && c == '[':
			r.state = arrayFirst
		case (r.state == arrayFirst || r.state == arrayNext) && c == ']':
			r.state, r.off = arrayDone, r.off+1
			return io.EOF
		case r.state == arrayNext && c == ',':
			r.state = arrayElem
		case r.state == arrayFirst || r.state == arrayElem:
			return nil
		default:
			return fmt.Errorf("jsonobjects: a byte %q where the array's next element belongs", c)
		}
		r.off++
	}
}

func space(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// find advances the scan of the object at off through what is buffered: the index just past the object,
// or 0 where it is not complete yet; an error for a byte that does not start an object.
func (r *Reader) find() (int, error) {
	if !r.open {
		if r.state == arrayDone && r.array {
			return 0, io.EOF
		}
		if err := r.between(); err != nil {
			return 0, err
		}
		if r.off == r.end {
			return 0, nil
		}
		if r.buf[r.off] != '{' {
			return 0, fmt.Errorf("jsonobjects: a byte %q where a JSON object belongs", r.buf[r.off])
		}
		r.open, r.scan, r.depth, r.inStr, r.esc = true, r.off, 0, false, false
	}
	b := r.buf[:r.end]
	for i := r.scan; i < len(b); {
		if r.inStr {
			if r.esc {
				r.esc = false
				i++
				continue
			}
			j := bytes.IndexAny(b[i:], "\"\\")
			if j < 0 {
				i = len(b)
				break
			}
			i += j
			if b[i] == '\\' {
				r.esc = true
			} else {
				r.inStr = false
			}
			i++
			continue
		}
		switch b[i] {
		case '"':
			r.inStr = true
		case '{', '[':
			r.depth++
		case '}', ']':
			r.depth--
			if r.depth == 0 {
				r.scan = i + 1
				return i + 1, nil
			}
		}
		i++
		r.scan = i
	}
	r.scan = len(b)
	return 0, nil
}

// fill reads more input after what is buffered, compacting or growing the buffer as needed; false once
// the input has ended or failed (r.err).
func (r *Reader) fill() bool {
	if r.err != nil {
		return false
	}
	if r.off == r.end {
		// nothing read and not consumed: the read, which may wait for the upstream, holds no buffer
		r.off, r.end, r.scan = 0, 0, 0
		return r.fillParked()
	}
	if r.end == len(r.buf) {
		switch {
		case r.off > 0:
			n := copy(r.buf, r.buf[r.off:r.end])
			r.scan -= r.off
			r.off, r.end = 0, n
		default:
			if r.end-r.off >= r.max {
				r.err = fmt.Errorf("jsonobjects: an object is over %d bytes: %w", r.max, wire.ErrEventTooLarge)
				return false
			}
			nb := r.pool.Lend(min(2*len(r.buf), r.max+initialBuffer))
			copy(nb.B, r.buf[:r.end])
			r.transient = max(r.transient, len(r.buf)+len(nb.B))
			r.lease.Return()
			r.lease, r.buf = nb, nb.B
			r.grows++
		}
	}
	for range maxEmptyReads {
		n, err := r.r.Read(r.buf[r.end:])
		r.end += n
		if err != nil {
			r.err = err
			return n > 0
		}
		if n > 0 {
			return true
		}
	}
	r.err = io.ErrNoProgress
	return false
}

// Next returns the next object as an event (Data the object's bytes, valid until the next call; Frame
// nil: a writer writes the object and a line end); io.EOF at the end of input, also where the input ends
// inside an object (the caller tells a truncation by the dialect's terminal object).
func (r *Reader) Next() (wire.RawEvent, error) {
	for {
		n := r.cut
		r.cut = 0
		if n == 0 {
			var err error
			if n, err = r.find(); err != nil {
				r.err = err
				r.release()
				return wire.RawEvent{}, err
			}
		}
		if n > r.off+r.max || n == 0 && r.open && r.end-r.off > r.max {
			// an object over the bound, whole in the buffer or not: never handed out
			r.err = fmt.Errorf("jsonobjects: an object is over %d bytes: %w", r.max, wire.ErrEventTooLarge)
			r.release()
			return wire.RawEvent{}, r.err
		}
		if n > 0 {
			d := r.buf[r.off:n:n]
			r.off, r.open = n, false
			if r.array {
				r.state = arrayNext
			}
			return wire.RawEvent{Data: d}, nil
		}
		if !r.fill() {
			err := r.err
			r.release()
			return wire.RawEvent{}, err
		}
	}
}

// Buffered is the number of bytes read from the input and not yet consumed.
func (r *Reader) Buffered() int { return r.end - r.off }

// Ready reports whether Next returns without reading: a whole object is buffered, or the input has ended
// or failed. It reads nothing.
func (r *Reader) Ready() bool {
	if r.cut > 0 || r.err != nil {
		return true
	}
	n, err := r.find()
	if err != nil {
		r.err = err
		return true
	}
	r.cut = n
	return n > 0
}

// Close gives up the reader's buffer.
func (r *Reader) Close() { r.release() }

// fillParked reads with nothing buffered: into the probe, its buffer given back (wire.ReadParked), then
// into a buffer lent again; false once the input has ended or failed (r.err).
func (r *Reader) fillParked() bool {
	for range maxEmptyReads {
		n, err := wire.ReadParked(r.r, &r.lease, r.probe[:])
		r.buf = nil
		if n > 0 {
			r.lease = r.pool.Lend(initialBuffer)
			r.buf = r.lease.B
			r.end = copy(r.buf, r.probe[:n])
		}
		if err != nil {
			r.err = err
			return n > 0
		}
		if n > 0 {
			return true
		}
	}
	r.err = io.ErrNoProgress
	return false
}

func (r *Reader) release() {
	r.lease.Return()
	r.buf, r.off, r.end, r.scan, r.cut, r.open = nil, 0, 0, 0, 0, false
}

// Writer writes raw events as objects one per line (a wire.Writer).
type Writer struct {
	W   io.Writer
	buf []byte
}

// Write writes the event's Frame as it is, else its Data and a line end.
func (w *Writer) Write(ev wire.RawEvent) error {
	if ev.Frame != nil {
		_, err := w.W.Write(ev.Frame)
		return err
	}
	w.buf = append(append(w.buf[:0], ev.Data...), '\n')
	_, err := w.W.Write(w.buf)
	return err
}
