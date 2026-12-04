package sse

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/internal/wire"
)

func all(t *testing.T, r *Reader) []Event {
	t.Helper()
	var out []Event
	for {
		ev, err := r.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		ev.Frame = bytes.Clone(ev.Frame)
		ev.Data = bytes.Clone(ev.Data)
		ev.ID = bytes.Clone(ev.ID)
		out = append(out, ev)
	}
}

// The HTML standard's parsing rules: a byte order mark at the start, CRLF, LF and lone CR line ends,
// data lines joined, the last event line winning, unknown fields ignored, comments as their own events.
func TestReader(t *testing.T) {
	in := "\xEF\xBB\xBF: OPENROUTER PROCESSING\r\n\r\nevent: a\revent: b\rdata: one\rdata: two\rretry: 5\r\rid: 7\ndata: x\n\n:\n\ndata:no space\r\n\r\n"
	want := []Event{
		{Comment: true, Data: []byte("OPENROUTER PROCESSING")},
		{Name: "b", Data: []byte("one\ntwo")},
		{ID: []byte("7"), Data: []byte("x")},
		{Comment: true, Data: []byte{}},
		{Data: []byte("no space")},
	}
	for _, own := range []bool{true, false} {
		// every split of the input into reads gives the same events
		for _, r := range []io.Reader{strings.NewReader(in), iotest.OneByteReader(strings.NewReader(in))} {
			rd := NewFrameReader(r, wire.Buffers{})
			if own {
				rd = NewReader(r, wire.Buffers{})
			}
			got := all(t, rd)
			if len(got) != len(want) {
				t.Fatalf("%d events, want %d: %+v", len(got), len(want), got)
			}
			for i := range want {
				if got[i].Name != want[i].Name || !bytes.Equal(got[i].ID, want[i].ID) || got[i].Comment != want[i].Comment ||
					!bytes.Equal(got[i].Data, want[i].Data) {
					t.Errorf("event %d: %+v, want %+v", i, got[i], want[i])
				}
			}
		}
	}
}

// Frames are the bytes as they came where a client reads them as the standard does, with Data in them;
// the others are rewritten into one line per field, and a reader of the rewritten frame reads the same.
func TestFrames(t *testing.T) {
	for in, frame := range map[string]string{
		"event: a\ndata: {\"x\":1}\n\n":             "event: a\ndata: {\"x\":1}\n\n",
		"id:3\nevent:result\n:HTTP/200\ndata:x\n\n": "id:3\nevent:result\n:HTTP/200\ndata:x\n\n",
		"data: a\r\n\r\n":                           "data: a\r\n\r\n",
		": ping\n\n":                                ": ping\n\n",
		"data: a\ndata: b\n\n":                      "data: a\ndata: b\n\n",
		"event: a\nevent: b\ndata: x\n\n":           "event: b\ndata: x\n\n",
		"data: x\rid: 1\r\r":                        "id: 1\ndata: x\n\n",
		"data: x\nfoo: y\n\n":                       "data: x\n\n",
		"id: 1\nid: 2\ndata: x\n\n":                 "id: 2\ndata: x\n\n",
	} {
		r := NewFrameReader(strings.NewReader(in), wire.Buffers{})
		ev, err := r.Next()
		if err != nil || string(ev.Frame) != frame {
			t.Errorf("%q: frame %q (%v), want %q", in, ev.Frame, err, frame)
			continue
		}
		if !ev.Comment && strings.Count(in, "data") == 1 {
			if off := cap(ev.Frame) - cap(ev.Data); off < 0 || string(ev.Frame[off:off+len(ev.Data)]) != string(ev.Data) {
				t.Errorf("%q: data %q is not in the frame", in, ev.Data)
			}
		}
		again := all(t, NewReader(strings.NewReader(string(ev.Frame)), wire.Buffers{}))
		if len(again) != 1 || again[0].Name != ev.Name || string(again[0].Data) != string(ev.Data) || string(again[0].ID) != string(ev.ID) {
			t.Errorf("%q: the frame reads as %+v, the event was %+v", in, again, ev)
		}
	}
}

// A line longer than the buffer, an event cut by the end of input, and the buffer kept after a large
// event (the high-water mark) until the end of input gives it up.
func TestLongLineAndPartial(t *testing.T) {
	long := strings.Repeat("x", 200_000)
	r := NewFrameReader(strings.NewReader("data: "+long+"\n\ndata: a\n\ndata: cut"), wire.Buffers{})
	ev, err := r.Next()
	if err != nil || string(ev.Data) != long || r.Partial() {
		t.Fatalf("%d bytes, %v, partial %v", len(ev.Data), err, r.Partial())
	}
	ev, err = r.Next()
	if err != nil || string(ev.Data) != "a" || len(r.buf) < len(long) {
		t.Fatalf("%+v %v; buffer %d", ev, err, len(r.buf))
	}
	ev, err = r.Next()
	if err != nil || string(ev.Data) != "cut" || !r.Partial() {
		t.Fatalf("%+v %v partial %v", ev, err, r.Partial())
	}
	if _, err := r.Next(); err != io.EOF || r.buf != nil {
		t.Fatal(err, len(r.buf))
	}
}

// An event over the maximum is an error; a read error comes after the events read before it, and half
// an event before it is not an event.
func TestLimitsAndErrors(t *testing.T) {
	r := NewFrameReader(strings.NewReader("data: "+strings.Repeat("x", 10_000)+"\n\n"), wire.Buffers{MaxEvent: 5000})
	if _, err := r.Next(); !errors.Is(err, wire.ErrEventTooLarge) {
		t.Fatalf("%v", err)
	}
	boom := errors.New("boom")
	r = NewFrameReader(io.MultiReader(strings.NewReader("data: a\n\ndata: b\n\ndata: hal"), iotest.ErrReader(boom)), wire.Buffers{})
	for _, want := range []string{"a", "b"} {
		if ev, err := r.Next(); err != nil || string(ev.Data) != want {
			t.Fatalf("%q %v, want %s", ev.Data, err, want)
		}
	}
	if _, err := r.Next(); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	// half a comment line before a failed read is no heartbeat; at the input's end it is one
	r = NewFrameReader(io.MultiReader(strings.NewReader("data: a\n\n: pi"), iotest.ErrReader(boom)), wire.Buffers{})
	if ev, err := r.Next(); err != nil || string(ev.Data) != "a" {
		t.Fatalf("%q %v", ev.Data, err)
	}
	if ev, err := r.Next(); !errors.Is(err, boom) {
		t.Fatalf("%q %v", ev.Frame, err)
	}
	r = NewFrameReader(strings.NewReader(": ping"), wire.Buffers{})
	if ev, err := r.Next(); err != nil || string(ev.Frame) != ": ping" {
		t.Fatalf("%q %v", ev.Frame, err)
	}
}

// Buffered counts what is read and not yet returned; a reader keeps one small buffer and allocates
// nothing per event.
func TestBufferedAndAllocations(t *testing.T) {
	var in strings.Builder
	for range 200 {
		in.WriteString("event: delta\ndata: {\"type\":\"delta\",\"text\":\"some text\"}\n\n")
	}
	r := NewFrameReader(strings.NewReader(in.String()), wire.Buffers{})
	if _, err := r.Next(); err != nil || r.Buffered() == 0 {
		t.Fatalf("%v; buffered %d", err, r.Buffered())
	}
	src := strings.NewReader(in.String())
	// a caller's pool that keeps what it is given: the library's own pools are sync.Pools, which the
	// collector may empty at any time, so counting through them would count their refills
	pool := &keepingPool{}
	r = NewFrameReader(src, wire.Buffers{Pool: pool})
	size := 0
	n := testing.AllocsPerRun(1, func() {
		src.Reset(in.String())
		r.err, r.off, r.end, r.scan = nil, 0, 0, 0
		for {
			if _, err := r.Next(); err != nil {
				return
			}
			size = max(size, len(r.buf))
		}
	})
	// no allocation: the buffer is lent by the pool, and goes back at the end of input
	if n > 0 || size != initialBuffer || r.buf != nil || pool.out != 0 {
		t.Errorf("%v allocations for 200 events; buffer %d, kept %d, %d still lent", n, size, len(r.buf), pool.out)
	}
}

// keepingPool lends the buffers it was given back, allocating only when it has none of the size asked.
type keepingPool struct {
	free [][]byte
	out  int
}

func (p *keepingPool) Get(n int) []byte {
	p.out++
	for i, b := range p.free {
		if cap(b) >= n {
			p.free = append(p.free[:i], p.free[i+1:]...)
			return b[:n]
		}
	}
	return make([]byte, n)
}

func (p *keepingPool) Put(b []byte) {
	p.out--
	p.free = append(p.free, b)
}

// Events keep their data after later reads when the reader copies them.
func TestDataIsOwned(t *testing.T) {
	r := NewReader(strings.NewReader("data: a\n\ndata: b\n\n"), wire.Buffers{})
	a, _ := r.Next()
	b, _ := r.Next()
	if !reflect.DeepEqual([]string{string(a.Data), string(b.Data)}, []string{"a", "b"}) {
		t.Fatal(string(a.Data), string(b.Data))
	}
}

// A JSON array after white space is left to another reader, from its first byte.
func TestFirstByteAndRest(t *testing.T) {
	r := NewReader(strings.NewReader("\n  [1,2]"), wire.Buffers{})
	c, err := r.FirstByte()
	rest, _ := io.ReadAll(r.Rest())
	if c != '[' || err != nil || string(rest) != "[1,2]" {
		t.Fatalf("%q %v %q", c, err, rest)
	}
}

// The writer writes a frame as it is, else frames the event; it never flushes.
func TestRawWriter(t *testing.T) {
	var b bytes.Buffer
	w := NewRawWriter(&b)
	_ = w.Write(wire.RawEvent{Frame: []byte("data: kept\n\n"), Data: []byte("ignored")})
	_ = w.Write(wire.RawEvent{Name: "x", ID: []byte("1"), Data: []byte("a\nb")})
	_ = w.Write(wire.RawEvent{Comment: true, Data: []byte("hi")})
	if b.String() != "data: kept\n\nevent: x\nid: 1\ndata: a\ndata: b\n\n: hi\n\n" {
		t.Fatalf("%q", b.String())
	}
}

// Data with line ends of every kind is written a data line per line, as a reader ends lines: read back,
// its lines are whole, joined with LF.
func TestAppendEventLineEnds(t *testing.T) {
	data := "{\"type\":\"x\",\r\"a\":1,\r\n\"b\":2,\n\"c\":3}\r"
	b := AppendEvent(nil, "x", nil, []byte(data))
	if want := "event: x\ndata: {\"type\":\"x\",\ndata: \"a\":1,\ndata: \"b\":2,\ndata: \"c\":3}\ndata: \n\n"; string(b) != want {
		t.Fatalf("%q", b)
	}
	ev, err := NewReader(bytes.NewReader(b), wire.Buffers{}).Next()
	if err != nil || ev.Name != "x" || string(ev.Data) != "{\"type\":\"x\",\n\"a\":1,\n\"b\":2,\n\"c\":3}\n" {
		t.Fatalf("%+v %v", ev, err)
	}
}

// Ready tells a complete event from part of one without reading, and Next then returns what Ready found.
func TestReady(t *testing.T) {
	big := strings.Repeat("x", 384<<10)
	r := NewFrameReader(&chunks{parts: []string{"\xEF\xBB\xBFdata: " + big + "\n\n: ping\n\ndata: b", "\n\n"}}, wire.Buffers{})
	if r.Ready() {
		t.Fatal("ready before reading")
	}
	ev, err := r.Next()
	if err != nil || len(ev.Data) != len(big) {
		t.Fatal(err)
	}
	if !r.Ready() {
		t.Fatal("a comment is buffered whole")
	}
	if ev, err = r.Next(); err != nil || !ev.Comment || string(ev.Data) != "ping" {
		t.Fatalf("%+v %v", ev, err)
	}
	if r.Ready() {
		t.Fatal("ready with half an event")
	}
	if ev, err = r.Next(); err != nil || string(ev.Data) != "b" {
		t.Fatalf("%+v %v", ev, err)
	}
	if _, err = r.Next(); err != io.EOF || !r.Ready() {
		t.Fatalf("%v", err)
	}
}

// chunks reads its parts one per Read.
type chunks struct{ parts []string }

func (c *chunks) Read(p []byte) (int, error) {
	if len(c.parts) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.parts[0])
	if c.parts[0] = c.parts[0][n:]; c.parts[0] == "" {
		c.parts = c.parts[1:]
	}
	return n, nil
}

// The buffer policy: the buffer grows by doubling to fit the largest event, ceil(log2(L/1 KB)) times, keeps
// that high-water buffer through events large and small (no regrowth), and is given up at the end of input
// and at Close.
func TestBufferHighWater(t *testing.T) {
	const large = 100 << 10
	big := "data: " + strings.Repeat("x", large) + "\n\n"
	var in strings.Builder
	for range 20 {
		in.WriteString(big)
		in.WriteString("data: small\n\n")
	}
	r := NewFrameReader(strings.NewReader(in.String()), wire.Buffers{})
	peak := 0
	for {
		_, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		peak = max(peak, cap(r.buf))
	}
	l := len(big)
	want := 0
	for n := initialBuffer; n < l; n *= 2 {
		want++
	}
	if r.grows != want {
		t.Errorf("%d growths for 20 events of %d bytes between small ones; want %d (no regrowth)", r.grows, l, want)
	}
	if peak >= 2*l {
		t.Errorf("a buffer of %d bytes for events of %d; budget under 2L", peak, l)
	}
	// the transient peak: during a growth the old buffer (< L) and the new (< 2L) both exist
	if r.transient >= 3*l {
		t.Errorf("%d bytes held during a growth for events of %d; budget under 3L", r.transient, l)
	}
	if r.buf != nil {
		t.Errorf("the buffer is kept after the end of input")
	}
	r = NewFrameReader(strings.NewReader(in.String()), wire.Buffers{})
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	r.Close()
	if r.buf != nil || r.canon != nil {
		t.Errorf("Close kept the buffer")
	}
}

// A frame cut inside its last line, taken whole (EOFTail), is written with the blank line that ends it.
func TestRawWriterEndsTail(t *testing.T) {
	r := NewRawEvents(strings.NewReader("data: a\n\ndata: [DONE]"), wire.Buffers{EOFTail: true}, nil)
	var out bytes.Buffer
	w := NewRawWriter(&out)
	for {
		ev, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Write(ev); err != nil {
			t.Fatal(err)
		}
	}
	if out.String() != "data: a\n\ndata: [DONE]\n\n" {
		t.Fatalf("%q", out.String())
	}
}
