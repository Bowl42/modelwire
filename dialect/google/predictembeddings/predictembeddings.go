// Package predictembeddings is the codec of google.predict_embeddings: the embedding models of the
// Gemini Enterprise Agent Platform (formerly Vertex AI) called by their publisher model's predict method.
// Paths are relative to the base URL
// https://{region}-aiplatform.googleapis.com/v1/projects/{project}/locations/{region}: POST
// publishers/google/models/{model}:predict, a JSON body {"instances": [...], "parameters": {...}},
// answered by {"predictions": [...]} with one prediction per instance.
//
// The API has two instance shapes, one per reference page:
//
//   - Text embeddings (gemini-embedding-001, gemini-embedding-2, text-embedding-005,
//     text-multilingual-embedding-002): instances {content, task_type, title}; parameters {autoTruncate,
//     outputDimensionality}; each prediction is {embeddings: {values, statistics: {token_count,
//     truncated}}}. task_type takes RETRIEVAL_QUERY (the default when left blank), RETRIEVAL_DOCUMENT,
//     SEMANTIC_SIMILARITY, CLASSIFICATION, CLUSTERING, QUESTION_ANSWERING, FACT_VERIFICATION and
//     CODE_RETRIEVAL_QUERY (Purpose query, document, similarity, classification, clustering,
//     question_answering, fact_verification, code_query); title is "only valid with
//     task_type=RETRIEVAL_DOCUMENT" (a title under another purpose is a field_conflict); autoTruncate
//     defaults to true (Truncate auto: the page states no side; false is Truncate none, and start or end
//     have no value).
//   - Multimodal embeddings: instances {text, image: {bytesBase64Encoded | gcsUri, mimeType}, video:
//     {bytesBase64Encoded | gcsUri, videoSegmentConfig: {startOffsetSec, endOffsetSec, intervalSec}}};
//     parameter dimension (128, 256, 512 or 1408, for text and image only); each prediction is
//     {textEmbedding, imageEmbedding, videoEmbeddings: [{startOffsetSec, endOffsetSec, embedding}]}, and
//     the answer carries deployedModelId. Each modality of an instance is embedded apart: one input gives
//     one record per modality, and one per video segment, with Vector.Modality (text, image, video) and,
//     for a video segment, Vector.Span (StartSeconds, EndSeconds). The videoSegmentConfig of a video part
//     is kept in the part's Extra.
//
// Which shape a request takes: a request read from the wire is written in the shape it came in (the
// private marker "@instances" in its Extra); otherwise the multimodal shape where an input has a part
// that is not text, or where the catalog model gives one record per modality
// (embedding.records_per_input per_modality), else the text shape. An answer is read by the shape of
// each prediction (embeddings, or textEmbedding/imageEmbedding/videoEmbeddings); it is written in the
// multimodal shape where a record names its modality, else the text shape.
//
// Media is written as bytesBase64Encoded (a lazy base64 segment of the body, no encoded copy) or as a
// gs:// gcsUri; the image mimeType is written where the part states one (the video object has no
// mimeType member). Members the codec does not model are kept: unknown members of the body under their
// own names in the request's Extra, unknown parameters as "parameters.<name>", unknown members of an
// instance in the input's Extra (a task_type that differs between instances stays there too), unknown
// members of a media object in the part's Extra; unknown members of a prediction as
// "prediction[<i>].<name>" in the answer's Extra, and unknown members of an embeddings object or a video
// segment in the record's Extra (statistics.token_count, the input's token count, is kept there as well
// so the answer can be written again).
//
// Usage: the text answer counts each input's tokens (statistics.token_count); InputTokens is their sum,
// reported where every text prediction states one; the counts are not one object, so Usage.Raw is nil.
// The multimodal answer reports no usage.
//
// Not documented, so not modelled: a request id response header (RequestIDHeader is ""); whether
// gemini-embedding-2, which the multimodal page lists as its supported model, takes the multimodal
// instance shape over :predict (the page shows only SDK examples for it, and REST examples for
// multimodalembedding@001); the multimodal page's integer startOffsetSec and endOffsetSec are read as any
// JSON number. The pages document no inline audio or document field: such parts are refused. The error
// body is the Google Cloud one (gcpwire).
//
// Sources (read 2026-11-20):
// https://docs.cloud.google.com/vertex-ai/generative-ai/docs/model-reference/text-embeddings-api ,
// https://docs.cloud.google.com/vertex-ai/generative-ai/docs/model-reference/multimodal-embeddings-api .
package predictembeddings

import (
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/google/internal/gcpwire"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	// Name is the catalog dialect name.
	Name = "google.predict_embeddings"
	// method is the publisher model method.
	method = "predict"
	// paramPrefix marks Extra fields of the request's parameters.
	paramPrefix = "parameters."
	// shapeMark is the private marker of the instance shape a request was read in.
	shapeMark   = "instances"
	shapeText   = "text"
	shapeMulti  = "multimodal"
	predPrefix  = "prediction["
	segmentKey  = "videoSegmentConfig"
	tokenKey    = "statistics.token_count"
	documentVal = "RETRIEVAL_DOCUMENT"
)

// PredictEmbeddings is the predict API of the platform's embedding models (google.predict_embeddings).
var PredictEmbeddings = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](codec{})

type codec struct{}

var (
	_ wire.EmbeddingCodec  = codec{}
	_ wire.EmbeddingBodies = codec{}
	_ wire.BodyPatcher     = codec{}
	_ wire.FieldPaths      = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the pages name no request id header.
func (codec) RequestIDHeader() string { return "" }

// purposes are task_type's values, by registry embedding_purposes word, in the page's order.
var purposes = [...][2]string{
	{"query", "RETRIEVAL_QUERY"}, {"document", "RETRIEVAL_DOCUMENT"}, {"similarity", "SEMANTIC_SIMILARITY"},
	{"classification", "CLASSIFICATION"}, {"clustering", "CLUSTERING"}, {"question_answering", "QUESTION_ANSWERING"},
	{"fact_verification", "FACT_VERIFICATION"}, {"code_query", "CODE_RETRIEVAL_QUERY"},
}

// purposeValue is the task_type a purpose word takes: the catalog model's own value, else the
// dialect's.
func purposeValue(word string, m *catalog.Model) (string, bool) {
	if m != nil && m.Embedding != nil {
		for _, p := range m.Embedding.Purposes {
			if p.Word == word {
				return p.Value, true
			}
		}
	}
	for _, p := range purposes {
		if p[0] == word {
			return p[1], true
		}
	}
	return "", false
}

// purposeWord is the word of a task_type value of the dialect's.
func purposeWord(v string) (string, bool) {
	for _, p := range purposes {
		if p[1] == v {
			return p[0], true
		}
	}
	return "", false
}

// FieldPaths are the request fields whose defaults the text page states: task_type (RETRIEVAL_QUERY) as
// the purpose it is, autoTruncate (true) as the truncation.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "purpose", Field: "task_type", Value: func(v any, _ *catalog.Model) (any, bool) {
		s, ok := v.(string)
		if !ok {
			return nil, false
		}
		return purposeWord(s)
	}},
	{Path: "truncate", Field: "autoTruncate", Value: func(v any, _ *catalog.Model) (any, bool) {
		switch v {
		case true, "true":
			return "auto", true
		case false, "false":
			return "none", true
		}
		return nil, false
	}},
}

// multimodal reports whether a request is written as multimodal instances (see the package doc).
func multimodal(r *neutral.EmbeddingRequest, m *catalog.Model) bool {
	if raw, ok := r.Extra.Of(Name)["@"+shapeMark]; ok {
		return string(raw) == `"`+shapeMulti+`"`
	}
	for i := range r.Inputs {
		for j := range r.Inputs[i].Parts {
			if r.Inputs[i].Parts[j].Type != neutral.PartText {
				return true
			}
		}
	}
	return m != nil && m.Embedding != nil && m.Embedding.RecordsPerInput == "per_modality"
}

// writable reports whether a media object can carry a part's media: bytes, or a gs:// URI.
func writable(m *neutral.Media) bool {
	return m != nil && (m.Data != nil || strings.HasPrefix(m.URL, "gs://"))
}

// ---------------------------------------------------------------- check

// CheckRequest states the dialect's rules: a model for the path, at least one input, each input one
// text (text instances) or at most one text, one image and one video (multimodal instances), media as
// bytes or a gs:// URI, float vectors in JSON, a purpose task_type has a value for, a title only with
// the document purpose, truncation auto or none; what neither shape has a field for is unrepresentable.
// With d.Checking(), also what the catalog says (wire.CheckEmbedding).
func (codec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model", Message: "the model goes in the path"})
	}
	if len(r.Inputs) == 0 {
		d.Add(wire.Issue{Code: "inputs_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs", Message: "predict embeds at least one instance"})
	}
	multi := multimodal(r, opt.Model)
	purpose := ""
	if r.Purpose != "" && !multi {
		v, ok := purposeValue(r.Purpose, opt.Model)
		if !ok {
			d.Add(wire.Unrep("value_unsupported", "purpose", wire.ImpactRemovesSetting, "task_type has no value for the purpose %s", r.Purpose))
		}
		purpose = v
	}
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if len(in.Tokens) > 0 {
			d.Add(wire.Unrep("field_unrepresentable", wire.InputPath(i)+".tokens", wire.ImpactRemovesInput, "an instance takes no token ids"))
		}
		if len(in.Parts) == 0 && len(in.Tokens) == 0 {
			d.Add(wire.Issue{Code: "input_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: wire.InputPath(i), Message: "the input has no part"})
		}
		if multi {
			checkMulti(d, r, i)
			if in.Title != "" {
				d.Add(wire.Unrep("field_unrepresentable", wire.InputPath(i)+".title", wire.ImpactRemovesSetting, "a multimodal instance has no title"))
			}
			continue
		}
		switch {
		case len(in.Parts) > 1:
			d.Add(wire.InputPartsUnrepresentable(r, i, "a text instance is one text (content)"))
		case len(in.Parts) == 1 && in.Parts[0].Type != neutral.PartText:
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i)+".parts[0]", wire.ImpactRemovesInput, "a text instance takes text only"))
		}
		if in.Title != "" {
			tt := purpose
			if raw, ok := in.Extra.Of(Name)["task_type"]; ok {
				tt, _ = jsonscan.String(raw)
			}
			if tt != documentVal {
				d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: wire.InputPath(i) + ".title",
					Message: "title is only valid with task_type RETRIEVAL_DOCUMENT (purpose document)",
					Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, wire.InputPath(i)+".title")}})
			}
		}
	}
	if multi {
		if r.Purpose != "" {
			d.Add(wire.Unrep("field_unrepresentable", "purpose", wire.ImpactRemovesSetting, "a multimodal instance has no task_type"))
		}
		if r.Truncate != "" {
			d.Add(wire.Unrep("field_unrepresentable", "truncate", wire.ImpactRemovesSetting, "the multimodal parameters have no autoTruncate"))
		}
	} else if r.Truncate != "" && r.Truncate != "auto" && r.Truncate != "none" {
		d.Add(wire.Unrep("value_unsupported", "truncate", wire.ImpactRemovesSetting, "autoTruncate truncates on a side the page does not state; it has no %s", r.Truncate))
	}
	for i, t := range r.Types {
		if t != neutral.VectorFloat {
			d.Add(wire.Unrep("value_unsupported", fmt.Sprintf("types[%d]", i), wire.ImpactChangesOutputFormat, "predict gives float vectors only"))
		}
	}
	switch r.Packing {
	case neutral.PackBase64:
		d.Add(wire.Unrep("value_unsupported", "packing", wire.ImpactChangesOutputFormat, "predict answers in JSON numbers"))
	case neutral.PackJSON:
		d.Note("packing_implied", "packing", "predict takes no packing: it answers in JSON numbers, as asked")
	}
	wire.EmbeddingForeign(d, r, Name, opt.Dialect)
	for _, f := range [...]struct {
		set  bool
		path string
	}{{r.Instructions != "", "instructions"}, {r.Normalize != nil, "normalize"}, {r.Output != nil, "output"},
		{r.Deferred, "deferred"}, {r.User != "", "user"}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "predict has no field for %s", f.path))
		}
	}
	if d.Checking() {
		wire.CheckEmbedding(Name, r, opt, d)
	}
}

// checkMulti checks the parts of a multimodal input: at most one text, one image and one video, media
// as bytes or a gs:// URI.
func checkMulti(d *wire.Diagnosis, r *neutral.EmbeddingRequest, i int) {
	var texts, images, videos int
	for j := range r.Inputs[i].Parts {
		p := &r.Inputs[i].Parts[j]
		switch p.Type {
		case neutral.PartText:
			texts++
		case neutral.PartImage, neutral.PartVideo:
			if p.Type == neutral.PartImage {
				images++
			} else {
				videos++
			}
			if !writable(p.Media) {
				d.Add(wire.Unrep("media_source_unrepresentable", fmt.Sprintf("%s.parts[%d]", wire.InputPath(i), j), wire.ImpactRemovesInput,
					"an instance takes media as base64 bytes or a gs:// URI"))
			}
			at := func() string { return fmt.Sprintf("%s.parts[%d]", wire.InputPath(i), j) }
			if p.Type == neutral.PartImage {
				wire.UnsentMedia(d, at, "an instance's image", p.Media, "data", "url", "file_id", "mime_type")
			} else {
				wire.UnsentMedia(d, at, "an instance's video", p.Media, "data", "url", "file_id")
			}
		default:
			d.Add(wire.Unrep("input_unrepresentable", fmt.Sprintf("%s.parts[%d]", wire.InputPath(i), j), wire.ImpactRemovesInput,
				"a multimodal instance takes text, an image and a video; not %s", p.Type))
		}
	}
	if texts > 1 || images > 1 || videos > 1 {
		d.Add(wire.InputPartsUnrepresentable(r, i, "a multimodal instance has one text, one image and one video at most"))
	}
}

// ---------------------------------------------------------------- errors

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return gcpwire.DecodeError(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(gcpwire.EncodeError(Name, e))
}
