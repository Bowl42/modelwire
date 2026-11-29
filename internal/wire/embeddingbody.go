package wire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"
	"unsafe"

	"github.com/Bowl42/modelwire/neutral"
)

// EmbeddingBodies is implemented by embedding codecs that read a whole (not streamed) response body as
// it arrives, one vector record at a time: a response of thousands of vectors (OpenAI's 2048 inputs of
// 3072 dimensions, 32 MB of base64) never sits in memory whole, neither as the body nor as the vectors.
// Read the body of a successful response this way; an error response still decodes with DecodeError.
type EmbeddingBodies interface {
	NewEmbeddingBodyReader(r io.Reader, limits BodyLimits) EmbeddingBodyReader
}

// BodyLimits bound what a reader of a body read as it arrives holds at once.
type BodyLimits struct {
	// Record bounds the bytes one record's vector takes on the wire (its JSON array or base64 string;
	// the few members beside it in its object count toward Rest): a larger one is an error wrapping
	// ErrEventTooLarge. 0: DefaultMaxEvent.
	Record int
	// Rest bounds the bytes of everything else the reader keeps for Response (the model, the usage, the
	// members it does not know, an echo of the inputs): past it, an error wrapping ErrBodyTooLarge. 0: no
	// bound.
	Rest int64
}

// ErrBodyTooLarge is wrapped by the error reading an upstream's answer returns when the body is larger
// than its bound allows (dialect.WithMaxBody).
var ErrBodyTooLarge = errors.New("dialect: body too large")

// EmbeddingBodyReader reads one embedding response body.
type EmbeddingBodyReader interface {
	// Next returns the next vector record, in the body's order (Cohere's by-type form: every input's
	// float record, then every input's int8 record, ...); io.EOF after the last. The record, and its
	// payload, belong to the reader and are valid until the next call: the reader decodes each record
	// into buffers it reuses, so that reading a body allocates per body, not per record (Vector.Clone
	// is an owned copy). A body cut short is an error wrapping ErrTruncated and io.ErrUnexpectedEOF.
	Next() (*neutral.Vector, error)
	// Response is the rest of the response, read once Next returned io.EOF (it reads to the end itself
	// when called before, the records it passes left unread): the model, usage (with Raw), packing,
	// failures and the members the codec does not know, as DecodeResponse gives them, with Vectors nil.
	Response() (*neutral.EmbeddingResponse, error)
}

// LittleEndianFloats views b, little-endian IEEE 754 float32 values as OpenAI's base64 embeddings pack
// them, as []float32 without copying: in place on a little-endian machine; on another, b's bytes are
// swapped in place first. len(b) must be a multiple of 4 and b must come from make (aligned for float32).
func LittleEndianFloats(b []byte) []float32 {
	if len(b) == 0 {
		return b2f(b)
	}
	if !littleEndian {
		for i := 0; i+4 <= len(b); i += 4 {
			b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
		}
	}
	return b2f(b)
}

func b2f(b []byte) []float32 {
	if cap(b) < 4 {
		return []float32{}
	}
	return unsafe.Slice((*float32)(unsafe.Pointer(unsafe.SliceData(b))), cap(b)/4)[:len(b)/4]
}

// Fit returns a record buffer whose capacity append grew well past its length (by more than an eighth)
// as a copy of exactly its length, and any other as it is: a reader calls it after each record, so that
// what it holds between records is one record (the records of a body are alike in size, so the copy is
// made once per body).
func Fit[S ~[]E, E any](s S) S {
	if cap(s)-len(s) > len(s)/8 {
		return slices.Clone(s)
	}
	return s
}

// AppendLittleEndianFloats appends v as little-endian float32 bytes (the inverse of LittleEndianFloats).
func AppendLittleEndianFloats(dst []byte, v []float32) []byte {
	for _, x := range v {
		u := math.Float32bits(x)
		dst = append(dst, byte(u), byte(u>>8), byte(u>>16), byte(u>>24))
	}
	return dst
}

var littleEndian = func() bool {
	x := uint16(1)
	return *(*byte)(unsafe.Pointer(&x)) == 1
}()

// ---------------------------------------------------------------- reading JSON as it arrives

// windowSize is the reader's buffer: what it holds of the body at once, besides the record it decodes.
const windowSize = 64 << 10

// JSONReader reads a JSON body as it arrives, a token at a time, from a buffer of 64 KB it reuses:
// codecs reading records from a body (EmbeddingBodies) build on it. It decodes arrays of numbers and
// base64 strings straight from the buffer into the caller's slices, allocating nothing per value; every
// other value it copies as raw JSON for the caller to keep. A body cut short is an error wrapping
// ErrTruncated and io.ErrUnexpectedEOF; a value that is not JSON, a syntax error. No token (a number, an
// escape) may be longer than the buffer.
type JSONReader struct {
	origin string
	r      io.Reader
	buf    []byte
	i, n   int   // the unread bytes are buf[i:n]
	base   int64 // the body offset of buf[0]
	rerr   error // what r returned last, io.EOF at the end
	key    []byte
	esc    [4]byte // an escape undone
}

// NewJSONReader reads r; origin names the dialect in errors.
func NewJSONReader(r io.Reader, origin string) *JSONReader {
	return &JSONReader{origin: origin, r: r, buf: make([]byte, windowSize)}
}

// Offset is the number of body bytes read so far.
func (s *JSONReader) Offset() int64 { return s.base + int64(s.i) }

// fill reads more of the body into the buffer, keeping the unread bytes: false when nothing more comes
// (s.rerr says why).
func (s *JSONReader) fill() bool {
	if s.rerr != nil {
		return false
	}
	if s.i > 0 {
		copy(s.buf, s.buf[s.i:s.n])
		s.base += int64(s.i)
		s.n -= s.i
		s.i = 0
	}
	if s.n == len(s.buf) {
		s.rerr = fmt.Errorf("a token over %d bytes", len(s.buf))
		return false
	}
	for range 100 {
		k, err := s.r.Read(s.buf[s.n:])
		s.n += k
		if err != nil {
			s.rerr = err
		}
		if k > 0 || err != nil {
			return k > 0
		}
	}
	s.rerr = io.ErrNoProgress
	return false
}

// failure is the error for the body ending, or failing to read, where more was due.
func (s *JSONReader) failure() error {
	if s.rerr == nil || s.rerr == io.EOF {
		return Truncated(s.origin, "the end of the body")
	}
	return fmt.Errorf("%s: reading the body: %w", s.origin, s.rerr)
}

func (s *JSONReader) syntax(format string, a ...any) error {
	return fmt.Errorf("%s: at byte %d of the body: %s", s.origin, s.Offset(), fmt.Sprintf(format, a...))
}

func (s *JSONReader) tooLarge(limit int) error {
	return fmt.Errorf("%s: %w: a record over %d bytes", s.origin, ErrEventTooLarge, limit)
}

// Peek returns the next byte that is not white space, without reading it.
func (s *JSONReader) Peek() (byte, error) {
	for {
		for s.i < s.n {
			c := s.buf[s.i]
			if c != ' ' && c != '\n' && c != '\r' && c != '\t' {
				return c, nil
			}
			s.i++
		}
		if !s.fill() {
			return 0, s.failure()
		}
	}
}

// Expect reads the byte c, after white space.
func (s *JSONReader) Expect(c byte) error {
	got, err := s.Peek()
	if err != nil {
		return err
	}
	if got != c {
		return s.syntax("got %q, want %q", got, c)
	}
	s.i++
	return nil
}

// More reads what comes before the next member of an object or element of an array: false at its
// closing byte (read), else the comma between two (none before the first: *first, which it clears).
func (s *JSONReader) More(closing byte, first *bool) (bool, error) {
	c, err := s.Peek()
	if err != nil {
		return false, err
	}
	if c == closing {
		s.i++
		return false, nil
	}
	if !*first {
		if c != ',' {
			return false, s.syntax("got %q, want ',' or %q", c, closing)
		}
		s.i++
	}
	*first = false
	return true, nil
}

// End checks that nothing but white space is left of the body.
func (s *JSONReader) End() error {
	_, err := s.Peek()
	switch {
	case err == nil:
		return s.syntax("data after the value")
	case errors.Is(err, ErrTruncated):
		return nil
	}
	return err
}

// Key reads a member's name and the colon after it; the name, unescaped, is valid until the next call.
func (s *JSONReader) Key() ([]byte, error) {
	if err := s.Expect('"'); err != nil {
		return nil, err
	}
	s.key = s.key[:0]
	err := s.stringChunks(func(b []byte, escaped bool) error {
		if len(s.key)+len(b) > windowSize {
			return s.syntax("a member name over %d bytes", windowSize)
		}
		if !escaped && bytes.IndexFunc(b, func(r rune) bool { return r < 0x20 }) >= 0 {
			return s.syntax("a control character in a member name")
		}
		s.key = append(s.key, b...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.key, s.Expect(':')
}

// stringChunks passes the content of the string whose opening quote is read to f in pieces, each valid
// during the call: runs of bytes as written (escaped false) and each escape undone (escaped true). It
// reads the closing quote.
func (s *JSONReader) stringChunks(f func(b []byte, escaped bool) error) error {
	for {
		if s.i == s.n && !s.fill() {
			return s.failure()
		}
		b := s.buf[s.i:s.n]
		end := bytes.IndexByte(b, '"')
		q := end >= 0
		if !q {
			end = len(b)
		}
		if k := bytes.IndexByte(b[:end], '\\'); k >= 0 {
			end, q = k, false
		}
		if end > 0 {
			if err := f(b[:end], false); err != nil {
				return err
			}
		}
		s.i += end
		if q {
			s.i++ // the closing quote
			return nil
		}
		if s.i < s.n && s.buf[s.i] == '\\' {
			r, err := s.escape(s.esc[:0])
			if err != nil {
				return err
			}
			if err := f(r, true); err != nil {
				return err
			}
		}
	}
}

// escape reads the escape at the reader (its backslash unread) and appends what it stands for to dst.
func (s *JSONReader) escape(dst []byte) ([]byte, error) {
	for s.n-s.i < 2 || (s.buf[s.i+1] == 'u' && s.n-s.i < 6) {
		if !s.fill() {
			return nil, s.failure()
		}
	}
	c := s.buf[s.i+1]
	s.i += 2
	switch c {
	case '"', '\\', '/':
		return append(dst, c), nil
	case 'b':
		return append(dst, '\b'), nil
	case 'f':
		return append(dst, '\f'), nil
	case 'n':
		return append(dst, '\n'), nil
	case 'r':
		return append(dst, '\r'), nil
	case 't':
		return append(dst, '\t'), nil
	case 'u':
		var v rune
		for _, h := range s.buf[s.i : s.i+4] {
			d := hexDigit(h)
			if d < 0 {
				return nil, s.syntax("an invalid escape \\u%s", s.buf[s.i:s.i+4])
			}
			v = v<<4 | rune(d)
		}
		s.i += 4
		// a surrogate half is written as the replacement character: member names and base64 have none
		return utf8.AppendRune(dst, v), nil
	}
	return nil, s.syntax("an invalid escape \\%c", c)
}

func hexDigit(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// Raw reads one whole value and appends its JSON text, as written, to dst; past limit bytes of dst (0:
// no bound), an error wrapping ErrBodyTooLarge. It follows the value's strings and brackets, not its
// grammar (commas, colons, literals): what a codec keeps of it, it validates (json.Valid) once, as
// MemberBuffer.Object does, not per value.
func (s *JSONReader) Raw(dst []byte, limit int64) ([]byte, error) {
	c, err := s.Peek()
	if err != nil {
		return dst, err
	}
	from := len(dst)
	over := func() bool { return limit > 0 && int64(len(dst)) > limit }
	switch {
	case c == '"':
		if dst, err = s.rawString(dst, limit); err != nil {
			return dst, err
		}
	case c == '{' || c == '[':
		depth := 0
		for depth >= 0 {
			if s.i == s.n && !s.fill() {
				return dst, s.failure()
			}
			b := s.buf[s.i:s.n]
			k := 0
			for k < len(b) && !structural[b[k]] {
				k++
			}
			dst = append(dst, b[:k]...)
			s.i += k
			if over() {
				return dst, s.bodyTooLarge(limit)
			}
			if k == len(b) {
				continue
			}
			switch b[k] {
			case '"':
				if dst, err = s.rawString(dst, limit); err != nil {
					return dst, err
				}
				continue
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					depth = -1
				}
			}
			dst = append(dst, b[k])
			s.i++
		}
	default:
		for {
			for s.i < s.n && scalarByte[s.buf[s.i]] {
				dst = append(dst, s.buf[s.i])
				s.i++
			}
			if s.i < s.n || !s.fill() {
				break
			}
		}
		if s.i == s.n && s.rerr != io.EOF {
			return dst, s.failure()
		}
	}
	if over() {
		return dst, s.bodyTooLarge(limit)
	}
	if len(dst) == from {
		return dst, s.syntax("no value")
	}
	return dst, nil
}

func (s *JSONReader) bodyTooLarge(limit int64) error {
	return fmt.Errorf("%s: %w: over %d bytes", s.origin, ErrBodyTooLarge, limit)
}

var structural = [256]bool{'"': true, '{': true, '[': true, '}': true, ']': true}

var scalarByte = func() (t [256]bool) {
	for _, c := range []byte("0123456789+-.eEtruefalsn") {
		t[c] = true
	}
	return
}()

// rawString copies the string at the reader, quotes and escapes as written, to dst.
func (s *JSONReader) rawString(dst []byte, limit int64) ([]byte, error) {
	j := s.i + 1 // past the opening quote
	for {
		k := bytes.IndexByte(s.buf[j:s.n], '"')
		if k < 0 {
			// copy what there is but a trailing run of backslashes, which escapes what comes next
			t := s.n
			for t > j && s.buf[t-1] == '\\' {
				t--
			}
			dst = append(dst, s.buf[s.i:t]...)
			s.i = t
			if limit > 0 && int64(len(dst)) > limit {
				return dst, s.bodyTooLarge(limit)
			}
			if !s.fill() {
				return dst, s.failure()
			}
			j = s.i
			continue
		}
		q := j + k
		bs := 0
		for p := q - 1; p >= s.i && s.buf[p] == '\\'; p-- {
			bs++
		}
		j = q + 1
		if bs%2 == 0 {
			dst = append(dst, s.buf[s.i:j]...)
			s.i = j
			return dst, nil
		}
	}
}

// number reads one number token of an array; valid until the next call.
func (s *JSONReader) number() ([]byte, error) {
	if _, err := s.Peek(); err != nil {
		return nil, err
	}
	j := s.i
	for {
		for j < s.n && numByte[s.buf[j]] {
			j++
		}
		if j < s.n {
			break
		}
		// a number in an array is followed by a comma or the closing bracket: the body may not end here
		k := j - s.i
		if !s.fill() {
			return nil, s.failure()
		}
		j = s.i + k
	}
	tok := s.buf[s.i:j]
	if !validNumber(tok) {
		return nil, s.syntax("%q is not a number", tok)
	}
	s.i = j
	return tok, nil
}

var numByte = func() (t [256]bool) {
	for _, c := range []byte("0123456789+-.eE") {
		t[c] = true
	}
	return
}()

// validNumber reports whether b is a JSON number.
func validNumber(b []byte) bool {
	i := 0
	if i < len(b) && b[i] == '-' {
		i++
	}
	switch {
	case i < len(b) && b[i] == '0':
		i++
	case i < len(b) && b[i] >= '1' && b[i] <= '9':
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	default:
		return false
	}
	if i < len(b) && b[i] == '.' {
		i++
		d := i
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
		if i == d {
			return false
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		d := i
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
		if i == d {
			return false
		}
	}
	return i == len(b)
}

// array reads a JSON array of numbers, passing each to elem, while it has read at most limit bytes of it
// (0: DefaultMaxEvent; past it, an error wrapping ErrEventTooLarge).
func (s *JSONReader) array(limit int, elem func(tok []byte) error) error {
	if limit <= 0 {
		limit = DefaultMaxEvent
	}
	start := s.Offset()
	if err := s.Expect('['); err != nil {
		return err
	}
	first := true
	for {
		more, err := s.More(']', &first)
		if err != nil || !more {
			return err
		}
		tok, err := s.number()
		if err != nil {
			return err
		}
		if err := elem(tok); err != nil {
			return err
		}
		if s.Offset()-start > int64(limit) {
			return s.tooLarge(limit)
		}
	}
}

// Floats reads a JSON array of numbers into dst[:0] as float32 (rounded to nearest, as
// strconv.ParseFloat rounds to 32 bits; a value out of float32's range is an error); limit bounds the
// array's bytes (0: DefaultMaxEvent; past it, an error wrapping ErrEventTooLarge).
func (s *JSONReader) Floats(dst []float32, limit int) ([]float32, error) {
	dst = dst[:0]
	err := s.array(limit, func(tok []byte) error {
		// the token is a JSON number (validNumber), so ParseFloat reads it as JSON does
		f, err := strconv.ParseFloat(unsafe.String(unsafe.SliceData(tok), len(tok)), 32)
		if err != nil {
			return s.syntax("%q is out of the range of float32", tok)
		}
		dst = append(dst, float32(f))
		return nil
	})
	return dst, err
}

// Ints reads a JSON array of integers in [lo, hi] (within ±999999) into dst[:0], each as its low byte
// (an int8 value as its two's complement); limit as for Floats.
func (s *JSONReader) Ints(dst []byte, lo, hi int, limit int) ([]byte, error) {
	dst = dst[:0]
	err := s.array(limit, func(tok []byte) error {
		v, ok := smallInt(tok)
		if !ok || v < lo || v > hi {
			return s.syntax("%q is not an integer in [%d, %d]", tok, lo, hi)
		}
		dst = append(dst, byte(v))
		return nil
	})
	return dst, err
}

// smallInt reads an integer of at most 6 digits.
func smallInt(b []byte) (int, bool) {
	neg := len(b) > 0 && b[0] == '-'
	if neg {
		b = b[1:]
	}
	if len(b) == 0 || len(b) > 6 || (b[0] == '0' && len(b) > 1) {
		return 0, false
	}
	v := 0
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int(c-'0')
	}
	if neg {
		v = -v
	}
	return v, true
}

// Base64 reads a JSON string of standard, padded base64 and decodes it into dst[:0], growing it as
// needed: the string is decoded as it is read, never held whole. Escapes are undone; an escaped line
// break (\n, \r, as MIME-wrapped base64 has) is ignored, a raw one is not JSON. limit bounds the
// string's bytes as for Floats.
func (s *JSONReader) Base64(dst []byte, limit int) ([]byte, error) {
	if limit <= 0 {
		limit = DefaultMaxEvent
	}
	start := s.Offset()
	dst = dst[:0]
	if err := s.Expect('"'); err != nil {
		return dst, err
	}
	var carry [4]byte
	nc := 0
	ended := false // a padded quad was decoded: nothing may follow
	decode := func(src []byte) error {
		if ended {
			return s.syntax("base64 after its padding")
		}
		// a padded last quad decodes to fewer than 3 bytes: through a small array, so that dst grows
		// to exactly the decoded length (and a buffer fitted to a record takes the next one as it is)
		var last []byte
		if ended = src[len(src)-1] == '='; ended {
			src, last = src[:len(src)-4], src[len(src)-4:]
		}
		want := len(src) / 4 * 3
		dst = slices.Grow(dst, want)
		n, err := base64.StdEncoding.Decode(dst[len(dst):len(dst)+want], src)
		if err != nil {
			return s.syntax("invalid base64: %v", err)
		}
		dst = dst[:len(dst)+n]
		if last != nil {
			var q [3]byte
			n, err := base64.StdEncoding.Decode(q[:], last)
			if err != nil {
				return s.syntax("invalid base64: %v", err)
			}
			dst = append(dst, q[:n]...)
		}
		return nil
	}
	err := s.stringChunks(func(b []byte, escaped bool) error {
		if s.Offset()-start > int64(limit) {
			return s.tooLarge(limit)
		}
		if escaped {
			if b[0] == '\n' || b[0] == '\r' {
				return nil
			}
		} else if bytes.IndexByte(b, '\n') >= 0 || bytes.IndexByte(b, '\r') >= 0 {
			return s.syntax("a line break in a string")
		}
		for nc > 0 && len(b) > 0 {
			carry[nc] = b[0]
			nc, b = nc+1, b[1:]
			if nc == 4 {
				if err := decode(carry[:]); err != nil {
					return err
				}
				nc = 0
			}
		}
		if whole := len(b) &^ 3; whole > 0 {
			if err := decode(b[:whole]); err != nil {
				return err
			}
			b = b[whole:]
		}
		if len(b) > 0 {
			nc = copy(carry[:], b)
		}
		return nil
	})
	if err != nil {
		return dst, err
	}
	if nc != 0 {
		return dst, s.syntax("base64 of %d characters past a whole number of 4", nc)
	}
	if s.Offset()-start > int64(limit) {
		return dst, s.tooLarge(limit)
	}
	return dst, nil
}

// MemberBuffer keeps the members of an object a body reader does not read as records, as the JSON text
// of one object, for the codec's Response to decode as DecodeResponse would: at most limit bytes (0:
// no bound), an error wrapping ErrBodyTooLarge past it.
type MemberBuffer struct {
	b     []byte
	limit int64
}

// NewMemberBuffer keeps at most limit bytes.
func NewMemberBuffer(limit int64) MemberBuffer { return MemberBuffer{b: []byte{'{'}, limit: limit} }

// Add reads the value of the member named key (read already, with its colon) from s and keeps it.
func (m *MemberBuffer) Add(s *JSONReader, key []byte) error {
	if len(m.b) > 1 {
		m.b = append(m.b, ',')
	}
	m.b = AppendJSONString(m.b, key)
	m.b = append(m.b, ':')
	var err error
	m.b, err = s.Raw(m.b, m.limit)
	return err
}

// Object is the kept members as one JSON object; an error where they are not JSON.
func (m *MemberBuffer) Object() ([]byte, error) {
	o := append(m.b[:len(m.b):len(m.b)], '}')
	if !json.Valid(o) {
		return nil, fmt.Errorf("the members around the records are not JSON: %.80q", o)
	}
	return o, nil
}

// AppendJSONString appends s as a JSON string, escaping only what JSON requires.
func AppendJSONString(dst, s []byte) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for _, c := range s {
		switch {
		case c == '"' || c == '\\':
			dst = append(dst, '\\', c)
		case c < 0x20:
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&15])
		default:
			dst = append(dst, c)
		}
	}
	return append(dst, '"')
}
