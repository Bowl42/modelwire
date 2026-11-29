package jsonobjects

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

// An object whose bytes came whole is returned at once, the upstream then pausing, whatever its size
// against the probe's: the reader never reads to see whether more follows while it holds the object.
func TestNoWaitAfterAWholeObject(t *testing.T) {
	for _, size := range []int{wire.ProbeSize - 1, wire.ProbeSize, wire.ProbeSize + 1, 2 * wire.ProbeSize} {
		obj := `{"a":"` + strings.Repeat("x", size-len(`{"a":""}`)) + `"}`
		up := &paced{sent: make(chan []byte, 4)}
		r := NewReader(up, wire.Buffers{})
		up.sent <- []byte(obj)
		done := make(chan error, 1)
		go func() {
			ev, err := r.Next()
			if err == nil && len(ev.Data) != size {
				err = io.ErrShortBuffer
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("an object of %d bytes: %v", size, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("an object of %d bytes: Next waits for more while it holds it", size)
		}
		close(up.sent)
	}
}
