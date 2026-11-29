package predictembeddings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// NewEmbeddingBodyReader reads an answer as it arrives, one record at a time: each embedding (a JSON
// array of numbers) is decoded straight from the read buffer into a []float32 the reader reuses. Text
// predictions give one record each; multimodal predictions one per modality and video segment, in the
// body's order.
func (codec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return newBodyReader(r, limits)
}

// The places the reader can be in the body.
const (
	atStart = iota
	inTop   // the top-level object
	inPreds // the predictions array
	inPred  // a prediction object
	inVideo // a prediction's videoEmbeddings array
	atEnd
)

// Members of a prediction, as bits, to refuse one named twice.
const (
	seenEmbeddings = 1 << iota
	seenText
	seenImage
	seenVideo
)

type bodyReader struct {
	s      *wire.JSONReader
	limits wire.BodyLimits
	stage  int
	first  bool // the next member or element of the array or object the reader is in is its first
	pred   int  // the index of the prediction the reader is in
	seen   int
	rest   wire.MemberBuffer
	// kept are the unknown members of predictions, as "prediction[i].name" and their JSON text.
	kept []keptMember

	v      neutral.Vector
	floats []float32
	trunc  bool
	scr    []byte
	cnt    []byte // the token count of the prediction being read, as written

	// usage: the text predictions read, those stating token_count, the sum, and each token_count as
	// written (null where a prediction states none), for writing the answer again; the token counts
	// that are no count (unreadCount)
	texts, counted, tokens int
	counts                 []byte
	unread                 neutral.Usage
	multi                  bool

	err  error
	resp *neutral.EmbeddingResponse
}

type keptMember struct {
	key string
	raw json.RawMessage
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
			if string(key) == "predictions" {
				if err := s.Expect('['); err != nil {
					return b.fail(err)
				}
				b.stage, b.first = inPreds, true
				continue
			}
			if err := b.rest.Add(s, key); err != nil {
				return b.fail(err)
			}
		case inPreds:
			more, err := s.More(']', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				b.stage, b.first = inTop, false
				continue
			}
			if err := s.Expect('{'); err != nil {
				return b.fail(err)
			}
			b.stage, b.first, b.seen = inPred, true, 0
		case inPred:
			more, err := s.More('}', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				if b.seen&seenEmbeddings != 0 {
					b.texts++
				}
				b.pred++
				b.stage, b.first = inPreds, false
				continue
			}
			key, err := s.Key()
			if err != nil {
				return b.fail(err)
			}
			bit, modality := 0, ""
			switch string(key) {
			case "embeddings":
				bit = seenEmbeddings
			case "textEmbedding":
				bit, modality = seenText, "text"
			case "imageEmbedding":
				bit, modality = seenImage, "image"
			case "videoEmbeddings":
				bit = seenVideo
			}
			if bit == 0 {
				if b.scr, err = s.Raw(b.scr[:0], b.limits.Rest); err != nil {
					return b.fail(err)
				}
				if !json.Valid(b.scr) {
					return b.fail(fmt.Errorf("%s response: predictions[%d].%s is not JSON", Name, b.pred, key))
				}
				b.kept = append(b.kept, keptMember{predPrefix + strconv.Itoa(b.pred) + "]." + string(key), append(json.RawMessage(nil), b.scr...)})
				continue
			}
			if b.seen&bit != 0 {
				return b.fail(fmt.Errorf("%s response: predictions[%d] names %s twice", Name, b.pred, key))
			}
			b.seen |= bit
			if text := bit == seenEmbeddings; text && b.multi || !text && b.texts+b.seen&seenEmbeddings > 0 {
				return b.fail(fmt.Errorf("%s response: predictions[%d] mixes text and multimodal embeddings", Name, b.pred))
			}
			switch bit {
			case seenEmbeddings:
				if err := b.embeddings(); err != nil {
					return b.fail(err)
				}
				return &b.v, nil
			case seenVideo:
				b.multi = true
				if err := s.Expect('['); err != nil {
					return b.fail(err)
				}
				b.stage, b.first = inVideo, true
			default:
				b.multi = true
				b.v = neutral.Vector{Input: b.pred, Type: neutral.VectorFloat, Modality: modality}
				if b.floats, err = s.Floats(b.floats[:0], b.limits.Record); err != nil {
					return b.fail(err)
				}
				b.floats = wire.Fit(b.floats)
				b.v.Float, b.v.Dimensions = b.floats, len(b.floats)
				return &b.v, nil
			}
		case inVideo:
			more, err := s.More(']', &b.first)
			if err != nil {
				return b.fail(err)
			}
			if !more {
				b.stage, b.first = inPred, false
				continue
			}
			if err := b.segment(); err != nil {
				return b.fail(err)
			}
			return &b.v, nil
		}
	}
}

// embeddings reads a text prediction's {values, statistics} into b.v.
func (b *bodyReader) embeddings() error {
	s := b.s
	if err := s.Expect('{'); err != nil {
		return err
	}
	b.v = neutral.Vector{Input: b.pred, Type: neutral.VectorFloat}
	values, stats := false, false
	count := []byte("null")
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
		case "values":
			if values {
				return fmt.Errorf("%s response: predictions[%d] has two values", Name, b.pred)
			}
			values = true
			if b.floats, err = s.Floats(b.floats[:0], b.limits.Record); err != nil {
				return err
			}
			b.floats = wire.Fit(b.floats)
			b.v.Float = b.floats
		case "statistics":
			if stats {
				return fmt.Errorf("%s response: predictions[%d] has two statistics", Name, b.pred)
			}
			stats = true
			c, err := b.statistics()
			if err != nil {
				return err
			}
			if c != nil {
				count = c
			}
		default:
			if err := b.keep(string(key)); err != nil {
				return err
			}
		}
	}
	if !values {
		return fmt.Errorf("%s response: predictions[%d] has no values", Name, b.pred)
	}
	b.v.Dimensions = len(b.v.Float)
	if len(b.counts) > 0 {
		b.counts = append(b.counts, ',')
	}
	b.counts = append(b.counts, count...)
	return nil
}

// statistics reads {token_count, truncated}: the token count as written (nil where absent).
func (b *bodyReader) statistics() ([]byte, error) {
	s := b.s
	if err := s.Expect('{'); err != nil {
		return nil, err
	}
	var count []byte
	first := true
	for {
		more, err := s.More('}', &first)
		if err != nil {
			return nil, err
		}
		if !more {
			return count, nil
		}
		key, err := s.Key()
		if err != nil {
			return nil, err
		}
		switch string(key) {
		case "token_count":
			if b.scr, err = s.Raw(b.scr[:0], 64); err != nil {
				return nil, err
			}
			if jsonscan.IsNull(b.scr) {
				continue // states none
			}
			n, ok := tokenCount(b.scr)
			if !ok {
				unreadCount(&b.unread, b.pred, b.scr)
			} else if count == nil {
				b.counted++
				b.tokens += n
			}
			b.cnt = append(b.cnt[:0], b.scr...)
			count = b.cnt
		case "truncated":
			if b.scr, err = s.Raw(b.scr[:0], 8); err != nil {
				return nil, err
			}
			switch string(b.scr) {
			case "true", "false":
				b.trunc = string(b.scr) == "true"
				b.v.Truncated = &b.trunc
			default:
				return nil, fmt.Errorf("%s response: predictions[%d]: truncated %s", Name, b.pred, b.scr)
			}
		default:
			if err := b.keep("statistics." + string(key)); err != nil {
				return nil, err
			}
		}
	}
}

// tokenCount reads a token count. The reference types statistics.token_count as an integer ("token_count":
// integer, https://docs.cloud.google.com/vertex-ai/generative-ai/docs/model-reference/text-embeddings-api,
// checked 2026-11-22): a fraction, 5.0 too, is no count (jsonscan.Count).
func tokenCount(v []byte) (int, bool) {
	n, stated, ok := jsonscan.Count(v)
	return n, ok && stated
}

// segment reads a video segment {startOffsetSec, endOffsetSec, embedding} into b.v.
func (b *bodyReader) segment() error {
	s := b.s
	if err := s.Expect('{'); err != nil {
		return err
	}
	b.v = neutral.Vector{Input: b.pred, Type: neutral.VectorFloat, Modality: "video"}
	var span *neutral.EmbeddingSpan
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
		switch k := string(key); k {
		case "embedding":
			if have {
				return fmt.Errorf("%s response: predictions[%d] has a video segment with two embeddings", Name, b.pred)
			}
			have = true
			if b.floats, err = s.Floats(b.floats[:0], b.limits.Record); err != nil {
				return err
			}
			b.floats = wire.Fit(b.floats)
			b.v.Float = b.floats
		case "startOffsetSec", "endOffsetSec":
			if b.scr, err = s.Raw(b.scr[:0], 64); err != nil {
				return err
			}
			f, err := strconv.ParseFloat(string(b.scr), 64)
			if err != nil {
				return fmt.Errorf("%s response: predictions[%d]: %s %s", Name, b.pred, k, b.scr)
			}
			if span == nil {
				span = &neutral.EmbeddingSpan{}
			}
			if k == "startOffsetSec" {
				span.StartSeconds = &f
			} else {
				span.EndSeconds = &f
			}
		default:
			if err := b.keep(k); err != nil {
				return err
			}
		}
	}
	if !have {
		return fmt.Errorf("%s response: predictions[%d] has a video segment without an embedding", Name, b.pred)
	}
	b.v.Span = span
	b.v.Dimensions = len(b.v.Float)
	return nil
}

// keep reads the next value into the record's Extra under name.
func (b *bodyReader) keep(name string) error {
	var err error
	if b.scr, err = b.s.Raw(b.scr[:0], b.limits.Rest); err != nil {
		return err
	}
	if !json.Valid(b.scr) {
		return fmt.Errorf("%s response: predictions[%d].%s is not JSON", Name, b.pred, name)
	}
	b.v.Extra.Set(Name, name, append(json.RawMessage(nil), b.scr...))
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
	ms, err := members(rest)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.EmbeddingResponse{Packing: neutral.PackJSON, Origin: Name}
	for _, m := range ms {
		r.Extra.Set(Name, m.name, m.raw)
	}
	for _, k := range b.kept {
		r.Extra.Set(Name, k.key, k.raw)
	}
	if b.counted > 0 || len(b.unread.Unread) > 0 {
		r.Usage = usageOf(b.tokens, b.counted, b.texts, b.unread.Unread)
		if b.texts > 1 || len(b.unread.Unread) > 0 {
			r.Extra.Set(Name, countsMark, json.RawMessage(append(append([]byte{'['}, b.counts...), ']')))
		}
	}
	b.resp = r
	return r, nil
}

// countsMark is the private marker of each text prediction's token_count (a JSON array, null where one
// states none), kept where an answer has several or one that is no count, so that it is written again
// as it was.
const countsMark = "@token_counts"

// bodyUsage reads the usage of a text answer without decoding it, as the decoder does: the sum of its
// token counts (nil where none states one), those that are no count unread.
func bodyUsage(body []byte) (*neutral.Usage, error) {
	preds, ok := jsonscan.Find(body, "predictions")
	if !ok || len(preds) == 0 || preds[0] != '[' {
		return nil, nil
	}
	i, texts, counted, sum := -1, 0, 0, 0
	var unread neutral.Usage
	_, err := jsonscan.Elements(preds, 0, func(s, e int) bool {
		i++
		emb, ok := jsonscan.Find(preds[s:e], "embeddings")
		if !ok {
			return true
		}
		texts++
		if v, ok := jsonscan.Path(emb, "statistics", "token_count"); ok && !jsonscan.IsNull(bytes.TrimSpace(v)) {
			if n, ok := tokenCount(bytes.TrimSpace(v)); ok {
				counted++
				sum += n
			} else {
				unreadCount(&unread, i, v)
			}
		}
		return true
	})
	switch {
	case err != nil:
		return nil, err
	case counted == 0 && len(unread.Unread) == 0:
		return nil, nil
	}
	return usageOf(sum, counted, texts, unread.Unread), nil
}

// usageOf is the usage of a text answer: InputTokens the sum of the token counts read, reported where
// every text prediction states one; where one is unread the sum cannot be formed and is not stated (0,
// the unread count standing for it).
func usageOf(sum, counted, texts int, unread []neutral.UnreadCount) *neutral.Usage {
	u := &neutral.Usage{Unread: unread}
	switch {
	case len(unread) > 0:
	case counted == texts:
		u.InputTokens, u.Reported = sum, neutral.UsageInputTokens
	default:
		u.InputTokens = sum
	}
	return u
}

// unreadCount records the token_count of prediction i that is no count (a string, a fraction, a negative
// number), standing for InputTokens, their sum.
func unreadCount(u *neutral.Usage, i int, v []byte) {
	u.AddUnread("predictions."+strconv.Itoa(i)+".embeddings.statistics.token_count", v, neutral.CountOf(neutral.UsageInputTokens))
}
