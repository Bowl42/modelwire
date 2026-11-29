package jsonscan

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"sync"
)

// Reading a JSON text that is not in memory (a request body the caller keeps on disk): a Window reads it
// from an io.ReaderAt through one fixed buffer, and the same scans as over a slice (Skip, members,
// elements) run over it at absolute offsets, a buffer's worth at a time, so that a value is skipped
// without ever being held whole. Only what a caller asks for is copied out (Append): a member's key, a
// small value.

// WindowSize is the size of the buffer a Window reads through.
const WindowSize = 64 << 10

// ErrKeyTooLong is the error for an object key longer than a Window's buffer: no API names a member so,
// and a key is copied out whole.
var ErrKeyTooLong = errors.New("jsonscan: an object key over 64 KB")

// Window reads a JSON text of size bytes from src through a buffer of WindowSize bytes. Its methods take
// and return absolute offsets in the text. It is not safe for concurrent use; src is only read.
type Window struct {
	src    io.ReaderAt
	size   int64
	pooled *[WindowSize]byte
	buf    []byte
	base   int64 // the offset of buf[0]
	n      int   // the bytes of buf that hold the text from base
}

var windows = sync.Pool{New: func() any { return new([WindowSize]byte) }}

// NewWindow starts reading the size bytes of src from offset 0. Release gives its buffer back.
func NewWindow(src io.ReaderAt, size int64) *Window {
	b := windows.Get().(*[WindowSize]byte)
	return &Window{src: src, size: size, pooled: b, buf: b[:]}
}

// Release gives the window's buffer back; the window is not used after.
func (w *Window) Release() {
	if w.pooled != nil {
		windows.Put(w.pooled)
		w.pooled, w.buf, w.n = nil, nil, 0
	}
}

// Size is the text's length.
func (w *Window) Size() int64 { return w.size }

// chunk returns the text from p to the end of what the window holds, reading the window from p where p is
// not in it; empty at the end of the text. A src with fewer bytes than size is io.ErrUnexpectedEOF.
func (w *Window) chunk(p int64) ([]byte, error) {
	if p >= w.base && p < w.base+int64(w.n) {
		return w.buf[p-w.base : w.n], nil
	}
	if p >= w.size {
		return nil, nil
	}
	want := min(int64(len(w.buf)), w.size-p)
	k, err := w.src.ReadAt(w.buf[:want], p)
	if int64(k) < want {
		w.n = 0
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	w.base, w.n = p, k
	return w.buf[:k], nil
}

// at is the byte at p; ok false at the end of the text.
func (w *Window) at(p int64) (byte, bool, error) {
	c, err := w.chunk(p)
	if err != nil || len(c) == 0 {
		return 0, false, err
	}
	return c[0], true, nil
}

// Byte is the byte at p; an error at the end of the text.
func (w *Window) Byte(p int64) (byte, error) {
	b, ok, err := w.at(p)
	if err == nil && !ok {
		err = ErrSyntax
	}
	return b, err
}

// Append appends the text [from, to) to dst: from the window where it holds it, else read from src
// straight into dst.
func (w *Window) Append(dst []byte, from, to int64) ([]byte, error) {
	n := int(to - from)
	if from >= w.base && to <= w.base+int64(w.n) {
		return append(dst, w.buf[from-w.base:to-w.base]...), nil
	}
	l := len(dst)
	dst = slices.Grow(dst, n)[:l+n]
	k, err := w.src.ReadAt(dst[l:], from)
	if k < n {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return dst[:l], err
	}
	return dst, nil
}

// SkipSpace returns the offset of the first byte at or after p that is not white space (the size at the
// end of the text).
func (w *Window) SkipSpace(p int64) (int64, error) {
	for {
		c, err := w.chunk(p)
		if err != nil || len(c) == 0 {
			return p, err
		}
		for i, b := range c {
			if !space(b) {
				return p + int64(i), nil
			}
		}
		p += int64(len(c))
	}
}

// Skip returns the offset just past the value that starts at p (after white space).
func (w *Window) Skip(p int64) (int64, error) {
	p, err := w.SkipSpace(p)
	if err != nil {
		return 0, err
	}
	b, ok, err := w.at(p)
	switch {
	case err != nil:
		return 0, err
	case !ok:
		return 0, ErrSyntax
	case b == '"':
		return w.skipString(p)
	case b == '{' || b == '[':
		return w.skipContainer(p)
	}
	start := p
	for {
		c, err := w.chunk(p)
		if err != nil {
			return 0, err
		}
		if len(c) == 0 {
			return p, nil // a scalar that ends the text
		}
		for i, b := range c {
			if b == ',' || b == '}' || b == ']' || space(b) {
				if p+int64(i) == start {
					return 0, ErrSyntax
				}
				return p + int64(i), nil
			}
		}
		p += int64(len(c))
	}
}

// skipContainer returns the offset just past the object or array that starts at p.
func (w *Window) skipContainer(p int64) (int64, error) {
	depth := 0
	for {
		c, err := w.chunk(p)
		if err != nil {
			return 0, err
		}
		if len(c) == 0 {
			return 0, ErrSyntax
		}
		i := 0
		for i < len(c) {
			b := c[i]
			if !structural[b] {
				i++
				continue
			}
			switch b {
			case '"':
				end, err := w.skipString(p + int64(i))
				if err != nil {
					return 0, err
				}
				p, i, c = end, 0, nil // the string moved the window: read on from its end
			case '{', '[':
				depth++
				i++
			case '}', ']':
				depth--
				if depth == 0 {
					return p + int64(i) + 1, nil
				}
				i++
			}
		}
		if c != nil {
			p += int64(len(c))
		}
	}
}

// skipString returns the offset just past the string whose opening quote is at p: the next quote not
// escaped, found with a vectorized byte search a window at a time. Whether the byte before a window is an
// escape that is still open is carried into the next.
func (w *Window) skipString(p int64) (int64, error) {
	q := p + 1
	open := false // the byte before q is a backslash that escapes q
	for {
		c, err := w.chunk(q)
		if err != nil {
			return 0, err
		}
		if len(c) == 0 {
			return 0, ErrSyntax
		}
		from := 0
		for {
			k := bytes.IndexByte(c[from:], '"')
			if k < 0 {
				n := 0
				for j := len(c) - 1; j >= from && c[j] == '\\'; j-- {
					n++
				}
				if n == len(c)-from {
					open = open != (n%2 == 1)
				} else {
					open = n%2 == 1
				}
				break
			}
			at := from + k
			n := 0
			for j := at - 1; j >= from && c[j] == '\\'; j-- {
				n++
			}
			escaped := n%2 == 1
			if n == at-from {
				escaped = open != (n%2 == 1)
			}
			if !escaped {
				return q + int64(at) + 1, nil
			}
			open, from = false, at+1
		}
		q += int64(len(c))
	}
}

// MemberAt is one member of an object read through a Window: its key as written (with escapes; owned by
// the iterator, valid until its next call) and its spans as absolute offsets.
type MemberAt struct {
	Key        []byte
	Start, End int64 // the value
	From, To   int64 // the whole member, from its key to its value's end
}

// Is reports whether the member's key is name.
func (m MemberAt) Is(name string) bool { return Member{Key: m.Key}.Is(name) }

// Plain reports whether the member's key has no escapes.
func (m MemberAt) Plain() bool { return Member{Key: m.Key}.Plain() }

// Name is the member's key unescaped.
func (m MemberAt) Name() string { return Member{Key: m.Key}.Name() }

// MembersAt iterates over the members of an object read through a Window, as Members does over a slice.
type MembersAt struct {
	w    *Window
	i    int64
	end  int64 // just past the closing brace, once done without an error
	key  []byte
	err  error
	done bool
}

// Members starts iterating over the object that starts at p (after white space).
func (w *Window) Members(p int64) MembersAt {
	it := MembersAt{w: w}
	i, ok := it.expect(p, '{')
	if !ok {
		return it
	}
	if i, it.err = w.SkipSpace(i); it.err != nil {
		it.done = true
		return it
	}
	if b, ok, err := w.at(i); err == nil && ok && b == '}' {
		it.done, it.end = true, i+1
		return it
	}
	it.i = i
	return it
}

// expect checks that the byte at p (after white space) is c and returns the offset after it.
func (it *MembersAt) expect(p int64, c byte) (int64, bool) {
	p, err := it.w.SkipSpace(p)
	b, ok, err2 := it.w.at(p)
	switch {
	case err != nil:
		it.err = err
	case err2 != nil:
		it.err = err2
	case !ok || b != c:
		it.err = ErrSyntax
	default:
		return p + 1, true
	}
	it.done = true
	return 0, false
}

// Next returns the next member.
func (it *MembersAt) Next() (MemberAt, bool) {
	if it.done {
		return MemberAt{}, false
	}
	w := it.w
	fail := func(err error) (MemberAt, bool) {
		if err == nil {
			err = ErrSyntax
		}
		it.err, it.done = err, true
		return MemberAt{}, false
	}
	if b, ok, err := w.at(it.i); err != nil || !ok || b != '"' {
		return fail(err)
	}
	kend, err := w.skipString(it.i)
	if err != nil {
		return fail(err)
	}
	if kend-it.i-2 > WindowSize {
		return fail(ErrKeyTooLong)
	}
	if it.key, err = w.Append(it.key[:0], it.i+1, kend-1); err != nil {
		return fail(err)
	}
	m := MemberAt{Key: it.key, From: it.i}
	i, ok := it.expect(kend, ':')
	if !ok {
		return MemberAt{}, false
	}
	if m.Start, err = w.SkipSpace(i); err != nil {
		return fail(err)
	}
	if m.End, err = w.Skip(m.Start); err != nil {
		return fail(err)
	}
	m.To = m.End
	if i, err = w.SkipSpace(m.End); err != nil {
		return fail(err)
	}
	b, ok, err := w.at(i)
	switch {
	case err != nil || !ok:
		return fail(err)
	case b == '}':
		it.done, it.end = true, i+1
	case b == ',':
		if it.i, err = w.SkipSpace(i + 1); err != nil {
			return fail(err)
		}
	default:
		return fail(nil)
	}
	return m, true
}

// Err is the error iterating stopped at, if any.
func (it *MembersAt) Err() error { return it.err }

// End is the offset just past the object's closing brace, once Next has returned every member without an
// error; 0 before.
func (it *MembersAt) End() int64 { return it.end }

// ElementsAt iterates over the elements of an array read through a Window.
type ElementsAt struct {
	w    *Window
	i    int64
	err  error
	done bool
}

// Elements starts iterating over the array that starts at p (after white space).
func (w *Window) Elements(p int64) ElementsAt {
	it := ElementsAt{w: w}
	p, err := w.SkipSpace(p)
	b, ok, err2 := w.at(p)
	switch {
	case err != nil || err2 != nil:
		it.err, it.done = errors.Join(err, err2), true
		return it
	case !ok || b != '[':
		it.err, it.done = ErrSyntax, true
		return it
	}
	if p, it.err = w.SkipSpace(p + 1); it.err != nil {
		it.done = true
		return it
	}
	if b, ok, err := w.at(p); err == nil && ok && b == ']' {
		it.done = true
		return it
	}
	it.i = p
	return it
}

// Next returns the next element's span.
func (it *ElementsAt) Next() (start, end int64, ok bool) {
	if it.done {
		return 0, 0, false
	}
	w := it.w
	fail := func(err error) (int64, int64, bool) {
		if err == nil {
			err = ErrSyntax
		}
		it.err, it.done = err, true
		return 0, 0, false
	}
	start = it.i
	end, err := w.Skip(start)
	if err != nil {
		return fail(err)
	}
	i, err := w.SkipSpace(end)
	if err != nil {
		return fail(err)
	}
	b, ok, err := w.at(i)
	switch {
	case err != nil || !ok:
		return fail(err)
	case b == ']':
		it.done = true
	case b == ',':
		if it.i, err = w.SkipSpace(i + 1); err != nil {
			return fail(err)
		}
	default:
		return fail(nil)
	}
	return start, end, true
}

// Err is the error iterating stopped at, if any.
func (it *ElementsAt) Err() error { return it.err }
