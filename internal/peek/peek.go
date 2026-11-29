// Package peek reads what routing needs from a JSON request body without decoding it.
package peek

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"unsafe"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsonscan"
)

// Body reads the model and, when stream is set, the stream flag from a JSON request body's top-level
// members. It scans the whole top level, skipping over every other value (a megabyte of base64) without
// decoding or copying it, and refuses a body that names model or stream twice, or with an escaped key:
// upstream JSON decoders read such a body otherwise than a first match would (encoding/json takes the
// last), so routing and billing could disagree with what the upstream serves.
//
// The model shares memory with body where it has no escapes: body must not change while it is used.
func Body(body []byte, stream bool) (wire.Peek, error) {
	var r reader
	it := jsonscan.Open(body)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		if err := r.member(m.Key, stream, func() ([]byte, error) { return bytes.TrimSpace(body[m.Start:m.End]), nil }); err != nil {
			return r.p, err
		}
	}
	if err := it.Err(); err != nil {
		return r.p, fmt.Errorf("the body is not a JSON object: %w", err)
	}
	return r.p, nil
}

// MaxModelAt is the longest model value At reads: a value it copies out of the window.
const MaxModelAt = 4 << 10

// At reads what Body reads from a JSON body of size bytes read through src, a window at a time
// (jsonscan.Window): the same members, the same refusals, with every other value skipped as it streams
// by. The model is copied; a model value over MaxModelAt bytes is refused.
func At(src io.ReaderAt, size int64, stream bool) (wire.Peek, error) {
	w := jsonscan.NewWindow(src, size)
	defer w.Release()
	var r reader
	var buf []byte
	it := w.Members(0)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		err := r.member(m.Key, stream, func() ([]byte, error) {
			if m.End-m.Start > MaxModelAt {
				return nil, fmt.Errorf("a %s value over %d bytes", m.Name(), MaxModelAt)
			}
			var err error
			buf, err = w.Append(buf[:0], m.Start, m.End)
			return bytes.TrimSpace(buf), err
		})
		if err != nil {
			return r.p, err
		}
		if m.Is("model") {
			r.p.Model = strings.Clone(r.p.Model) // it may share buf, which the next value reuses
		}
	}
	if err := it.Err(); err != nil {
		return r.p, fmt.Errorf("the body is not a JSON object: %w", err)
	}
	return r.p, nil
}

// reader takes the top-level members in order.
type reader struct {
	p             wire.Peek
	model, stream bool
}

// member takes one member: its key as written and, for model and stream, its value (read only then).
func (r *reader) member(key []byte, stream bool, value func() ([]byte, error)) error {
	m := jsonscan.Member{Key: key}
	isModel, isStream := m.Is("model"), m.Is("stream")
	if !isModel && !isStream {
		return nil
	}
	if !m.Plain() {
		return errors.New("the body names model or stream with an escaped key")
	}
	switch {
	case isModel:
		if r.model {
			return errors.New("the body names model twice")
		}
		r.model = true
		v, err := value()
		if err != nil {
			return err
		}
		if jsonscan.IsNull(v) {
			return nil
		}
		s, ok := str(v)
		if !ok {
			return fmt.Errorf("model is not a string: %.64s", v)
		}
		r.p.Model = s
	case isStream:
		if r.stream {
			return errors.New("the body names stream twice")
		}
		r.stream = true
		if !stream {
			return nil
		}
		v, err := value()
		if err != nil {
			return err
		}
		switch string(v) {
		case "true":
			r.p.Stream = true
		case "false", "null":
		default:
			return fmt.Errorf("stream is not a boolean: %.64s", v)
		}
	}
	return nil
}

// str reads a JSON string, sharing v's memory where it has no escapes.
func str(v []byte) (string, bool) {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' && bytes.IndexByte(v, '\\') < 0 {
		if len(v) == 2 {
			return "", true
		}
		s := v[1 : len(v)-1]
		return unsafe.String(&s[0], len(s)), true
	}
	return jsonscan.String(v)
}
