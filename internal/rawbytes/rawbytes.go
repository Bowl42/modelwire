// Package rawbytes reads and writes a body that is a stream of bytes with no framing of its own (audio as it
// is made, a chunked body): each read is one wire event whose Data is its Frame, the bytes as they came.
//
// One read per event, its bytes returned as soon as it returns: the reader never reads again to see
// whether more follows. What it reads into follows the stream's pace. Idle (the read before returned
// less than it had room for, or waited over wire.Waited), a read goes into the reader's 128-byte probe,
// holding nothing lent while it waits. Flowing (the read before filled its room without waiting), it
// goes into a buffer lent for it, of growing room: 4 KB, then the event bound (32 KB by default), so that
// a burst ramps up in two reads and a fast body comes in events of the bound's size. A read that returns
// short or waits sends the next back to the probe. A buffer is held through a wait only where a flowing
// stream pauses right after a full read, and only for that one read.
package rawbytes

import (
	"io"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"
)

// ChunkSize is the most bytes one event carries when the event bound is not lower.
const ChunkSize = 32 << 10

// rampSize is the room of the first lent read after the probe filled.
const rampSize = 4 << 10

// Reader reads a body as raw events (a wire.RawReader).
type Reader struct {
	r     io.Reader
	size  int // the most bytes an event carries
	room  int // what the next read reads into: ProbeSize (the probe), else a lent buffer of room bytes
	err   error
	pool  wire.Buffers
	lease wire.Lease           // the buffer of the event returned last, where lent; given back before the next read
	probe [wire.ProbeSize]byte // what an idle stream's read reads into
}

// NewReader reads r in events of at most min(ChunkSize, b.MaxEvent) bytes (b.MaxEvent 0: ChunkSize), each
// the bytes one read gives, into the probe or buffers b lends.
func NewReader(r io.Reader, b wire.Buffers) *Reader {
	size := ChunkSize
	if b.MaxEvent > 0 && b.MaxEvent < size {
		size = b.MaxEvent
	}
	return &Reader{r: r, size: size, room: wire.ProbeSize, pool: b}
}

// Next returns the bytes one read gives, at least one and at most the event bound, as an event (Data and
// Frame the same bytes, valid until the next call); io.EOF at the end of input.
func (r *Reader) Next() (wire.RawEvent, error) {
	if r.err != nil {
		r.Close()
		return wire.RawEvent{}, r.err
	}
	var into []byte
	if room := min(r.room, r.size); room <= wire.ProbeSize {
		r.lease.Return()
		into = r.probe[:room]
	} else {
		if cap(r.lease.B) < room {
			r.lease.Return()
			r.lease = r.pool.Lend(room)
		}
		into = r.lease.B[:room]
	}
	var n int
	var err error
	start := time.Now()
	for range 100 {
		if n, err = r.r.Read(into); n > 0 || err != nil {
			break
		}
	}
	waited := time.Since(start) > wire.Waited
	switch {
	case n == len(into) && !waited && len(into) < r.size:
		r.room = min(max(rampSize, len(into)*8), r.size) // flowing: more room for the next
	case n < len(into) || waited:
		r.room = wire.ProbeSize // idle: the next read holds nothing lent
	}
	if n == 0 && err == nil {
		err = io.ErrNoProgress
	}
	if err != nil {
		r.err = err
	}
	if n == 0 {
		r.Close()
		return wire.RawEvent{}, r.err
	}
	b := into[:n:n]
	return wire.RawEvent{Data: b, Frame: b}, nil
}

// Buffered is 0: the reader reads nothing ahead of what it returns.
func (r *Reader) Buffered() int { return 0 }

// Ready reports whether Next returns without reading: only once the input has ended or failed.
func (r *Reader) Ready() bool { return r.err != nil }

// Close gives back the buffer the reader holds, where it holds one.
func (r *Reader) Close() { r.lease.Return() }

// Writer writes raw events as they are (a wire.Writer).
type Writer struct{ W io.Writer }

// Write writes the event's bytes: its Frame, else its Data.
func (w Writer) Write(ev wire.RawEvent) error {
	b := ev.Frame
	if b == nil {
		b = ev.Data
	}
	_, err := w.W.Write(b)
	return err
}
