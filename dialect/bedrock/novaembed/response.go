package novaembed

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/embedwire"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// embeddingTypes are the embeddingType words and the modalities they name.
var embeddingTypes = [...]struct{ wire, modality string }{{"TEXT", "text"}, {"IMAGE", "image"}, {"VIDEO", "video"}, {"AUDIO", "audio"},
	{"AUDIO_VIDEO_COMBINED", "fusion"}}

const (
	memberEmbeddings = "embeddings"
	memberEmbedding  = "embedding"
	memberType       = "embeddingType"
	memberTruncated  = "truncatedCharLength"
	memberARN        = "invocationArn"
)

// DecodeResponse reads an InvokeModel answer (its records owned copies), or a StartAsyncInvoke or
// GetAsyncInvoke answer (the job).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.EmbeddingResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	if _, ok := jsonscan.Find(w.Body, memberARN); ok {
		return decodeJob(w.Body)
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
	if r.Job == nil {
		r.Vectors = vs
	}
	return r, nil
}

func decodeJob(body []byte) (*neutral.EmbeddingResponse, error) {
	j, err := runtime.DecodeAsyncJob(body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.EmbeddingResponse{Origin: Name}
	job := runtime.JobOf(Name, j, &r.Extra)
	r.Job = &job
	return r, nil
}

// EncodeResponse writes the job, or the records of input 0 as embeddings. What the body has no place for
// (other records, usage) is reported by Unread.
func (c codec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (codec) encodeResponse(r *neutral.EmbeddingResponse) (*wire.Response, error) {
	if r.Job != nil {
		if r.Job.ID == "" {
			return nil, fmt.Errorf("%s: an asynchronous invocation is named by its ARN; the job has no id", Name)
		}
		return wire.JSONResponse(runtime.EncodeAsyncJob(runtime.AsyncOf(Name, *r.Job, r.Extra, r.Origin))), nil
	}
	list := []json.RawMessage{}
	for i := range r.Vectors {
		v := &r.Vectors[i]
		if v.Type != neutral.VectorFloat || v.Input != 0 {
			continue
		}
		x := v.Extra.Of(Name)
		var b wirejson.Builder
		switch t := typeWord(v.Modality); {
		case t != "":
			b.Set(memberType, t)
		case x[memberType] != nil:
			b.Set(memberType, x[memberType])
		default:
			return nil, fmt.Errorf("%s: vectors[%d] names no modality, which embeddingType requires", Name, i)
		}
		b.Set(memberEmbedding, nonNil(v.Float))
		if t := x[memberTruncated]; t != nil {
			b.Set(memberTruncated, t)
		}
		for _, k := range wire.SortedKeys(x) {
			if !wirejson.Private(k) && k != memberType && k != memberTruncated {
				b.Set(k, x[k])
			}
		}
		list = append(list, b.Bytes())
	}
	var b wirejson.Builder
	b.Set(memberEmbeddings, list)
	x := r.Extra.Of(Name)
	for _, k := range wire.SortedKeys(x) {
		if !wirejson.Private(k) {
			b.Set(k, x[k])
		}
	}
	return wire.JSONResponse(b.Bytes()), nil
}

func typeWord(modality string) string {
	for _, t := range embeddingTypes {
		if t.modality == modality {
			return t.wire
		}
	}
	return ""
}

func nonNil(v []float32) []float32 {
	if v == nil {
		return []float32{}
	}
	return v
}

// ---------------------------------------------------------------- reading answers as they arrive

// NewEmbeddingBodyReader reads an InvokeModel answer as it arrives, one record per element of embeddings
// (two for a video embedded AUDIO_VIDEO_SEPARATE), each vector into a buffer the reader reuses. A job
// answer read so gives no records and its job in Response.
func (codec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return newBodyReader(r, limits)
}

const (
	atStart = iota
	inTop
	inList
	atEnd
)

type bodyReader struct {
	s      *wire.JSONReader
	limits wire.BodyLimits
	stage  int
	first  bool
	found  bool
	rest   wire.MemberBuffer
	word   []byte

	v      neutral.Vector
	floats []float32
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
			if string(key) != memberEmbeddings {
				if err := b.rest.Add(s, key); err != nil {
					return b.fail(err)
				}
				continue
			}
			if b.found {
				return b.fail(fmt.Errorf("%s response: embeddings twice", Name))
			}
			b.found = true
			if err := s.Expect('['); err != nil {
				return b.fail(err)
			}
			b.stage, b.first = inList, true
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

// record reads one element of embeddings into b.v.
func (b *bodyReader) record() error {
	s := b.s
	b.v = neutral.Vector{Type: neutral.VectorFloat}
	if err := s.Expect('{'); err != nil {
		return err
	}
	first, gotVector, gotType := true, false, false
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
		case memberEmbedding:
			if gotVector {
				return fmt.Errorf("%s response: embedding twice in a record", Name)
			}
			gotVector = true
			if b.floats, err = s.Floats(b.floats, b.limits.Record); err != nil {
				return err
			}
			b.floats = wire.Fit(b.floats)
			b.v.Float, b.v.Dimensions = b.floats, len(b.floats)
		case memberType:
			if gotType {
				return fmt.Errorf("%s response: embeddingType twice in a record", Name)
			}
			gotType = true
			if b.word, err = s.Raw(b.word[:0], 256); err != nil {
				return err
			}
			known := false
			for _, t := range embeddingTypes {
				if len(b.word) == len(t.wire)+2 && string(b.word[1:len(b.word)-1]) == t.wire {
					b.v.Modality, known = t.modality, true
				}
			}
			if !known { // a type the schema does not list: kept as it came
				b.v.Extra.Set(Name, memberType, append(json.RawMessage(nil), b.word...))
			}
		default:
			raw, err := s.Raw(nil, int64(b.limits.Record))
			if err != nil {
				return err
			}
			if !json.Valid(raw) {
				return fmt.Errorf("%s response: %s is not JSON", Name, key)
			}
			if string(key) == memberTruncated {
				t := true
				b.v.Truncated = &t
			}
			if b.v.Extra.Of(Name)[string(key)] != nil {
				return fmt.Errorf("%s response: %s twice in a record", Name, key)
			}
			b.v.Extra.Set(Name, string(key), raw)
		}
	}
	if !gotVector {
		return fmt.Errorf("%s response: a record without embedding", Name)
	}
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
	o, err := embedwire.Object(Name, "response", rest)
	if err != nil {
		return nil, err
	}
	var r *neutral.EmbeddingResponse
	switch _, job := o[memberARN]; {
	case job && !b.found:
		if r, err = decodeJob(rest); err != nil {
			return nil, err
		}
	case !b.found:
		return nil, fmt.Errorf("%s response: no embeddings", Name)
	default:
		r = &neutral.EmbeddingResponse{Packing: neutral.PackJSON, Origin: Name}
		mediawire.Keep(&r.Extra, Name, o.Rest())
	}
	b.resp = r
	return r, nil
}
