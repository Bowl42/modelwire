package predictembeddings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// DecodeResponse reads a body held whole, with the reader of NewEmbeddingBodyReader: every record is an
// owned copy.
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

// EncodeResponse writes one prediction per input, in the multimodal shape where a record names its
// modality, else the text shape; what the dialect does not carry (failures, a model, a usage it cannot
// split over the predictions) is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := encodeResponse(r)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func encodeResponse(r *neutral.EmbeddingResponse) (*wire.Response, error) {
	multi := false
	n := 0
	for i := range r.Vectors {
		v := &r.Vectors[i]
		if v.Type != neutral.VectorFloat {
			return nil, fmt.Errorf("%s: vectors[%d]: predict carries float vectors only, not %s", Name, i, v.Type)
		}
		if v.Input < 0 {
			return nil, fmt.Errorf("%s: vectors[%d]: input %d", Name, i, v.Input)
		}
		multi = multi || v.Modality != ""
		n = max(n, v.Input+1)
	}
	x := r.Extra.Of(Name)
	kept := make([]map[string]json.RawMessage, n)
	for k, v := range x {
		if rest, ok := strings.CutPrefix(k, predPrefix); ok {
			idx, name, ok := strings.Cut(rest, "].")
			i, err := strconv.Atoi(idx)
			if !ok || err != nil || i < 0 {
				continue
			}
			if i >= n {
				kept = append(kept, make([]map[string]json.RawMessage, i+1-n)...)
				n = i + 1
			}
			if kept[i] == nil {
				kept[i] = map[string]json.RawMessage{}
			}
			kept[i][name] = v
		}
	}
	counts := tokenCounts(r, n)
	var b []byte
	b = append(b, `{"predictions":[`...)
	for i := 0; i < n; i++ {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '{')
		var err error
		if multi {
			b, err = multiPrediction(b, r.Vectors, i)
		} else {
			b, err = textPrediction(b, r.Vectors, i, counts[i])
		}
		if err != nil {
			return nil, err
		}
		b = members2(b, kept[i])
		b = append(b, '}')
	}
	b = append(b, ']')
	for _, k := range mediawire.SortedKeys(x) {
		if wirejson.Private(k) || strings.HasPrefix(k, predPrefix) || k == "predictions" {
			continue
		}
		b = append(b, ',')
		b = wire.AppendJSONString(b, []byte(k))
		b = append(b, ':')
		b = append(b, x[k]...)
	}
	b = append(b, '}')
	return wire.JSONResponse(b), nil
}

// tokenCounts are the token_count of each text prediction: those the answer was read with, else, for an
// answer of one prediction, its usage's input tokens; nil where unknown.
func tokenCounts(r *neutral.EmbeddingResponse, n int) []json.RawMessage {
	out := make([]json.RawMessage, n)
	if raw, ok := r.Extra.Of(Name)[countsMark]; ok {
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) == nil && len(list) == n {
			for i, v := range list {
				if string(v) != "null" {
					out[i] = v
				}
			}
			unstatedCounts(r.Usage, out)
			return out
		}
	}
	// the usage's input tokens where it states them (Reported, or not zero), never below 0, never one it
	// names unread
	if u := r.Usage; n == 1 && u != nil && u.States(neutral.CountOf(neutral.UsageInputTokens)) && u.InputTokens >= 0 {
		out[0] = strconv.AppendInt(nil, int64(r.Usage.InputTokens), 10)
	}
	return out
}

// unstatedCounts writes the token counts kept for a usage that names InputTokens, their sum, unread
// (neutral.Usage.Unstated): never only readable counts from before, which would state the sum again.
// Where one is no count, they stay as they came (the sum is not stated); else the readable ones are left
// out and the first is the value that came unread.
func unstatedCounts(u *neutral.Usage, counts []json.RawMessage) {
	c := neutral.CountOf(neutral.UsageInputTokens)
	if u == nil || !u.Unstated(c) {
		return
	}
	for _, v := range counts {
		if _, ok := tokenCount(v); v != nil && !ok {
			return // carried
		}
	}
	v, ok := u.UnreadValue(c)
	if !ok || len(counts) == 0 {
		return
	}
	clear(counts)
	counts[0] = v
}

// members2 appends the members of m (sorted), each after a comma unless the object has just opened.
func members2(b []byte, m map[string]json.RawMessage) []byte {
	for _, k := range mediawire.SortedKeys(m) {
		if b[len(b)-1] != '{' {
			b = append(b, ',')
		}
		b = wire.AppendJSONString(b, []byte(k))
		b = append(b, ':')
		b = append(b, m[k]...)
	}
	return b
}

func appendFloats(b []byte, fs []float32) []byte {
	b = append(b, '[')
	for i, f := range fs {
		if i > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendFloat(b, float64(f), 'g', -1, 32)
	}
	return append(b, ']')
}

// textPrediction writes "embeddings": {values, statistics} for input i's one record.
func textPrediction(b []byte, vs []neutral.Vector, i int, count json.RawMessage) ([]byte, error) {
	var v *neutral.Vector
	for k := range vs {
		if vs[k].Input == i {
			if v != nil {
				return nil, fmt.Errorf("%s: input %d has two records; a text prediction has one", Name, i)
			}
			v = &vs[k]
		}
	}
	if v == nil {
		return b, nil
	}
	b = append(b, `"embeddings":{"values":`...)
	b = appendFloats(b, v.Float)
	var stats, other map[string]json.RawMessage
	for k, raw := range v.Extra.Of(Name) {
		if s, ok := strings.CutPrefix(k, "statistics."); ok {
			if stats == nil {
				stats = map[string]json.RawMessage{}
			}
			stats[s] = raw
		} else if !wirejson.Private(k) {
			if other == nil {
				other = map[string]json.RawMessage{}
			}
			other[k] = raw
		}
	}
	if count != nil || v.Truncated != nil || stats != nil {
		b = append(b, `,"statistics":{`...)
		if count != nil {
			b = append(b, `"token_count":`...)
			b = append(b, count...)
		}
		if v.Truncated != nil {
			if b[len(b)-1] != '{' {
				b = append(b, ',')
			}
			b = strconv.AppendBool(append(b, `"truncated":`...), *v.Truncated)
		}
		b = append(members2(b, stats), '}')
	}
	b = members2(b, other)
	return append(b, '}'), nil
}

// multiPrediction writes textEmbedding, imageEmbedding and videoEmbeddings for input i's records.
func multiPrediction(b []byte, vs []neutral.Vector, i int) ([]byte, error) {
	var text, image *neutral.Vector
	var video []*neutral.Vector
	for k := range vs {
		v := &vs[k]
		if v.Input != i {
			continue
		}
		switch v.Modality {
		case "text":
			if text != nil {
				return nil, fmt.Errorf("%s: input %d has two text records", Name, i)
			}
			text = v
		case "image":
			if image != nil {
				return nil, fmt.Errorf("%s: input %d has two image records", Name, i)
			}
			image = v
		case "video":
			video = append(video, v)
		default:
			return nil, fmt.Errorf("%s: input %d has a record of modality %q; a multimodal prediction has text, image and video", Name, i, v.Modality)
		}
	}
	comma := func() {
		if b[len(b)-1] != '{' {
			b = append(b, ',')
		}
	}
	if text != nil {
		b = appendFloats(append(b, `"textEmbedding":`...), text.Float)
	}
	if image != nil {
		comma()
		b = appendFloats(append(b, `"imageEmbedding":`...), image.Float)
	}
	if video != nil {
		comma()
		b = append(b, `"videoEmbeddings":[`...)
		for k, v := range video {
			if k > 0 {
				b = append(b, ',')
			}
			b = append(b, '{')
			if sp := v.Span; sp != nil {
				if sp.StartSeconds != nil {
					b = strconv.AppendFloat(append(b, `"startOffsetSec":`...), *sp.StartSeconds, 'f', -1, 64)
				}
				if sp.EndSeconds != nil {
					if b[len(b)-1] != '{' {
						b = append(b, ',')
					}
					b = strconv.AppendFloat(append(b, `"endOffsetSec":`...), *sp.EndSeconds, 'f', -1, 64)
				}
			}
			if b[len(b)-1] != '{' {
				b = append(b, ',')
			}
			b = appendFloats(append(b, `"embedding":`...), v.Float)
			b = members2(b, mediawire.Wire(v.Extra, Name))
			b = append(b, '}')
		}
		b = append(b, ']')
	}
	return b, nil
}

// ---------------------------------------------------------------- passthrough

// Patching (wire.BodyPatcher): the answer names no model (deployedModelId names a deployment) and
// carries no usage object; its usage is the sum of the text predictions' token counts.
var spec = &patch.Spec{
	Body:      patch.Obj(patch.KindResponse, []string{"predictions", "deployedModelId"}, nil),
	BodyUsage: bodyUsage,
	// predictions, which every predict answer carries
	Identity: []patch.Ident{patch.Is("predictions")},
}

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }
