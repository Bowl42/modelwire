// Package cohereembed is the codec of Cohere Embed bodies on Bedrock InvokeModel, bedrock.cohere_embed
// (POST model/{modelId}/invoke on bedrock-runtime): one codec for Embed v3 (English, Multilingual) and
// Embed v4.
//
// Sources (read 2026-11-20):
//   - https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-embed-v3.html: the request
//     {"input_type" (search_document, search_query, classification, clustering, image), "texts",
//     "images" (data URIs), "truncate" (NONE, START, END; default END), "embedding_types" (float, int8,
//     uint8, binary, ubinary; default float)}, texts and images exclusive; the answer {"embeddings",
//     "id", "response_type", "texts", "images"};
//   - https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-embed-v4.html: the request
//     adds "inputs" (each {"content": [{"type": "text", "text"} | {"type": "image_url", "image_url":
//     {"url"}}]}, one fused input each), "output_dimension" (256, 512, 1024, 1536; default 1536),
//     "max_tokens", and writes truncate NONE, LEFT, RIGHT; the answer is embeddings_floats (an array of
//     float vectors) or embeddings_by_type (an object of vector arrays by type), with "inputs" echoed.
//
// Neutral truncate none, start and end are v3's NONE, START, END and v4's NONE, LEFT, RIGHT. Which words
// a request is written with: the word it was read with (a private marker), else the model id's family
// (cohere.embed-v4 is v4, cohere.embed-english-v3 and cohere.embed-multilingual-v3 are v3); a model id
// naming neither (an ARN) with a side to truncate is refused (truncate_family_unknown). The v3 input_type
// "image" names no registry purpose: it stays in Extra as written. max_tokens stays in Extra.
//
// The answer form is decided by its shape, not by response_type (see the conflicts below): an array is
// one float record per input, an object one record per type and input, in the body's order. The answer
// reports no usage. id, texts, images and inputs stay in Extra; response_type is a private marker the
// encoder writes back.
//
// Conflicts between the pages, recorded as found: the v3 page says response_type is "always
// embeddings_floats" while its own code example reads embeddings as a dict by type; the v4 page says a
// single requested type answers embeddings_floats while its example A asks for int8 alone and shows
// embeddings_by_type; the v4 page names the model cohere.embed-v4 while its code examples call
// cohere.embed-v4:0.
//
// Not documented: the shape of uint8, binary and ubinary vectors in an answer (both pages list the types
// as request values; the answers shown hold float and int8 only, and whether the bit types pack 8
// dimensions per integer, signed or not, is not stated). Requesting them is refused
// (value_unrepresentable) until a live answer settles it; a list of such a type in an answer is kept as it
// came, in Extra under "embeddings", and written back by this dialect's encoder.
package cohereembed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/embedwire"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name is the dialect of Cohere Embed bodies on Bedrock.
const Name = "bedrock.cohere_embed"

// Embeddings is Cohere Embed v3 and v4 on Bedrock (bedrock.cohere_embed).
var Embeddings = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](codec{})

type codec struct{}

var (
	_ wire.EmbeddingCodec  = codec{}
	_ wire.EmbeddingBodies = codec{}
	_ wire.FieldPaths      = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the InvokeModel reference documents none.
func (codec) RequestIDHeader() string { return "" }

// purposes are the input_type values both pages define, by registry word.
var purposes = []embedwire.Purpose{{Word: "document", Value: "search_document"}, {Word: "query", Value: "search_query"},
	{Word: "classification", Value: "classification"}, {Word: "clustering", Value: "clustering"}}

// The request's members.
const (
	memberInputType  = "input_type"
	memberTexts      = "texts"
	memberImages     = "images"
	memberInputs     = "inputs"
	memberTypes      = "embedding_types"
	memberDimension  = "output_dimension"
	memberTruncate   = "truncate"
	memberEmbeddings = "embeddings"
	markTruncate     = "truncate"
	markResponseType = "response_type"
)

// FieldPaths: embedding_types (float when left out, both pages), output_dimension (v4: 1536) and
// truncate (v3: END), the last two stated per model.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "types", Field: memberTypes, Format: true, Value: embedwire.TypesValue},
	{Path: "dimensions", Field: memberDimension, Format: true, Value: embedwire.IntValue},
	{Path: "truncate", Field: memberTruncate, Value: func(v any, _ *catalog.Model) (any, bool) {
		s, _ := v.(string)
		t, ok := truncateWord(s)
		return t, ok && t != ""
	}},
}

// The model families, whose truncate words differ.
const (
	familyUnknown = iota
	familyV3
	familyV4
)

func family(model string) int {
	switch {
	case strings.Contains(model, "cohere.embed-v4"):
		return familyV4
	case strings.Contains(model, "cohere.embed-english-v3"), strings.Contains(model, "cohere.embed-multilingual-v3"):
		return familyV3
	}
	return familyUnknown
}

// truncateWord is the neutral truncation of a wire word of either family; ok false for another word.
func truncateWord(s string) (string, bool) {
	switch s {
	case "NONE":
		return "none", true
	case "START", "LEFT":
		return "start", true
	case "END", "RIGHT":
		return "end", true
	}
	return "", false
}

// wireWord is the truncate word b spells, as a constant ("" for another).
func wireWord(b []byte) string {
	for _, w := range [...]string{"NONE", "START", "END", "LEFT", "RIGHT"} {
		if string(b) == w {
			return w
		}
	}
	return ""
}

// truncateWire is the word truncate t is written with: the word the request was read with where it
// still says t, else the family's; "" where the family is unknown and t is a side.
func truncateWire(r *neutral.EmbeddingRequest) string {
	if raw := r.Extra.Of(Name)["@"+markTruncate]; len(raw) > 2 && raw[0] == '"' {
		// read without decoding the marker: a check allocates nothing
		if w := wireWord(raw[1 : len(raw)-1]); w != "" {
			if t, _ := truncateWord(w); t == r.Truncate {
				return w
			}
		}
	}
	f := family(r.Model)
	switch {
	case r.Truncate == "none":
		return "NONE"
	case r.Truncate == "start" && f == familyV3:
		return "START"
	case r.Truncate == "end" && f == familyV3:
		return "END"
	case r.Truncate == "start" && f == familyV4:
		return "LEFT"
	case r.Truncate == "end" && f == familyV4:
		return "RIGHT"
	}
	return ""
}

// ---------------------------------------------------------------- requests

// CheckRequest reports what keeps a request from being one Cohere Embed body: inputs of texts and inline
// images (fused inputs only on v4, and a v3 request all texts or all images), a purpose input_type has,
// the vector types whose answers are documented, a truncation it can write, and the fields it has no
// place for.
func (codec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	runtime.ModelRequired(d, r.Model)
	embedwire.Unsent(d, Name, r, embedwire.TakesDimensions|embedwire.TakesPurpose|embedwire.TakesTruncate)
	f := family(r.Model)
	if len(r.Inputs) == 0 {
		d.Add(wire.Issue{Code: "inputs_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs", Message: "Cohere Embed embeds at least one input"})
	}
	texts, images := false, false
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if len(in.Parts) == 0 && len(in.Tokens) == 0 {
			d.Add(wire.Issue{Code: "input_empty", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: wire.InputPath(i), Message: "an input needs a text or an image"})
		}
		if f == familyV3 {
			for _, k := range wire.SortedKeys(in.Extra.Of(Name)) { // sorted only where there are members
				if !wirejson.Private(k) {
					d.Add(wire.Unrep("field_unrepresentable", embedwire.ExtraPath(i, Name, k), wire.ImpactRemovesMetadata, "a Cohere Embed v3 input is a text or an image, with no members"))
				}
			}
		}
		if len(in.Parts) > 1 && f == familyV3 {
			d.Add(wire.InputPartsUnrepresentable(r, i, "Cohere Embed v3 takes one text or one image per input, not %d fused parts", len(in.Parts)))
		}
		for j := range in.Parts {
			p := &in.Parts[j]
			at := func() string { return fmt.Sprintf("inputs[%d].parts[%d]", i, j) }
			switch {
			case p.Type == neutral.PartText:
				texts = true
			case p.Type == neutral.PartImage && p.Media == nil:
				d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "an image part without media"})
			case p.Type == neutral.PartImage && p.Media.Data == nil:
				d.Add(wire.Unrep("media_source_unrepresentable", at(), wire.ImpactRemovesInput, "Cohere Embed takes images as base64 data URIs, not by URL or file id"))
			case p.Type == neutral.PartImage:
				images = true
				embedwire.UnsentMedia(d, at, "a Cohere Embed image", p.Media)
			default:
				d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "Cohere Embed embeds texts and images, not %s", p.Type))
			}
		}
	}
	if f == familyV3 && texts && images {
		d.Add(wire.InputsUnrepresentable("Cohere Embed v3 takes texts or images in one request, not both"))
	}
	if r.Purpose != "" {
		if _, ok := embedwire.PurposeValue(opt.Model, purposes, r.Purpose); !ok {
			d.Add(wire.Unrep("value_unrepresentable", "purpose", wire.ImpactRemovesSetting, "input_type has no value for purpose %s", r.Purpose))
		}
	} else if r.Extra.Of(Name)[memberInputType] == nil {
		d.Add(wire.Issue{Code: "purpose_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "purpose", Message: "input_type is required"})
	}
	for i, t := range r.Types {
		switch t {
		case neutral.VectorFloat, neutral.VectorInt8:
		case neutral.VectorUint8, neutral.VectorBinary, neutral.VectorUbinary:
			d.Add(wire.Unrep("value_unrepresentable", fmt.Sprintf("types[%d]", i), wire.ImpactChangesOutputFormat,
				"not documented: the shape of %s vectors in a Cohere Embed answer on Bedrock (the pages show float and int8 only)", t))
		default:
			d.Add(wire.Unrep("value_unrepresentable", fmt.Sprintf("types[%d]", i), wire.ImpactChangesOutputFormat, "embedding_types has no %s", t))
		}
	}
	switch r.Truncate {
	case "", "none":
	case "start", "end":
		if truncateWire(r) == "" {
			d.Add(wire.Issue{Code: "truncate_family_unknown", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "truncate",
				Message: fmt.Sprintf("truncate is START/END on Cohere Embed v3 and LEFT/RIGHT on v4; the model id %q names neither", r.Model)})
		}
	default:
		d.Add(wire.Unrep("value_unrepresentable", "truncate", wire.ImpactRemovesSetting, "truncate has no %s", r.Truncate))
	}
	if d.Checking() {
		wire.CheckEmbedding(Name, r, opt, d)
	}
}

// form is the member the inputs go in: texts where each is one text, images where each is one image,
// else inputs (each a content list, fused).
func form(r *neutral.EmbeddingRequest) string {
	texts, images := true, true
	for _, in := range r.Inputs {
		if len(mediawire.Wire(in.Extra, Name)) > 0 {
			return memberInputs // members of an input go in its object
		}
		one := len(in.Parts) == 1
		texts = texts && one && in.Parts[0].Type == neutral.PartText
		images = images && one && in.Parts[0].Type == neutral.PartImage
	}
	switch {
	case texts:
		return memberTexts
	case images:
		return memberImages
	}
	return memberInputs
}

// EncodeRequest renders the body as it is: images as data URIs whose base64 is a lazy segment of the
// image's bytes.
func (codec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", Name)
	}
	x := r.Extra.Of(Name)
	var w embedwire.Writer
	w.Open('{')
	if r.Purpose != "" {
		v, ok := embedwire.PurposeValue(opt.Model, purposes, r.Purpose)
		if !ok {
			return nil, fmt.Errorf("%s: input_type has no value for purpose %s", Name, r.Purpose)
		}
		w.Member(memberInputType, v)
	}
	f := form(r)
	w.Key(f)
	w.Open('[')
	for i := range r.Inputs {
		in := &r.Inputs[i]
		w.Elem()
		switch f {
		case memberTexts:
			w.Value(in.Parts[0].Text)
		case memberImages:
			if err := dataURI(&w, in.Parts[0].Media); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", Name, wire.InputPath(i), err)
			}
		default:
			w.Open('{')
			w.Key("content")
			w.Open('[')
			for _, p := range in.Parts {
				w.Elem()
				w.Open('{')
				switch p.Type {
				case neutral.PartText:
					w.Member("type", "text")
					w.Member("text", p.Text)
				case neutral.PartImage:
					w.Member("type", "image_url")
					w.Key("image_url")
					w.Open('{')
					w.Key("url")
					if err := dataURI(&w, p.Media); err != nil {
						return nil, fmt.Errorf("%s: %s: %w", Name, wire.InputPath(i), err)
					}
					w.Close('}')
				default:
					return nil, fmt.Errorf("%s: %s: no place for a %s part", Name, wire.InputPath(i), p.Type)
				}
				w.Close('}')
			}
			w.Close(']')
			w.Extra(in.Extra.Of(Name), "content")
			w.Close('}')
		}
	}
	w.Close(']')
	if len(r.Types) > 0 {
		w.Member(memberTypes, r.Types)
	}
	if r.Dimensions != nil {
		w.Member(memberDimension, *r.Dimensions)
	}
	if r.Truncate != "" {
		t := truncateWire(r)
		if t == "" {
			return nil, fmt.Errorf("%s: truncate %s: the model id %q names neither v3 nor v4", Name, r.Truncate, r.Model)
		}
		w.Member(memberTruncate, t)
	}
	skip := []string{memberTexts, memberImages, memberInputs, memberTypes, memberDimension, memberTruncate}
	if r.Purpose != "" {
		skip = append(skip, memberInputType)
	}
	w.Extra(x, skip...)
	w.Close('}')
	out := runtime.InvokeRequest(r.Model, false, nil)
	out.Body = w.Body()
	return out, nil
}

// dataURI writes an image as a data URI string, its base64 a lazy segment.
func dataURI(w *embedwire.Writer, m *neutral.Media) error {
	if m == nil || m.Data == nil {
		return errors.New("an image goes inline, as a data URI")
	}
	head, _ := json.Marshal("data:" + m.MIMEType + ";base64,")
	w.Text(string(head[:len(head)-1]))
	w.Base64(m.Data)
	w.Text(`"`)
	return nil
}

// DecodeRequest reads an InvokeModel body; members it does not know stay in Extra.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	model, err := invokeModel(w)
	if err != nil {
		return nil, err
	}
	o, err := embedwire.Object(Name, "request", w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingRequest{Model: model}
	if raw, ok := o[memberInputType]; ok {
		var t string
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, fmt.Errorf("%s request: input_type: %w", Name, err)
		}
		if word, ok := embedwire.PurposeWord(purposes, t); ok {
			r.Purpose = word
			delete(o, memberInputType)
		} // a value no registry word names (v3's image) stays in Extra
	}
	n := 0
	for _, k := range []string{memberTexts, memberImages, memberInputs} {
		if _, ok := o[k]; ok {
			n++
		}
	}
	if n > 1 {
		return nil, fmt.Errorf("%s request: texts, images and inputs are exclusive", Name)
	}
	var texts, images []string
	if _, err := embedwire.Take(Name, o, memberTexts, &texts); err != nil {
		return nil, err
	}
	if _, err := embedwire.Take(Name, o, memberImages, &images); err != nil {
		return nil, err
	}
	for _, t := range texts {
		r.Inputs = append(r.Inputs, neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartText, Text: t}}})
	}
	for _, u := range images {
		m := dataurl.Parse(u)
		r.Inputs = append(r.Inputs, neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartImage, Media: &m}}})
	}
	if raw, ok := o.TakeRaw(memberInputs); ok {
		var inputs []json.RawMessage
		if err := json.Unmarshal(raw, &inputs); err != nil {
			return nil, fmt.Errorf("%s request: inputs: %w", Name, err)
		}
		for i, raw := range inputs {
			in, err := decodeInput(raw)
			if err != nil {
				return nil, fmt.Errorf("%s request: inputs[%d]: %w", Name, i, err)
			}
			r.Inputs = append(r.Inputs, in)
		}
	}
	if _, err := embedwire.Take(Name, o, memberTypes, &r.Types); err != nil {
		return nil, err
	}
	var dims int
	if ok, err := embedwire.Take(Name, o, memberDimension, &dims); err != nil {
		return nil, err
	} else if ok {
		r.Dimensions = &dims
	}
	var t string
	if ok, err := embedwire.Take(Name, o, memberTruncate, &t); err != nil {
		return nil, err
	} else if ok {
		if r.Truncate, ok = truncateWord(t); !ok {
			return nil, fmt.Errorf("%s request: truncate %q", Name, t)
		}
		mediawire.SetMark(&r.Extra, Name, markTruncate, t)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// decodeInput reads an element of inputs: its content parts, fused; its other members stay in the
// input's Extra.
func decodeInput(raw []byte) (neutral.EmbeddingInput, error) {
	var in neutral.EmbeddingInput
	o, err := embedwire.Object(Name, "input", raw)
	if err != nil {
		return in, err
	}
	var content []json.RawMessage
	if _, err := o.Take("content", &content); err != nil {
		return in, fmt.Errorf("content: %w", err)
	}
	for k, raw := range content {
		p, err := embedwire.Object(Name, "content part", raw)
		if err != nil {
			return in, err
		}
		switch typ := p.String("type"); typ {
		case "text":
			var text string
			if _, err := p.Take("text", &text); err != nil {
				return in, fmt.Errorf("content[%d].text: %w", k, err)
			}
			in.Parts = append(in.Parts, neutral.Part{Type: neutral.PartText, Text: text})
		case "image_url":
			var u struct {
				URL string `json:"url"`
			}
			if _, err := p.Take("image_url", &u); err != nil {
				return in, fmt.Errorf("content[%d].image_url: %w", k, err)
			}
			m := dataurl.Parse(u.URL)
			in.Parts = append(in.Parts, neutral.Part{Type: neutral.PartImage, Media: &m})
		default:
			return in, fmt.Errorf("content[%d]: a part of type %q", k, typ)
		}
		if rest := p.Rest(); rest != nil {
			return in, fmt.Errorf("content[%d]: members %v the pages do not name", k, mediawire.Keys(mediawire.JSON(rest)))
		}
	}
	mediawire.Keep(&in.Extra, Name, o.Rest())
	return in, nil
}

func invokeModel(w *wire.Inbound) (string, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", Name, err)
	}
	if stream {
		return "", fmt.Errorf("%s: AWS documents no response stream for embedding bodies", Name)
	}
	return model, nil
}

// Peek reads the model from the path.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	m, err := invokeModel(w)
	return wire.Peek{Model: m}, err
}

// ---------------------------------------------------------------- responses

// DecodeResponse reads an answer held whole, with the reader of NewEmbeddingBodyReader: every record an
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

// decodeRest reads the members of an answer but its embeddings: id and the echoes stay in Extra,
// response_type is a marker; kept is the embeddings of undocumented types (nil: none).
func decodeRest(body, kept []byte) (*neutral.EmbeddingResponse, error) {
	o, err := embedwire.Object(Name, "response", body)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingResponse{Packing: neutral.PackJSON, Origin: Name}
	if t := o.String(markResponseType); t != "" {
		mediawire.SetMark(&r.Extra, Name, markResponseType, t)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	if kept != nil {
		r.Extra.Set(Name, memberEmbeddings, kept)
	}
	return r, nil
}

// EncodeResponse writes embeddings_floats where every record is float and the answer was read so (or
// says nothing), else embeddings_by_type, each type's vectors in input order (the kept lists of
// undocumented types first). Records of other types are reported by Unread.
func (c codec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (codec) encodeResponse(r *neutral.EmbeddingResponse) (*wire.Response, error) {
	var order []neutral.VectorType
	by := map[neutral.VectorType][]json.RawMessage{}
	for i := range r.Vectors {
		v := &r.Vectors[i]
		var raw []byte
		var err error
		switch v.Type {
		case neutral.VectorFloat:
			raw, err = json.Marshal(nonNil(v.Float))
		case neutral.VectorInt8:
			raw, err = json.Marshal(nonNil(v.Int8))
		default:
			continue // no documented shape: Unread reports it
		}
		if err != nil {
			return nil, err
		}
		list := by[v.Type]
		if list == nil {
			order = append(order, v.Type)
		}
		if v.Input != len(list) {
			return nil, fmt.Errorf("%s: vectors[%d]: the %s vectors must come in input order", Name, i, v.Type)
		}
		by[v.Type] = append(list, raw)
	}
	x := r.Extra.Of(Name)
	kept := x[memberEmbeddings]
	kind := mediawire.Mark(r.Extra, Name, markResponseType)
	byType := len(order) > 1 || len(order) == 1 && order[0] != neutral.VectorFloat || kept != nil
	if kind == "" || kind == "embeddings_floats" && byType {
		kind = "embeddings_floats"
		if byType {
			kind = "embeddings_by_type"
		}
	}
	var b wirejson.Builder
	if kind == "embeddings_floats" {
		list := by[neutral.VectorFloat]
		if list == nil {
			list = []json.RawMessage{}
		}
		b.Set(memberEmbeddings, list)
	} else {
		var e wirejson.Builder
		if kept != nil {
			o, err := embedwire.Object(Name, "embeddings", kept)
			if err != nil {
				return nil, err
			}
			for _, k := range wire.SortedKeys(o) {
				e.Set(k, o[k])
			}
		}
		for _, t := range order {
			e.Set(string(t), by[t])
		}
		b.Set(memberEmbeddings, &e)
	}
	b.Set(markResponseType, kind)
	for _, k := range wire.SortedKeys(x) {
		if !wirejson.Private(k) && k != memberEmbeddings {
			b.Set(k, x[k])
		}
	}
	return wire.JSONResponse(b.Bytes()), nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// ---------------------------------------------------------------- errors

func (codec) DecodeError(w *wire.Response) *neutral.Error { return runtime.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return runtime.EncodeError(Name, e) }
