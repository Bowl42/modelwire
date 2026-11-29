// Package titanembed holds the codecs of the Amazon Titan embedding bodies of Bedrock InvokeModel (POST
// model/{modelId}/invoke on bedrock-runtime): bedrock.titan_text_embeddings (Titan Text Embeddings G1 and
// V2) and bedrock.titan_multimodal_embeddings (Titan Multimodal Embeddings G1). Each body embeds one
// input; a request of several is inputs_unrepresentable (neutral.SplitEmbeddings(req, 1)).
//
// Sources (read 2026-11-20):
//   - https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-titan-embed-text.html: the V2
//     request {"inputText", "dimensions" (1024 default, 512, 256), "normalize" (default true),
//     "embeddingTypes" (["float"], ["binary"] or both; default float)}, the V2 answer {"embedding",
//     "inputTextTokenCount", "embeddingsByType"} ("embedding" absent when only binary is asked;
//     "embeddingsByType" always there, with "float" at least), the G1 request {"inputText"} and answer
//     {"embedding", "inputTextTokenCount"};
//   - https://docs.aws.amazon.com/bedrock/latest/userguide/titan-embedding-models.html: V2 takes up to
//     8,192 tokens or 50,000 characters (catalog facts, not checked here);
//   - https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-titan-embed-mm.html: the
//     request {"inputText", "inputImage" (base64), "embeddingConfig": {"outputEmbeddingLength": 256 | 384
//     | 1024 (default)}}, at least one input, both giving the average of the two vectors (one fused input
//     of two parts); the answer {"embedding", "inputTextTokenCount", "message"} (message: an error during
//     generation, kept in Extra);
//   - https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html: no request id
//     header is documented for the body.
//
// One float vector is one record (Input 0). Where a V2 answer carries it twice ("embedding" and
// "embeddingsByType.float") it is one record; a private marker remembers which members the answer had,
// so that the answer encodes back as it came. inputTextTokenCount is Usage.InputTokens; the count is a
// member of the body, not an object, so Usage.Raw is nil.
//
// Not documented: how a binary vector's integers carry its bits (the page shows "binary": [int,..] and
// nothing more: one integer per dimension or packed bytes, and in which bit order, is not stated). A
// request asking for binary vectors is therefore refused (value_unrepresentable): its answer cannot be
// read into packed bits without guessing. A "binary" list (or any other list but "float") in an answer's
// embeddingsByType is kept as it came, in Extra under "embeddingsByType", and written back by this
// dialect's encoder. Titan Multimodal names no image format on the wire: the API reads it from the bytes;
// a decoded image has no media type.
package titanembed

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/embedwire"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// The answer's members.
const (
	memberEmbedding = "embedding"
	memberByType    = "embeddingsByType"
	memberTokens    = "inputTextTokenCount"
	// formsMark is the private marker of the members an answer carried its float vector in.
	formsMark = "forms"
)

// The forms marker's values.
const (
	formEmbedding = "embedding"
	formByType    = "embeddingsByType"
	formBoth      = "embedding,embeddingsByType"
)

// ---------------------------------------------------------------- reading answers

// The places the reader can be in the body.
const (
	atStart = iota
	inTop
	inByType
	atEnd
)

// bodyReader reads a Titan answer as it arrives: the float vector into a buffer it reuses, the other
// members kept for Response.
type bodyReader struct {
	name string
	// answersByType: the dialect's answer has embeddingsByType (Titan Text V2); elsewhere a member of that
	// name is not a vector, and is kept as it came, as other members are
	answersByType bool
	s             *wire.JSONReader
	limits        wire.BodyLimits
	stage         int
	first         bool
	rest          wire.MemberBuffer // top-level members but the vector and the count
	kept          wire.MemberBuffer // embeddingsByType members but float
	nKept         int
	tokens        []byte // inputTextTokenCount as written

	embedding, byType, byTypeFloat bool // the members met
	emitted                        bool // the float record was given

	v       neutral.Vector
	floats  []float32
	scratch []float32
	err     error
	resp    *neutral.EmbeddingResponse
}

func newBodyReader(name string, answersByType bool, r io.Reader, limits wire.BodyLimits) *bodyReader {
	return &bodyReader{name: name, answersByType: answersByType, s: wire.NewJSONReader(r, name), limits: limits,
		rest: wire.NewMemberBuffer(limits.Rest), kept: wire.NewMemberBuffer(limits.Rest)}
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
			switch string(key) {
			case memberEmbedding:
				if b.embedding {
					return b.fail(fmt.Errorf("%s response: embedding twice", b.name))
				}
				b.embedding = true
				if v, err := b.float(); err != nil || v != nil {
					if err != nil {
						return b.fail(err)
					}
					return v, nil
				}
			case memberByType:
				if !b.answersByType {
					if err := b.rest.Add(s, key); err != nil {
						return b.fail(err)
					}
					continue
				}
				if b.byType {
					return b.fail(fmt.Errorf("%s response: embeddingsByType twice", b.name))
				}
				b.byType = true
				if err := s.Expect('{'); err != nil {
					return b.fail(err)
				}
				b.stage, b.first = inByType, true
			case memberTokens:
				if b.tokens != nil {
					return b.fail(fmt.Errorf("%s response: inputTextTokenCount twice", b.name))
				}
				if b.tokens, err = s.Raw(make([]byte, 0, 8), 64); err != nil {
					return b.fail(err)
				}
			default:
				if err := b.rest.Add(s, key); err != nil {
					return b.fail(err)
				}
			}
		case inByType:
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
			if string(key) != "float" {
				// not documented as anything but [int,..] (binary): kept as it came
				b.nKept++
				if err := b.kept.Add(s, key); err != nil {
					return b.fail(err)
				}
				continue
			}
			if b.byTypeFloat {
				return b.fail(fmt.Errorf("%s response: embeddingsByType.float twice", b.name))
			}
			b.byTypeFloat = true
			if v, err := b.float(); err != nil || v != nil {
				if err != nil {
					return b.fail(err)
				}
				return v, nil
			}
		}
	}
}

// float reads a float vector: the record, or nil where the answer gave it already (the same vector in
// its other member, read and passed over).
func (b *bodyReader) float() (*neutral.Vector, error) {
	var err error
	if b.emitted {
		b.scratch, err = b.s.Floats(b.scratch, b.limits.Record)
		b.scratch = wire.Fit(b.scratch)
		return nil, err
	}
	if b.floats, err = b.s.Floats(b.floats, b.limits.Record); err != nil {
		return nil, err
	}
	b.floats = wire.Fit(b.floats)
	b.emitted = true
	b.v = neutral.Vector{Type: neutral.VectorFloat, Dimensions: len(b.floats), Float: b.floats}
	return &b.v, nil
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
	if !b.embedding && !b.byType {
		return nil, fmt.Errorf("%s response: no embedding", b.name)
	}
	r := &neutral.EmbeddingResponse{Packing: neutral.PackJSON, Origin: b.name}
	rest, err := b.rest.Object()
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", b.name, err)
	}
	o, err := embedwire.Object(b.name, "response", rest)
	if err != nil {
		return nil, err
	}
	mediawire.Keep(&r.Extra, b.name, o.Rest())
	if b.nKept > 0 {
		kept, err := b.kept.Object()
		if err != nil {
			return nil, fmt.Errorf("%s response: embeddingsByType: %w", b.name, err)
		}
		if _, err := embedwire.Object(b.name, "response embeddingsByType", kept); err != nil {
			return nil, err
		}
		r.Extra.Set(b.name, memberByType, kept)
	}
	switch {
	case b.embedding && b.byType:
		mediawire.SetMark(&r.Extra, b.name, formsMark, formBoth)
	case b.byType:
		mediawire.SetMark(&r.Extra, b.name, formsMark, formByType)
	default:
		mediawire.SetMark(&r.Extra, b.name, formsMark, formEmbedding)
	}
	r.Usage = tokensUsage(b.tokens)
	b.resp = r
	return r, nil
}

// decodeResponse reads an answer held whole, with the reader: the record an owned copy.
func decodeResponse(name string, byType bool, w *wire.Response) (*neutral.EmbeddingResponse, error) {
	if w.Status >= 400 {
		return nil, runtime.DecodeError(name, w)
	}
	br := newBodyReader(name, byType, bytes.NewReader(w.Body), wire.BodyLimits{})
	vs := []neutral.Vector{}
	for {
		v, err := br.Next()
		if errors.Is(err, io.EOF) {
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

// ---------------------------------------------------------------- writing answers

// encodeResponse writes an answer: the float record of input 0 in the members the forms marker names
// ("embedding" where none is named), inputTextTokenCount from the usage, the kept members. What the body
// has no place for (other records, other counts) is reported by Unread.
func encodeResponse(name string, byType bool, r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	var float *neutral.Vector
	for i := range r.Vectors {
		if v := &r.Vectors[i]; v.Type == neutral.VectorFloat && v.Input == 0 {
			float = v
			break
		}
	}
	x := r.Extra.Of(name)
	if float == nil && (!byType || x[memberByType] == nil) {
		// the body carries its vector as embedding (or, on Titan Text, embeddingsByType): an answer with
		// neither has nothing to write there
		return nil, fmt.Errorf("%s: the answer has no float vector of input 0 to write as the body's embedding", name)
	}
	forms := mediawire.Mark(r.Extra, name, formsMark)
	if forms == "" || !byType && forms != formEmbedding {
		forms = formEmbedding
	}
	var b wirejson.Builder
	if float != nil && (forms == formEmbedding || forms == formBoth) {
		b.Set(memberEmbedding, floats(float.Float))
	}
	if u := r.Usage; u != nil {
		// stated, or as it came where it came as no count; never a count of 0 no one stated
		if v, ok := runtime.CountValue(u, memberTokens, u.InputTokens, neutral.CountOf(neutral.UsageInputTokens)); ok {
			b.Set(memberTokens, v)
		}
	}
	kept := x[memberByType]
	if byType && forms != formEmbedding || kept != nil {
		var e wirejson.Builder
		if kept != nil {
			o, err := embedwire.Object(name, "embeddingsByType", kept)
			if err != nil {
				return nil, err
			}
			for _, k := range wire.SortedKeys(o) {
				e.Set(k, o[k])
			}
		}
		if float != nil && forms != formEmbedding {
			e.Set("float", floats(float.Float))
		}
		b.Set(memberByType, &e)
	}
	for _, k := range wire.SortedKeys(x) {
		if !wirejson.Private(k) && k != memberByType {
			b.Set(k, x[k])
		}
	}
	w := wire.JSONResponse(b.Bytes())
	wire.Unread(name, r, w, func(w *wire.Response) (*neutral.EmbeddingResponse, error) { return decodeResponse(name, byType, w) }, opt)
	return w, nil
}

// floats is a vector as the body writes it: an array, never null.
func floats(v []float32) []float32 {
	if v == nil {
		return []float32{}
	}
	return v
}
