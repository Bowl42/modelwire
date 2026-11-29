package wire

import "bytes"

// StringChunk reads the next piece of the string value whose opening quote was read (Expect('"')), for a
// reader that passes a long string on as it arrives (a speech answer's base64 audio) rather than holding
// it whole: a run of its bytes as written (escaped false), or one escape undone (escaped true), valid
// until the next call to the reader; done is true, with b empty, once the closing quote is read. A body
// that ends inside the string is an error wrapping ErrTruncated.
func (s *JSONReader) StringChunk() (b []byte, escaped, done bool, err error) {
	if s.i == s.n && !s.fill() {
		return nil, false, false, s.failure()
	}
	if s.buf[s.i] == '"' {
		s.i++
		return nil, false, true, nil
	}
	if s.buf[s.i] == '\\' {
		r, err := s.escape(s.esc[:0])
		return r, true, false, err
	}
	rest := s.buf[s.i:s.n]
	end := len(rest)
	if k := bytes.IndexByte(rest, '"'); k >= 0 {
		end = k
	}
	if k := bytes.IndexByte(rest[:end], '\\'); k >= 0 {
		end = k
	}
	s.i += end
	return rest[:end], false, false, nil
}
