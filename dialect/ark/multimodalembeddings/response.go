package multimodalembeddings

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"unsafe"

	"github.com/Bowl42/modelwire/dialect/ark/internal/arkusage"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// NewEmbeddingBodyReader reads an answer as it arrives: data.embedding (a JSON array of numbers, or the
// base64 of little-endian float32 values) decoded from the read buffer into a buffer the reader reuses,
// data.sparse_embedding into a []SparseValue; the members around data are kept for Response.
func (codec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return newBodyReader(r, limits)
}

// DecodeResponse reads an answer held whole (its records owned copies).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.EmbeddingResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	br := newBodyReader(bytes.NewReader(w.Body), wire.BodyLimits{})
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

const (
	atStart = iota
	inTop
	atEnd
)

type bodyReader struct {
	s       *wire.JSONReader
	limits  wire.BodyLimits
	stage   int
	first   bool
	rest    wire.MemberBuffer
	packing neutral.Packing
	seen    bool // data was read

	recs   [2]neutral.Vector
	nrec   int
	next   int
	floats []float32
	bytes  []byte
	sparse []neutral.SparseValue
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
			if string(key) == "data" {
				if c, err := s.Peek(); err != nil {
					return b.fail(err)
				} else if c == '{' {
					if b.seen {
						return b.fail(fmt.Errorf("%s response: data given twice", Name))
					}
					b.seen = true
					if err := b.readData(); err != nil {
						return b.fail(err)
					}
					if b.nrec > 0 {
						b.next = 1
						return &b.recs[0], nil
					}
					continue
				}
			}
			if err := b.rest.Add(s, key); err != nil {
				return b.fail(err)
			}
		}
	}
}

// readData reads the data object into its records: the dense vector, then the sparse one where there is
// one (in member order); multi_embedding and unknown members stay in the first record's Extra.
func (b *bodyReader) readData() error {
	s := b.s
	if err := s.Expect('{'); err != nil {
		return err
	}
	b.recs[0], b.recs[1] = neutral.Vector{}, neutral.Vector{}
	b.nrec = 0
	var extra map[string]json.RawMessage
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
		switch k := string(key); k {
		case "embedding":
			if b.has(neutral.VectorFloat) {
				return fmt.Errorf("%s response: data has two embeddings", Name)
			}
			c, err := s.Peek()
			if err != nil {
				return err
			}
			v := neutral.Vector{Type: neutral.VectorFloat}
			if c == '"' {
				b.packing = neutral.PackBase64
				if b.bytes, err = s.Base64(b.bytes, b.limits.Record); err != nil {
					return err
				}
				if len(b.bytes)%4 != 0 {
					return fmt.Errorf("%s response: %d bytes of base64 are not float32 values", Name, len(b.bytes))
				}
				b.bytes = wire.Fit(b.bytes)
				v.Float = wire.LittleEndianFloats(b.bytes)
			} else {
				b.packing = neutral.PackJSON
				if b.floats, err = s.Floats(b.floats, b.limits.Record); err != nil {
					return err
				}
				b.floats = wire.Fit(b.floats)
				v.Float = b.floats
			}
			v.Dimensions = len(v.Float)
			b.recs[b.nrec] = v
			b.nrec++
		case "sparse_embedding":
			if b.has(neutral.VectorSparse) {
				return fmt.Errorf("%s response: data has two sparse embeddings", Name)
			}
			if err := b.readSparse(); err != nil {
				return err
			}
			b.recs[b.nrec] = neutral.Vector{Type: neutral.VectorSparse, Sparse: b.sparse}
			b.nrec++
		default:
			limit := b.limits.Rest
			if k == "multi_embedding" {
				limit = int64(b.limits.Record)
				if limit <= 0 {
					limit = wire.DefaultMaxEvent
				}
			}
			if b.scr, err = s.Raw(b.scr[:0], limit); err != nil {
				return err
			}
			if k == "object" && string(b.scr) == `"embedding"` {
				continue
			}
			if !json.Valid(b.scr) {
				return fmt.Errorf("%s response: data.%s is not JSON", Name, k)
			}
			if extra == nil {
				extra = map[string]json.RawMessage{}
			}
			extra[k] = append(json.RawMessage(nil), b.scr...)
		}
	}
	if b.nrec == 0 {
		if extra != nil {
			return fmt.Errorf("%s response: data has no embedding", Name)
		}
		return nil
	}
	for k, v := range extra {
		b.recs[0].Extra.Set(Name, k, v)
	}
	return nil
}

func (b *bodyReader) has(t neutral.VectorType) bool {
	for i := range b.nrec {
		if b.recs[i].Type == t {
			return true
		}
	}
	return false
}

// readSparse reads data.sparse_embedding, [{"index", "value"}], into b.sparse.
func (b *bodyReader) readSparse() error {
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
					return fmt.Errorf("%s response: sparse index %s", Name, b.scr)
				}
				v.Index = n
			case "value":
				x, err := strconv.ParseFloat(unsafe.String(unsafe.SliceData(b.scr), len(b.scr)), 32)
				if err != nil {
					return fmt.Errorf("%s response: sparse value %s", Name, b.scr)
				}
				v.Value = float32(x)
			default:
				return fmt.Errorf("%s response: a sparse entry member %q the page does not document", Name, key)
			}
		}
		b.sparse = append(b.sparse, v)
		if s.Offset()-start > int64(limit) {
			return fmt.Errorf("%s: %w: a record over %d bytes", Name, wire.ErrEventTooLarge, limit)
		}
	}
	b.sparse = wire.Fit(b.sparse)
	return nil
}

func (b *bodyReader) Response() (*neutral.EmbeddingResponse, error) {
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

// decodeRest reads the members around data: model, usage, and the others (id, created) in Extra; object
// list is the constant it is.
func decodeRest(body []byte, packing neutral.Packing) (*neutral.EmbeddingResponse, error) {
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.EmbeddingResponse{Model: o.String("model"), Packing: packing, Origin: Name}
	if string(o["object"]) == `"list"` {
		delete(o, "object")
	}
	if raw, ok := o.TakeRaw("usage"); ok && !jsonscan.IsNull(raw) {
		if r.Usage, err = decodeUsage(raw); err != nil {
			return nil, fmt.Errorf("%s response: usage: %w", Name, err)
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// DecodeUsage reads a usage object as the response decoder does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

// decodeUsage reads {prompt_tokens, prompt_tokens_details{image_tokens, text_tokens}, total_tokens}: a
// count that is not one is left out, named in Unread, and kept as it came in Extra (arkusage), the others
// read; other members stay in Extra. Only a usage that is not an object is an error.
func decodeUsage(raw []byte) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{Raw: raw}
	arkusage.Count(u, o, "prompt_tokens", "prompt_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	if det, ok := o.TakeRaw("prompt_tokens_details"); ok && !jsonscan.IsNull(det) {
		d, err := wirejson.Parse(det)
		if err != nil || det[0] != '{' {
			// holds no count that can be read: unread itself, kept as it came
			u.AddUnread("prompt_tokens_details", det, neutral.UsageCount{}) // stands for no count apart
			u.Extra.Set(Name, "prompt_tokens_details", det)
		} else {
			for _, k := range [...][2]string{{"text_tokens", "text"}, {"image_tokens", "image"}} {
				var n int
				if arkusage.Count(u, d, "prompt_tokens_details."+k[0], k[0], &n, neutral.CountIn(neutral.UsageInputByModality, k[1])) {
					if u.InputByModality == nil {
						u.InputByModality = map[string]int{}
					}
					u.InputByModality[k[1]] = n
				}
			}
			if len(d) > 0 {
				b, _ := json.Marshal(map[string]json.RawMessage(d))
				u.Extra.Set(Name, "prompt_tokens_details", b)
			}
		}
	}
	// total_tokens is no count of the neutral form: one that is not a count stays as it came
	if t, stated, ok := jsonscan.Count(o["total_tokens"]); ok {
		delete(o, "total_tokens")
		if stated && (t != u.InputTokens || len(u.Unread) > 0 || !u.Reported.Has(neutral.UsageInputTokens)) {
			u.Extra.Set(Name, "total_tokens", mediawire.JSON(t))
		}
	}
	mediawire.Keep(&u.Extra, Name, o.Rest())
	return u, nil
}

// EncodeResponse writes the one data object: the float record (packed as r.Packing says) and the sparse
// record of input 0; any other record, or more, is an error. What the dialect does not carry is reported
// to opt.Diag.
func (c codec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (codec) encodeResponse(r *neutral.EmbeddingResponse) (*wire.Response, error) {
	var dense, sparse *neutral.Vector
	for i := range r.Vectors {
		v := &r.Vectors[i]
		switch {
		case v.Input != 0:
			return nil, fmt.Errorf("%s: vectors[%d]: the API answers one input's vector, not input %d's", Name, i, v.Input)
		case v.Type == neutral.VectorFloat && dense == nil:
			dense = v
		case v.Type == neutral.VectorSparse && sparse == nil:
			sparse = v
		default:
			return nil, fmt.Errorf("%s: vectors[%d]: the API answers one float and one sparse vector, not this %s one", Name, i, v.Type)
		}
	}
	if dense == nil {
		return nil, fmt.Errorf("%s: the API answers a dense vector", Name)
	}
	var data []byte
	data = append(data, `{"embedding":`...)
	if r.Packing == neutral.PackBase64 {
		raw := wire.AppendLittleEndianFloats(nil, dense.Float)
		data = append(data, '"')
		data = base64.StdEncoding.AppendEncode(data, raw)
		data = append(data, '"')
	} else {
		var err error
		if data, err = appendFloats(data, dense.Float); err != nil {
			return nil, err
		}
	}
	if sparse != nil {
		data = append(data, `,"sparse_embedding":[`...)
		for n, x := range sparse.Sparse {
			if n > 0 {
				data = append(data, ',')
			}
			data = append(data, `{"index":`...)
			data = strconv.AppendInt(data, int64(x.Index), 10)
			data = append(data, `,"value":`...)
			var err error
			if data, err = appendFloat(data, x.Value); err != nil {
				return nil, err
			}
			data = append(data, '}')
		}
		data = append(data, ']')
	}
	kept := dense.Extra.Of(Name)
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range kept {
			if !wirejson.Private(k) && !yield(k) {
				return
			}
		}
	}) {
		data = append(data, ',')
		data = wire.AppendJSONString(data, []byte(k))
		data = append(data, ':')
		data = append(data, kept[k]...)
	}
	data = append(data, `,"object":"embedding"}`...)
	var b wirejson.Builder
	b.Set("data", json.RawMessage(data))
	if r.Model != "" {
		b.Set("model", r.Model)
	}
	b.Set("object", "list")
	if u := r.Usage; u != nil {
		var ub wirejson.Builder
		// the counts the usage states (arkusage.Stated); one unread is written again as it came (Extra)
		in, hasIn := arkusage.Stated(u, u.InputTokens, neutral.UsageInputTokens)
		if hasIn {
			ub.Set("prompt_tokens", in)
		}
		if raw := u.Extra.Of(Name)["prompt_tokens_details"]; len(u.InputByModality) == 0 && len(raw) > 0 && raw[0] != '{' {
			ub.Set("prompt_tokens_details", raw) // no object: written again as it came
		} else if len(u.InputByModality) > 0 || raw != nil {
			var d wirejson.Builder
			if n, ok := u.InputByModality["image"]; ok && n >= 0 {
				d.Set("image_tokens", n)
			}
			if n, ok := u.InputByModality["text"]; ok && n >= 0 {
				d.Set("text_tokens", n)
			}
			if raw, ok := u.Extra.Of(Name)["prompt_tokens_details"]; ok {
				if o, err := wirejson.Parse(raw); err == nil {
					d.Merge(o)
				}
			}
			ub.Set("prompt_tokens_details", json.RawMessage(d.Bytes()))
		}
		if _, ok := u.Extra.Of(Name)["total_tokens"]; !ok && hasIn && len(u.Unread) == 0 {
			ub.Set("total_tokens", in) // a total that came is written with the rest
		}
		rest := map[string]json.RawMessage{}
		for k, v := range u.Extra.Of(Name) {
			if k != "prompt_tokens_details" {
				rest[k] = v
			}
		}
		ub.Merge(rest)
		b.Set("usage", json.RawMessage(ub.Bytes()))
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return wire.JSONResponse(b.Bytes()), nil
}

func appendFloats(dst []byte, fs []float32) ([]byte, error) {
	dst = append(dst, '[')
	for i, f := range fs {
		if i > 0 {
			dst = append(dst, ',')
		}
		var err error
		if dst, err = appendFloat(dst, f); err != nil {
			return nil, err
		}
	}
	return append(dst, ']'), nil
}

func appendFloat(dst []byte, f float32) ([]byte, error) {
	if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
		return nil, fmt.Errorf("%s: %v is not a JSON number", Name, f)
	}
	return strconv.AppendFloat(dst, float64(f), 'g', -1, 32), nil
}

// ---------------------------------------------------------------- passthrough

// Patching (wire.BodyPatcher): the answer's model, id and usage.
var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{"prompt_tokens": patch.Leaf,
	"prompt_tokens_details": patch.Leaf, "total_tokens": patch.Leaf}}

var responseShape = patch.Obj(patch.KindResponse, []string{"created", "data", "object"}, map[string]*patch.Shape{
	"model": {Role: patch.Model}, "id": {Role: patch.ID}, "usage": usageShape,
})

func spec() *patch.Spec {
	return patch.Cached(Name, func() *patch.Spec {
		return &patch.Spec{Body: responseShape, UsageAt: "usage", DecodeUsage: decodeUsage,
			// data, which every answer carries (the reference in multimodalembeddings.go)
			Identity: []patch.Ident{patch.Is("data")}}
	})
}

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec().PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec().ScanBody(body) }

func (codec) ReportsModel() bool { return true }

func (codec) BodyReasoning(body []byte) (bool, error) { return false, nil }
