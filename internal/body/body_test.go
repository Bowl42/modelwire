package body

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"sync"
	"testing"
)

// source is n bytes of a fixed pseudo-random sequence.
func source(n int) []byte {
	r := rand.New(rand.NewPCG(uint64(n), 7))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// readAll reads r with reads of size k.
func readAll(t testing.TB, r io.Reader, k int) []byte {
	t.Helper()
	var out []byte
	buf := make([]byte, k)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			t.Fatalf("Read(%d) returned 0, nil before the end", k)
		}
	}
}

// TestBase64Property: for source lengths 0..1027 and read sizes 1..4097, a Base64 segment reads as
// base64.StdEncoding.EncodeToString, and Len is EncodedLen.
func TestBase64Property(t *testing.T) {
	sizes := []int{}
	for k := 1; k <= 4097; k++ {
		// every size up to 64 and around every multiple of 4 and 3 after it; then a sample
		if k <= 64 || k%97 == 0 || k > 4090 || (k%4 <= 1 && k < 300) || k%3 == 0 && k < 200 {
			sizes = append(sizes, k)
		}
	}
	if testing.Short() {
		sizes = []int{1, 2, 3, 4, 5, 7, 8, 64, 4096, 4097}
	}
	for n := 0; n <= 1027; n++ {
		src := source(n)
		want := base64.StdEncoding.EncodeToString(src)
		wantURL := base64.URLEncoding.EncodeToString(src)
		b := New(Base64(src))
		u := New(Base64URL(src))
		if b.Len() != int64(base64.StdEncoding.EncodedLen(n)) || u.Len() != int64(len(wantURL)) {
			t.Fatalf("len %d: Len %d, EncodedLen %d", n, b.Len(), base64.StdEncoding.EncodedLen(n))
		}
		for _, k := range sizes {
			if got := readAll(t, b.Reader(), k); string(got) != want {
				t.Fatalf("len %d, reads of %d: %q, want %q", n, k, got, want)
			}
		}
		if got := readAll(t, u.Reader(), 5); string(got) != wantURL {
			t.Fatalf("len %d, URL: %q, want %q", n, got, wantURL)
		}
		if got := b.Flat(); string(got) != want {
			t.Fatalf("len %d, AppendTo: %q", n, got)
		}
		var w bytes.Buffer
		if m, err := b.WriteTo(&w); err != nil || m != int64(len(want)) || w.String() != want {
			t.Fatalf("len %d, WriteTo: %d %v", n, m, err)
		}
	}
}

// TestBase64QuantumOffsets: reads that end at every offset inside an output quantum (0–3), for source
// lengths ≡ 0, 1, 2 (mod 3), each followed by reads of every size.
func TestBase64QuantumOffsets(t *testing.T) {
	for _, n := range []int{30, 31, 32, 300, 301, 302} {
		src := source(n)
		want := base64.StdEncoding.EncodeToString(src)
		b := New(Raw([]byte("<")), Base64(src), Raw([]byte(">")))
		want = "<" + want + ">"
		for first := 0; first < 12; first++ { // ends at offsets 0..3 of the first quanta (after "<")
			for next := 1; next <= 9; next++ {
				r := b.Reader()
				head := make([]byte, first)
				if first > 0 {
					if k, err := io.ReadFull(r, head); err != nil || k != first {
						t.Fatal(k, err)
					}
				}
				got := append(head, readAll(t, r, next)...)
				if string(got) != want {
					t.Fatalf("len %d, first read %d, then %d: %q, want %q", n, first, next, got, want)
				}
			}
		}
	}
}

// TestSegmentsBackToBack: a base64 segment between two byte segments, and two base64 segments back to
// back, each padded on its own.
func TestSegmentsBackToBack(t *testing.T) {
	a, c := source(4), source(5)
	b := New(Raw([]byte(`{"a":"`)), Base64(a), Base64(c), Raw([]byte(`","b":"`)), Base64URL(c), Raw([]byte(`"}`)))
	want := `{"a":"` + base64.StdEncoding.EncodeToString(a) + base64.StdEncoding.EncodeToString(c) + `","b":"` +
		base64.URLEncoding.EncodeToString(c) + `"}`
	if b.Len() != int64(len(want)) {
		t.Fatalf("Len %d, want %d", b.Len(), len(want))
	}
	for k := 1; k <= len(want)+1; k++ {
		if got := readAll(t, b.Reader(), k); string(got) != want {
			t.Fatalf("reads of %d: %q, want %q", k, got, want)
		}
	}
	if got, err := b.AppendTo([]byte("x")); err != nil || string(got) != "x"+want {
		t.Fatalf("AppendTo: %q", got)
	}
	// empty segments are dropped, the empty body reads nothing
	e := New(Raw(nil), Base64(nil), Raw([]byte{}))
	if e.Len() != 0 || len(readAll(t, e.Reader(), 4)) != 0 || len(e.Flat()) != 0 {
		t.Fatal("an empty body reads bytes")
	}
	if Bytes(nil).Len() != 0 || New().Len() != 0 {
		t.Fatal("the empty body has a length")
	}
}

// TestOneByteReads3MB: a Read buffer of 1 byte across a whole 3 MB base64 segment.
func TestOneByteReads3MB(t *testing.T) {
	src := source(3 << 20)
	b := New(Base64(src))
	want := base64.StdEncoding.EncodeToString(src)
	r := b.Reader()
	got := make([]byte, 0, len(want))
	var one [1]byte
	for {
		n, err := r.Read(one[:])
		if err == io.EOF {
			break
		}
		if err != nil || n != 1 {
			t.Fatal(n, err)
		}
		got = append(got, one[0])
	}
	if string(got) != want {
		t.Fatal("1-byte reads differ from the encoding")
	}
}

// TestEmptyReads: Read with a zero-length buffer returns 0, nil and advances nothing (at the end too),
// and a consumer that meets 0, nil reads still gets every byte.
func TestEmptyReads(t *testing.T) {
	src := source(100)
	b := New(Raw([]byte("ab")), Base64(src), Raw([]byte("cd")))
	want := b.Flat()
	r := b.Reader()
	var got []byte
	buf := make([]byte, 3)
	for i := 0; ; i++ {
		if n, err := r.Read(buf[:0]); n != 0 || err != nil {
			t.Fatalf("empty read: %d, %v", n, err)
		}
		if i%3 == 0 { // an empty read in between changes nothing
			continue
		}
		n, err := r.Read(buf)
		got = append(got, buf[:n]...)
		if err == io.EOF {
			break
		}
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
	if n, err := r.Read(nil); n != 0 || err != nil {
		t.Fatalf("an empty read at the end: %d, %v", n, err)
	}
	if n, err := r.Read(buf); n != 0 || err != io.EOF {
		t.Fatalf("a read at the end: %d, %v", n, err)
	}
	// io.Copy through a writer that takes nothing but reports no error stops with io.ErrShortWrite
	// rather than spinning
	if _, err := io.Copy(zeroWriter{}, b.Reader()); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("copy into a writer that takes nothing: %v", err)
	}
}

type zeroWriter struct{}

func (zeroWriter) Write(p []byte) (int, error) { return 0, nil }

// shortWriter takes at most max bytes in all, then writes short: with no error, or with err.
type shortWriter struct {
	buf bytes.Buffer
	max int
	err error
}

func (w *shortWriter) Write(p []byte) (int, error) {
	room := w.max - w.buf.Len()
	if len(p) <= room {
		w.buf.Write(p)
		return len(p), nil
	}
	w.buf.Write(p[:room])
	return room, w.err
}

// TestShortWrites: WriteTo into a writer that writes short stops and reports the exact count, with
// io.ErrShortWrite when the writer gave no error and with its error when it did; the reader stands
// after the bytes taken, so a second WriteTo resumes.
func TestShortWrites(t *testing.T) {
	src := source(70_000)
	b := New(Raw([]byte(`{"data":"`)), Base64(src), Raw([]byte(`"}`)))
	want := b.Flat()
	boom := errors.New("boom")
	for _, max := range []int{0, 1, 5, 9, 10, 11, 12, 13, 4096, 32768 + 9, 50_000, len(want) - 2, len(want) - 1} {
		for _, werr := range []error{nil, boom} {
			w := &shortWriter{max: max, err: werr}
			r := b.Reader()
			n, err := r.WriteTo(w)
			wantErr := werr
			if wantErr == nil {
				wantErr = io.ErrShortWrite
			}
			if n != int64(max) || !errors.Is(err, wantErr) || !bytes.Equal(w.buf.Bytes(), want[:max]) {
				t.Fatalf("max %d, error %v: wrote %d, %v", max, werr, n, err)
			}
			if r.Len() != int64(len(want)-max) {
				t.Fatalf("max %d: %d left, want %d", max, r.Len(), len(want)-max)
			}
			var rest bytes.Buffer
			if m, err := r.WriteTo(&rest); err != nil || m != int64(len(want)-max) || !bytes.Equal(rest.Bytes(), want[max:]) {
				t.Fatalf("max %d: resumed %d, %v", max, m, err)
			}
		}
	}
	// Body.WriteTo: the same, from the start
	w := &shortWriter{max: 100}
	if n, err := b.WriteTo(w); n != 100 || err != io.ErrShortWrite {
		t.Fatalf("Body.WriteTo: %d, %v", n, err)
	}
}

// TestReplay: Reader twice gives identical bytes, so does a new reader after a partial read (GetBody's
// use), ContentLength equals the bytes read, and 8 concurrent readers read the same (run with -race).
func TestReplay(t *testing.T) {
	src := source(1 << 20)
	b := New(Raw([]byte(`{"x":"`)), Base64(src), Raw([]byte(`"}`)))
	first := readAll(t, b.Reader(), 1000)
	if second := readAll(t, b.Reader(), 4096); !bytes.Equal(first, second) {
		t.Fatal("two readers differ")
	}
	r, _ := http.NewRequest("POST", "http://example.invalid/", nil)
	b.SetBody(r)
	if _, err := io.ReadFull(r.Body, make([]byte, 12345)); err != nil {
		t.Fatal(err)
	}
	again, err := r.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(again)
	if !bytes.Equal(got, first) || r.ContentLength != int64(len(got)) || b.Len() != int64(len(got)) {
		t.Fatalf("GetBody after a partial read: %d bytes, ContentLength %d", len(got), r.ContentLength)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := readAll(t, b.Reader(), 1+i*977)
			if !bytes.Equal(got, first) {
				errs <- errors.New("a concurrent reader differs")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	// the empty body is http.NoBody
	e, _ := http.NewRequest("POST", "http://example.invalid/", nil)
	Body{}.SetBody(e)
	if e.Body != http.NoBody || e.ContentLength != 0 {
		t.Fatal("the empty body is not http.NoBody")
	}
}

// TestOwnership: a body aliases its buffers: changing a source after the body is made changes what the
// body reads (the documented contract: the buffers must not change while the body is in use).
func TestOwnership(t *testing.T) {
	src := []byte("abc")
	raw := []byte("xyz")
	b := New(Raw(raw), Base64(src))
	before := string(b.Flat())
	src[0], raw[0] = 'A', 'X'
	after := string(b.Flat())
	if before != "xyzYWJj" || after != "XyzQWJj" {
		t.Fatalf("before %q, after %q: the body does not alias its buffers", before, after)
	}
	// New takes the segment slice: the body reads what it was made of even if the caller's variables
	// change, but the slice itself belongs to the body
	segs := []Segment{Raw([]byte("1")), Raw(nil), Raw([]byte("2"))}
	if got := New(segs...).Flat(); string(got) != "12" {
		t.Fatalf("%q", got)
	}
}

// TestReadAllocations: reading a base64 body allocates nothing per read.
func TestReadAllocations(t *testing.T) {
	src := source(1 << 16)
	b := New(Raw([]byte(`"`)), Base64(src), Raw([]byte(`"`)))
	buf := make([]byte, 1001)
	r := b.Reader()
	if n := testing.AllocsPerRun(100, func() {
		*r = Reader{b: b}
		for {
			if _, err := r.Read(buf); err != nil {
				break
			}
		}
	}); n != 0 {
		t.Fatalf("reading: %v allocations; want 0", n)
	}
	if n := testing.AllocsPerRun(100, func() { _, _ = b.WriteTo(io.Discard) }); n != 0 {
		t.Fatalf("WriteTo: %v allocations; want 0 (the scratch buffer is pooled)", n)
	}
}

func BenchmarkBase64Reader(b *testing.B) {
	src := source(25 << 20)
	b.Run("body.Reader", func(b *testing.B) {
		body := New(Base64(src))
		buf := make([]byte, 32<<10)
		b.SetBytes(body.Len())
		b.ReportAllocs()
		for b.Loop() {
			r := body.Reader()
			for {
				if _, err := r.Read(buf); err != nil {
					break
				}
			}
		}
	})
	b.Run("body.WriteTo", func(b *testing.B) {
		body := New(Base64(src))
		b.SetBytes(body.Len())
		b.ReportAllocs()
		for b.Loop() {
			_, _ = body.WriteTo(io.Discard)
		}
	})
	b.Run("EncodeToString+bytes.Reader", func(b *testing.B) {
		buf := make([]byte, 32<<10)
		b.SetBytes(int64(base64.StdEncoding.EncodedLen(len(src))))
		b.ReportAllocs()
		for b.Loop() {
			r := bytes.NewReader([]byte(base64.StdEncoding.EncodeToString(src)))
			for {
				if _, err := r.Read(buf); err != nil {
					break
				}
			}
		}
	})
}

// failAt is a reader of src whose reads fail from offset bad on.
type failAt struct {
	src []byte
	bad int64
}

var errDisk = errors.New("disk read failed")

func (f failAt) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) > f.bad {
		n := max(0, int(f.bad-off))
		copy(p, f.src[off:off+int64(n)])
		return n, errDisk
	}
	return copy(p, f.src[off:]), nil
}

// TestAt: an At segment reads its span of the reader, beside byte and base64 segments, with reads of any
// size, through WriteTo, AppendTo, Flat and concurrent readers alike; a reader that fails or has fewer
// bytes makes the read fail where it does.
func TestAt(t *testing.T) {
	file := source(300 << 10)
	r := bytes.NewReader(file)
	b := New(At(r, 0, 1000), Raw([]byte(`"m"`)), At(r, 1003, 100<<10), Base64(file[:10]), At(r, 1003+100<<10, int64(len(file))-1003-100<<10), At(r, 5, 0))
	want := append(append(append(append([]byte(nil), file[:1000]...), `"m"`...), file[1003:1003+100<<10]...), base64.StdEncoding.EncodeToString(file[:10])...)
	want = append(want, file[1003+100<<10:]...)
	if b.Len() != int64(len(want)) {
		t.Fatalf("Len %d, want %d", b.Len(), len(want))
	}
	for _, k := range []int{1, 3, 4096, 70000, 1 << 20} {
		if got := readAll(t, b.Reader(), k); !bytes.Equal(got, want) {
			t.Fatalf("reads of %d differ", k)
		}
	}
	var w bytes.Buffer
	if n, err := b.Reader().WriteTo(&w); err != nil || n != int64(len(want)) || !bytes.Equal(w.Bytes(), want) {
		t.Fatalf("WriteTo: %d %v", n, err)
	}
	if got, err := b.AppendTo(nil); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("AppendTo: %v", err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := readAll(t, b.Reader(), 1+i*4093); !bytes.Equal(got, want) {
				t.Error("a concurrent reader differs")
			}
		}()
	}
	wg.Wait()

	// a failing reader: the bytes before the failure, then its error, by Read, WriteTo and AppendTo
	bad := New(Raw([]byte("[")), At(failAt{file, 5000}, 0, 10000), Raw([]byte("]")))
	rd := bad.Reader()
	got, err := io.ReadAll(rd)
	if !errors.Is(err, errDisk) || !bytes.Equal(got, append([]byte("["), file[:5000]...)) {
		t.Fatalf("Read: %d bytes, %v", len(got), err)
	}
	w.Reset()
	if n, err := bad.Reader().WriteTo(&w); !errors.Is(err, errDisk) || n != 1 {
		t.Fatalf("WriteTo: %d %v", n, err)
	}
	if _, err := bad.AppendTo(nil); !errors.Is(err, errDisk) {
		t.Fatalf("AppendTo: %v", err)
	}
	// a reader with fewer bytes than the span
	short := New(At(bytes.NewReader(file[:10]), 0, 20))
	if _, err := io.ReadAll(short.Reader()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short: %v", err)
	}
}

// countingAt counts the reads of its bytes.
type countingAt struct {
	src   []byte
	reads int
}

func (c *countingAt) ReadAt(p []byte, off int64) (int, error) {
	c.reads++
	return copy(p, c.src[off:]), nil
}

// TestFlatRefusesAt: Flat never makes a body with an At segment contiguous, readable or not: it panics
// before reading any of it, so a file is never read whole into memory by accident.
func TestFlatRefusesAt(t *testing.T) {
	src := &countingAt{src: source(1 << 20)}
	for _, b := range []Body{New(At(src, 0, 1<<20)), New(Raw([]byte("{")), At(src, 0, 1<<20), Raw([]byte("}")))} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("Flat of a body with an At segment did not panic")
				}
			}()
			b.Flat()
		}()
	}
	if src.reads != 0 {
		t.Errorf("Flat read the At segment %d times", src.reads)
	}
}
