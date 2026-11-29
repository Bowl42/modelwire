package wire

import (
	"errors"
	"io"
	mathbits "math/bits"
	"sync"
	"time"
)

// A Lease is a buffer a stream holds while it uses it: lent by the caller's pool (Buffers.Pool) or by the
// library's, and given back when the stream lets go of it. A stream holds its leases only while they hold
// bytes it has not consumed (an event read in part) or that a caller may still read (the current event):
// a stream waiting for its upstream with nothing read in part holds none (ReadParked). The one exception
// is a raw byte stream that flows (package rawbytes): its read goes into a lent buffer while the read
// before filled its room without waiting, so a buffer is held through a wait where such a stream pauses
// right after a full read, for that one read.

// The size classes of the library's buffers: powers of two from 1 KB to 64 KB; a buffer outside them is
// allocated and left to the collector.
const (
	minClassBits = 10
	maxClassBits = 16
)

// classes are the library's buffers by size class, each kept as a pointer to its slice, so that giving
// one back allocates nothing.
var classes [maxClassBits - minClassBits + 1]sync.Pool

// classOf is the class of buffers of at least n bytes; -1 past the largest.
func classOf(n int) int {
	if n <= 1<<minClassBits {
		return 0
	}
	c := mathbits.Len(uint(n-1)) - minClassBits
	if c >= len(classes) {
		return -1
	}
	return c
}

// Lease is a lent buffer. The zero Lease holds nothing.
type Lease struct {
	// B is the buffer, of the length asked for (Lend) and the capacity lent.
	B []byte
	// pool is the caller's pool it came from; slot its library slot. Neither: B is the lease's own
	// (allocated, or one a build grew in its place) and goes to the collector.
	pool BufferPool
	slot *[]byte
}

// Lend lends a buffer of n bytes: the caller's pool's (a pooled buffer shorter than n is not used), else
// one of the library's size classes, else a new one.
func (b Buffers) Lend(n int) Lease {
	if b.Pool != nil {
		if p := b.Pool.Get(n); len(p) >= n {
			return Lease{B: p[:n], pool: b.Pool}
		}
		return Lease{B: make([]byte, n)}
	}
	c := classOf(n)
	if c < 0 {
		return Lease{B: make([]byte, n)}
	}
	slot, _ := classes[c].Get().(*[]byte)
	if slot == nil {
		b := make([]byte, 1<<(c+minClassBits))
		slot = &b
	}
	return Lease{B: (*slot)[:n], slot: slot}
}

// Return gives the buffer back to where it came from, and holds nothing. The buffer is not read or
// written after.
func (l *Lease) Return() {
	switch {
	case l.pool != nil:
		l.pool.Put(l.B)
	case l.slot != nil:
		*l.slot = (*l.slot)[:cap(*l.slot)]
		classes[classOf(cap(*l.slot))].Put(l.slot)
	}
	*l = Lease{}
}

// Held reports whether the lease holds a buffer.
func (l *Lease) Held() bool { return l.B != nil }

// Adopt makes b the lease's buffer in place of the lent one, which goes back where it came from unless b
// is in it (a build that outgrew the lent buffer appended into an array of its own): b goes to the
// collector when the lease is returned.
func (l *Lease) Adopt(b []byte) {
	if sameArray(b, l.B) {
		l.B = b
		return
	}
	l.Return()
	l.B = b
}

// sameArray reports whether two slices start at the same element of one array.
func sameArray(a, b []byte) bool {
	return cap(a) > 0 && cap(b) > 0 && &a[:1][0] == &b[:1][0]
}

// ErrPark is what Next returns, having read nothing, for a reader whose waits are left to its caller
// (Parker.LeaveWaits) where it holds no complete event and nothing read and not consumed: Park then does
// the read, and Next is called again.
var ErrPark = errors.New("wire: nothing buffered: the read is the caller's (Park)")

// Parker is implemented by RawReaders that leave the read that may wait for the upstream to their
// caller, so that it happens in the caller's frame, at the shallowest depth of the goroutine's stack:
// after LeaveWaits, Next returns ErrPark where it would read with nothing buffered, and Park reads
// (holding no buffer while it waits, ReadParked); an error reading is Next's to return after.
type Parker interface {
	LeaveWaits()
	Park()
}

// Waited is how long a read takes that is taken to have waited for the upstream: longer than a read of
// bytes already sent takes, shorter than the gap between the events of a model that writes slowly. A
// stream whose last read waited is idle: it holds nothing lent through its next read.
const Waited = time.Millisecond

// ProbeSize is the room of the small buffer a reader reads into while it holds nothing read in part.
const ProbeSize = 128

// ReadParked reads from r for a reader that holds nothing read and not consumed: its buffer goes back
// first (where it holds one; buf nil: it lends none), and the read, which may wait for the network for as long as the upstream
// says nothing, goes into probe (a reader's own few bytes, ProbeSize at most), so that a reader waiting
// holds no buffer. It returns what was read (probe's bytes) and the read's error. A reader returns or
// keeps all of it: it never reads again to see whether more follows (the next read may wait as long as
// this one did, holding what it has).
func ReadParked(r io.Reader, buf *Lease, probe []byte) (int, error) {
	if buf != nil && buf.Held() {
		buf.Return()
	}
	return r.Read(probe)
}
