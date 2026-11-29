package images

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/neutral"
)

var _ wire.ImageBodies = codec{}

// NewImageBodyReader reads a response body as it arrives: the b64_json of each image is decoded while it
// is read, so neither the body nor an image is ever held whole. Everything else of the body (small) is
// kept, and Response decodes it as DecodeResponse does.
func (c codec) NewImageBodyReader(r io.Reader) wire.ImageBodyReader {
	return &bodyReader{c: c, s: &scanner{r: bufio.NewReaderSize(r, 64*1024)}}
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

type bodyReader struct {
	c     codec
	s     *scanner
	stage int
	first bool // no member or element read yet at this level

	top      []member // top-level members, data as nil at its place
	items    [][]member
	hasBytes []bool
	data     io.Reader // the current image's bytes
	str      *stringReader
	err      error
	resp     *neutral.ImageResponse
}

func (b *bodyReader) fail(err error) (int, io.Reader, error) {
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	b.err = fmt.Errorf("%s response: %w", b.c.Name(), err)
	return 0, nil, b.err
}

func (b *bodyReader) Next() (int, io.Reader, error) {
	if b.err != nil {
		return 0, nil, b.err
	}
	if b.str != nil {
		// skip what the caller left of the image, then the item goes on after the string
		if _, err := io.Copy(io.Discard, b.str); err != nil {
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
			key, err := s.key()
			if err != nil {
				return b.fail(err)
			}
			if key == "data" {
				if c, err := s.peek(); err == nil && c == '[' {
					s.r.ReadByte()
					b.top = append(b.top, member{key: key})
					b.stage, b.first = inData, true
					continue
				}
			}
			raw, err := s.value()
			if err != nil {
				return b.fail(err)
			}
			b.top = append(b.top, member{key, raw})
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
			key, err := s.key()
			if err != nil {
				return b.fail(err)
			}
			if c, err := s.peek(); err == nil && c == '"' && key == "b64_json" && !b.hasBytes[i] {
				s.r.ReadByte()
				b.hasBytes[i] = true
				b.str = &stringReader{r: s.r}
				b.data = base64.NewDecoder(base64.StdEncoding, b.str)
				return i, b.data, nil
			}
			raw, err := s.value()
			if err != nil {
				return b.fail(err)
			}
			b.items[i] = append(b.items[i], member{key, raw})
		}
	}
}

func (b *bodyReader) Response() (*neutral.ImageResponse, error) {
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
		for i, m := range ms {
			if i > 0 {
				buf.WriteByte(',')
			}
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
	r, err := b.c.DecodeResponse(wire.JSONResponse(buf.Bytes()))
	if err != nil {
		return nil, err
	}
	for i := range r.Images {
		if i < len(b.hasBytes) && b.hasBytes[i] {
			r.Images[i].Media.MIMEType = mimeOf(r.Format)
		}
	}
	b.resp = r
	return r, nil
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
		return fmt.Errorf("got %q, want %q", c, want)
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
			err = errors.New("data after the object")
		}
		return err
	}
	return nil
}

// key reads a member name and the colon after it.
func (s *scanner) key() (string, error) {
	raw, err := s.value()
	if err != nil {
		return "", err
	}
	var k string
	if err := json.Unmarshal(raw, &k); err != nil {
		return "", fmt.Errorf("member name: %w", err)
	}
	return k, s.expect(':')
}

// value reads one JSON value whole.
func (s *scanner) value() (json.RawMessage, error) {
	c, err := s.peek()
	if err != nil {
		return nil, err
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
		return nil, fmt.Errorf("invalid value %.40q", out)
	}
	return out, nil
}

// stringReader yields the contents of a JSON string, escapes undone, up to its closing quote (read and
// dropped); the opening quote is already read.
type stringReader struct {
	r    *bufio.Reader
	done bool
	pend []byte // decoded bytes of an escape not yet returned
}

func (s *stringReader) Read(p []byte) (int, error) {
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
		i := bytes.IndexAny(buf, "\"\\")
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
		return nil, io.ErrUnexpectedEOF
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
			return nil, io.ErrUnexpectedEOF
		}
		v, err := strconv.ParseUint(string(hex[:]), 16, 16)
		if err != nil {
			return nil, fmt.Errorf("escape \\u%s: %w", hex[:], err)
		}
		return utf8.AppendRune(nil, rune(v)), nil
	}
	return nil, fmt.Errorf("invalid escape \\%c", c)
}
