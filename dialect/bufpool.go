package dialect

import (
	"math/bits"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"
)

// What a stream holds besides its read buffer, the buffers it builds patched events in and the shapes
// it remembers, is lent while the stream runs and given back when it lets go of them: the build buffers
// by the caller's pool (WithBufferPool) or the library's, between events too (a stream waiting for the
// network holds none), and the shapes by the library's pool, at the end of the stream or at Close.
// Nothing given back is read again by the stream, and nothing a caller may still read aliases it: an
// event and its facts are valid until the next Next, and the stream gives back only what the event
// before it was built in, or everything once Next has said there is nothing more.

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
	c := bits.Len(uint(n-1)) - minClassBits
	if c >= len(classes) {
		return -1
	}
	return c
}

// scratch is a buffer a stream builds events in, lent by a pool and given back when the stream lets go
// of it.
type scratch struct {
	b    []byte          // the buffer, b[:0]; nil while none is lent
	pool wire.BufferPool // the caller's; nil: the library's
	// lent is what the pool lent, as lent (the caller's pool), or its slot (the library's): b is in it,
	// or b outgrew it (an event built past its room), and it went back then
	lent  []byte
	lentp *[]byte
}

// room returns an empty buffer of at least n bytes' room: the one held where it has the room, else one
// lent (the one held given back first).
func (x *scratch) room(n int) []byte {
	if cap(x.b) >= n {
		return x.b[:0]
	}
	x.give()
	switch c := classOf(n); {
	case x.pool != nil:
		x.lent = x.pool.Get(n)
		if len(x.lent) < n {
			x.lent = make([]byte, n)
		}
		x.b = x.lent[:0]
	case c < 0:
		x.b = make([]byte, 0, n)
	default:
		if p, _ := classes[c].Get().(*[]byte); p != nil {
			x.lentp = p
		} else {
			b := make([]byte, 0, 1<<(c+minClassBits))
			x.lentp = &b
		}
		x.b = (*x.lentp)[:0]
	}
	return x.b
}

// keep makes out (built in a buffer room returned, or in one appending grew from it) the buffer held;
// what was lent goes back when out is no longer in it.
func (x *scratch) keep(out []byte) {
	if !sameBuffer(out, x.b) {
		x.give() // the event outgrew the lent buffer: its bytes are in out
	}
	x.b = out[:0]
}

// give gives back what was lent, and holds nothing.
func (x *scratch) give() {
	switch {
	case x.lent != nil:
		x.pool.Put(x.lent)
	case x.lentp != nil:
		*x.lentp = (*x.lentp)[:0]
		classes[classOf(cap(*x.lentp))].Put(x.lentp)
	}
	x.b, x.lent, x.lentp = nil, nil, nil
}

// sameBuffer reports whether two slices share their backing array's start.
func sameBuffer(a, b []byte) bool {
	return cap(a) > 0 && cap(b) > 0 && cap(a) == cap(b) && &a[:1][0] == &b[:1][0]
}

// memos are the shapes streams remembered, given back at their end (memo.reset); memosHeld counts the
// ones taken and not given back (wire.MemosHeld, for tests).
var (
	memos     = sync.Pool{New: func() any { return new(memo) }}
	memosHeld atomic.Int64
)

// takeMemo takes a memo from the pool.
func takeMemo() *memo {
	memosHeld.Add(1)
	return memos.Get().(*memo)
}

// giveMemo gives a memo back to the pool, emptied, where *m holds one.
func giveMemo(m **memo) {
	if *m == nil {
		return
	}
	(*m).reset()
	memos.Put(*m)
	*m = nil
	memosHeld.Add(-1)
}

// The states of a stream that holds shapes, as the reaper sees them.
const (
	psRunning = iota // reading or scanning: its shapes are its own
	psParked         // in a read with nothing buffered: the reaper may take its shapes
	psReaping        // the reaper is taking them back
	psReaped         // the reaper took them: the stream remembers none
	psClosed         // the stream gave them back at its end
)

// reapTick is how often the reaper looks at the streams it lists: a stream parked through a whole tick
// (seen parked twice, the same read) gives its shapes back, between one and two ticks after it parked.
const reapTick = 20 * time.Millisecond

// reaper takes back the shapes of streams parked on their upstream: a stream that remembered shapes in a
// burst and then waits (it cannot tell a wait from a pause before the read) holds them only until the
// reaper's next look but one. It runs while it lists streams, a timer at a time; a stream is listed
// while it parks holding shapes, and let go once it holds none, runs again or has ended.
var reaper reaping

// reapPause, where set, runs as the reaper takes a stream's shapes back, just before the stream may run
// again (wire.SetReapPause, for tests of what a stream does in that window).
var reapPause func()

type reaping struct {
	mu      sync.Mutex
	streams []reaped
	armed   bool // a timer is scheduled to look
	manual  bool // looks only when asked (reapNow), not on its timer: for tests (wire.SetReapManual)
}

// reaped is a stream the reaper lists, with what it saw of it at its last look.
type reaped struct {
	s     *EventScanner
	parks uint32
	seen  bool // parked at the last look, at the read parks counts
}

// list lists a stream (once: the stream's listed flag).
func (r *reaping) list(s *EventScanner) {
	r.mu.Lock()
	r.streams = append(r.streams, reaped{s: s})
	if !r.armed && !r.manual {
		r.armed = true
		time.AfterFunc(reapTick, r.tick)
	}
	r.mu.Unlock()
}

// tick is the timer's look: none in manual mode, where only reapNow looks (a timer scheduled before the
// mode began fires as nothing, disarmed); else a look, and the timer again while streams are listed.
func (r *reaping) tick() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.manual {
		r.armed = false
		return
	}
	r.look()
	r.armed = len(r.streams) > 0
	if r.armed {
		time.AfterFunc(reapTick, r.tick)
	}
}

// setManual starts (true) or ends manual mode, serialized with the looks: ending it schedules the timer
// again where streams are listed and none is scheduled.
func (r *reaping) setManual(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.manual = on
	if !on && !r.armed && len(r.streams) > 0 {
		r.armed = true
		time.AfterFunc(reapTick, r.tick)
	}
}

// reapNow looks once, now, whatever the mode: in manual mode the looks a test counts.
func (r *reaping) reapNow() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.look()
}

// look takes back the shapes of the streams parked since the last look in the same read, and lets go of
// the streams that have ended or hold no shapes; r.mu is held.
func (r *reaping) look() {
	kept := r.streams[:0]
	for _, x := range r.streams {
		s := x.s
		switch st := s.ps.Load(); {
		case st == psClosed: // it ends unlisted: Close's psClosed is the last state it takes
			s.listed.Store(false)
			continue
		case st != psParked:
			// running (or reaped and not yet resumed): let go of it, so that a scanner dropped while
			// running (Idle, then Scan, never Released) is not held here; it lists itself anew when it next
			// parks (lend). Where it parked between the load and the unlisting, it keeps its place: lend
			// either saw it listed (and the recheck finds it parked) or lists it anew (and the CAS fails).
			s.listed.Store(false)
			if s.ps.Load() == psParked && s.listed.CompareAndSwap(false, true) {
				x.seen = false
				break
			}
			continue
		case !x.seen || x.parks != s.parks.Load():
			x.seen, x.parks = true, s.parks.Load()
		case s.ps.CompareAndSwap(psParked, psReaping):
			giveMemo(&s.memo)
			s.burst = 0
			// let go of the stream before it may run again: once reaped, it may resume, remember shapes
			// and park again, and must then list itself anew (lend), which it does only where unlisted
			s.listed.Store(false)
			if reapPause != nil {
				reapPause()
			}
			s.ps.Store(psReaped)
			continue
		}
		kept = append(kept, x)
	}
	clear(r.streams[len(kept):])
	r.streams = kept
}
