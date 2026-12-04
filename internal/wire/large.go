package wire

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// SpillStore keeps the long strings of large events (dialect.WithLargeEvents) out of memory: Spill opens
// a piece, its bytes written to w until w is closed, and names it by ref; Open reads a piece back, as
// written. Both may be called from the stream's goroutine only; a piece is read back (Open) once or more
// while the event it is of is written, and never after the stream is closed.
type SpillStore interface {
	Spill() (w io.WriteCloser, ref uint64, err error)
	Open(ref uint64) (io.ReadCloser, error)
}

// ErrStore is wrapped by the error of a SpillStore (opening a piece, writing, closing or reading it back),
// the error itself wrapped too: the caller's store failed, not the answer being read.
var ErrStore = errors.New("the spill store failed")

// LargeEvents has a stream reader read an event over Event bytes as a skeleton: the event's bytes as
// they came, each string value of it over String bytes written to Store in its place (as written,
// escapes and all) and a placeholder left where it was. The skeleton, not the event, is bounded by the
// stream's maximum event size.
type LargeEvents struct {
	Store         SpillStore
	Event, String int
}

// Defaults of LargeEvents: an event over 1 MB is read as a skeleton, a string over 64 KB spilled.
const (
	DefaultLargeEvent  = 1 << 20
	DefaultLargeString = 64 << 10
)

// Large is the skeleton of a large event, as a reader read it: Pieces are its spilled strings in the order
// they came, each named in the skeleton by a placeholder, a JSON string's text of the form
// ~mws-<nonce>-<index>~ (nonce random per stream, so that no upstream's bytes are taken for one).
type Large struct {
	Store  SpillStore
	Nonce  []byte // 16 hex digits
	Pieces []Piece
}

// Piece is a spilled string of a large event: its ref in the store, and its length as written.
type Piece struct {
	Ref uint64
	Len int64
}

// LargeReader is implemented by raw readers that read large events as skeletons: Large is the skeleton
// of the event Next returned last, nil for an event read whole.
type LargeReader interface {
	Large() *Large
}

// ErrBadPlaceholder is wrapped by the error expanding a skeleton that names a piece it does not have.
var ErrBadPlaceholder = errors.New("a placeholder names no piece of the event")

// Placeholder appends the placeholder of piece i to dst.
func (l *Large) Placeholder(dst []byte, i int) []byte {
	dst = append(append(append(dst, "~mws-"...), l.Nonce...), '-')
	return append(strconv.AppendInt(dst, int64(i), 10), '~')
}

// Expand writes b (a skeleton's bytes, patched or not) to w with each placeholder of the event replaced
// by its piece, read back from the store through buf.
func (l *Large) Expand(w io.Writer, b, buf []byte) (int64, error) {
	prefix := make([]byte, 0, 5+len(l.Nonce)+1)
	prefix = append(append(append(prefix, "~mws-"...), l.Nonce...), '-')
	var n int64
	for {
		i := bytes.Index(b, prefix)
		if i < 0 {
			m, err := w.Write(b)
			return n + int64(m), err
		}
		j := i + len(prefix)
		k := j
		for k < len(b) && b[k] >= '0' && b[k] <= '9' {
			k++
		}
		idx, err := strconv.Atoi(string(b[j:k]))
		if k == j || k >= len(b) || b[k] != '~' || err != nil || idx >= len(l.Pieces) {
			return n, fmt.Errorf("large event: %q: %w", b[i:min(k+1, len(b))], ErrBadPlaceholder)
		}
		m, err := w.Write(b[:i])
		n += int64(m)
		if err != nil {
			return n, err
		}
		r, err := l.Store.Open(l.Pieces[idx].Ref)
		if err != nil {
			return n, fmt.Errorf("large event: reading back a spilled string: %w: %w", ErrStore, err)
		}
		c, err := io.CopyBuffer(w, io.LimitReader(storeReader{r}, l.Pieces[idx].Len), buf)
		n += c
		r.Close()
		if err == nil && c != l.Pieces[idx].Len {
			err = fmt.Errorf("large event: a spilled string reads back %d of its %d bytes: %w: %w", c, l.Pieces[idx].Len, ErrStore, io.ErrUnexpectedEOF)
		}
		if err != nil {
			return n, err
		}
		b = b[k+1:]
	}
}

// storeReader reads a piece back from the store, its errors the store's (ErrStore).
type storeReader struct{ r io.Reader }

func (s storeReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF {
		err = fmt.Errorf("large event: reading back a spilled string: %w: %w", ErrStore, err)
	}
	return n, err
}
