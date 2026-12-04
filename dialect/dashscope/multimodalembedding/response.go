package multimodalembedding

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsembed"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// The marks of a usage this dialect read (neutral.Usage.Marks, of Name): usageDetails, the usage came in
// the details form (input_tokens_details); usageNoInputTokens, input_tokens left out, the input stated by
// image_tokens alone (not written as 0).
const (
	usageDetails uint32 = 1 << iota
	usageNoInputTokens
)

// NewEmbeddingBodyReader reads an answer as it arrives, one record at a time, each embedding decoded from
// the read buffer into a []float32 the reader reuses.
func (codec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return dsembed.NewReader(r, Name, limits, rest)
}

// DecodeResponse reads an answer held whole (every record an owned copy).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.EmbeddingResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return dsembed.Decode(w.Body, Name, rest)
}

// rest reads the members around the records: usage, request_id and the others (Extra; output's other
// members as the object "output").
func rest(top, out []byte, _ string) (*neutral.EmbeddingResponse, error) {
	o, err := wirejson.Parse(top)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.EmbeddingResponse{Origin: Name}
	if raw, ok := o.TakeRaw("usage"); ok && !jsonscan.IsNull(raw) {
		if r.Usage, err = decodeUsage(raw); err != nil {
			return nil, fmt.Errorf("%s response: usage: %w", Name, err)
		}
	}
	if len(out) > 2 {
		r.Extra.Set(Name, "output", append(json.RawMessage(nil), out...))
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// DecodeUsage reads a usage object as the response decoder does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

// decodeUsage reads the usage as the package doc says. A count that is not one (a string, a fraction, a
// negative number) is left out and named in Unread, kept as it came, the others read; an
// input_tokens_details that is no object is unread itself, kept as it came. Where input_tokens counts text
// only, a part of the input that is unread (input_tokens, or the top-level image_tokens) leaves the input
// tokens out, the other part kept as it came. The other members stay in Extra whatever their values. Every
// count is an integer (int, https://www.alibabacloud.com/help/en/model-studio/multimodal-embedding-api-reference):
// a fraction is unread.
func decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{Raw: raw}
	in := neutral.CountOf(neutral.UsageInputTokens)
	setModality := func(k string, n int) {
		if u.InputByModality == nil {
			u.InputByModality = map[string]int{}
		}
		u.InputByModality[k] = n
	}
	if raw, ok := o["input_tokens_details"]; ok && !jsonscan.IsNull(raw) {
		dsapi.ReadCount(u, o, "input_tokens", &u.InputTokens, in)
		if det, err := wirejson.Parse(raw); err != nil {
			u.AddUnread("input_tokens_details", raw, neutral.UsageCount{}) // stays in Extra as it came
		} else {
			delete(o, "input_tokens_details")
			for _, k := range [...][2]string{{"input_tokens_details.text_tokens", "text"}, {"input_tokens_details.image_tokens", "image"}} {
				var n int
				if dsapi.ReadCount(u, det, k[0], &n, neutral.CountIn(neutral.UsageInputByModality, k[1])) {
					setModality(k[1], n)
				}
			}
			if len(det) > 0 {
				b, _ := json.Marshal(map[string]json.RawMessage(det))
				u.Extra.Set(Name, "input_tokens_details", b)
			}
			u.Marks.Set(Name, usageDetails)
		}
	} else {
		// input_tokens counts text only: the input tokens are input_tokens + image_tokens, an unread part
		// of which stands for them
		var text, img int
		rawText := o["input_tokens"]
		textOK := dsapi.ReadCount(u, o, "input_tokens", &text, in)
		imgOK := dsapi.ReadCount(u, o, "image_tokens", &img, in)
		textBad, imgBad := !textOK && !jsonscan.IsNull(o["input_tokens"]), !imgOK && !jsonscan.IsNull(o["image_tokens"])
		if imgOK {
			setModality("image", img)
		}
		switch {
		case textBad || imgBad:
			u.Reported &^= neutral.UsageInputTokens
			if textOK {
				o["input_tokens"] = rawText // kept as it came beside the unread part
			}
		default:
			u.InputTokens = text + img
			if !textOK && imgOK {
				// stated by image_tokens alone: the input tokens are the image's; input_tokens, which the
				// answer left out, is not written as 0
				u.Marks.Set(Name, usageNoInputTokens)
			}
		}
	}
	dsapi.ReadCount(u, o, "output_tokens", &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	for _, k := range [...][2]string{{"image_count", "images_in"}, {"duration", "video_in_seconds"}} {
		var n int
		if dsapi.ReadCount(u, o, k[0], &n, neutral.CountIn(neutral.UsageUnits, k[1])) {
			if u.Units == nil {
				u.Units = map[string]neutral.Decimal{}
			}
			u.Units[k[1]] = neutral.Decimal(strconv.Itoa(n))
		}
	}
	mediawire.Keep(&u.Extra, Name, o.Rest())
	return u, nil
}

// encodeUsage writes a usage in the form its counts were read in: with input_tokens_details where the
// split has a text count (or the details were read), else input_tokens of text and image_tokens apart. A
// count the usage does not state is never written (as 0, or as a difference below 0): one that came is
// written back as it came (Extra).
func encodeUsage(b *wirejson.Builder, u *neutral.Usage) {
	// the API reference marks no usage member required (its response tables label none required or
	// optional; checked 2026-11-22, https://www.alibabacloud.com/help/en/model-studio/multimodal-embedding-api-reference): a
	// member the usage does not state is left out, no loss raised
	img, hasImg := u.InputByModality["image"]
	text, hasText := u.InputByModality["text"]
	details := hasText || u.Marks.Has(Name, usageDetails)
	in := u.States(neutral.CountOf(neutral.UsageInputTokens))
	switch {
	case details:
		if in {
			b.Set("input_tokens", u.InputTokens)
		}
		var d wirejson.Builder
		if hasImg {
			d.Set("image_tokens", img)
		}
		if hasText {
			d.Set("text_tokens", text)
		}
		if raw, ok := u.Extra.Of(Name)["input_tokens_details"]; ok {
			if o, err := wirejson.Parse(raw); err == nil {
				d.Merge(o)
			}
		}
		b.Set("input_tokens_details", json.RawMessage(d.Bytes()))
	case hasImg:
		// input_tokens is the text's: the input tokens less the image's, where both are stated
		if t := u.InputTokens - img; in && t >= 0 && !(t == 0 && u.Marks.Has(Name, usageNoInputTokens)) {
			b.Set("input_tokens", t)
		}
		b.Set("image_tokens", img)
	case in:
		b.Set("input_tokens", u.InputTokens)
	}
	if u.States(neutral.CountOf(neutral.UsageOutputTokens)) {
		b.Set("output_tokens", u.OutputTokens)
	}
	if d, ok := u.Units["images_in"]; ok {
		b.Set("image_count", json.RawMessage(d))
	}
	if d, ok := u.Units["video_in_seconds"]; ok {
		b.Set("duration", json.RawMessage(d))
	}
	kept := map[string]json.RawMessage{}
	for k, v := range u.Extra.Of(Name) {
		if k != "input_tokens_details" || !details {
			kept[k] = v
		}
	}
	b.Merge(kept)
}

// EncodeResponse writes the records as output.embeddings, each with its index and type; what the dialect
// does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (codec) encodeResponse(r *neutral.EmbeddingResponse) (*wire.Response, error) {
	var b dsapi.ResponseBuilder
	items, err := dsembed.AppendItems(nil, Name, r.Vectors, dsembed.Index, false, typeOf)
	if err != nil {
		return nil, err
	}
	b.Output.Set("embeddings", json.RawMessage(items))
	if u := r.Usage; u != nil {
		encodeUsage(&b.Usage, u)
	}
	return wire.JSONResponse(b.Bytes(r.Extra, Name)), nil
}

// typeOf is a record's type: the one kept in its Extra, else its modality.
func typeOf(v *neutral.Vector) string {
	if raw, ok := v.Extra.Of(Name)["type"]; ok {
		if s, ok := jsonscan.String(raw); ok {
			return s
		}
	}
	return v.Modality
}

// ---------------------------------------------------------------- passthrough

// Patching (wire.BodyPatcher): the answer's usage and request_id; it names no model.
var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{"input_tokens": patch.Leaf, "input_tokens_details": patch.Leaf,
	"output_tokens": patch.Leaf, "total_tokens": patch.Leaf, "image_tokens": patch.Leaf, "image_count": patch.Leaf, "duration": patch.Leaf}}

var responseShape = patch.Obj(patch.KindResponse, []string{"request_id", "output", "code", "message"}, map[string]*patch.Shape{"usage": usageShape})

func spec() *patch.Spec {
	return patch.Cached(Name, func() *patch.Spec {
		return &patch.Spec{Body: responseShape, UsageAt: "usage", DecodeUsage: func(raw []byte) (*neutral.Usage, error) { return decodeUsage(raw) },
			// output, which every DashScope answer carries ({request_id, output, usage}); an error body has none
			Identity: []patch.Ident{patch.Is("output")}}
	})
}

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec().PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec().ScanBody(body) }

func (codec) ReportsModel() bool { return false }

func (codec) BodyReasoning(body []byte) (bool, error) { return false, nil }
