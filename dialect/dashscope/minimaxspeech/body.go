package minimaxspeech

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// NewAudioBodyReader reads a whole answer as it arrives: output.data.audio's hex is decoded while it is
// read, so neither the body nor the audio is held whole. Everything else of the body (small) is kept, up to
// limits.Rest bytes (0: no bound), and Response decodes it as DecodeResponse does.
func (codec) NewAudioBodyReader(r io.Reader, ctx wire.StreamContext, limits wire.BodyLimits) wire.AudioBodyReader {
	return &bodyReader{r: bufio.NewReaderSize(r, 32<<10), ctx: ctx, limit: limits.Rest}
}

// audioPath is where the audio is: the members output, data and audio, one in the other.
var audioPath = [...]string{"output", "data", "audio"}

// The places the reader can be in the body.
const (
	inStart   = iota
	inObjects // an object of the body, before a member or its end (level says which)
	inAudio   // the audio's hex
	inEnd     // the body is read
)

type bodyReader struct {
	r      *bufio.Reader
	ctx    wire.StreamContext
	limit  int64
	state  int
	level  int    // the objects of audioPath entered (0: the top-level object)
	kept   []byte // the body without the audio: an object being written
	wfirst bool   // no member read yet at the current level
	kfirst bool   // no member kept yet at the current level
	half   int    // a hex digit read whose pair is still to come (-1: none)
	audio  bool   // the audio's string was entered
	err    error
}

func (b *bodyReader) fail(err error) error {
	if b.err == nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = wire.Truncated(Name, "the end of the answer")
		} else if !errors.Is(err, wire.ErrBodyTooLarge) && !errors.Is(err, wire.ErrTruncated) {
			err = fmt.Errorf("%s response: %w", Name, err)
		}
		b.err = err
	}
	return b.err
}

// space reads white space and returns the next byte, unread.
func (b *bodyReader) space() (byte, error) {
	for {
		c, err := b.r.ReadByte()
		if err != nil {
			return 0, err
		}
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return c, b.r.UnreadByte()
		}
	}
}

func (b *bodyReader) expect(c byte) error {
	got, err := b.space()
	if err != nil {
		return err
	}
	if got != c {
		return fmt.Errorf("a byte %q where %q belongs", got, c)
	}
	_, err = b.r.ReadByte()
	return err
}

func (b *bodyReader) keep(p ...byte) error {
	b.kept = append(b.kept, p...)
	if b.limit > 0 && int64(len(b.kept)) > b.limit {
		return fmt.Errorf("%s response: the members besides the audio exceed %d bytes: %w", Name, b.limit, wire.ErrBodyTooLarge)
	}
	return nil
}

// str copies a JSON string (its opening quote next) to the kept bytes, as written.
func (b *bodyReader) str() error {
	if err := b.expect('"'); err != nil {
		return err
	}
	if err := b.keep('"'); err != nil {
		return err
	}
	for {
		c, err := b.r.ReadByte()
		if err != nil {
			return err
		}
		if err := b.keep(c); err != nil {
			return err
		}
		switch c {
		case '\\':
			c, err = b.r.ReadByte()
			if err != nil {
				return err
			}
			if err := b.keep(c); err != nil {
				return err
			}
		case '"':
			return nil
		}
	}
}

// value copies one JSON value to the kept bytes, following its strings and brackets (its grammar is
// checked when the kept object is decoded).
func (b *bodyReader) value() error {
	c, err := b.space()
	if err != nil {
		return err
	}
	switch c {
	case '"':
		return b.str()
	case '{', '[':
		depth := 0
		for {
			c, err := b.space()
			if err != nil {
				return err
			}
			if c == '"' {
				if err := b.str(); err != nil {
					return err
				}
				continue
			}
			b.r.ReadByte()
			if err := b.keep(c); err != nil {
				return err
			}
			switch c {
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return nil
				}
			}
		}
	}
	for {
		c, err := b.r.ReadByte()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if c == ',' || c == '}' || c == ']' || c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			return b.r.UnreadByte()
		}
		if err := b.keep(c); err != nil {
			return err
		}
	}
}

// member reads the separator before the next member of the object at the current level: false at its
// end (read).
func (b *bodyReader) member() (bool, error) {
	c, err := b.space()
	if err != nil {
		return false, err
	}
	if c == '}' {
		b.r.ReadByte()
		return false, nil
	}
	if !b.wfirst {
		if c != ',' {
			return false, fmt.Errorf("a byte %q between members", c)
		}
		b.r.ReadByte()
	}
	return true, nil
}

// key reads a member's name (kept with a separator before it) and its colon, and reports whether it is
// name.
func (b *bodyReader) key(name string) (bool, error) {
	if !b.kfirst {
		if err := b.keep(','); err != nil {
			return false, err
		}
	}
	b.kfirst, b.wfirst = false, false
	from := len(b.kept)
	if err := b.str(); err != nil {
		return false, err
	}
	is := string(b.kept[from:]) == `"`+name+`"`
	if err := b.expect(':'); err != nil {
		return false, err
	}
	return is, b.keep(':')
}

// advance reads the body until the audio's hex begins, or to its end.
func (b *bodyReader) advance() error {
	if b.err != nil {
		return b.err
	}
	for {
		switch b.state {
		case inStart:
			if err := b.expect('{'); err != nil {
				return b.fail(err)
			}
			b.kept, b.wfirst, b.kfirst, b.half, b.level, b.state = append(b.kept[:0], '{'), true, true, -1, 0, inObjects
		case inObjects:
			more, err := b.member()
			if err != nil {
				return b.fail(err)
			}
			if !more {
				if err := b.keep('}'); err != nil {
					return b.fail(err)
				}
				if b.level > 0 {
					b.level--
					b.wfirst, b.kfirst = false, false
					continue
				}
				if _, err := b.space(); err != io.EOF {
					return b.fail(errors.New("data after the answer's object"))
				}
				b.state = inEnd
				return nil
			}
			last := b.level == len(audioPath)-1
			is, err := b.key(audioPath[b.level])
			if err != nil {
				return b.fail(err)
			}
			c, err := b.space()
			if err != nil {
				return b.fail(err)
			}
			switch {
			case is && !last && c == '{':
				b.r.ReadByte()
				if err := b.keep('{'); err != nil {
					return b.fail(err)
				}
				b.level++
				b.wfirst, b.kfirst = true, true
			case is && last && c == '"' && !b.audio && b.hexNext():
				b.r.ReadByte()
				b.kept = b.kept[:len(b.kept)-len(`"audio":`)] // the audio is not kept
				if bytes.HasSuffix(b.kept, []byte{','}) {
					b.kept = b.kept[:len(b.kept)-1]
				} else {
					b.kfirst = true
				}
				b.audio, b.state = true, inAudio
				return nil
			default:
				if err := b.value(); err != nil {
					return b.fail(err)
				}
			}
		case inAudio, inEnd:
			return nil
		}
	}
}

// hexNext reports whether the string whose opening quote is next starts with a hex digit (audio; an empty
// string or another value is kept as it is).
func (b *bodyReader) hexNext() bool {
	p, err := b.r.Peek(2)
	return err == nil && unhex(p[1]) >= 0
}

// Read reads the audio's bytes, decoded; io.EOF after the last.
func (b *bodyReader) Read(p []byte) (int, error) {
	if b.state != inAudio {
		if err := b.advance(); err != nil {
			return 0, err
		}
		if b.state != inAudio {
			return 0, io.EOF
		}
	}
	n := 0
	for n < len(p) {
		if b.r.Buffered() == 0 {
			if n > 0 {
				return n, nil
			}
			if _, err := b.r.Peek(1); err != nil {
				return 0, b.fail(err)
			}
		}
		avail, _ := b.r.Peek(b.r.Buffered())
		q := bytes.IndexByte(avail, '"')
		seg := avail
		if q >= 0 {
			seg = avail[:q]
		}
		i := 0
		for i < len(seg) && n < len(p) {
			d := unhex(seg[i])
			if d < 0 {
				return n, b.fail(fmt.Errorf("output.data.audio is not hex: a byte %q", seg[i]))
			}
			i++
			if b.half < 0 {
				b.half = d
				continue
			}
			p[n] = byte(b.half<<4 | d)
			b.half = -1
			n++
		}
		b.r.Discard(i)
		if q >= 0 && i == q {
			b.r.ReadByte() // the closing quote
			if b.half >= 0 {
				return n, b.fail(errors.New("output.data.audio has an odd number of hex digits"))
			}
			b.state = inObjects
			if n == 0 {
				return 0, io.EOF
			}
			return n, nil
		}
	}
	return n, nil
}

// Format is what the answer states of the audio before it (output.extra_info, where it comes before data),
// else what the headers say, else the asked format through the table with the documented defaults.
func (b *bodyReader) Format() (neutral.AudioFormat, error) {
	if err := b.advance(); err != nil {
		return neutral.AudioFormat{}, err
	}
	var f neutral.AudioFormat
	if b.state == inAudio {
		// the kept bytes are open at output.data: close them to find extra_info in output
		closed := append(b.kept[:len(b.kept):len(b.kept)], "}}}"...)
		if out, ok := jsonscan.Find(closed, "output"); ok {
			if info, ok := jsonscan.Find(out, "extra_info"); ok && !jsonscan.IsNull(info) {
				f = infoFormat(info)
			}
		}
	} else if b.state == inEnd {
		if out, ok := jsonscan.Find(b.kept, "output"); ok {
			if info, ok := jsonscan.Find(out, "extra_info"); ok && !jsonscan.IsNull(info) {
				f = infoFormat(info)
			}
		}
	}
	f = f.Fill(wire.AudioFormatOf(b.ctx.Header))
	if req, ok := b.ctx.Request.(*neutral.SpeechRequest); ok && req != nil {
		f = f.Fill(asked(req, b.ctx.Model))
	}
	return f, nil
}

// Response reads the rest of the answer (audio not yet read is passed over) and decodes what was kept.
func (b *bodyReader) Response() (*neutral.SpeechResponse, error) {
	for b.state != inEnd {
		if b.state == inAudio {
			if _, err := io.Copy(io.Discard, onlyReader{b}); err != nil {
				return nil, err
			}
			continue
		}
		if err := b.advance(); err != nil {
			return nil, err
		}
	}
	return decodeResponse(200, b.kept)
}

// onlyReader hides bodyReader's other methods from io.Copy.
type onlyReader struct{ b *bodyReader }

func (o onlyReader) Read(p []byte) (int, error) {
	if o.b.state != inAudio {
		return 0, io.EOF
	}
	return o.b.Read(p)
}
