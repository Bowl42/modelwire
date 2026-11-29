package dialect

import (
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"
)

// lendingPool lends buffers and records what comes back.
type lendingPool struct {
	out        map[*byte]bool
	gets, puts int
}

func (p *lendingPool) Get(n int) []byte {
	b := make([]byte, n)
	p.out[&b[:1][0]] = true
	p.gets++
	return b
}

func (p *lendingPool) Put(b []byte) {
	if !p.out[&b[:1][0]] {
		panic("put back a buffer not lent")
	}
	delete(p.out, &b[:1][0])
	p.puts++
}

// A scratch buffer is lent once and reused while it has the room; an event built past its room goes
// back at once (its bytes copied out), and give gives back what is out, once.
func TestScratch(t *testing.T) {
	p := &lendingPool{out: map[*byte]bool{}}
	x := scratch{pool: p}
	b := x.room(100)
	if cap(b) < 100 || p.gets != 1 {
		t.Fatalf("cap %d, %d lent", cap(b), p.gets)
	}
	x.keep(append(b, "abc"...))
	if b2 := x.room(50); p.gets != 1 || !sameBuffer(b2, b) {
		t.Fatal("a buffer with the room was not reused")
	}
	grown := append(x.room(10), make([]byte, 500)...) // outgrows it: append made another
	x.keep(grown)
	if p.puts != 1 || len(p.out) != 0 || !sameBuffer(x.b, grown) {
		t.Fatalf("outgrown: %d put, %d out", p.puts, len(p.out))
	}
	x.give() // the grown one is not the pool's: nothing more goes back
	x.give()
	if p.puts != 1 || x.b != nil {
		t.Fatalf("%d put", p.puts)
	}

	// the library's classes: a buffer comes back to the class it came from
	var y scratch
	for _, n := range []int{1, 1024, 1025, 40 << 10} {
		b := y.room(n)
		if c := classOf(n); cap(b) != 1<<(c+minClassBits) {
			t.Errorf("room(%d): cap %d", n, cap(b))
		}
		y.give()
	}
	if b := y.room(1 << 20); cap(b) < 1<<20 || y.lentp != nil {
		t.Error("a buffer past the classes is the pool's")
	}
	y.give()
}

// A memo given back forgets its shapes and keeps only small text shape buffers.
func TestMemoReset(t *testing.T) {
	m := memos.Get().(*memo)
	f := &wire.Scan{}
	f.Texts = 1
	small := wire.RawEvent{Name: "x", Data: []byte(`{"t":"a"}`)}
	m.keep(small, small, []hole{{start: 6, end: 7, kind: holeText}}, f, true)
	if m.text.used != 1 || m.match(&small, false) == nil {
		t.Fatal("not kept")
	}
	m.all[1].buf = make([]byte, 0, maxKeptShape+1)
	m.reset()
	if m.text.used != 0 || m.text.shapes != nil || m.match(&small, false) != nil || m.kept != 0 {
		t.Fatal("a reset memo remembers")
	}
	if cap(m.all[0].buf) == 0 || m.all[1].buf != nil || m.all[0].raw != nil {
		t.Errorf("buffers kept: %d, %d", cap(m.all[0].buf), cap(m.all[1].buf))
	}
	memos.Put(m)
}

// parkedWithShapes is a stream parked on its upstream holding shapes, listed with the reaper.
func parkedWithShapes() *EventScanner {
	s := &EventScanner{}
	s.memo = takeMemo()
	s.ps.Store(psParked)
	s.listed.Store(true)
	reaper.list(s)
	return s
}

// The reaper's manual mode is exact: a timer scheduled before it began looks at nothing, so that a stream
// gives its shapes back at the second of the looks asked for and not before; and ending it schedules the
// timer again for the streams still listed, which then give their shapes back on their own.
func TestReapManual(t *testing.T) {
	s := parkedWithShapes() // the timer is scheduled
	wire.SetReapManual(true)
	time.Sleep(3 * reapTick) // the timer scheduled before fires in manual mode
	wire.Reap()
	if s.ps.Load() != psParked || s.memo == nil {
		t.Fatal("a stream gave its shapes back at the first look asked for: the timer looked in manual mode")
	}
	wire.Reap()
	if s.ps.Load() != psReaped || s.memo != nil {
		t.Fatal("a stream parked at two looks kept its shapes")
	}

	s = parkedWithShapes() // listed in manual mode: no timer
	wire.SetReapManual(false)
	deadline := time.Now().Add(time.Second)
	for s.ps.Load() != psReaped && time.Now().Before(deadline) {
		time.Sleep(reapTick / 2)
	}
	if s.ps.Load() != psReaped {
		t.Error("ending manual mode left a listed stream holding shapes: no timer looks again")
	}
}

// A scanner the reaper lists that runs again at a look is let go, so that one dropped while running (Idle,
// then Scan, never released) is not held by the reaper; parking again lists it anew.
func TestReaperLetsGoOfRunning(t *testing.T) {
	wire.SetReapManual(true)
	defer wire.SetReapManual(false)
	s := parkedWithShapes()
	s.own() // the next Scan
	wire.Reap()
	if s.listed.Load() || listedNow(s) {
		t.Fatal("the reaper still holds a scanner that runs again")
	}
	s.lend()
	if !s.listed.Load() || !listedNow(s) {
		t.Fatal("a scanner let go of did not list itself anew when it parked")
	}
	wire.Reap()
	wire.Reap()
	if s.ps.Load() != psReaped || s.memo != nil {
		t.Fatal("a scanner listed anew kept its shapes through two looks")
	}
}

func listedNow(s *EventScanner) bool {
	reaper.mu.Lock()
	defer reaper.mu.Unlock()
	for _, x := range reaper.streams {
		if x.s == s {
			return true
		}
	}
	return false
}
