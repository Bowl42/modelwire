// Package novaembed is the codec of Amazon Nova Multimodal Embeddings bodies on Bedrock,
// bedrock.nova_embeddings: the synchronous SINGLE_EMBEDDING body of InvokeModel (POST
// model/{modelId}/invoke on bedrock-runtime) and the SEGMENTED_EMBEDDING job of StartAsyncInvoke (POST
// async-invoke, polled with GetAsyncInvoke), whose embeddings the job writes to Amazon S3.
//
// Sources (read 2026-11-20):
//   - https://docs.aws.amazon.com/nova/latest/userguide/embeddings-schema.html: the synchronous and
//     asynchronous request schemas ({"schemaVersion" (optional, "nova-multimodal-embed-v1"), "taskType",
//     "singleEmbeddingParams" | "segmentedEmbeddingParams": {"embeddingPurpose" (required),
//     "embeddingDimension" (256, 384, 1024, 3072; default 3072), exactly one of "text" {"truncationMode"
//     (required: START, END, NONE), "value" | "source", "segmentationConfig"}, "image" {"format",
//     "source", "detailLevel"}, "audio" {"format", "source", "segmentationConfig"}, "video" {"format",
//     "source", "embeddingMode" (required), "segmentationConfig"}}}; segmentationConfig is required in
//     the asynchronous schema and absent from the synchronous one), the InvokeModel answer {"embeddings":
//     [{"embeddingType", "embedding", "truncatedCharLength"}]}, the StartAsyncInvoke answer, and the
//     job's output files (segmented-embedding-result.json and one embedding-<modality>.jsonl per
//     modality);
//   - https://docs.aws.amazon.com/nova/latest/userguide/nova-embeddings.html: the synchronous and
//     asynchronous examples, source {"s3Location": {"uri"}};
//   - https://docs.aws.amazon.com/nova/latest/nova2-userguide/embeddings.html: s3Location's "bucketOwner";
//   - the Bedrock Runtime API reference (StartAsyncInvoke, GetAsyncInvoke), through
//     dialect/bedrock/internal/runtime.
//
// One request embeds one input of one part (several inputs: inputs_unrepresentable; a fused input:
// input_parts_unrepresentable, whose split action makes one input per part). A request with Deferred is
// the segmented job: its Output is the s3:// location the job writes under, and its answers are
// GetAsyncInvoke's job states (EmbeddingResponse.Job). A text part is "value"; a document part of
// text/plain in S3 is a text "source"; image, audio and video parts are their S3 objects, the media type
// written as the format word (video/mpeg as mpeg; mpg, read, is remembered). truncationMode is the
// request's Truncate (none, start, end). The embeddingPurpose values the page defines are, by registry
// word: document GENERIC_INDEX, query GENERIC_RETRIEVAL, classification CLASSIFICATION, clustering
// CLUSTERING; the modality-specific retrieval values (TEXT_RETRIEVAL, IMAGE_RETRIEVAL, VIDEO_RETRIEVAL,
// DOCUMENT_RETRIEVAL, AUDIO_RETRIEVAL) name no registry word and stay in Extra as written. The members of
// a modality object the neutral form does not hold (detailLevel, embeddingMode, segmentationConfig) are
// the input's Extra; the other members of the params object, the request's.
//
// An answer's record is one float vector for input 0, its Modality the embeddingType (text, image,
// video, audio; AUDIO_VIDEO_COMBINED is fusion); truncatedCharLength marks it Truncated and stays in its
// Extra. The answers report no usage and name no model.
//
// Not documented: the field of SourceObject that carries inline bytes. The schema refers to a "Common
// Objects" section it does not show, and says only that "the bytes option of the SourceObject is not
// applicable for text inputs"; the user guide says content may be passed "inline as a base64 encoding"
// without naming the field. Inline media is therefore refused (media_source_unrepresentable): send it from
// Amazon S3. A source of another form read from a request is kept as it came (the input's Extra
// "source") and written back. Also not documented: whether the job's output files are compressed (they
// are read as h's Content-Encoding says), and the modality of a .jsonl file's lines (its name says it:
// the records it gives have no Modality). The schema says segment end character positions are both
// inclusive ("all ending text positions ... are inclusive") and exclusive (segmentEndCharPosition "The
// ending character (exclusive) position"): Span.EndChar is the value as written.
package novaembed

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/embedwire"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Name is the dialect of Nova Multimodal Embeddings bodies.
const Name = "bedrock.nova_embeddings"

// Embeddings is Amazon Nova Multimodal Embeddings on Bedrock (bedrock.nova_embeddings).
var Embeddings = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](codec{})

type codec struct{}

var (
	_ wire.EmbeddingCodec                         = codec{}
	_ wire.EmbeddingBodies                        = codec{}
	_ wire.Jobs                                   = codec{}
	_ wire.FieldPaths                             = codec{}
	_ wire.ResultFiles[neutral.EmbeddingResponse] = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the InvokeModel reference documents none.
func (codec) RequestIDHeader() string { return "" }

// Wire words.
const (
	taskSingle      = "SINGLE_EMBEDDING"
	taskSegmented   = "SEGMENTED_EMBEDDING"
	paramsSingle    = "singleEmbeddingParams"
	paramsSegmented = "segmentedEmbeddingParams"

	memberSchema       = "schemaVersion"
	memberTask         = "taskType"
	memberPurpose      = "embeddingPurpose"
	memberDimension    = "embeddingDimension"
	memberTruncation   = "truncationMode"
	memberValue        = "value"
	memberSource       = "source"
	memberFormat       = "format"
	memberMode         = "embeddingMode"
	memberSegmentation = "segmentationConfig"

	markSchema = "schemaVersion"
	markOwner  = "bucketOwner"
	markFormat = "format"
)

// purposes are the embeddingPurpose values the schema defines that a registry word names.
var purposes = []embedwire.Purpose{{Word: "document", Value: "GENERIC_INDEX"}, {Word: "query", Value: "GENERIC_RETRIEVAL"},
	{Word: "classification", Value: "CLASSIFICATION"}, {Word: "clustering", Value: "CLUSTERING"}}

// modalities are the members a part goes in, by modality.
var modalities = [...]string{"text", "image", "audio", "video"}

// formats are the format words of each modality and the media types they stand for (mpeg and mpg both
// video/mpeg: mpeg is written, mpg read is remembered).
var formats = [...]struct{ modality, word, mime string }{
	{"image", "png", "image/png"}, {"image", "jpeg", "image/jpeg"}, {"image", "gif", "image/gif"}, {"image", "webp", "image/webp"},
	{"audio", "mp3", "audio/mpeg"}, {"audio", "wav", "audio/wav"}, {"audio", "ogg", "audio/ogg"},
	{"video", "mp4", "video/mp4"}, {"video", "mov", "video/quicktime"}, {"video", "mkv", "video/x-matroska"}, {"video", "webm", "video/webm"},
	{"video", "flv", "video/x-flv"}, {"video", "mpeg", "video/mpeg"}, {"video", "mpg", "video/mpeg"}, {"video", "wmv", "video/x-ms-wmv"},
	{"video", "3gp", "video/3gpp"},
}

// aliases are other names of the media types the format words stand for.
var aliases = [...]struct{ alias, mime string }{{"image/jpg", "image/jpeg"}, {"audio/mp3", "audio/mpeg"}, {"audio/x-wav", "audio/wav"},
	{"audio/wave", "audio/wav"}, {"audio/vnd.wave", "audio/wav"}}

// formatWord is the format word of a media type for a modality: the word the request was read with
// (marked on the input) where it still stands for the media type, else the table's first.
func formatWord(modality, mime string, x neutral.Extra) string {
	for _, a := range aliases {
		if mime == a.alias {
			mime = a.mime
		}
	}
	if raw := x.Of(Name)["@"+markFormat]; len(raw) > 2 && raw[0] == '"' {
		for _, f := range formats {
			if f.modality == modality && f.mime == mime && string(raw[1:len(raw)-1]) == f.word {
				return f.word
			}
		}
	}
	for _, f := range formats {
		if f.modality == modality && f.mime == mime {
			return f.word
		}
	}
	return ""
}

// modalityOf is the member a part goes in, "" for a part the body has no place for.
func modalityOf(p *neutral.Part) string {
	switch p.Type {
	case neutral.PartText:
		return "text"
	case neutral.PartDocument:
		if p.Media != nil && (p.Media.MIMEType == "text/plain" || p.Media.MIMEType == "") {
			return "text"
		}
	case neutral.PartImage:
		return "image"
	case neutral.PartAudio:
		return "audio"
	case neutral.PartVideo:
		return "video"
	}
	return ""
}

var truncation = [...]struct{ neutral, wire string }{{"none", "NONE"}, {"start", "START"}, {"end", "END"}}

func truncationWire(t string) string {
	for _, x := range truncation {
		if x.neutral == t {
			return x.wire
		}
	}
	return ""
}

// FieldPaths: embeddingDimension, whose default (3072) the schema states.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{{Path: "dimensions", Field: memberDimension, Format: true, Value: embedwire.IntValue}}

// ---------------------------------------------------------------- requests

// CheckRequest reports what keeps a request from being one Nova Embeddings body: one input of one part,
// media from Amazon S3 in a format the schema lists, a purpose, a truncation for text, the members the
// schema requires (embeddingMode for video; segmentationConfig for text, audio and video in a job),
// float vectors, an output location for a job, and the fields the body has no place for.
func (codec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	runtime.ModelRequired(d, r.Model)
	embedwire.Unsent(d, Name, r, embedwire.TakesDimensions|embedwire.TakesPurpose|embedwire.TakesTruncate|embedwire.TakesDeferred)
	if r.Deferred {
		runtime.CheckOutput(d, r.Output)
	} else if r.Output != nil {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "only the segmented job (deferred) writes to an output location"))
	}
	modality := ""
	if embedwire.OneInput(d, Name, r) {
		modality = checkInput(d, r)
	}
	switch {
	case r.Truncate == "" && modality == "text":
		d.Add(wire.Issue{Code: "truncate_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "truncate", Message: "truncationMode is required for text"})
	case r.Truncate == "" || modality == "":
	case modality != "text":
		d.Add(wire.Unrep("field_unrepresentable", "truncate", wire.ImpactRemovesSetting, "truncationMode applies to text, not %s", modality))
	case truncationWire(r.Truncate) == "":
		d.Add(wire.Unrep("value_unrepresentable", "truncate", wire.ImpactRemovesSetting, "truncationMode has no %s", r.Truncate))
	}
	if r.Purpose != "" {
		if _, ok := embedwire.PurposeValue(opt.Model, purposes, r.Purpose); !ok {
			d.Add(wire.Unrep("value_unrepresentable", "purpose", wire.ImpactRemovesSetting, "embeddingPurpose has no value for purpose %s", r.Purpose))
		}
	} else if r.Extra.Of(Name)[memberPurpose] == nil {
		d.Add(wire.Issue{Code: "purpose_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "purpose", Message: "embeddingPurpose is required"})
	}
	for i, t := range r.Types {
		if t != neutral.VectorFloat {
			d.Add(wire.Unrep("value_unrepresentable", fmt.Sprintf("types[%d]", i), wire.ImpactChangesOutputFormat, "Nova Embeddings gives float vectors only, not %s", t))
		}
	}
	if d.Checking() {
		wire.CheckEmbedding(Name, r, opt, d)
	}
}

// checkInput checks the one input; it returns its modality ("" where it has none the body takes).
func checkInput(d *wire.Diagnosis, r *neutral.EmbeddingRequest) string {
	in := &r.Inputs[0]
	switch {
	case len(in.Parts) == 0:
		if len(in.Tokens) == 0 {
			d.Add(wire.Issue{Code: "input_empty", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: wire.InputPath(0), Message: "an input needs a part"})
		}
		return ""
	case len(in.Parts) > 1:
		d.Add(wire.InputPartsUnrepresentable(r, 0, "Nova Embeddings embeds exactly one of text, image, audio and video per request, not %d fused parts", len(in.Parts)))
		return ""
	}
	p := &in.Parts[0]
	at := func() string { return "inputs[0].parts[0]" }
	m := modalityOf(p)
	if m == "" {
		d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "Nova Embeddings embeds text, images, audio and video, not %s", p.Type))
		return ""
	}
	x := in.Extra.Of(Name)
	if p.Type != neutral.PartText {
		checkSource(d, at, p.Media, x[memberSource] != nil)
		if m != "text" && p.Media != nil && formatWord(m, p.Media.MIMEType, in.Extra) == "" {
			d.Add(wire.Unrep("media_type_unrepresentable", at(), wire.ImpactRemovesInput, "format takes no %s of media type %q", m, p.Media.MIMEType))
		}
	}
	if m == "video" && x[memberMode] == nil {
		d.Add(wire.Issue{Code: "embedding_mode_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: embedwire.ExtraPath(0, Name, memberMode),
			Message: "a video needs embeddingMode (AUDIO_VIDEO_COMBINED or AUDIO_VIDEO_SEPARATE) in the input's extra"})
	}
	seg := x[memberSegmentation] != nil
	switch {
	case r.Deferred && m != "image" && !seg:
		d.Add(wire.Issue{Code: "segmentation_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: embedwire.ExtraPath(0, Name, memberSegmentation),
			Message: "the segmented job needs segmentationConfig for " + m + " in the input's extra"})
	case !r.Deferred && seg:
		d.Add(wire.Unrep("field_unrepresentable", embedwire.ExtraPath(0, Name, memberSegmentation), wire.ImpactRemovesSetting, "only the segmented job (deferred) takes segmentationConfig"))
	}
	return m
}

// checkSource checks where a media part comes from: an s3:// object, or a source kept as it came.
func checkSource(d *wire.Diagnosis, at func() string, m *neutral.Media, kept bool) {
	switch {
	case m == nil:
		d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "a part without media"})
	case m.Data != nil:
		d.Add(wire.Unrep("media_source_unrepresentable", at(), wire.ImpactRemovesInput,
			"not documented: the field of SourceObject that carries inline bytes; send the media from Amazon S3"))
	case strings.HasPrefix(m.URL, "s3://"):
		embedwire.UnsentMedia(d, at, "a Nova Embeddings source", m)
	case m.URL == "" && m.FileID == "" && kept:
	default:
		d.Add(wire.Unrep("media_source_unrepresentable", at(), wire.ImpactRemovesInput, "Nova Embeddings reads media from Amazon S3 (s3://) only"))
	}
}

// EncodeRequest renders the request as it is: InvokeModel, or StartAsyncInvoke for a deferred one.
func (codec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id", Name)
	}
	if len(r.Inputs) != 1 || len(r.Inputs[0].Parts) != 1 {
		return nil, fmt.Errorf("%s: the body embeds one input of one part", Name)
	}
	in := &r.Inputs[0]
	p := &in.Parts[0]
	m := modalityOf(p)
	if m == "" {
		return nil, fmt.Errorf("%s: no place for a %s part", Name, p.Type)
	}
	task, params := taskSingle, paramsSingle
	if r.Deferred {
		task, params = taskSegmented, paramsSegmented
	}
	x := r.Extra.Of(Name)
	var w embedwire.Writer
	w.Open('{')
	if v := x["@"+markSchema]; v != nil {
		w.Member(memberSchema, v)
	}
	w.Member(memberTask, task)
	w.Key(params)
	w.Open('{')
	if r.Purpose != "" {
		v, ok := embedwire.PurposeValue(opt.Model, purposes, r.Purpose)
		if !ok {
			return nil, fmt.Errorf("%s: embeddingPurpose has no value for purpose %s", Name, r.Purpose)
		}
		w.Member(memberPurpose, v)
	}
	if r.Dimensions != nil {
		w.Member(memberDimension, *r.Dimensions)
	}
	w.Key(m)
	w.Open('{')
	ix := in.Extra.Of(Name)
	if m == "text" {
		if r.Truncate != "" {
			t := truncationWire(r.Truncate)
			if t == "" {
				return nil, fmt.Errorf("%s: truncationMode has no %s", Name, r.Truncate)
			}
			w.Member(memberTruncation, t)
		}
		if p.Type == neutral.PartText {
			w.Member(memberValue, p.Text)
		} else if err := writeSource(&w, p.Media, ix); err != nil {
			return nil, err
		}
	} else {
		if p.Media == nil {
			return nil, fmt.Errorf("%s: a %s part without media", Name, m)
		}
		f := formatWord(m, p.Media.MIMEType, in.Extra)
		if f == "" {
			return nil, fmt.Errorf("%s: format takes no %s of media type %q", Name, m, p.Media.MIMEType)
		}
		w.Member(memberFormat, f)
		if err := writeSource(&w, p.Media, ix); err != nil {
			return nil, err
		}
	}
	w.Extra(ix, memberTruncation, memberValue, memberSource, memberFormat)
	w.Close('}')
	skip := []string{memberDimension, "text", "image", "audio", "video"}
	if r.Purpose != "" {
		skip = append(skip, memberPurpose)
	}
	w.Extra(x, skip...)
	w.Close('}')
	w.Close('}')
	if r.Deferred {
		return runtime.StartRequest(Name, r.Model, w.Body().Flat(), r.Output, r.Extra)
	}
	out := runtime.InvokeRequest(r.Model, false, nil)
	out.Body = w.Body()
	return out, nil
}

// writeSource writes source: the media's S3 object (with the bucket owner marked on the input), or the
// source kept as it came.
func writeSource(w *embedwire.Writer, m *neutral.Media, x map[string]json.RawMessage) error {
	switch {
	case m != nil && strings.HasPrefix(m.URL, "s3://"):
		w.Key(memberSource)
		w.Open('{')
		w.Key("s3Location")
		w.Open('{')
		w.Member("uri", m.URL)
		if o := x["@"+markOwner]; o != nil {
			w.Member(markOwner, o)
		}
		w.Close('}')
		w.Close('}')
	case (m == nil || m.URL == "" && m.Data == nil) && x[memberSource] != nil:
		w.Member(memberSource, x[memberSource])
	default:
		return fmt.Errorf("%s: media goes from Amazon S3 (s3://)", Name)
	}
	return nil
}

// DecodeRequest reads an InvokeModel body or a StartAsyncInvoke request.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	r := &neutral.EmbeddingRequest{}
	body, wantTask, params := w.Body, taskSingle, paramsSingle
	if runtime.IsAsyncStart(w) {
		model, input, out, err := runtime.ReadStart(Name, w, &r.Extra)
		if err != nil {
			return nil, err
		}
		r.Model, r.Output, r.Deferred, body = model, out, true, input
		wantTask, params = taskSegmented, paramsSegmented
	} else {
		model, err := invokeModel(w)
		if err != nil {
			return nil, err
		}
		r.Model = model
	}
	o, err := embedwire.Object(Name, "request", body)
	if err != nil {
		return nil, err
	}
	var schema, task string
	if ok, err := embedwire.Take(Name, o, memberSchema, &schema); err != nil {
		return nil, err
	} else if ok {
		mediawire.SetMark(&r.Extra, Name, markSchema, schema)
	}
	if _, err := embedwire.Take(Name, o, memberTask, &task); err != nil {
		return nil, err
	}
	if task != wantTask {
		return nil, fmt.Errorf("%s request: taskType %q; this operation takes %s", Name, task, wantTask)
	}
	raw, ok := o.TakeRaw(params)
	if !ok {
		return nil, fmt.Errorf("%s request: no %s", Name, params)
	}
	if rest := o.Rest(); rest != nil {
		return nil, fmt.Errorf("%s request: members %v the schema does not name", Name, mediawire.Keys(mediawire.JSON(rest)))
	}
	po, err := embedwire.Object(Name, params, raw)
	if err != nil {
		return nil, err
	}
	if raw, ok := po[memberPurpose]; ok {
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("%s request: embeddingPurpose: %w", Name, err)
		}
		if word, ok := embedwire.PurposeWord(purposes, v); ok {
			r.Purpose = word
			delete(po, memberPurpose)
		} // the modality-specific values stay in Extra
	}
	var dims int
	if ok, err := embedwire.Take(Name, po, memberDimension, &dims); err != nil {
		return nil, err
	} else if ok {
		r.Dimensions = &dims
	}
	for _, m := range modalities {
		raw, ok := po.TakeRaw(m)
		if !ok {
			continue
		}
		if len(r.Inputs) > 0 {
			return nil, fmt.Errorf("%s request: more than one of text, image, audio and video", Name)
		}
		in, err := decodeInput(r, m, raw)
		if err != nil {
			return nil, err
		}
		r.Inputs = []neutral.EmbeddingInput{in}
	}
	mediawire.Keep(&r.Extra, Name, po.Rest())
	return r, nil
}

// decodeInput reads a modality object into the input; truncationMode goes to the request.
func decodeInput(r *neutral.EmbeddingRequest, m string, raw []byte) (neutral.EmbeddingInput, error) {
	var in neutral.EmbeddingInput
	o, err := embedwire.Object(Name, m, raw)
	if err != nil {
		return in, err
	}
	var media *neutral.Media
	if src, ok := o.TakeRaw(memberSource); ok {
		if media, err = decodeSource(&in, src); err != nil {
			return in, err
		}
	}
	if m == "text" {
		var t, value string
		if ok, err := embedwire.Take(Name, o, memberTruncation, &t); err != nil {
			return in, err
		} else if ok {
			for _, x := range truncation {
				if x.wire == t {
					r.Truncate = x.neutral
				}
			}
			if r.Truncate == "" {
				return in, fmt.Errorf("%s request: truncationMode %q", Name, t)
			}
		}
		hasValue, err := embedwire.Take(Name, o, memberValue, &value)
		if err != nil {
			return in, err
		}
		switch {
		case hasValue && (media != nil || in.Extra.Of(Name)[memberSource] != nil):
			return in, fmt.Errorf("%s request: text has both value and source", Name)
		case hasValue:
			in.Parts = []neutral.Part{{Type: neutral.PartText, Text: value}}
		default:
			if media == nil {
				media = &neutral.Media{}
			}
			media.MIMEType = "text/plain"
			in.Parts = []neutral.Part{{Type: neutral.PartDocument, Media: media}}
		}
	} else {
		var f string
		if _, err := embedwire.Take(Name, o, memberFormat, &f); err != nil {
			return in, err
		}
		if media == nil {
			media = &neutral.Media{}
		}
		for _, x := range formats {
			if x.modality == m && x.word == f && media.MIMEType == "" {
				media.MIMEType = x.mime
			}
		}
		if media.MIMEType == "" {
			return in, fmt.Errorf("%s request: %s format %q", Name, m, f)
		}
		if formatWord(m, media.MIMEType, nil) != f {
			mediawire.SetMark(&in.Extra, Name, markFormat, f)
		}
		typ := map[string]neutral.PartType{"image": neutral.PartImage, "audio": neutral.PartAudio, "video": neutral.PartVideo}[m]
		in.Parts = []neutral.Part{{Type: typ, Media: media}}
	}
	mediawire.Keep(&in.Extra, Name, o.Rest())
	return in, nil
}

// decodeSource reads source: an S3 object is the media's URL (its bucket owner marked on the input); a
// source of another form is kept as it came, in the input's Extra.
func decodeSource(in *neutral.EmbeddingInput, raw []byte) (*neutral.Media, error) {
	o, err := embedwire.Object(Name, "source", raw)
	if err != nil {
		return nil, err
	}
	loc, ok := o["s3Location"]
	if !ok || len(o) != 1 {
		in.Extra.Set(Name, memberSource, raw)
		return nil, nil
	}
	s3, err := embedwire.Object(Name, "s3Location", loc)
	if err != nil {
		return nil, err
	}
	var uri, owner string
	if _, err := embedwire.Take(Name, s3, "uri", &uri); err != nil {
		return nil, err
	}
	hasOwner, err := embedwire.Take(Name, s3, markOwner, &owner)
	if err != nil {
		return nil, err
	}
	if len(s3) > 0 || !strings.HasPrefix(uri, "s3://") {
		in.Extra.Set(Name, memberSource, raw)
		return nil, nil
	}
	if hasOwner {
		mediawire.SetMark(&in.Extra, Name, markOwner, owner)
	}
	return &neutral.Media{URL: uri}, nil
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

// Peek reads the model: the path's, or a StartAsyncInvoke body's modelId (named twice: an error).
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	if runtime.IsAsyncStart(w) {
		o, err := embedwire.Object(Name, "request", w.Body)
		if err != nil {
			return wire.Peek{}, err
		}
		var m string
		_, err = embedwire.Take(Name, o, "modelId", &m)
		return wire.Peek{Model: m}, err
	}
	m, err := invokeModel(w)
	return wire.Peek{Model: m}, err
}

// ---------------------------------------------------------------- jobs

// EncodePoll is GetAsyncInvoke of the job's invocation ARN.
func (codec) EncodePoll(id string) *wire.Outbound { return runtime.AsyncPoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return runtime.DecodeAsyncPoll(w) }

// ---------------------------------------------------------------- errors

func (codec) DecodeError(w *wire.Response) *neutral.Error { return runtime.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return runtime.EncodeError(Name, e) }
