package gc

import (
	"bytes"
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsonobjects"
	"github.com/Bowl42/modelwire/internal/sse"
)

// streamGenerateContent answers in one of two framings, as the request's alt parameter chooses
// (https://aistudio.google.com/api-reference/generate-content/stream-generate-content.md, checked
// 2026-11-20):
// with alt=sse, server-sent events whose data is one GenerateContentResponse each; without it, one JSON
// array of GenerateContentResponse objects, written as they come. The reader takes either, by the first
// byte of the stream.

// Frames reads the chunks of a stream in either framing, each of at most b.MaxEvent bytes (an event, or
// an element of the array; past it, an error wrapping wire.ErrEventTooLarge), in buffers b gives.
type Frames struct {
	sse     *sse.Reader
	arr     *jsonobjects.Reader
	b       wire.Buffers
	own     bool // the caller keeps a chunk's data
	partial bool
	began   bool
}

// NewFrames reads chunks whose data the caller keeps; NewRawFrames reads them without copying, each
// valid until the next call.
func NewFrames(r io.Reader, b wire.Buffers) *Frames {
	return &Frames{sse: sse.NewReader(r, b), b: b, own: true}
}
func NewRawFrames(r io.Reader, b wire.Buffers) *Frames {
	s := sse.NewFrameReader(r, b)
	s.EnableLarge(b.Large) // server-sent events only: an array's elements are read whole
	b.Large = nil
	return &Frames{sse: s, b: b}
}

// Next returns the next chunk as an event, or io.EOF at the end.
func (f *Frames) Next() (sse.Event, error) {
	if !f.began {
		f.began = true
		c, err := f.sse.FirstByte()
		if err != nil && err != io.EOF {
			return sse.Event{}, err
		}
		if err == nil && c == '[' {
			f.arr = jsonobjects.NewArrayReader(f.sse.Rest(), f.b)
			f.sse = nil
		}
	}
	if f.sse != nil {
		ev, err := f.sse.Next()
		f.partial = f.sse.Partial()
		return ev, err
	}
	// the closing bracket, and an array cut before it, are io.EOF: the caller tells a truncation
	ev, err := f.arr.Next()
	if err != nil {
		return sse.Event{}, err
	}
	if f.own {
		return sse.Event{Data: bytes.Clone(ev.Data)}, nil
	}
	return sse.Event{Data: ev.Data}, nil
}

// Partial reports whether the event returned last was cut by the end of input.
func (f *Frames) Partial() bool { return f.partial }

// RawFrames reads chunks as wire events.
type RawFrames struct{ F *Frames }

func (r RawFrames) Next() (wire.RawEvent, error) {
	ev, err := r.F.Next()
	return ev.Raw(), err
}

// LeaveWaits and Park leave the read that may wait to the caller (wire.Parker), for server-sent events
// (one JSON array is read by its decoder, which waits itself).
func (r RawFrames) LeaveWaits() {
	if r.F.sse != nil {
		r.F.sse.LeaveWaits()
	}
}

func (r RawFrames) Park() {
	if r.F.sse != nil {
		r.F.sse.Park()
	}
}

// Buffered is the number of bytes read from the input and not yet consumed.
func (f *Frames) Buffered() int {
	if f.arr != nil {
		return f.arr.Buffered()
	}
	return f.sse.Buffered()
}

// Ready reports whether Next returns without reading; false before the framing is known.
func (f *Frames) Ready() bool {
	switch {
	case !f.began:
		return false
	case f.arr != nil:
		return f.arr.Ready()
	}
	return f.sse.Ready()
}

// Buffered is the number of bytes read from the input and not yet consumed.
func (r RawFrames) Buffered() int { return r.F.Buffered() }

// Ready reports whether Next returns without reading.
func (r RawFrames) Ready() bool { return r.F.Ready() }

// Large is the skeleton of the chunk Next returned last (wire.LargeReader): server-sent events only.
func (r RawFrames) Large() *wire.Large {
	if r.F.sse == nil {
		return nil
	}
	return r.F.sse.Large()
}

// Reframe completes the frame of an event whose data changed (wire.Reframer).
func (r RawFrames) Reframe(frame []byte, ev wire.RawEvent) []byte { return sse.Reframe(frame, ev) }

// Close gives up the reader's buffer.
func (r RawFrames) Close() { r.F.Close() }

// Close gives up the reader's buffer (the stream has ended or is closed).
func (f *Frames) Close() {
	if f.arr != nil {
		f.arr.Close()
		return
	}
	f.sse.Close()
}

// ChunkWriter writes chunks in one of the two framings.
type ChunkWriter interface {
	Write(name string, data []byte) error
	Comment(text string) error
}

// NewChunkWriter writes server-sent events, or with array the elements of one JSON array (ArrayWriter).
func NewChunkWriter(w io.Writer, array bool) ChunkWriter {
	if array {
		return &ArrayWriter{w: w}
	}
	return sse.NewWriter(w)
}

// ArrayWriter writes chunks as the elements of one JSON array, closed by Close; a heartbeat is a line
// end between elements.
type ArrayWriter struct {
	w io.Writer
	n int
}

func (a *ArrayWriter) out(s string) error {
	_, err := io.WriteString(a.w, s)
	return err
}

// Write writes one element.
func (a *ArrayWriter) Write(_ string, data []byte) error {
	sep := ",\r\n"
	if a.n == 0 {
		sep = "["
	}
	a.n++
	if err := a.out(sep); err != nil {
		return err
	}
	_, err := a.w.Write(data)
	return err
}

// Comment writes a line end between elements.
func (a *ArrayWriter) Comment(string) error { return a.out("\n") }

// Close closes the array.
func (a *ArrayWriter) Close() error {
	if a.n == 0 {
		return a.out("[]")
	}
	return a.out("]")
}

// CloseChunks closes a ChunkWriter's framing: the JSON array's bracket (server-sent events need nothing).
func CloseChunks(w ChunkWriter) error {
	if a, ok := w.(*ArrayWriter); ok {
		return a.Close()
	}
	return nil
}
