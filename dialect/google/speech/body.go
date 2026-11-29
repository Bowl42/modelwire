package speech

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// NewAudioBodyReader reads a whole answer as it arrives (wire.AudioBodies): the inlineData's base64 is
// decoded while it is read, so neither the body nor the audio is held whole. The rest of the body (small)
// is kept, the audio's string left empty, up to limits.Rest bytes (0: no bound), and Response decodes it
// as DecodeResponse does. Format is the inlineData's media type where it comes before the data (the
// documented examples do not show the members' order: where the data comes first, Format has only the
// asked format, and Response the media type), filled from the asked format (ctx.Request).
func (codec) NewAudioBodyReader(r io.Reader, ctx wire.StreamContext, limits wire.BodyLimits) wire.AudioBodyReader {
	return &bodyReader{s: wire.NewJSONReader(r, Name), asked: askedFormat(ctx), limit: limits.Rest}
}

// audioPath is where an answer's audio is: candidates[].content.parts[].inlineData.data.
var audioPath = [...]string{"candidates", "[]", "content", "parts", "[]", "inlineData", "data"}

type level struct{ obj, first bool }

type bodyReader struct {
	s       *wire.JSONReader
	asked   neutral.AudioFormat
	limit   int64
	kept    []byte
	stack   []level
	path    []string // the names the open containers below the top were entered by ("[]" for an element)
	started bool
	inAudio bool
	done    bool
	audios  int
	mime    string
	carry   [4]byte
	nc      int
	out     []byte
	pend    int
	err     error
}

func (b *bodyReader) fail(err error) error {
	if b.err == nil {
		b.err = err
	}
	return b.err
}

// onPath reports whether the containers entered and name lead toward the audio (all of audioPath when
// whole).
func (b *bodyReader) onPath(name string, whole bool) bool {
	n := len(b.path) + 1
	if n > len(audioPath) || whole && n != len(audioPath) {
		return false
	}
	for i, p := range b.path {
		if audioPath[i] != p {
			return false
		}
	}
	return audioPath[n-1] == name
}

// advance reads the body, keeping it, up to the next audio string (entered) or the body's end.
func (b *bodyReader) advance() error {
	s := b.s
	if !b.started {
		b.started = true
		if err := s.Expect('{'); err != nil {
			return b.fail(err)
		}
		b.kept = append(b.kept, '{')
		b.stack = append(b.stack, level{obj: true, first: true})
	}
	for !b.inAudio {
		if len(b.stack) == 0 {
			if err := s.End(); err != nil {
				return b.fail(err)
			}
			b.done = true
			return nil
		}
		top := &b.stack[len(b.stack)-1]
		closing := byte(']')
		if top.obj {
			closing = '}'
		}
		first := top.first
		more, err := s.More(closing, &top.first)
		if err != nil {
			return b.fail(err)
		}
		if !more {
			b.kept = append(b.kept, closing)
			b.stack = b.stack[:len(b.stack)-1]
			if len(b.path) > 0 && len(b.stack) > 0 {
				b.path = b.path[:len(b.path)-1]
			}
			continue
		}
		if !first {
			b.kept = append(b.kept, ',')
		}
		name := "[]"
		if top.obj {
			key, err := s.Key()
			if err != nil {
				return b.fail(err)
			}
			b.kept = wire.AppendJSONString(b.kept, key)
			b.kept = append(b.kept, ':')
			name = gc.Camel(string(key))
		}
		c, err := s.Peek()
		if err != nil {
			return b.fail(err)
		}
		switch {
		case c == '"' && b.onPath(name, true):
			if b.audios++; b.audios > 1 {
				return b.fail(errors.New(Name + ": an answer of several audio parts: not documented"))
			}
			if err := s.Expect('"'); err != nil {
				return b.fail(err)
			}
			b.kept = append(b.kept, `""`...)
			b.inAudio = true
			return nil
		case (c == '{' || c == '[') && b.onPath(name, false):
			if err := s.Expect(c); err != nil {
				return b.fail(err)
			}
			b.kept = append(b.kept, c)
			b.stack = append(b.stack, level{obj: c == '{', first: true})
			b.path = append(b.path, name)
			continue
		}
		at := len(b.kept)
		if b.kept, err = s.Raw(b.kept, b.limit); err != nil {
			return b.fail(err)
		}
		if name == "mimeType" && len(b.path) == len(audioPath)-1 && b.onPath("data", true) {
			b.mime, _ = jsonscan.String(b.kept[at:])
		}
	}
	return nil
}

// Read reads the audio's bytes, decoded.
func (b *bodyReader) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n := 0
	for n < len(p) {
		if b.pend < len(b.out) {
			k := copy(p[n:], b.out[b.pend:])
			b.pend += k
			n += k
			continue
		}
		if !b.inAudio {
			if n > 0 {
				return n, nil
			}
			if b.done {
				return 0, io.EOF
			}
			if err := b.advance(); err != nil {
				return 0, err
			}
			continue
		}
		chunk, _, end, err := b.s.StringChunk()
		if err != nil {
			return n, b.fail(err)
		}
		if end {
			b.inAudio = false
			if b.nc != 0 {
				return n, b.fail(fmt.Errorf("%s: inlineData.data: base64 cut inside a quantum", Name))
			}
			continue
		}
		if err := b.feed(chunk); err != nil {
			return n, b.fail(err)
		}
	}
	return n, nil
}

// feed decodes a piece of the audio's base64 into out, whole quanta at a time (a quantum split across
// pieces is carried).
func (b *bodyReader) feed(chunk []byte) error {
	b.out, b.pend = b.out[:0], 0
	slow := bytes.ContainsAny(chunk, "\r\n")
	for len(chunk) > 0 {
		if slow || b.nc > 0 || len(chunk) < 4 {
			c := chunk[0]
			chunk = chunk[1:]
			if c == '\r' || c == '\n' {
				continue
			}
			b.carry[b.nc] = c
			if b.nc++; b.nc == 4 {
				var err error
				if b.out, err = base64.StdEncoding.AppendDecode(b.out, b.carry[:]); err != nil {
					return fmt.Errorf("%s: inlineData.data: %w", Name, err)
				}
				b.nc = 0
			}
			continue
		}
		q := len(chunk) &^ 3
		var err error
		if b.out, err = base64.StdEncoding.AppendDecode(b.out, chunk[:q]); err != nil {
			return fmt.Errorf("%s: inlineData.data: %w", Name, err)
		}
		chunk = chunk[q:]
	}
	return nil
}

// Format is the audio's format as far as known before its first byte.
func (b *bodyReader) Format() (neutral.AudioFormat, error) {
	if b.err != nil {
		return neutral.AudioFormat{}, b.err
	}
	if !b.started {
		if err := b.advance(); err != nil {
			return neutral.AudioFormat{}, err
		}
	}
	if f, ok := formatOfMediaType(b.mime); ok {
		return f.Fill(b.asked), nil
	}
	return b.asked, nil
}

// Response reads the rest of the answer (audio not yet read passed over) and decodes it, with Audio.Data
// nil.
func (b *bodyReader) Response() (*neutral.SpeechResponse, error) {
	for !b.done {
		if b.err != nil {
			return nil, b.err
		}
		if b.inAudio {
			for {
				_, _, end, err := b.s.StringChunk()
				if err != nil {
					return nil, b.fail(err)
				}
				if end {
					break
				}
			}
			b.inAudio, b.nc, b.out, b.pend = false, 0, b.out[:0], 0
		}
		if err := b.advance(); err != nil {
			return nil, err
		}
	}
	resp, err := decodeResponse(b.kept, false)
	if err != nil {
		return nil, err
	}
	resp.Audio.Data = nil
	resp.Format = resp.Format.Fill(b.asked)
	return resp, nil
}
