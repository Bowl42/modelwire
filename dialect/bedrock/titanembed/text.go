package titanembed

import (
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/embedwire"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TextName is the dialect of Titan Text Embeddings bodies.
const TextName = "bedrock.titan_text_embeddings"

// TextEmbeddings is Titan Text Embeddings G1 and V2 on Bedrock (bedrock.titan_text_embeddings).
var TextEmbeddings = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](textCodec{})

// textCodec is the bedrock.titan_text_embeddings codec. G1 takes inputText only; that dimensions,
// normalize and embeddingTypes reach a model that takes them is the catalog's (CheckEmbedding).
type textCodec struct{}

var (
	_ wire.EmbeddingCodec  = textCodec{}
	_ wire.EmbeddingBodies = textCodec{}
	_ wire.FieldPaths      = textCodec{}
	_ wire.BodyPatcher     = textCodec{}
)

func (textCodec) Name() string { return TextName }

// RequestIDHeader: the InvokeModel reference documents none.
func (textCodec) RequestIDHeader() string { return "" }

// The request's members.
const (
	memberText       = "inputText"
	memberDimensions = "dimensions"
	memberNormalize  = "normalize"
	memberTypes      = "embeddingTypes"
)

// FieldPaths: the V2 fields whose defaults the page states (dimensions 1024, normalize true,
// embeddingTypes float).
func (textCodec) FieldPaths() []wire.FieldPath { return textPaths }

var textPaths = []wire.FieldPath{
	{Path: "dimensions", Field: memberDimensions, Format: true, Value: embedwire.IntValue},
	{Path: "normalize", Field: memberNormalize, Format: true},
	{Path: "types", Field: memberTypes, Format: true, Value: embedwire.TypesValue},
}

// CheckRequest reports what keeps a request from being one Titan Text Embeddings body: one input of one
// text, float vectors (binary vectors are refused: how their integers carry the bits is not documented),
// and the fields the body has no place for.
func (textCodec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	runtime.ModelRequired(d, r.Model)
	embedwire.Unsent(d, TextName, r, embedwire.TakesDimensions|embedwire.TakesNormalize)
	if embedwire.OneInput(d, TextName, r) {
		in := &r.Inputs[0]
		switch {
		case len(in.Parts) == 0 && len(in.Tokens) == 0:
			d.Add(wire.Issue{Code: "input_empty", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: wire.InputPath(0), Message: "inputText needs a text"})
		case len(in.Parts) > 1:
			d.Add(wire.InputPartsUnrepresentable(r, 0, "inputText is one text, not %d fused parts", len(in.Parts)))
		case len(in.Parts) == 1 && in.Parts[0].Type != neutral.PartText:
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(0)+".parts[0]", wire.ImpactRemovesInput, "Titan Text Embeddings embeds text only, not %s", in.Parts[0].Type))
		}
	}
	for i, t := range r.Types {
		switch t {
		case neutral.VectorFloat:
		case neutral.VectorBinary:
			d.Add(wire.Unrep("value_unrepresentable", fmt.Sprintf("types[%d]", i), wire.ImpactChangesOutputFormat,
				"not documented: how a Titan binary vector's integers carry its bits, so its answer cannot be read"))
		default:
			d.Add(wire.Unrep("value_unrepresentable", fmt.Sprintf("types[%d]", i), wire.ImpactChangesOutputFormat, "embeddingTypes takes float and binary, not %s", t))
		}
	}
	if d.Checking() {
		wire.CheckEmbedding(TextName, r, opt, d)
	}
}

// EncodeRequest renders the body as it is (CheckRequest says what it must hold).
func (textCodec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", TextName)
	}
	if len(r.Inputs) != 1 || len(r.Inputs[0].Parts) != 1 || r.Inputs[0].Parts[0].Type != neutral.PartText {
		return nil, fmt.Errorf("%s: the body embeds one input of one text", TextName)
	}
	var w embedwire.Writer
	w.Open('{')
	w.Member(memberText, r.Inputs[0].Parts[0].Text)
	if r.Dimensions != nil {
		w.Member(memberDimensions, *r.Dimensions)
	}
	if r.Normalize != nil {
		w.Member(memberNormalize, *r.Normalize)
	}
	if len(r.Types) > 0 {
		w.Member(memberTypes, r.Types)
	}
	w.Extra(r.Extra.Of(TextName), memberText, memberDimensions, memberNormalize, memberTypes)
	w.Close('}')
	out := runtime.InvokeRequest(r.Model, false, nil)
	out.Body = w.Body()
	return out, nil
}

// DecodeRequest reads an InvokeModel body; members it does not know stay in Extra.
func (textCodec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	model, err := invokeModel(TextName, w)
	if err != nil {
		return nil, err
	}
	o, err := embedwire.Object(TextName, "request", w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingRequest{Model: model}
	var text string
	if ok, err := embedwire.Take(TextName, o, memberText, &text); err != nil {
		return nil, err
	} else if ok {
		r.Inputs = []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: text}}}}
	}
	var dims int
	if ok, err := embedwire.Take(TextName, o, memberDimensions, &dims); err != nil {
		return nil, err
	} else if ok {
		r.Dimensions = &dims
	}
	var norm bool
	if ok, err := embedwire.Take(TextName, o, memberNormalize, &norm); err != nil {
		return nil, err
	} else if ok {
		r.Normalize = &norm
	}
	if _, err := embedwire.Take(TextName, o, memberTypes, &r.Types); err != nil {
		return nil, err
	}
	mediawire.Keep(&r.Extra, TextName, o.Rest())
	return r, nil
}

// invokeModel reads the model of an InvokeModel request; the streaming operation is refused (AWS
// documents no stream for embedding bodies).
func invokeModel(name string, w *wire.Inbound) (string, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	if stream {
		return "", fmt.Errorf("%s: AWS documents no response stream for embedding bodies", name)
	}
	return model, nil
}

// Peek reads the model from the path.
func (textCodec) Peek(w *wire.Inbound) (wire.Peek, error) {
	m, err := invokeModel(TextName, w)
	return wire.Peek{Model: m}, err
}

func (textCodec) DecodeResponse(w *wire.Response) (*neutral.EmbeddingResponse, error) {
	return decodeResponse(TextName, true, w)
}

func (textCodec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	return encodeResponse(TextName, true, r, opt)
}

// NewEmbeddingBodyReader reads an answer as it arrives: its one float record, then Response.
func (textCodec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return newBodyReader(TextName, true, r, limits)
}

func (textCodec) DecodeError(w *wire.Response) *neutral.Error {
	return runtime.DecodeError(TextName, w)
}

func (textCodec) EncodeError(e *neutral.Error) *wire.Response {
	return runtime.EncodeError(TextName, e)
}
