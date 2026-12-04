package sse

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/internal/wire"
)

// memStore is a SpillStore in memory, for tests: it counts what it holds.
type memStore struct {
	pieces [][]byte
	open   int
	fail   bool
}

type memPiece struct {
	s *memStore
	i int
}

func (p memPiece) Write(b []byte) (int, error) {
	if p.s.fail {
		return 0, errors.New("store full")
	}
	p.s.pieces[p.i] = append(p.s.pieces[p.i], b...)
	return len(b), nil
}
func (p memPiece) Close() error { return nil }

func (s *memStore) Spill() (io.WriteCloser, uint64, error) {
	s.pieces = append(s.pieces, nil)
	return memPiece{s, len(s.pieces) - 1}, uint64(len(s.pieces) - 1), nil
}

func (s *memStore) Open(ref uint64) (io.ReadCloser, error) {
	s.open++
	return io.NopCloser(bytes.NewReader(s.pieces[ref])), nil
}

// readAll reads every event of in: whole, or with large events as skeletons, expanded (frame and data).
func readAll(t *testing.T, in string, large *wire.LargeEvents, one bool) (evs []Event, frames, datas []string, err error) {
	t.Helper()
	var r io.Reader = strings.NewReader(in)
	if one {
		r = iotest.OneByteReader(r)
	}
	re := NewRawEvents(r, wire.Buffers{Large: large}, nil)
	for {
		ev, e := re.Next()
		if e != nil {
			if e != io.EOF {
				err = e
			}
			return
		}
		f, d := ev.Frame, ev.Data
		if l := re.Large(); l != nil {
			var fb, db bytes.Buffer
			if _, e := l.Expand(&fb, f, nil); e != nil {
				t.Fatal(e)
			}
			if _, e := l.Expand(&db, d, nil); e != nil {
				t.Fatal(e)
			}
			f, d = fb.Bytes(), db.Bytes()
		}
		evs = append(evs, Event{Name: ev.Name, ID: bytes.Clone(ev.ID), Comment: ev.Comment})
		frames, datas = append(frames, string(f)), append(datas, string(d))
	}
}

var largeStreams = []string{
	"data: {\"type\":\"x\",\"text\":\"" + strings.Repeat("a", 300) + "\",\"n\":1}\n\n",
	"event: big\nid: 7\ndata: {\"s\":\"" + strings.Repeat("b\\\"c", 100) + "\"}\n\ndata: {\"small\":\"x\"}\n\n",
	"data: {\"a\":\"" + strings.Repeat("x", 200) + "\",\r\ndata: \"b\":\"" + strings.Repeat("y", 200) + "\"}\r\n\r\ndata: after\r\n\r\n",
	"data: {\"a\":\"" + strings.Repeat("x", 200) + "\"}\r\rdata: cr only\r\r",
	": " + strings.Repeat("c", 300) + "\n\ndata: after a comment\n\n",
	": " + strings.Repeat("c", 300) + "\ndata: right after a comment\n\n",
	"data: {\"open\":\"" + strings.Repeat("z", 300) + "\n\ndata: next\n\n", // a string a line end cuts
	"data: {\"esc\":\"" + strings.Repeat("\\\\", 150) + "\",\"q\":\"" + strings.Repeat("q", 100) + "\"}\n\n",
	"data: {\"t\":\"" + strings.Repeat("u", 300) + "\"}\n\n" + "data: {\"t\":\"" + strings.Repeat("v", 300) + "\"}\n\n",
	"data: " + strings.Repeat("[1,2,3]", 60) + "\n\n",        // long, no string
	"data: {\"end\":\"" + strings.Repeat("e", 300) + "\"}\n", // the input ends before the blank line
	"data: {\"multi\":[\"" + strings.Repeat("m", 100) + "\",\"" + strings.Repeat("n", 100) + "\"]}\nretry: 5\nfoo: bar\n\n",
}

// A large event read as a skeleton and expanded is the event read whole: its frame (canonical where the
// frame needs one), data, name and id, in every line end and in reads of any size.
func TestLargeEventsExpand(t *testing.T) {
	for i, in := range largeStreams {
		for _, one := range []bool{false, true} {
			want, wf, wd, werr := readAll(t, in, nil, one)
			store := &memStore{}
			got, gf, gd, err := readAll(t, in, &wire.LargeEvents{Store: store, Event: 64, String: 16}, one)
			if (err != nil) != (werr != nil) || len(got) != len(want) {
				t.Fatalf("stream %d (one byte %v): %d events, %v; want %d, %v", i, one, len(got), err, len(want), werr)
			}
			for j := range got {
				if got[j].Name != want[j].Name || !bytes.Equal(got[j].ID, want[j].ID) || got[j].Comment != want[j].Comment ||
					gf[j] != wf[j] || gd[j] != wd[j] {
					t.Errorf("stream %d (one byte %v) event %d:\n got %q %q\nwant %q %q", i, one, j, gf[j], gd[j], wf[j], wd[j])
				}
			}
			if len(store.pieces) == 0 && strings.Contains(in, `"`) && i != 9 {
				t.Errorf("stream %d: nothing spilled", i)
			}
		}
	}
}

// The skeleton holds the event's bytes but its long strings: what is held is bounded by the threshold,
// not the strings' length; a skeleton over the stream's maximum is refused.
func TestLargeEventsBounded(t *testing.T) {
	text := strings.Repeat("a", 4<<20)
	in := "data: {\"type\":\"big\",\"text\":\"" + text + "\",\"usage\":{\"n\":1}}\n\n"
	store := &memStore{}
	re := NewRawEvents(strings.NewReader(in), wire.Buffers{MaxEvent: 1 << 20, Large: &wire.LargeEvents{Store: store, Event: 64 << 10, String: 1 << 10}}, nil)
	ev, err := re.Next()
	if err != nil {
		t.Fatal(err)
	}
	l := re.Large()
	if l == nil || len(l.Pieces) != 1 || l.Pieces[0].Len != int64(len(text)) || len(ev.Frame) > 200 {
		t.Fatalf("large %+v, frame %q", l, ev.Frame)
	}
	if !bytes.Contains(ev.Data, []byte(`"usage":{"n":1}`)) || re.r.grows > 7 || cap(re.r.buf) > 256<<10 {
		t.Errorf("data %q, buffer %d after %d growths", ev.Data, cap(re.r.buf), re.r.grows)
	}
	if _, err := re.Next(); err != io.EOF {
		t.Errorf("end: %v", err)
	}

	// a skeleton over the maximum: many short strings
	many := "data: [" + strings.Repeat(`"s",`, 1<<18) + `"s"]` + "\n\n"
	re = NewRawEvents(strings.NewReader(many), wire.Buffers{MaxEvent: 64 << 10, Large: &wire.LargeEvents{Store: &memStore{}, Event: 16 << 10}}, nil)
	if _, err := re.Next(); !errors.Is(err, wire.ErrEventTooLarge) {
		t.Errorf("a skeleton over the maximum: %v", err)
	}

	// a skeleton over the maximum in the bytes it ends with: no string, its second buffer the last
	long := "data: " + strings.Repeat("[1,2]", 122800) + "\n\n"
	re = NewRawEvents(strings.NewReader(long), wire.Buffers{MaxEvent: 300 << 10, Large: &wire.LargeEvents{Store: &memStore{}, Event: 300 << 10}}, nil)
	if _, err := re.Next(); !errors.Is(err, wire.ErrEventTooLarge) {
		t.Errorf("a skeleton over the maximum at its end: %v", err)
	}

	// a store that fails ends the stream with its error
	re = NewRawEvents(strings.NewReader(in), wire.Buffers{Large: &wire.LargeEvents{Store: &memStore{fail: true}, Event: 64 << 10}}, nil)
	if _, err := re.Next(); err == nil || !strings.Contains(err.Error(), "store full") {
		t.Errorf("a failing store: %v", err)
	}
}

// Without the option, and for events under the threshold, nothing changes: the event is read whole.
func TestLargeEventsUnderThreshold(t *testing.T) {
	in := "data: {\"text\":\"" + strings.Repeat("a", 1000) + "\"}\n\n"
	store := &memStore{}
	re := NewRawEvents(strings.NewReader(in), wire.Buffers{Large: &wire.LargeEvents{Store: store, Event: 4096, String: 16}}, nil)
	ev, err := re.Next()
	if err != nil || re.Large() != nil || len(store.pieces) != 0 || !strings.Contains(string(ev.Data), strings.Repeat("a", 1000)) {
		t.Errorf("an event under the threshold: %v, large %v, %d pieces", err, re.Large(), len(store.pieces))
	}
}

func FuzzLargeEventsExpand(f *testing.F) {
	for _, s := range largeStreams {
		f.Add(s, 24, 8)
	}
	f.Fuzz(func(t *testing.T, in string, event, str int) {
		event, str = 16+abs(event)%256, 1+abs(str)%64
		for _, one := range []bool{false, true} {
			// against the event read whole in reads of the same size (a comment's blank line, not yet read
			// when the comment is, is not its frame's)
			want, wf, wd, werr := readAll(t, in, nil, one)
			got, gf, gd, err := readAll(t, in, &wire.LargeEvents{Store: &memStore{}, Event: event, String: str}, one)
			if (err != nil) != (werr != nil) || len(got) != len(want) {
				t.Fatalf("one byte %v: %d events, %v; want %d, %v", one, len(got), err, len(want), werr)
			}
			for j := range got {
				if got[j].Name != want[j].Name || !bytes.Equal(got[j].ID, want[j].ID) || got[j].Comment != want[j].Comment || gf[j] != wf[j] || gd[j] != wd[j] {
					t.Fatalf("one byte %v, event %d:\n got %q %q\nwant %q %q", one, j, gf[j], gd[j], wf[j], wd[j])
				}
			}
		}
	})
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// The threshold stays under the reader's maximum, the buffer does not outgrow it, and the skeleton goes
// back with the buffers at the end.
func TestLargeEventsLimits(t *testing.T) {
	in := "data: {\"img\":\"" + strings.Repeat("A", 1400<<10) + "\"}\n\ndata: {\"small\":1}\n\n"
	re := NewRawEvents(strings.NewReader(in), wire.Buffers{MaxEvent: 512 << 10, Large: &wire.LargeEvents{Store: &memStore{}}}, nil)
	ev, err := re.Next()
	if err != nil || re.Large() == nil || cap(re.r.buf) > 512<<10 {
		t.Fatalf("a default threshold over the maximum: %v, large %v, buffer %d", err, re.Large() != nil, cap(re.r.buf))
	}
	_ = ev
	// a threshold of the maximum itself: the event past it is a skeleton, not too large
	re = NewRawEvents(strings.NewReader(in), wire.Buffers{MaxEvent: 300 << 10, Large: &wire.LargeEvents{Store: &memStore{}, Event: 300 << 10}}, nil)
	if _, err := re.Next(); err != nil || re.Large() == nil || cap(re.r.buf) > 300<<10 {
		t.Fatalf("a threshold of the maximum: %v, large %v, buffer %d", err, re.Large() != nil, cap(re.r.buf))
	}
	if ev, err := re.Next(); err != nil || re.Large() != nil || string(ev.Data) != `{"small":1}` {
		t.Fatalf("after: %v %q", err, ev.Data)
	}
	re = NewRawEvents(strings.NewReader(in), wire.Buffers{Large: &wire.LargeEvents{Store: &memStore{}, Event: 100<<10 + 1}}, nil)
	if _, err := re.Next(); err != nil || cap(re.r.buf) > 100<<10+1 {
		t.Fatalf("%v, buffer %d over the threshold", err, cap(re.r.buf))
	}
	for {
		if _, err := re.Next(); err != nil {
			break
		}
	}
	if g := re.r.lg; g.skel != nil || g.sp.Pending() != 0 || g.sp.Pieces != nil || re.r.Large() != nil {
		t.Errorf("the skeleton is held after the end: %d bytes", cap(g.skel))
	}
}
