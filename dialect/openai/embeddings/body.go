package embeddings

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// NewEmbeddingBodyReader reads a response body as it arrives, one data item at a time: its embedding,
// a JSON array of numbers or the base64 of little-endian float32 values, is decoded straight from the
// read buffer into a []float32 the reader reuses, so that reading allocates per body, not per record.
// The members around data (model, usage, ...) are kept for Response.
func (codec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return newBodyReader(r, limits)
}

// The places the reader can be in the body.
const (
	atStart = iota
	inTop   // the top-level object
	inData  // the data array
	atEnd
)

type bodyReader struct {
	s       *wire.JSONReader
	limits  wire.BodyLimits
	stage   int
	first   bool
	item    int // the data items read
	rest    wire.MemberBuffer
	packing neutral.Packing

	v      neutral.Vector
	floats []float32 // the payload of a record of numbers
	bytes  []byte    // the payload of a base64 record, viewed as floats
	scr    []byte
	err    error
	resp   *neutral.EmbeddingResponse
}

func newBodyReader(r io.Reader, limits wire.BodyLimits) *bodyReader {
	return &bodyReader{s: wire.NewJSONReader(r, Name), limits: limits, rest: wire.NewMemberBuffer(limits.Rest)}
}

func (b *bodyReader) fail(err error) (*neutral.Vector, error) {
	b.err = err
	return nil, err
}

func (b *bodyReader) Next() (*neutral.Vector, error) {
	if b.err != nil {
		return nil, b.err
	}
	s := b.s
	for {
		switch b.stage {
		case atEnd:
			return nil, io.EOF
		case atStart:
			if err := s.Expect('{'); err != nil {
				return b.fail(err)
			}
			b.stage, b.first = inTop, true
		case inTop:
			more, err := s.More('}', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				if err := s.End(); err != nil {
					return b.fail(err)
				}
				b.stage = atEnd
				continue
			}
			key, err := s.Key()
			if err != nil {
				return b.fail(err)
			}
			if string(key) == "data" {
				if err := s.Expect('['); err != nil {
					return b.fail(err)
				}
				b.stage, b.first = inData, true
				continue
			}
			if err := b.rest.Add(s, key); err != nil {
				return b.fail(err)
			}
		case inData:
			more, err := s.More(']', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				b.stage, b.first = inTop, false
				continue
			}
			if err := b.record(); err != nil {
				return b.fail(err)
			}
			return &b.v, nil
		}
	}
}

// record reads one data item into b.v. The index may come after the embedding (the reference's sample
// writes object, embedding, index), so the record is complete at the item's end; without an index, it
// is the item's position.
func (b *bodyReader) record() error {
	s := b.s
	if err := s.Expect('{'); err != nil {
		return err
	}
	b.v = neutral.Vector{Input: b.item, Type: neutral.VectorFloat}
	have := false
	first := true
	for {
		more, err := s.More('}', &first)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		key, err := s.Key()
		if err != nil {
			return err
		}
		switch string(key) {
		case "embedding":
			if have {
				return fmt.Errorf("%s response: data[%d] has two embeddings", Name, b.item)
			}
			have = true
			c, err := s.Peek()
			if err != nil {
				return err
			}
			p := neutral.PackJSON
			if c == '"' {
				p = neutral.PackBase64
				if b.bytes, err = s.Base64(b.bytes, b.limits.Record); err != nil {
					return err
				}
				if len(b.bytes)%4 != 0 {
					return fmt.Errorf("%s response: data[%d]: %d bytes of base64 are not float32 values", Name, b.item, len(b.bytes))
				}
				b.bytes = wire.Fit(b.bytes)
				b.v.Float = wire.LittleEndianFloats(b.bytes)
			} else {
				if b.floats, err = s.Floats(b.floats, b.limits.Record); err != nil {
					return err
				}
				b.floats = wire.Fit(b.floats)
				b.v.Float = b.floats
			}
			if b.packing != "" && b.packing != p {
				return fmt.Errorf("%s response: data[%d] is packed as %s, the items before as %s", Name, b.item, p, b.packing)
			}
			b.packing = p
		case "index":
			if b.scr, err = s.Raw(b.scr[:0], 32); err != nil {
				return err
			}
			n, ok := jsonscan.Int(b.scr)
			if !ok || n < 0 {
				return fmt.Errorf("%s response: data[%d]: index %s", Name, b.item, b.scr)
			}
			b.v.Input = n
		default:
			// the key stays the reader's until its next Key
			if b.scr, err = s.Raw(b.scr[:0], b.limits.Rest); err != nil {
				return err
			}
			if string(key) == "object" && string(b.scr) == `"embedding"` {
				continue
			}
			if !json.Valid(b.scr) {
				return fmt.Errorf("%s response: data[%d].%s is not JSON", Name, b.item, key)
			}
			b.v.Extra.Set(Name, string(key), append(json.RawMessage(nil), b.scr...))
		}
	}
	if !have {
		return fmt.Errorf("%s response: data[%d] has no embedding", Name, b.item)
	}
	b.v.Dimensions = len(b.v.Float)
	b.item++
	return nil
}

func (b *bodyReader) Response() (*neutral.EmbeddingResponse, error) {
	if b.resp != nil {
		return b.resp, nil
	}
	for {
		_, err := b.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	rest, err := b.rest.Object()
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r, err := decodeRest(rest, b.packing)
	if err != nil {
		return nil, err
	}
	b.resp = r
	return r, nil
}
