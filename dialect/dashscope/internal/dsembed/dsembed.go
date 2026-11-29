// Package dsembed is what the DashScope embedding codecs (dashscope.text_embedding,
// dashscope.multimodal_embedding) share: their answer, {"output": {"embeddings": [...]}, "usage", "request_id"},
// read one vector record at a time (wire.EmbeddingBodies) and written back, and the strict reading of a
// native request envelope (a member named twice is an error).
//
// An item of output.embeddings gives one record per vector it carries, in the item's member order: its
// embedding (a dense float vector) and, on the text endpoint, its sparse_embedding (entries {index, value,
// token}). Its position in the input is index (the multimodal endpoint, and the text endpoint's pages) or
// text_index (the text endpoint's wire, as the official SDKs read it); its type (multimodal) says what it
// embeds. Sources: see the codecs' package docs.
package dsembed

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"unsafe"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Index names of an item's position.
const (
	Index     = "index"
	TextIndex = "text_index"
)

// Rest is what a codec makes of an answer's members besides the records: top holds the top-level members
// but output, out the members of output but embeddings, each as one JSON object; index is the name the
// items gave their position ("" where there were none).
type Rest func(top, out []byte, index string) (*neutral.EmbeddingResponse, error)

// The places the reader can be in the body.
const (
	atStart = iota
	inTop
	inOutput
	inItems
	atEnd
)

// Reader reads one answer as it arrives (wire.EmbeddingBodyReader).
type Reader struct {
	s      *wire.JSONReader
	origin string
	limits wire.BodyLimits
	rest   Rest
	stage  int
	first  bool
	top    wire.MemberBuffer
	out    wire.MemberBuffer
	item   int    // the items read
	index  string // the name of the items' position

	recs   [2]neutral.Vector
	nrec   int
	next   int
	floats []float32
	sparse []neutral.SparseValue
	scr    []byte
	err    error
	resp   *neutral.EmbeddingResponse
}

// NewReader reads r for the dialect origin; rest makes the response of the members around the records.
func NewReader(r io.Reader, origin string, limits wire.BodyLimits, rest Rest) *Reader {
	return &Reader{s: wire.NewJSONReader(r, origin), origin: origin, limits: limits, rest: rest,
		top: wire.NewMemberBuffer(limits.Rest), out: wire.NewMemberBuffer(limits.Rest)}
}

func (b *Reader) fail(err error) (*neutral.Vector, error) {
	b.err = err
	return nil, err
}

// Next returns the next record (valid until the next call); io.EOF after the last.
func (b *Reader) Next() (*neutral.Vector, error) {
	if b.err != nil {
		return nil, b.err
	}
	if b.next < b.nrec {
		b.next++
		return &b.recs[b.next-1], nil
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
			if string(key) == "output" {
				if c, err := s.Peek(); err != nil {
					return b.fail(err)
				} else if c == '{' {
					s.Expect('{')
					b.stage, b.first = inOutput, true
					continue
				}
			}
			if err := b.top.Add(s, key); err != nil {
				return b.fail(err)
			}
		case inOutput:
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
			if string(key) == "embeddings" {
				if c, err := s.Peek(); err != nil {
					return b.fail(err)
				} else if c == '[' {
					s.Expect('[')
					b.stage, b.first = inItems, true
					continue
				}
			}
			if err := b.out.Add(s, key); err != nil {
				return b.fail(err)
			}
		case inItems:
			more, err := s.More(']', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				b.stage, b.first = inOutput, false
				continue
			}
			if err := b.readItem(); err != nil {
				return b.fail(err)
			}
			if b.nrec == 0 {
				continue // an item with no vector (a member the reader keeps on no record cannot occur: see readItem)
			}
			b.next = 1
			return &b.recs[0], nil
		}
	}
}

func (b *Reader) errorf(format string, a ...any) error {
	return fmt.Errorf("%s response: output.embeddings[%d]: %s", b.origin, b.item, fmt.Sprintf(format, a...))
}

// readItem reads one item of output.embeddings into its records, in member order.
func (b *Reader) readItem() error {
	s := b.s
	if err := s.Expect('{'); err != nil {
		return err
	}
	b.recs[0], b.recs[1] = neutral.Vector{}, neutral.Vector{}
	b.nrec, b.next = 0, 0
	input, haveIndex := b.item, ""
	modality, kind := "", ""
	var extra neutral.Extra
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
		case Index, TextIndex:
			name := Index
			if string(key) == TextIndex {
				name = TextIndex
			}
			if haveIndex != "" {
				return b.errorf("both %s and %s", haveIndex, name)
			}
			haveIndex = name
			if b.scr, err = s.Raw(b.scr[:0], 32); err != nil {
				return err
			}
			n, ok := jsonscan.Int(b.scr)
			if !ok || n < 0 {
				return b.errorf("%s %s", name, b.scr)
			}
			input = n
		case "embedding":
			if b.has(neutral.VectorFloat) {
				return b.errorf("two embeddings")
			}
			if b.floats, err = s.Floats(b.floats, b.limits.Record); err != nil {
				return err
			}
			b.floats = wire.Fit(b.floats)
			b.recs[b.nrec] = neutral.Vector{Type: neutral.VectorFloat, Float: b.floats, Dimensions: len(b.floats)}
			b.nrec++
		case "sparse_embedding":
			if b.has(neutral.VectorSparse) {
				return b.errorf("two sparse embeddings")
			}
			if err := b.readSparse(); err != nil {
				return err
			}
			b.recs[b.nrec] = neutral.Vector{Type: neutral.VectorSparse, Sparse: b.sparse}
			b.nrec++
		case "type":
			if b.scr, err = s.Raw(b.scr[:0], 256); err != nil {
				return err
			}
			t, ok := internType(b.scr)
			if !ok {
				return b.errorf("type %s", b.scr)
			}
			kind = t
			modality = Modality(kind)
		default:
			if b.scr, err = s.Raw(b.scr[:0], b.limits.Rest); err != nil {
				return err
			}
			if !json.Valid(b.scr) {
				return b.errorf("%s is not JSON", key)
			}
			extra.Set(b.origin, string(key), append(json.RawMessage(nil), b.scr...))
		}
	}
	if haveIndex != "" {
		if b.index != "" && b.index != haveIndex {
			return b.errorf("%s after items with %s", haveIndex, b.index)
		}
		b.index = haveIndex
	}
	if b.nrec == 0 {
		return b.errorf("no embedding")
	}
	for i := range b.nrec {
		r := &b.recs[i]
		r.Input, r.Modality = input, modality
		if kind != "" && kind != modality {
			r.Extra.Set(b.origin, "type", typeJSON(kind))
		}
	}
	if extra != nil {
		for k, v := range extra[b.origin] {
			b.recs[0].Extra.Set(b.origin, k, v)
		}
	}
	b.item++
	return nil
}

func (b *Reader) has(t neutral.VectorType) bool {
	for i := range b.nrec {
		if b.recs[i].Type == t {
			return true
		}
	}
	return false
}

// readSparse reads a sparse_embedding array, [{"index", "value", "token"}], into b.sparse.
func (b *Reader) readSparse() error {
	s := b.s
	limit := b.limits.Record
	if limit <= 0 {
		limit = wire.DefaultMaxEvent
	}
	start := s.Offset()
	b.sparse = b.sparse[:0]
	if err := s.Expect('['); err != nil {
		return err
	}
	first := true
	for {
		more, err := s.More(']', &first)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		if err := s.Expect('{'); err != nil {
			return err
		}
		var v neutral.SparseValue
		f := true
		for {
			more, err := s.More('}', &f)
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
			if b.scr, err = s.Raw(b.scr[:0], int64(limit)); err != nil {
				return err
			}
			switch string(key) {
			case "index":
				n, ok := jsonscan.Int(b.scr)
				if !ok || n < 0 {
					return b.errorf("sparse index %s", b.scr)
				}
				v.Index = n
			case "value":
				x, err := strconv.ParseFloat(unsafe.String(unsafe.SliceData(b.scr), len(b.scr)), 32)
				if err != nil {
					return b.errorf("sparse value %s", b.scr)
				}
				v.Value = float32(x)
			case "token":
				t, ok := jsonscan.String(b.scr)
				if !ok {
					return b.errorf("sparse token %s", b.scr)
				}
				v.Token = t
			default:
				return b.errorf("a sparse entry member %q the API does not document", key)
			}
		}
		b.sparse = append(b.sparse, v)
		if s.Offset()-start > int64(limit) {
			return fmt.Errorf("%s: %w: a record over %d bytes", b.origin, wire.ErrEventTooLarge, limit)
		}
	}
	b.sparse = wire.Fit(b.sparse)
	return nil
}

// Response is the rest of the answer (wire.EmbeddingBodyReader.Response).
func (b *Reader) Response() (*neutral.EmbeddingResponse, error) {
	if b.resp != nil {
		return b.resp, nil
	}
	if b.err != nil {
		return nil, b.err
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
	top, err := b.top.Object()
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", b.origin, err)
	}
	out, err := b.out.Object()
	if err != nil {
		return nil, fmt.Errorf("%s response: output: %w", b.origin, err)
	}
	r, err := b.rest(top, out, b.index)
	if err != nil {
		return nil, err
	}
	b.resp = r
	return r, nil
}

// Decode reads a whole answer with the reader: every record an owned copy.
func Decode(body []byte, origin string, rest Rest) (*neutral.EmbeddingResponse, error) {
	br := NewReader(bytes.NewReader(body), origin, wire.BodyLimits{}, rest)
	vs := []neutral.Vector{}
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
	return r, nil
}

// Modality is what an item's type says it embeds, as a neutral modality word: text, image and video as
// they are, multi_images (an image sequence) image, fusion (several contents fused) fusion; "" for vl
// (the qwen3-vl-embedding independent mode, which names no modality) and any other.
func Modality(t string) string {
	switch t {
	case "text", "image", "video", "fusion":
		return t
	case "multi_images":
		return "image"
	}
	return ""
}

// internType reads a type string: one of the documented words without allocating, any other as a new
// string.
func internType(raw []byte) (string, bool) {
	if len(raw) >= 2 && raw[0] == '"' {
		for _, k := range [...]string{"text", "image", "video", "fusion", "multi_images", "vl"} {
			if string(raw[1:len(raw)-1]) == k {
				return k, true
			}
		}
	}
	return jsonscan.String(raw)
}

func typeJSON(t string) json.RawMessage {
	b, _ := json.Marshal(t)
	return b
}
