package titanembed

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/embedwire"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// MultimodalName is the dialect of Titan Multimodal Embeddings G1 bodies.
const MultimodalName = "bedrock.titan_multimodal_embeddings"

// MultimodalEmbeddings is Titan Multimodal Embeddings G1 on Bedrock (bedrock.titan_multimodal_embeddings).
var MultimodalEmbeddings = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](mmCodec{})

// mmCodec is the bedrock.titan_multimodal_embeddings codec: one input of a text, an inline image, or
// both (one fused input: the API averages the two vectors). Members of embeddingConfig other than
// outputEmbeddingLength stay in Extra under "embeddingConfig".
type mmCodec struct{}

var (
	_ wire.EmbeddingCodec  = mmCodec{}
	_ wire.EmbeddingBodies = mmCodec{}
	_ wire.FieldPaths      = mmCodec{}
	_ wire.BodyPatcher     = mmCodec{}
)

func (mmCodec) Name() string { return MultimodalName }

// RequestIDHeader: the InvokeModel reference documents none.
func (mmCodec) RequestIDHeader() string { return "" }

const (
	memberImage  = "inputImage"
	memberConfig = "embeddingConfig"
	memberLength = "outputEmbeddingLength"
)

// FieldPaths: outputEmbeddingLength, whose default (1024) the page states.
func (mmCodec) FieldPaths() []wire.FieldPath { return mmPaths }

var mmPaths = []wire.FieldPath{{Path: "dimensions", Field: memberConfig + "." + memberLength, Format: true, Value: embedwire.IntValue}}

// CheckRequest reports what keeps a request from being one Titan Multimodal body: one input of at most
// one text and one inline image, float vectors, and the fields the body has no place for.
func (mmCodec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	runtime.ModelRequired(d, r.Model)
	embedwire.Unsent(d, MultimodalName, r, embedwire.TakesDimensions)
	if embedwire.OneInput(d, MultimodalName, r) {
		in := &r.Inputs[0]
		if len(in.Parts) == 0 && len(in.Tokens) == 0 {
			d.Add(wire.Issue{Code: "input_empty", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: wire.InputPath(0), Message: "the body needs inputText or inputImage"})
		}
		texts, images := 0, 0
		for j := range in.Parts {
			p := &in.Parts[j]
			at := func() string { return fmt.Sprintf("inputs[0].parts[%d]", j) }
			switch p.Type {
			case neutral.PartText:
				if texts++; texts > 1 {
					d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "the body takes one text (inputText)"))
				}
			case neutral.PartImage:
				if images++; images > 1 {
					d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "the body takes one image (inputImage)"))
					continue
				}
				switch {
				case p.Media == nil:
					d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "an image part without media"})
				case p.Media.Data == nil:
					d.Add(wire.Unrep("media_source_unrepresentable", at(), wire.ImpactRemovesInput, "inputImage takes the image's bytes (base64), not a URL or a file id"))
				default:
					// the API reads the format from the bytes: the media type is not lost, only not written
					embedwire.UnsentMedia(d, at, "a Titan Multimodal image", p.Media)
					if p.Media.MIMEType != "" {
						d.Note("media_type_from_bytes", at()+".media.mime_type", "inputImage carries the image's bytes only: the API reads its format from them")
					}
				}
			default:
				d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "Titan Multimodal Embeddings embeds a text and an image, not %s", p.Type))
			}
		}
	}
	for i, t := range r.Types {
		if t != neutral.VectorFloat {
			d.Add(wire.Unrep("value_unrepresentable", fmt.Sprintf("types[%d]", i), wire.ImpactChangesOutputFormat, "Titan Multimodal Embeddings gives float vectors only, not %s", t))
		}
	}
	if d.Checking() {
		wire.CheckEmbedding(MultimodalName, r, opt, d)
	}
}

// EncodeRequest renders the body as it is: the image as a lazy base64 segment of its bytes.
func (mmCodec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", MultimodalName)
	}
	if len(r.Inputs) != 1 {
		return nil, fmt.Errorf("%s: the body embeds one input", MultimodalName)
	}
	x := r.Extra.Of(MultimodalName)
	var w embedwire.Writer
	w.Open('{')
	// the members in the order of the parts, so that a body decodes back to the parts it was made of
	texts, images := 0, 0
	for _, p := range r.Inputs[0].Parts {
		switch {
		case p.Type == neutral.PartText && texts == 0:
			texts++
			w.Member(memberText, p.Text)
		case p.Type == neutral.PartImage && images == 0 && p.Media != nil && p.Media.Data != nil:
			images++
			w.Key(memberImage)
			w.Text(`"`)
			w.Base64(p.Media.Data)
			w.Text(`"`)
		default:
			return nil, fmt.Errorf("%s: the body takes one text and one inline image", MultimodalName)
		}
	}
	if r.Dimensions != nil || x[memberConfig] != nil {
		w.Key(memberConfig)
		w.Open('{')
		if r.Dimensions != nil {
			w.Member(memberLength, *r.Dimensions)
		}
		if raw := x[memberConfig]; raw != nil {
			o, err := embedwire.Object(MultimodalName, "embeddingConfig", raw)
			if err != nil {
				return nil, err
			}
			w.Extra(o, memberLength)
		}
		w.Close('}')
	}
	w.Extra(x, memberText, memberImage, memberConfig)
	w.Close('}')
	out := runtime.InvokeRequest(r.Model, false, nil)
	out.Body = w.Body()
	return out, nil
}

// DecodeRequest reads an InvokeModel body; members it does not know stay in Extra.
func (mmCodec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	model, err := invokeModel(MultimodalName, w)
	if err != nil {
		return nil, err
	}
	o, err := embedwire.Object(MultimodalName, "request", w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingRequest{Model: model}
	var in neutral.EmbeddingInput
	var text, image string
	if ok, err := embedwire.Take(MultimodalName, o, memberText, &text); err != nil {
		return nil, err
	} else if ok {
		in.Parts = append(in.Parts, neutral.Part{Type: neutral.PartText, Text: text})
	}
	if ok, err := embedwire.Take(MultimodalName, o, memberImage, &image); err != nil {
		return nil, err
	} else if ok {
		data, err := base64.StdEncoding.DecodeString(image)
		if err != nil {
			return nil, fmt.Errorf("%s request: inputImage: %w", MultimodalName, err)
		}
		in.Parts = append(in.Parts, neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{Data: data}})
	}
	if len(in.Parts) == 2 && imageFirst(w.Body) {
		in.Parts[0], in.Parts[1] = in.Parts[1], in.Parts[0]
	}
	if in.Parts != nil {
		r.Inputs = []neutral.EmbeddingInput{in}
	}
	if raw, ok := o.TakeRaw(memberConfig); ok {
		c, err := embedwire.Object(MultimodalName, "request embeddingConfig", raw)
		if err != nil {
			return nil, err
		}
		var n int
		if ok, err := embedwire.Take(MultimodalName, c, memberLength, &n); err != nil {
			return nil, err
		} else if ok {
			r.Dimensions = &n
		}
		if rest := c.Rest(); rest != nil {
			b, _ := json.Marshal(rest) // map keys in order: deterministic
			r.Extra.Set(MultimodalName, memberConfig, b)
		}
	}
	mediawire.Keep(&r.Extra, MultimodalName, o.Rest())
	return r, nil
}

// Peek reads the model from the path.
func (mmCodec) Peek(w *wire.Inbound) (wire.Peek, error) {
	m, err := invokeModel(MultimodalName, w)
	return wire.Peek{Model: m}, err
}

func (mmCodec) DecodeResponse(w *wire.Response) (*neutral.EmbeddingResponse, error) {
	return decodeResponse(MultimodalName, false, w)
}

func (mmCodec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	return encodeResponse(MultimodalName, false, r, opt)
}

// NewEmbeddingBodyReader reads an answer as it arrives: its one float record, then Response.
func (mmCodec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return newBodyReader(MultimodalName, false, r, limits)
}

func (mmCodec) DecodeError(w *wire.Response) *neutral.Error {
	return runtime.DecodeError(MultimodalName, w)
}

func (mmCodec) EncodeError(e *neutral.Error) *wire.Response {
	return runtime.EncodeError(MultimodalName, e)
}

// imageFirst reports whether a body names inputImage before inputText: the parts are read in the body's
// order.
func imageFirst(body []byte) bool {
	it := jsonscan.Open(body)
	for {
		m, ok := it.Next()
		switch {
		case !ok:
			return false
		case m.Is(memberText):
			return false
		case m.Is(memberImage):
			return true
		}
	}
}
