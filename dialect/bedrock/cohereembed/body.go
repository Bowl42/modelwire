package cohereembed

import (
	"fmt"
	"io"
	"unsafe"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// NewEmbeddingBodyReader reads a response body as it arrives, one vector at a time, in the body's order:
// in the by-type form, every input's vector of the first type, then of the next. Each vector is decoded
// from the read buffer into a slice the reader reuses (one per element type), so that reading allocates
// per body, not per record. The other members (id, response_type, the echoed texts or inputs) and the
// lists of types whose shape is not documented (uint8, binary, ubinary, any other) are kept for
// Response.
func (codec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return newBodyReader(r, limits)
}

// The places the reader can be in the body.
const (
	atStart = iota
	inTop   // the top-level object
	inList  // an array of vectors: embeddings (embeddings_floats), or one type's (embeddings_by_type)
	inTypes // the object of embeddings by type
	atEnd
)

type bodyReader struct {
	s      *wire.JSONReader
	limits wire.BodyLimits
	stage  int
	first  bool
	byType bool               // the list being read is one type's, in the embeddings object
	typ    neutral.VectorType // the type of the list being read
	input  int                // the vectors of the list read so far
	seen   map[neutral.VectorType]bool
	rest   wire.MemberBuffer
	kept   wire.MemberBuffer // embeddings_by_type lists of undocumented types
	nKept  int
	found  bool // the body has embeddings

	v      neutral.Vector
	floats []float32
	bytes  []byte
	err    error
	resp   *neutral.EmbeddingResponse
}

func newBodyReader(r io.Reader, limits wire.BodyLimits) *bodyReader {
	return &bodyReader{s: wire.NewJSONReader(r, Name), limits: limits, rest: wire.NewMemberBuffer(limits.Rest), kept: wire.NewMemberBuffer(limits.Rest)}
}

func (b *bodyReader) fail(err error) (*neutral.Vector, error) {
	b.err = err
	return nil, err
}

// typeOf is the vector type of a key of embeddings_by_type whose shape the pages show (float, int8).
func typeOf(key []byte) (neutral.VectorType, bool) {
	switch string(key) {
	case "float":
		return neutral.VectorFloat, true
	case "int8":
		return neutral.VectorInt8, true
	}
	return "", false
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
				if !b.found {
					return b.fail(fmt.Errorf("%s response: no embeddings", Name))
				}
				b.stage = atEnd
				continue
			}
			key, err := s.Key()
			if err != nil {
				return b.fail(err)
			}
			if string(key) != "embeddings" {
				if err := b.rest.Add(s, key); err != nil {
					return b.fail(err)
				}
				continue
			}
			if b.found {
				return b.fail(fmt.Errorf("%s response: embeddings twice", Name))
			}
			b.found = true
			c, err := s.Peek()
			if err != nil {
				return b.fail(err)
			}
			switch c {
			case '[': // embeddings_floats
				s.Expect('[')
				b.stage, b.first, b.byType, b.typ, b.input = inList, true, false, neutral.VectorFloat, 0
			case '{': // embeddings_by_type
				s.Expect('{')
				b.stage, b.first = inTypes, true
			default:
				return b.fail(fmt.Errorf("%s response: embeddings is neither an array nor an object", Name))
			}
		case inTypes:
			more, err := s.More('}', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				b.stage, b.first = inTop, false
				continue
			}
			key, err := s.Key()
			if err != nil {
				return b.fail(err)
			}
			t, ok := typeOf(key)
			if !ok {
				// not documented: kept as it came
				b.nKept++
				if err := b.kept.Add(s, key); err != nil {
					return b.fail(err)
				}
				continue
			}
			if b.seen[t] {
				return b.fail(fmt.Errorf("%s response: embeddings of type %s twice", Name, t))
			}
			if b.seen == nil {
				b.seen = map[neutral.VectorType]bool{}
			}
			b.seen[t] = true
			if err := s.Expect('['); err != nil {
				return b.fail(err)
			}
			b.stage, b.first, b.byType, b.typ, b.input = inList, true, true, t, 0
		case inList:
			more, err := s.More(']', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				if b.byType {
					b.stage, b.first = inTypes, false
				} else {
					b.stage, b.first = inTop, false
				}
				continue
			}
			if err := b.record(); err != nil {
				return b.fail(err)
			}
			return &b.v, nil
		}
	}
}

// record reads one vector of type b.typ into b.v.
func (b *bodyReader) record() error {
	s, limit := b.s, b.limits.Record
	b.v = neutral.Vector{Input: b.input, Type: b.typ}
	var err error
	if b.typ == neutral.VectorFloat {
		if b.floats, err = s.Floats(b.floats, limit); err != nil {
			return err
		}
		b.floats = wire.Fit(b.floats)
		b.v.Float, b.v.Dimensions = b.floats, len(b.floats)
		b.input++
		return nil
	}
	// int8
	if b.bytes, err = s.Ints(b.bytes, -128, 127, limit); err != nil {
		return err
	}
	b.bytes = wire.Fit(b.bytes)
	b.v.Int8, b.v.Dimensions = int8s(b.bytes), len(b.bytes)
	b.input++
	return nil
}

// int8s views bytes as int8 values, without copying.
func int8s(b []byte) []int8 {
	if cap(b) == 0 {
		return []int8{}
	}
	return unsafe.Slice((*int8)(unsafe.Pointer(unsafe.SliceData(b))), cap(b))[:len(b)]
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
	var kept []byte
	if b.nKept > 0 {
		if kept, err = b.kept.Object(); err != nil {
			return nil, fmt.Errorf("%s response: embeddings: %w", Name, err)
		}
	}
	r, err := decodeRest(rest, kept)
	if err != nil {
		return nil, err
	}
	b.resp = r
	return r, nil
}
