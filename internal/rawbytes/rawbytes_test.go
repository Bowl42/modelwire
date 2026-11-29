package rawbytes

import (
	"bytes"
	"io"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"
)

// chunky gives its bytes in reads of up to 1000 bytes.
type chunky struct{ rest []byte }

func (c *chunky) Read(p []byte) (int, error) {
	if len(c.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), 1000)], c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

// The events rebuild the body byte for byte, whatever the event bound: below the probe's size, at it and
// above it, with reads that give more than one event holds.
func TestRebuild(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	body := make([]byte, 10_000)
	for i := range body {
		body[i] = byte(r.Uint32())
	}
	for _, max := range []int{1, 7, 64, 127, 128, 129, 4096, 0} {
		rd := NewReader(&chunky{rest: body}, wire.Buffers{MaxEvent: max})
		var out []byte
		for {
			ev, err := rd.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if max > 0 && len(ev.Data) > max {
				t.Fatalf("bound %d: an event of %d bytes", max, len(ev.Data))
			}
			out = append(out, ev.Data...)
		}
		if !bytes.Equal(out, body) {
			t.Errorf("bound %d: %d bytes read of %d", max, len(out), len(body))
		}
	}
}

// paced gives what it was sent, then waits for more.
type paced struct{ sent chan []byte }

func (p *paced) Read(b []byte) (int, error) {
	d, ok := <-p.sent
	if !ok {
		return 0, io.EOF
	}
	if len(d) > len(b) {
		go func() { p.sent <- d[len(b):] }() // the rest, for the next read
	}
	return copy(b, d), nil
}

// Bytes an upstream sent are returned as soon as they come: a send of exactly the probe's size (or a
// multiple), then a pause, gives its events at once, never held back by a read to see whether more
// follows.
func TestNoWaitAfterAFullProbe(t *testing.T) {
	for _, n := range []int{wire.ProbeSize, 2 * wire.ProbeSize, 3 * wire.ProbeSize} {
		up := &paced{sent: make(chan []byte, 4)}
		rd := NewReader(up, wire.Buffers{})
		up.sent <- bytes.Repeat([]byte{7}, n)
		got := 0
		for got < n {
			done := make(chan int, 1)
			go func() {
				ev, err := rd.Next()
				if err != nil {
					done <- -1
					return
				}
				done <- len(ev.Data)
			}()
			select {
			case k := <-done:
				if k <= 0 {
					t.Fatalf("%d bytes sent: Next failed", n)
				}
				got += k
			case <-time.After(2 * time.Second):
				t.Fatalf("%d bytes sent, %d returned: Next waits for more while it holds what came", n, got)
			}
		}
		close(up.sent)
	}
}

// A body that flows comes out in events of the event bound's size once the reads ramp up (the probe's
// 128 bytes, then 4 KB, then 32 KB): a megabyte from a fast reader in about thirty-five events, every
// buffer lent given back at the end.
func TestFlowingBodyRampsUp(t *testing.T) {
	body := bytes.Repeat([]byte{0xff, 0xf3, 0x01}, (1<<20)/3)
	pool := &countingPool{out: map[*byte]bool{}}
	rd := NewReader(bytes.NewReader(body), wire.Buffers{Pool: pool})
	var out []byte
	events := 0
	for {
		ev, err := rd.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		events++
		out = append(out, ev.Data...)
	}
	if !bytes.Equal(out, body) || events > 40 {
		t.Errorf("%d events for %d bytes", events, len(body))
	}
	if pool.held() > 0 || pool.gets == 0 {
		t.Errorf("%d lent, %d not given back", pool.gets, len(pool.out))
	}
}

// After a read that waited, the next reads into the probe: a stream that paces its bytes holds nothing
// lent while it waits, though its reads before filled their room.
func TestIdleAfterAWait(t *testing.T) {
	up := &paced{sent: make(chan []byte, 8)}
	pool := &countingPool{out: map[*byte]bool{}}
	rd := NewReader(up, wire.Buffers{Pool: pool})
	up.sent <- bytes.Repeat([]byte{1}, 1<<16) // flowing: 128, 4 KB, 32 KB reads, all full
	for got := 0; got < 128+4096+32768; {
		ev, err := rd.Next()
		if err != nil {
			t.Fatal(err)
		}
		got += len(ev.Data)
	}
	if n := pool.held(); n != 1 {
		t.Fatalf("%d buffers out while flowing", n)
	}
	// the rest arrives after a wait: that read's room is the 32 KB buffer (it cannot know), the next the probe
	go func() {
		time.Sleep(5 * time.Millisecond)
		up.sent <- []byte{2}
	}()
	for got := 0; got < (1<<16)-128-4096-32768; {
		ev, _ := rd.Next()
		got += len(ev.Data)
	}
	if _, err := rd.Next(); err != nil { // the one byte, after the wait
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_, _ = rd.Next() // waits: nothing more is sent until the check below
		close(done)
	}()
	time.Sleep(10 * time.Millisecond)
	if n := pool.held(); n != 0 {
		t.Errorf("an idle stream holds %d buffers while it waits", n)
	}
	close(up.sent)
	<-done
}

// countingPool lends buffers and records what is out.
type countingPool struct {
	mu   sync.Mutex
	out  map[*byte]bool
	gets int
}

func (p *countingPool) Get(n int) []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := make([]byte, n)
	p.out[&b[0]] = true
	p.gets++
	return b
}

func (p *countingPool) Put(b []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.out[&b[:1][0]] {
		panic("a buffer put back that is not out")
	}
	delete(p.out, &b[:1][0])
}

func (p *countingPool) held() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.out)
}
