package eventstream

import (
	"bytes"
	"io"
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

// A message whose bytes came whole is returned at once, the upstream then pausing, whatever its size
// against the probe's: the decoder never reads to see whether more follows while it holds the message.
func TestNoWaitAfterAWholeMessage(t *testing.T) {
	const overhead = preludeLen + crcLen
	for _, total := range []int{wire.ProbeSize - 1, wire.ProbeSize, wire.ProbeSize + 1, 2 * wire.ProbeSize, 3 * wire.ProbeSize} {
		b, err := Encode(Message{Payload: bytes.Repeat([]byte{'p'}, total-overhead)})
		if err != nil || len(b) != total {
			t.Fatalf("%d bytes: %v", len(b), err)
		}
		for _, park := range []bool{false, true} {
			up := &paced{sent: make(chan []byte, 4)}
			d := NewDecoder(up)
			if park {
				d.LeaveWaits()
			}
			up.sent <- b
			done := make(chan error, 1)
			go func() {
				for {
					m, err := d.Next()
					if err == wire.ErrPark {
						d.Park()
						continue
					}
					if err == nil && len(m.Payload) != total-overhead {
						err = io.ErrShortBuffer
					}
					done <- err
					return
				}
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("a message of %d bytes: %v", total, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("a message of %d bytes (parked %v): Next waits for more while it holds it", total, park)
			}
			close(up.sent)
		}
	}
}
