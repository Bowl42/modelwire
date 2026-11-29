package embedwire

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The places a body reader can be in the body.
const (
	atStart = iota
	inTop
	inList
	atEnd
)

// ListMark is the private marker ("@" + ListMark in Extra) of an answer read from a list of embeddings
// (batchEmbedContents' embeddings), so that it is written as one again.
const ListMark = "list"

// BodyReader reads an EmbedContentResponse ({embedding, usageMetadata}) or a BatchEmbedContentsResponse
// ({embeddings: [...], usageMetadata}) as it arrives, one ContentEmbedding at a time: its values are
// decoded from the read buffer into a []float32 the reader reuses. The members around the embeddings are
// kept for Response.
type BodyReader struct {
	origin string
	s      *wire.JSONReader
	limits wire.BodyLimits
	stage  int
	first  bool
	item   int
	list   bool
	rest   wire.MemberBuffer

	v      neutral.Vector
	floats []float32
	scr    []byte
	err    error
	resp   *neutral.EmbeddingResponse
}

// NewBodyReader reads r; origin names the dialect (errors, Extra).
func NewBodyReader(r io.Reader, origin string, limits wire.BodyLimits) *BodyReader {
	return &BodyReader{origin: origin, s: wire.NewJSONReader(r, origin), limits: limits, rest: wire.NewMemberBuffer(limits.Rest)}
}

func (b *BodyReader) fail(err error) (*neutral.Vector, error) {
	b.err = err
	return nil, err
}

// Next returns the next record; io.EOF after the last.
func (b *BodyReader) Next() (*neutral.Vector, error) {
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
			switch string(key) {
			case "embedding":
				if b.item > 0 || b.list {
					return b.fail(fmt.Errorf("%s response: an embedding beside other embeddings", b.origin))
				}
				c, err := s.Peek()
				if err != nil {
					return b.fail(err)
				}
				if c == 'n' { // null: no embedding
					if b.scr, err = s.Raw(b.scr[:0], 8); err != nil {
						return b.fail(err)
					}
					continue
				}
				if err := b.record(); err != nil {
					return b.fail(err)
				}
				return &b.v, nil
			case "embeddings":
				if b.item > 0 || b.list {
					return b.fail(fmt.Errorf("%s response: embeddings beside other embeddings", b.origin))
				}
				b.list = true
				if err := s.Expect('['); err != nil {
					return b.fail(err)
				}
				b.stage, b.first = inList, true
			default:
				if err := b.rest.Add(s, key); err != nil {
					return b.fail(err)
				}
			}
		case inList:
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

// record reads one ContentEmbedding into b.v: values, its other members (shape) in the vector's Extra.
func (b *BodyReader) record() error {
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
		if string(key) == "values" {
			if have {
				return fmt.Errorf("%s response: embedding %d names values twice", b.origin, b.item)
			}
			have = true
			if b.floats, err = s.Floats(b.floats, b.limits.Record); err != nil {
				return err
			}
			b.floats = wire.Fit(b.floats)
			b.v.Float = b.floats
			continue
		}
		name := string(key)
		if b.scr, err = s.Raw(b.scr[:0], b.limits.Rest); err != nil {
			return err
		}
		if !json.Valid(b.scr) {
			return fmt.Errorf("%s response: embedding %d: %s is not JSON", b.origin, b.item, name)
		}
		b.v.Extra.Set(b.origin, name, append(json.RawMessage(nil), b.scr...))
	}
	if !have {
		// "This is for 3P users only and will not be populated for 1P calls": an embedding without values
		b.v.Float = b.floats[:0]
	}
	b.v.Dimensions = len(b.v.Float)
	b.item++
	return nil
}

// Response is the rest of the answer once the records are read (read to the end where they are not).
func (b *BodyReader) Response() (*neutral.EmbeddingResponse, error) {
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
		return nil, fmt.Errorf("%s response: %w", b.origin, err)
	}
	r, err := ReadRest(rest, b.origin)
	if err != nil {
		return nil, err
	}
	if b.list {
		r.Extra.Set(b.origin, "@"+ListMark, json.RawMessage("true"))
	}
	b.resp = r
	return r, nil
}

// ReadRest reads the members of an answer but its embeddings: usageMetadata, the others kept.
func ReadRest(body []byte, origin string) (*neutral.EmbeddingResponse, error) {
	o, err := gc.Parse(body, origin+" response")
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingResponse{Packing: neutral.PackJSON, Origin: origin}
	if raw, ok := o.Take("usageMetadata"); ok {
		if r.Usage, err = ReadUsage(raw, origin); err != nil {
			return nil, fmt.Errorf("%s response: %w", origin, err)
		}
	}
	for k, v := range o.Rest() {
		r.Extra.Set(origin, k, v)
	}
	return r, nil
}

// ReadAll reads a whole answer with a BodyReader: every record an owned copy.
func ReadAll(br *BodyReader) (*neutral.EmbeddingResponse, error) {
	var vs []neutral.Vector
	for {
		v, err := br.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		vs = append(vs, v.Clone())
	}
	r, err := br.Response()
	if err != nil {
		return nil, err
	}
	r.Vectors = vs
	if r.Vectors == nil {
		r.Vectors = []neutral.Vector{}
	}
	return r, nil
}

// AppendEmbedding appends a ContentEmbedding of a float vector: values, then the vector's kept members.
func AppendEmbedding(dst []byte, v *neutral.Vector, origin string) []byte {
	w := gc.WriterOn(dst)
	w.S(`{"values":[`)
	for i, f := range v.Float {
		if i > 0 {
			w.S(",")
		}
		w.Float32(f)
	}
	w.S("]")
	w.Merge(v.Extra.Of(origin), "values")
	w.S("}")
	return w.Bytes()
}

// IsNull reports whether a raw value is null or absent.
func IsNull(v []byte) bool { return jsonscan.IsNull(v) }
