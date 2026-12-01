// Package imagebody reads a whole (not streamed) image response body as it arrives, for the image
// codecs whose bodies hold their images as {"data": [{"b64_json": ...}, ...]}: each image's base64 is
// decoded while it is read, so neither the body nor an image is ever held whole. Everything else of the
// body (small) is kept, and Response decodes it with the codec's own decoder.
package imagebody

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"strconv"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Decode decodes the body without the images' bytes (each image's b64_json member left out), as the
// codec's DecodeResponse does; inline[i] tells whether image i had its bytes in the body.
type Decode func(body []byte, inline []bool) (*neutral.ImageResponse, error)

// New reads r, the body of a successful response of the codec name, decode reading the rest.
func New(r io.Reader, name string, decode Decode) wire.ImageBodyReader {
	return &reader{name: name, decode: decode, s: &scanner{r: bufio.NewReaderSize(r, 64*1024)}}
}

type member struct {
	key string
	raw json.RawMessage
}

// The places the reader can be in the body.
const (
	atStart = iota
	inTop   // the top-level object
	inData  // the data array
	inItem  // one image object of data
	atEnd
)

type reader struct {
	name   string
	decode Decode
	s      *scanner
	stage  int
	first  bool // no member or element read yet at this level

	top      []member // top-level members, data as nil at its place
	items    [][]member
	hasBytes []bool
	data     io.Reader // the current image's bytes
	str      *stringReader
	err      error
	resp     *neutral.ImageResponse
	keys     wire.BodyKeys
}

func (b *reader) fail(err error) (int, io.Reader, error) {
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	b.err = fmt.Errorf("%s response: %w", b.name, err)
	return 0, nil, b.err
}

// named notes key, a member of the object whose members so far are ms, as the body named it (raw, with
// its quotes): an escape in it, or a name ms already has.
func (b *reader) named(ms []member, key string, raw []byte) {
	if bytes.IndexByte(raw, '\\') >= 0 {
		b.keys.Escaped = true
	}
	for _, m := range ms {
		if m.key == key {
			b.keys.Duplicate = true
		}
	}
}

// kept notes the member names of a value kept whole.
func (b *reader) kept(raw []byte) {
	if bytes.IndexByte(raw, '\\') >= 0 && jsonscan.EscapedNames(raw) {
		b.keys.Escaped = true
	}
	if len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') && jsonscan.UniqueMembers(raw) != nil {
		b.keys.Duplicate = true
	}
}

// value reads a member's value whole and keeps it among ms.
func (b *reader) value(ms *[]member, key string) error {
	raw, err := b.s.value()
	if err != nil {
		return err
	}
	b.kept(raw)
	*ms = append(*ms, member{key, raw})
	return nil
}

func (b *reader) Next() (int, io.Reader, error) {
	if b.err != nil {
		return 0, nil, b.err
	}
	if b.str != nil {
		// skip what the caller left of the image, then the item goes on after the string
		if _, err := io.Copy(io.Discard, b.data); err != nil { // decoded: bad base64 is an error unread too
			return b.fail(err)
		}
		b.str, b.data = nil, nil
	}
	s := b.s
	for {
		switch b.stage {
		case atEnd:
			return 0, nil, io.EOF
		case atStart:
			if err := s.expect('{'); err != nil {
				return b.fail(err)
			}
			b.stage, b.first = inTop, true
		case inTop:
			done, err := s.next('}', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if done {
				if err := s.end(); err != nil {
					return b.fail(err)
				}
				b.stage = atEnd
				continue
			}
			key, raw, err := s.key()
			if err != nil {
				return b.fail(err)
			}
			b.named(b.top, key, raw)
			if key == "data" && b.dataRead() {
				// named twice: the images given are the first array's, the later one is skipped
				if _, err := s.value(); err != nil {
					return b.fail(err)
				}
				continue
			}
			if key == "data" {
				if c, err := s.peek(); err == nil && c == '[' {
					s.r.ReadByte()
					b.top = append(b.top, member{key: key})
					b.stage, b.first = inData, true
					continue
				}
			}
			if err := b.value(&b.top, key); err != nil {
				return b.fail(err)
			}
		case inData:
			done, err := s.next(']', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if done {
				b.stage, b.first = inTop, false
				continue
			}
			if err := s.expect('{'); err != nil {
				return b.fail(err)
			}
			b.items = append(b.items, nil)
			b.hasBytes = append(b.hasBytes, false)
			b.stage, b.first = inItem, true
		case inItem:
			i := len(b.items) - 1
			done, err := s.next('}', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if done {
				b.stage, b.first = inData, false
				continue
			}
			key, raw, err := s.key()
			if err != nil {
				return b.fail(err)
			}
			b.named(b.items[i], key, raw)
			if key == "b64_json" {
				if b.hasBytes[i] {
					// named twice: the bytes given are the first's, the later one is skipped
					b.keys.Duplicate = true
					if _, err := s.value(); err != nil {
						return b.fail(err)
					}
					continue
				}
				if c, err := s.peek(); err == nil && c == '"' {
					s.r.ReadByte()
					b.hasBytes[i] = true
					b.items[i] = append(b.items[i], member{key: key}) // its place, for the names after it
					b.str = &stringReader{r: s.r}
					b.data = &decoded{base64.NewDecoder(base64.StdEncoding, b.str), b.str}
					return i, b.data, nil
				}
			}
			if err := b.value(&b.items[i], key); err != nil {
				return b.fail(err)
			}
		}
	}
}

// dataRead reports whether the top-level object already had its data array.
func (b *reader) dataRead() bool {
	for _, m := range b.top {
		if m.key == "data" && m.raw == nil {
			return true
		}
	}
	return false
}

func (b *reader) Response() (*neutral.ImageResponse, error) {
	if b.resp != nil {
		return b.resp, nil
	}
	for {
		_, _, err := b.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	var buf bytes.Buffer
	object := func(ms []member, data func()) {
		buf.WriteByte('{')
		n := 0
		for _, m := range ms {
			if m.raw == nil && data == nil {
				continue // an image's bytes, given by Next
			}
			if n > 0 {
				buf.WriteByte(',')
			}
			n++
			k, _ := json.Marshal(m.key)
			buf.Write(k)
			buf.WriteByte(':')
			if m.raw == nil {
				data()
			} else {
				buf.Write(m.raw)
			}
		}
		buf.WriteByte('}')
	}
	object(b.top, func() {
		buf.WriteByte('[')
		for i, it := range b.items {
			if i > 0 {
				buf.WriteByte(',')
			}
			object(it, nil)
		}
		buf.WriteByte(']')
	})
	r, err := b.decode(buf.Bytes(), b.hasBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", wire.ErrMalformedBody, err)
	}
	b.resp = r
	return r, nil
}

// Keys reads the body to its end (as Response does) and tells of its member names.
func (b *reader) Keys() (wire.BodyKeys, error) {
	if _, err := b.Response(); err != nil {
		return wire.BodyKeys{}, err
	}
	return b.keys, nil
}

// ---------------------------------------------------------------- scanning

// scanner reads JSON from a buffered reader a token at a time.
type scanner struct {
	r *bufio.Reader
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// peek returns the next byte that is not white space, without reading it.
func (s *scanner) peek() (byte, error) {
	for {
		c, err := s.r.ReadByte()
		if err != nil {
			return 0, err
		}
		if !isSpace(c) {
			return c, s.r.UnreadByte()
		}
	}
}

func (s *scanner) expect(want byte) error {
	c, err := s.peek()
	if err != nil {
		return err
	}
	if c != want {
		return malformed("got %q, want %q", c, want)
	}
	_, err = s.r.ReadByte()
	return err
}

// next reads the separator before a member or element: it reports true at the closing byte, and
// otherwise reads the comma that must come between members.
func (s *scanner) next(closing byte, first *bool) (bool, error) {
	c, err := s.peek()
	if err != nil {
		return false, err
	}
	if c == closing {
		s.r.ReadByte()
		return true, nil
	}
	if !*first {
		if err := s.expect(','); err != nil {
			return false, err
		}
	}
	*first = false
	return false, nil
}

// end checks that nothing but white space follows the value.
func (s *scanner) end() error {
	if _, err := s.peek(); err != io.EOF {
		if err == nil {
			err = malformed("data after the object")
		}
		return err
	}
	return nil
}

// key reads a member name and the colon after it, giving the name and the name as it came.
func (s *scanner) key() (string, []byte, error) {
	raw, err := s.value()
	if err != nil {
		return "", nil, err
	}
	var k string
	if err := json.Unmarshal(raw, &k); err != nil {
		return "", nil, malformed("member name: %w", err)
	}
	return k, raw, s.expect(':')
}

// value reads one JSON value whole.
func (s *scanner) value() (json.RawMessage, error) {
	c, err := s.peek()
	if err != nil {
		return nil, err
	}
	if c == '}' || c == ']' || c == ',' || c == ':' {
		return nil, malformed("got %q, want a value", c)
	}
	var out []byte
	depth, inString, escaped := 0, false, false
	for {
		c, err = s.r.ReadByte()
		if err != nil {
			return nil, err
		}
		if depth == 0 && !inString && len(out) > 0 && out[0] != '"' && out[0] != '{' && out[0] != '[' &&
			(c == ',' || c == '}' || c == ']' || c == ':' || isSpace(c)) {
			s.r.UnreadByte()
			break
		}
		out = append(out, c)
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			depth--
		}
		if depth == 0 && !inString && (out[0] == '"' || out[0] == '{' || out[0] == '[') {
			break
		}
	}
	if !json.Valid(out) {
		return nil, malformed("invalid value %.40q", out)
	}
	return out, nil
}

// malformed is an error of a body that is not JSON by its grammar (wire.ErrMalformedBody).
func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{wire.ErrMalformedBody}, args...)...)
}

// decoded is an image's bytes decoded from its base64 string s: base64 that is not is a malformed body,
// as is a string ended within a group of four (which the decoder reports as cut short).
type decoded struct {
	r io.Reader
	s *stringReader
}

func (d *decoded) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	var bad base64.CorruptInputError
	if errors.As(err, &bad) || err == io.ErrUnexpectedEOF && d.s.done && d.s.err == nil {
		err = malformed("b64_json: %w", err)
	}
	return n, err
}

// cut is err of a read the body ended within: io.ErrUnexpectedEOF for its end, the reader's error as it
// is otherwise.
func cut(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

const (
	quotes      = 0x2222222222222222 // a quote in every byte
	backslashes = 0x5c5c5c5c5c5c5c5c // a backslash in every byte
	spaces      = 0x2020202020202020 // 0x20 in every byte
	lows        = 0x0101010101010101
	highs       = 0x8080808080808080
)

// stop is the index of the first byte in b that stops a string's plain run: a quote, a backslash, or a
// control character (which JSON does not allow in a string); -1 where none does. Eight bytes at a time:
// a word's lowest flagged byte is always a true one.
func stop(b []byte) int {
	i := 0
	for ; i+8 <= len(b); i += 8 {
		x := binary.LittleEndian.Uint64(b[i:])
		q, k := x^quotes, x^backslashes
		m := (q-lows)&^q | (k-lows)&^k | (x-spaces)&^x
		if m &= highs; m != 0 {
			return i + bits.TrailingZeros64(m)/8
		}
	}
	for ; i < len(b); i++ {
		if c := b[i]; c == '"' || c == '\\' || c < 0x20 {
			return i
		}
	}
	return -1
}

// stringReader yields the contents of a JSON string, escapes undone, up to its closing quote (read and
// dropped); the opening quote is already read.
type stringReader struct {
	r    *bufio.Reader
	done bool
	pend []byte // decoded bytes of an escape not yet returned
	err  error  // the error reading ended with, given again by every later Read
}

func (s *stringReader) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

func (s *stringReader) read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		if len(s.pend) > 0 {
			k := copy(p[n:], s.pend)
			s.pend, n = s.pend[k:], n+k
			continue
		}
		if s.done {
			break
		}
		buf, err := s.r.Peek(1)
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return n, err
		}
		buf, _ = s.r.Peek(s.r.Buffered())
		i := stop(buf)
		if i != 0 {
			if i < 0 {
				i = len(buf)
			}
			k := copy(p[n:], buf[:i])
			s.r.Discard(k)
			n += k
			continue
		}
		c, _ := s.r.ReadByte()
		if c == '"' {
			s.done = true
			break
		}
		if c < 0x20 {
			return n, malformed("control character %#x in a string", c)
		}
		e, err := s.escape()
		if err != nil {
			return n, err
		}
		s.pend = e
	}
	if n == 0 && s.done && len(s.pend) == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// escape reads the escape after a backslash.
func (s *stringReader) escape() ([]byte, error) {
	c, err := s.r.ReadByte()
	if err != nil {
		return nil, cut(err)
	}
	switch c {
	case '"', '\\', '/':
		return []byte{c}, nil
	case 'b':
		return []byte{'\b'}, nil
	case 'f':
		return []byte{'\f'}, nil
	case 'n':
		return []byte{'\n'}, nil
	case 'r':
		return []byte{'\r'}, nil
	case 't':
		return []byte{'\t'}, nil
	case 'u':
		var hex [4]byte
		if _, err := io.ReadFull(s.r, hex[:]); err != nil {
			return nil, cut(err)
		}
		v, err := strconv.ParseUint(string(hex[:]), 16, 16)
		if err != nil {
			return nil, malformed("escape \\u%s: %w", hex[:], err)
		}
		return utf8.AppendRune(nil, rune(v)), nil
	}
	return nil, malformed("invalid escape \\%c", c)
}
