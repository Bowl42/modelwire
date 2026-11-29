package sse

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"
)

// paced gives what it was sent, then waits for more.
type paced struct{ sent chan []byte }

func (p *paced) Read(b []byte) (int, error) {
	d, ok := <-p.sent
	if !ok {
		return 0, io.EOF
	}
	if len(d) > len(b) {
		go func() { p.sent <- d[len(b):] }()
	}
	return copy(b, d), nil
}

// An event whose bytes came whole is returned at once, the upstream then pausing, whatever its size
// against the probe's (one byte under, at, over, a multiple): the reader never reads to see whether more
// follows while it holds a complete event.
func TestNoWaitAfterAWholeEvent(t *testing.T) {
	for _, size := range []int{wire.ProbeSize - 1, wire.ProbeSize, wire.ProbeSize + 1, 2 * wire.ProbeSize, 3 * wire.ProbeSize} {
		head := "event: delta\ndata: "
		frame := head + strings.Repeat("x", size-len(head)-2) + "\n\n"
		up := &paced{sent: make(chan []byte, 4)}
		for _, park := range []bool{false, true} {
			r := NewFrameReader(up, wire.Buffers{})
			if park {
				r.LeaveWaits()
			}
			up.sent <- []byte(frame)
			done := make(chan error, 1)
			go func() {
				for {
					ev, err := r.Next()
					if err == wire.ErrPark {
						r.Park()
						continue
					}
					if err == nil && len(ev.Frame) != size {
						err = io.ErrShortBuffer
					}
					done <- err
					return
				}
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("an event of %d bytes: %v", size, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("an event of %d bytes (parked %v): Next waits for more while it holds the event", size, park)
			}
		}
		close(up.sent)
	}
}

// An event bound under the probe's size loses nothing: a read of the probe's bytes is kept whole in the
// buffer lent for it, events within the bound come out byte for byte, and one over it is an error, not
// a cut event.
func TestSmallBoundAgainstTheProbe(t *testing.T) {
	var in strings.Builder
	for i := range 40 {
		in.WriteString("data: " + strings.Repeat("y", i%20) + "\n\n")
	}
	for _, max := range []int{40, 64, 127} {
		r := NewFrameReader(strings.NewReader(in.String()), wire.Buffers{MaxEvent: max})
		var out strings.Builder
		for {
			ev, err := r.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			out.Write(ev.Frame)
		}
		if out.String() != in.String() {
			t.Errorf("bound %d: the events differ from the stream", max)
		}
		big := "data: " + strings.Repeat("z", 200) + "\n\n"
		r = NewFrameReader(strings.NewReader(big), wire.Buffers{MaxEvent: max})
		if _, err := r.Next(); err == nil || !strings.Contains(err.Error(), "over") {
			t.Errorf("bound %d: an event over it: %v", max, err)
		}
	}
}
