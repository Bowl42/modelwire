// Package embedcontent is the codec of the Gemini API's embedding methods (google.embed_content):
// POST v1beta/models/{model}:embedContent for one input and POST v1beta/models/{model}:batchEmbedContents
// for several, under https://generativelanguage.googleapis.com.
//
// Wire format, from the publisher's pages (read 2026-11-20):
//   - https://aistudio.google.com/api-reference/embeddings/embed-content.md: the request {model,
//     content, embedContentConfig}, Content {parts, role}, Part (text, inlineData {mimeType, data,
//     displayName}, fileData {fileUri, mimeType, displayName}, mediaResolution, the media metadata
//     members), EmbedContentConfig {title, taskType, autoTruncate, outputDimensionality, documentOcr,
//     audioTrackExtraction}, TaskType, the response {embedding {values}, usageMetadata
//     {promptTokenCount, promptTokenDetails [{modality, tokenCount}]}};
//   - https://aistudio.google.com/api-reference/embeddings/batch-embed-contents.md: {requests: [an
//     EmbedContentRequest each, whose model "must match" the path's]}, answered by {embeddings: [...],
//     usageMetadata} "in the same order as provided in the batch request";
//   - https://aistudio.google.com/docs/embeddings.md: several parts in one Content give one aggregated
//     embedding (an input of several parts is one fused input), separate Content objects one embedding
//     each; the task types for gemini-embedding-001; "You cannot use the task_type field for the
//     gemini-embedding-2 model" (a catalog fact of the model, not the dialect's);
//   - https://aistudio.google.com/docs/models/gemini-embedding-2.md,
//     https://aistudio.google.com/docs/models/gemini-embedding-001.md (models, not the dialect);
//   - https://aistudio.google.com/docs/api-errors.md?generate-content=true (the error body, read by
//     the shared Gemini error codec).
//
// Mapping. An input is one EmbedContentRequest's content: text parts, media inline (base64, written as a
// lazy segment of the body) or by fileUri (a Files API file is Media.FileID, any other URI Media.URL),
// mediaResolution as Media.Detail. Purpose is taskType by the table in embedwire (the dialect's own
// TaskType values: query RETRIEVAL_QUERY, document RETRIEVAL_DOCUMENT, similarity SEMANTIC_SIMILARITY,
// classification CLASSIFICATION, clustering CLUSTERING, question_answering QUESTION_ANSWERING,
// fact_verification FACT_VERIFICATION, code_query CODE_RETRIEVAL_QUERY), or the model's own value where
// the catalog states one; Dimensions is outputDimensionality; Truncate auto is autoTruncate true and
// none autoTruncate false (the side truncated is not documented, so start and end have no value); an
// input's Title is its request's embedContentConfig.title. Vectors are float (values) and come back as
// JSON numbers.
//
// In a batch, each request carries its own embedContentConfig. The decoder puts a member every request
// states alike at the request's level (taskType, outputDimensionality, autoTruncate into the neutral
// fields; the others in Extra's "embedContentConfig" object), and a member the requests differ on in each
// input's Extra "embedContentConfig"; the encoder writes the request's config into every request, the
// input's own over it. The members of a Content the neutral form does not model (role) are kept in the
// input's Extra "content" object; a Part's (videoMetadata, documentMetadata, ...) in the part's Extra;
// a part with none of text, inlineData and fileData is an opaque part of this dialect. The members of
// the request the neutral form does not model are kept in Extra: for embedContent those of the
// EmbedContentRequest, for batchEmbedContents those of the batch request around requests (each
// request's own in its input's Extra). The private marker "@list" marks a request read from
// batchEmbedContents and an answer read from a list of embeddings, so that each is written as a list
// again; without it, one input is an embedContent request and one vector at input 0 an embedContent
// answer.
//
// The guide's REST samples write taskType and output_dimensionality at the request's top level, where the
// reference's EmbedContentRequest has no such members: the decoder reads them there (where
// embedContentConfig does not state them) and marks the input ("@top"), so that the encoder writes them
// there again; a request made otherwise has them in embedContentConfig, as the reference defines it.
//
// Not documented (and so not modelled): a limit on the number of requests of batchEmbedContents; which
// side autoTruncate truncates. The guide's gemini-embedding-001 example of three text parts
// in one embedContent request is read as the reference reads it: one Content, one input.
package embedcontent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/google/internal/embedwire"
	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "google.embed_content"

// The methods, by the name they take in the path.
const (
	MethodEmbed = "embedContent"
	MethodBatch = "batchEmbedContents"
)

type codec struct{}

// EmbedContent is the Gemini API's embedContent and batchEmbedContents (google.embed_content).
// DecodeUsage reads a usageMetadata object as the response decoder does (embedwire.ReadUsage,
// wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := embedwire.ReadUsage(raw, Name)
	return u, "", err
}

var EmbedContent = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](codec{})

var (
	_ wire.EmbeddingCodec  = codec{}
	_ wire.EmbeddingBodies = codec{}
	_ wire.BodyPatcher     = codec{}
	_ wire.FieldPaths      = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader is empty: the reference names no request id header.
func (codec) RequestIDHeader() string { return "" }

// Path is the path of a method of a model, relative to https://generativelanguage.googleapis.com.
func Path(model, method string) string {
	return embedwire.APIVersion + "/" + embedwire.ModelName(model) + ":" + method
}

// ---------------------------------------------------------------- field paths

// FieldPaths are the request fields whose defaults Check compares with a source context's: the output
// dimensionality, the task type as its purpose word, and autoTruncate as the truncation it is.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "dimensions", Field: "embedContentConfig.outputDimensionality", Format: true, Value: func(v any, _ *catalog.Model) (any, bool) {
		switch n := v.(type) {
		case float64:
			if n == float64(int(n)) && n > 0 {
				return int(n), true
			}
		case string:
			var i int
			if _, err := fmt.Sscanf(n, "%d", &i); err == nil && i > 0 {
				return i, true
			}
		}
		return nil, false
	}},
	{Path: "purpose", Field: "embedContentConfig.taskType", Value: func(v any, m *catalog.Model) (any, bool) {
		s, ok := v.(string)
		if !ok {
			return nil, false
		}
		if m != nil && m.Embedding != nil {
			for _, p := range m.Embedding.Purposes {
				if p.Value == s {
					return p.Word, true
				}
			}
		}
		if w := embedwire.PurposeWord(s); w != "" {
			return w, true
		}
		return nil, false
	}},
	{Path: "truncate", Field: "embedContentConfig.autoTruncate", Value: func(v any, _ *catalog.Model) (any, bool) {
		b, ok := v.(bool)
		if !ok {
			return nil, false
		}
		if b {
			return "auto", true
		}
		return "none", true
	}},
}

// taskType is the wire value of a purpose: the model's own where the catalog states one, else the
// dialect's.
func taskType(word string, m *catalog.Model) string {
	if word == "" {
		return ""
	}
	if m != nil && m.Embedding != nil {
		for _, p := range m.Embedding.Purposes {
			if p.Word == word {
				return p.Value
			}
		}
	}
	return embedwire.TaskType(word)
}

// ---------------------------------------------------------------- requests

// CheckRequest states the dialect's rules: a model and at least one input, each of parts the API takes
// (text, media inline with their MIME type or by URI); no token ids; float vectors only, as JSON numbers;
// a purpose the dialect or the model gives a taskType; truncation auto or none; and no field the API has
// no place for (instructions, normalize, an output location, deferred, user).
func (codec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	CheckInputs(r, opt, d, Name)
	if d.Checking() {
		wire.CheckEmbedding(Name, r, opt, d)
	}
}

// CheckInputs states the rules of the EmbedContentRequest objects the request is written as (shared with
// the batch codec, which writes the same objects; origin is the dialect whose Extra the request keeps).
func CheckInputs(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis, origin string) {
	if r.Model == "" {
		d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "the model names the method's path"})
	}
	if len(r.Inputs) == 0 {
		d.Add(wire.Issue{Code: "inputs_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "the API embeds at least one input"})
	}
	wire.EmbeddingForeign(d, r, Name, origin)
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if len(in.Tokens) > 0 {
			d.Add(wire.Unrep("field_unrepresentable", wire.InputPath(i)+".tokens", wire.ImpactRemovesInput, "the API embeds content, not token ids"))
		}
		if len(in.Parts) == 0 && len(in.Tokens) == 0 {
			d.Add(wire.Issue{Code: "field_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: wire.InputPath(i) + ".parts",
				Message: "an input needs its content"})
		}
		for j := range in.Parts {
			if why := embedwire.Writable(origin, &in.Parts[j]); why != "" {
				d.Add(wire.Unrep("input_unrepresentable", fmt.Sprintf("%s.parts[%d]", wire.InputPath(i), j), wire.ImpactRemovesInput, "%s", why))
			} else if in.Parts[j].Media != nil {
				checkMedia(d, i, j, &in.Parts[j])
			}
		}
	}
	for i, t := range r.Types {
		if t != neutral.VectorFloat {
			d.Add(wire.Unrep("value_unsupported", fmt.Sprintf("types[%d]", i), wire.ImpactChangesOutputFormat, "the API gives float vectors only, not %s", t))
		}
	}
	if r.Packing == neutral.PackJSON {
		wire.AsAsked(d, "packing", "the API answers in JSON numbers, with no field to ask for them")
	}
	if r.Packing == neutral.PackBase64 {
		d.Add(wire.Unrep("value_unsupported", "packing", wire.ImpactRemovesSetting, "the API answers in JSON numbers; it takes no packing"))
	}
	if r.Purpose != "" && taskType(r.Purpose, opt.Model) == "" {
		d.Add(wire.Unrep("value_unsupported", "purpose", wire.ImpactRemovesSetting, "taskType has no value for purpose %s", r.Purpose))
	}
	switch r.Truncate {
	case "", "auto", "none":
	default:
		d.Add(wire.Unrep("value_unsupported", "truncate", wire.ImpactRemovesSetting, "autoTruncate truncates as the API chooses (auto) or not at all (none); %s has no value", r.Truncate))
	}
	for _, f := range [...]struct {
		set  bool
		path string
	}{{r.Instructions != "", "instructions"}, {r.Normalize != nil, "normalize"}, {r.Output != nil, "output"},
		{r.Deferred, "deferred"}, {r.User != "", "user"}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the API has no %s", f.path))
		}
	}
}

// checkMedia states what a media part's object (inlineData or fileData) carries: its MIME type, bytes or
// URI, display name and media resolution; a part by URI without a MIME type does not say its kind (it
// reads back as a file), which is noted.
func checkMedia(d *wire.Diagnosis, i, j int, p *neutral.Part) {
	at := func() string { return fmt.Sprintf("%s.parts[%d]", wire.InputPath(i), j) }
	m := p.Media
	if m.Data == nil && m.MIMEType == "" && p.Type != neutral.PartFile {
		d.Note("media_type_unstated", at(), "fileData without a MIME type does not say it is %s; the API reads the kind from the file", p.Type)
	}
	key := "fileData"
	if m.Data != nil {
		key = "inlineData"
	}
	wire.UnsentMedia(d, at, "an embedding part's "+key, m, "data", "url", "file_id", "mime_type", "filename", "detail")
	switch m.Detail {
	case "", "low", "medium", "high", "ultra_high":
	case "auto":
		wire.AsAsked(d, at()+".media.detail", "detail auto is the API's default media resolution")
	default:
		d.Add(wire.Unrep("media_detail_unrepresentable", at()+".media.detail", wire.ImpactRemovesSetting, "no media resolution %s; the API's default applies", m.Detail))
	}
}

// EncodeRequest writes embedContent for one input, batchEmbedContents for several (or for one read from
// batchEmbedContents), each request naming the model.
func (codec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the model names the method's path", Name)
	}
	if len(r.Inputs) == 0 {
		return nil, fmt.Errorf("%s: no input", Name)
	}
	var w gc.Writer
	method := MethodEmbed
	if len(r.Inputs) > 1 || listed(r.Extra) {
		method = MethodBatch
		if err := WriteRequests(&w, r, opt, Name); err != nil {
			return nil, err
		}
		w.Merge(r.Extra.Of(Name), "requests", "embedContentConfig")
		w.S("}")
	} else {
		kept := map[string]json.RawMessage{}
		for k, v := range r.Extra.Of(Name) {
			if k != "embedContentConfig" {
				kept[k] = v
			}
		}
		if err := writeOne(&w, r, 0, opt, Name, kept); err != nil {
			return nil, err
		}
	}
	return &wire.Outbound{Method: "POST", Path: Path(r.Model, method), Headers: wire.JSONHeader(), Body: w.Body()}, nil
}

// WriteRequests writes `{"requests":[` and each input's EmbedContentRequest, then `]`; the caller writes
// what follows and the closing brace.
func WriteRequests(w *gc.Writer, r *neutral.EmbeddingRequest, opt wire.EncodeOptions, origin string) error {
	w.S(`{"requests":[`)
	for i := range r.Inputs {
		if i > 0 {
			w.S(",")
		}
		if err := writeOne(w, r, i, opt, origin, nil); err != nil {
			return err
		}
	}
	w.S("]")
	return nil
}

// WriteOne writes input i of r as one EmbedContentRequest, with kept members of the request beside its
// own (for inlined batch requests).
func WriteOne(w *gc.Writer, r *neutral.EmbeddingRequest, i int, opt wire.EncodeOptions, origin string) error {
	return writeOne(w, r, i, opt, origin, nil)
}

func writeOne(w *gc.Writer, r *neutral.EmbeddingRequest, i int, opt wire.EncodeOptions, origin string, kept map[string]json.RawMessage) error {
	in := &r.Inputs[i]
	cfg, err := config(r, in, opt, origin)
	if err != nil {
		return fmt.Errorf("%s: %s: %w", Name, wire.InputPath(i), err)
	}
	own := map[string]json.RawMessage{}
	for k, v := range kept {
		own[k] = v
	}
	for k, v := range in.Extra.Of(origin) {
		if k != "content" && k != "embedContentConfig" {
			own[k] = v
		}
	}
	if err := embedwire.WriteRequest(w, origin, r.Model, in, &cfg, own); err != nil {
		return fmt.Errorf("%s: %s.%w", Name, wire.InputPath(i), err)
	}
	return nil
}

// config is an input's embedContentConfig: the request's fields, its kept config members, and the
// input's own over them.
func config(r *neutral.EmbeddingRequest, in *neutral.EmbeddingInput, opt wire.EncodeOptions, origin string) (embedwire.Config, error) {
	c := embedwire.Config{Title: in.Title, OutputDimensionality: r.Dimensions}
	if raw, ok := in.Extra.Of(origin)["@"+embedwire.TopMark]; ok {
		_ = json.Unmarshal(raw, &c.Top)
	}
	if r.Purpose != "" {
		if c.TaskType = taskType(r.Purpose, opt.Model); c.TaskType == "" {
			return c, fmt.Errorf("taskType has no value for purpose %s", r.Purpose)
		}
	}
	switch r.Truncate {
	case "auto":
		t := true
		c.AutoTruncate = &t
	case "none":
		f := false
		c.AutoTruncate = &f
	case "":
	default:
		return c, fmt.Errorf("truncate %s has no value", r.Truncate)
	}
	// the request's kept members, then the input's own over them (the members the requests of a batch
	// differ on, modelled ones among them)
	for n, src := range [...]json.RawMessage{r.Extra.Of(origin)["embedContentConfig"], in.Extra.Of(origin)["embedContentConfig"]} {
		if len(src) == 0 {
			continue
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(src, &m); err != nil {
			return c, fmt.Errorf("extra embedContentConfig: %w", err)
		}
		own := n == 1
		for k, v := range m {
			if own {
				t := bytes.TrimSpace(v)
				switch gc.Camel(k) {
				case "taskType":
					if s, ok := jsonscan.String(t); ok {
						c.TaskType = s
						continue
					}
				case "outputDimensionality":
					if x, ok := jsonscan.Int(t); ok {
						c.OutputDimensionality = &x
						continue
					}
				case "autoTruncate":
					if string(t) == "true" || string(t) == "false" {
						b := string(t) == "true"
						c.AutoTruncate = &b
						continue
					}
				}
			}
			if c.Kept == nil {
				c.Kept = map[string]json.RawMessage{}
			}
			c.Kept[k] = v
		}
	}
	return c, nil
}

func listed(x neutral.Extra) bool {
	_, ok := x.Of(Name)["@"+embedwire.ListMark]
	return ok
}

// DecodeRequest reads embedContent or batchEmbedContents (by the path's method, else by the body's
// members), strictly: a member named twice is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	model, method := gc.ParsePath(w.Path)
	if method == "" {
		if o, err := gc.Parse(w.Body, Name+" request"); err == nil && o.Has("requests") {
			method = MethodBatch
		} else {
			method = MethodEmbed
		}
	}
	switch method {
	case MethodEmbed:
		q, err := embedwire.ReadRequest(w.Body, Name, Name+" request")
		if err != nil {
			return nil, err
		}
		if model != "" && q.Model != "" && q.Model != model {
			return nil, fmt.Errorf("%s request: the body names model %s, the path %s", Name, q.Model, model)
		}
		if model == "" {
			model = q.Model
		}
		r := &neutral.EmbeddingRequest{Model: model, Inputs: []neutral.EmbeddingInput{q.Input}}
		if err := setConfig(r, []*embedwire.Request{q}, Name); err != nil {
			return nil, err
		}
		for k, v := range q.Rest {
			r.Extra.Set(Name, k, v)
		}
		return r, nil
	case MethodBatch:
		r, err := ReadRequests(w.Body, model, Name)
		if err != nil {
			return nil, err
		}
		r.Extra.Set(Name, "@"+embedwire.ListMark, json.RawMessage("true"))
		return r, nil
	}
	return nil, fmt.Errorf("%s request: no method %q", Name, method)
}

// ReadRequests reads a body {requests: [EmbedContentRequest...], ...} (batchEmbedContents) as one
// request of model (each request naming it or none); the members around requests are kept in Extra
// under origin.
func ReadRequests(b []byte, model, origin string) (*neutral.EmbeddingRequest, error) {
	o, err := gc.Parse(b, origin+" request")
	if err != nil {
		return nil, err
	}
	raw, ok := o.Take("requests")
	if !ok {
		return nil, fmt.Errorf("%s request has no requests", origin)
	}
	qs, err := readList(raw, origin, func(i int) string { return fmt.Sprintf("%s request: requests[%d]", origin, i) }, nil)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingRequest{Model: model}
	if err := Assemble(r, qs, origin); err != nil {
		return nil, err
	}
	for k, v := range o.Rest() {
		r.Extra.Set(origin, k, v)
	}
	return r, nil
}

// readList reads an array of EmbedContentRequest objects; unwrap, where set, takes each element's
// request out of a wrapper object first.
func readList(raw json.RawMessage, origin string, where func(int) string, unwrap func(el json.RawMessage, i int) (json.RawMessage, error)) ([]*embedwire.Request, error) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] != '[' {
		return nil, fmt.Errorf("%s request: requests is not an array", origin)
	}
	var qs []*embedwire.Request
	var qerr error
	_, err := jsonscan.Elements(t, 0, func(s, e int) bool {
		el := json.RawMessage(t[s:e])
		if unwrap != nil {
			if el, qerr = unwrap(el, len(qs)); qerr != nil {
				return false
			}
		}
		q, err := embedwire.ReadRequest(el, origin, where(len(qs)))
		if err != nil {
			qerr = err
			return false
		}
		qs = append(qs, q)
		return true
	})
	if qerr != nil {
		return nil, qerr
	}
	if err != nil {
		return nil, fmt.Errorf("%s request: requests: %w", origin, err)
	}
	return qs, nil
}

// Assemble makes r's inputs of the requests read, each naming r.Model or none (r.Model, where empty,
// takes the first named), with their configs placed as the package doc says; each request's own members
// go in its input's Extra under origin.
func Assemble(r *neutral.EmbeddingRequest, qs []*embedwire.Request, origin string) error {
	for i, q := range qs {
		if q.Model != "" {
			if r.Model == "" {
				r.Model = q.Model
			} else if q.Model != r.Model {
				return fmt.Errorf("%s request: requests[%d] names model %s, the batch %s", origin, i, q.Model, r.Model)
			}
		}
	}
	r.Inputs = make([]neutral.EmbeddingInput, len(qs))
	for i, q := range qs {
		r.Inputs[i] = q.Input
		for k, v := range q.Rest {
			r.Inputs[i].Extra.Set(origin, k, v)
		}
	}
	return setConfig(r, qs, origin)
}

// setConfig places the requests' embedContentConfig members: those all state alike on the request, the
// others on each input.
func setConfig(r *neutral.EmbeddingRequest, qs []*embedwire.Request, origin string) error {
	vals := func(get func(c *embedwire.Config) (json.RawMessage, bool)) ([]json.RawMessage, bool) {
		out := make([]json.RawMessage, len(qs))
		same := true
		for i, q := range qs {
			v, ok := get(&q.Config)
			if ok {
				out[i] = compact(v)
			}
			if i > 0 && !bytes.Equal(out[i], out[0]) {
				same = false
			}
		}
		return out, same
	}
	perInput := make([]map[string]json.RawMessage, len(qs))
	put := func(i int, k string, v json.RawMessage) {
		if v == nil {
			return
		}
		if perInput[i] == nil {
			perInput[i] = map[string]json.RawMessage{}
		}
		perInput[i][k] = v
	}
	// taskType
	if vs, same := vals(func(c *embedwire.Config) (json.RawMessage, bool) {
		if c.TaskType == "" {
			return nil, false
		}
		b, _ := json.Marshal(c.TaskType)
		return b, true
	}); same {
		if qs[0].Config.TaskType != "" {
			r.Purpose = embedwire.PurposeWord(qs[0].Config.TaskType)
		}
	} else {
		for i, v := range vs {
			put(i, "taskType", v)
		}
	}
	if vs, same := vals(func(c *embedwire.Config) (json.RawMessage, bool) {
		if c.OutputDimensionality == nil {
			return nil, false
		}
		b, _ := json.Marshal(*c.OutputDimensionality)
		return b, true
	}); same {
		if d := qs[0].Config.OutputDimensionality; d != nil {
			n := *d
			r.Dimensions = &n
		}
	} else {
		for i, v := range vs {
			put(i, "outputDimensionality", v)
		}
	}
	if vs, same := vals(func(c *embedwire.Config) (json.RawMessage, bool) {
		if c.AutoTruncate == nil {
			return nil, false
		}
		b, _ := json.Marshal(*c.AutoTruncate)
		return b, true
	}); same {
		if t := qs[0].Config.AutoTruncate; t != nil {
			r.Truncate = "none"
			if *t {
				r.Truncate = "auto"
			}
		}
	} else {
		for i, v := range vs {
			put(i, "autoTruncate", v)
		}
	}
	// the kept members, by name
	names := map[string]bool{}
	for _, q := range qs {
		for k := range q.Config.Kept {
			names[k] = true
		}
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var common map[string]json.RawMessage
	for _, k := range keys {
		vs, same := vals(func(c *embedwire.Config) (json.RawMessage, bool) {
			v, ok := c.Kept[k]
			return v, ok
		})
		if same && vs[0] != nil {
			if common == nil {
				common = map[string]json.RawMessage{}
			}
			common[k] = qs[0].Config.Kept[k]
			continue
		}
		for i, q := range qs {
			if v, ok := q.Config.Kept[k]; ok {
				put(i, k, v)
			}
		}
	}
	if common != nil {
		b, _ := json.Marshal(common)
		r.Extra.Set(origin, "embedContentConfig", b)
	}
	for i, m := range perInput {
		if m != nil {
			b, _ := json.Marshal(m)
			r.Inputs[i].Extra.Set(origin, "embedContentConfig", b)
		}
	}
	return nil
}

func compact(v json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	if json.Compact(&b, v) != nil {
		return v
	}
	return b.Bytes()
}

// Peek reads the model from the path (else from the body); a body naming model twice is an error.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, _ := gc.ParsePath(w.Path)
	var p wire.Peek
	seen := false
	it := jsonscan.Open(w.Body)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		if gc.Camel(m.Name()) == "model" {
			if seen {
				return p, fmt.Errorf("%s request: model named twice", Name)
			}
			seen = true
			if s, ok := jsonscan.String(w.Body[m.Start:m.End]); ok && model == "" {
				model = embedwire.ModelID(s)
			}
		}
	}
	if err := it.Err(); err != nil {
		return p, fmt.Errorf("%s request: %w", Name, err)
	}
	p.Model = model
	return p, nil
}

// ---------------------------------------------------------------- responses

// NewEmbeddingBodyReader reads an answer as it arrives, one embedding at a time.
func (codec) NewEmbeddingBodyReader(r io.Reader, limits wire.BodyLimits) wire.EmbeddingBodyReader {
	return embedwire.NewBodyReader(r, Name, limits)
}

// DecodeResponse reads a body held whole: every record an owned copy.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.EmbeddingResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return embedwire.ReadAll(embedwire.NewBodyReader(bytes.NewReader(w.Body), Name, wire.BodyLimits{}))
}

// EncodeResponse writes the records as embeddings (a list where the answer was read from one or is not
// one vector of input 0, else embedContent's embedding) and the usage; what the dialect does not carry
// (other vector types, failures, modalities, spans) is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	list := listed(r.Extra) || len(r.Vectors) != 1 || r.Vectors[0].Input != 0
	b, err := AppendResponse(nil, r, list, Name)
	if err != nil {
		return nil, err
	}
	w := wire.JSONResponse(b)
	// what is written is compared as JSON numbers, in this dialect, with the list marker it carries
	src := *r
	src.Origin, src.Packing = Name, neutral.PackJSON
	src.Extra = withMark(r.Extra, list)
	wire.Unread(Name, &src, w, c.DecodeResponse, opt)
	return w, nil
}

func withMark(x neutral.Extra, list bool) neutral.Extra {
	out := neutral.Extra{}
	for d, fs := range x {
		m := make(map[string]json.RawMessage, len(fs))
		for k, v := range fs {
			m[k] = v
		}
		out[d] = m
	}
	if list {
		out.Set(Name, "@"+embedwire.ListMark, json.RawMessage("true"))
	} else if fs := out[Name]; fs != nil {
		delete(fs, "@"+embedwire.ListMark)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// AppendResponse appends an EmbedContentResponse (one embedding) or, with list, a
// BatchEmbedContentsResponse, its usage and its kept members (origin's Extra).
func AppendResponse(dst []byte, r *neutral.EmbeddingResponse, list bool, origin string) ([]byte, error) {
	for i := range r.Vectors {
		if t := r.Vectors[i].Type; t != neutral.VectorFloat {
			return nil, fmt.Errorf("%s: vectors[%d]: the API carries float vectors only, not %s", origin, i, t)
		}
	}
	b := append(dst, '{')
	if list {
		b = append(b, `"embeddings":[`...)
		for i := range r.Vectors {
			if i > 0 {
				b = append(b, ',')
			}
			b = embedwire.AppendEmbedding(b, &r.Vectors[i], origin)
		}
		b = append(b, ']')
	} else if len(r.Vectors) == 1 {
		b = append(b, `"embedding":`...)
		b = embedwire.AppendEmbedding(b, &r.Vectors[0], origin)
	}
	if r.Usage != nil {
		if len(b) > 1 {
			b = append(b, ',')
		}
		b = append(b, `"usageMetadata":`...)
		b = embedwire.AppendUsage(b, r.Usage, origin)
	}
	ex := r.Extra.Of(origin)
	keys := make([]string, 0, len(ex))
	for k := range ex {
		if !strings.HasPrefix(k, "@") && !strings.HasPrefix(k, "$") && k != "embedding" && k != "embeddings" && k != "usageMetadata" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(b) > 1 {
			b = append(b, ',')
		}
		b = wire.AppendJSONString(b, []byte(k))
		b = append(b, ':')
		b = append(b, ex[k]...)
	}
	return append(b, '}'), nil
}

// ---------------------------------------------------------------- passthrough

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"promptTokenCount": patch.Leaf, "promptTokenDetails": patch.Leaf,
}}

var spec = &patch.Spec{
	Body:        patch.Obj(patch.KindResponse, []string{"embedding", "embeddings"}, map[string]*patch.Shape{"usageMetadata": usageShape}),
	UsageAt:     "usageMetadata",
	DecodeUsage: func(raw []byte) (*neutral.Usage, error) { return embedwire.ReadUsage(raw, Name) },
	// an embedContent answer's embedding, a batchEmbedContents answer's embeddings (the references above)
	Identity: []patch.Ident{patch.AnyOf("embedding", "embeddings")},
}

// PatchBody applies a patch to a whole answer (its usageMetadata; the embeddings are passed over whole).
func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

// ScanBody reads an answer's usageMetadata; the answers name no model.
func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

// ReportsModel is false: the answers name no model.
func (codec) ReportsModel() bool { return false }

// BodyReasoning is false: an embedding answer carries no reasoning.
func (codec) BodyReasoning([]byte) (bool, error) { return false, nil }

// ---------------------------------------------------------------- errors

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return gc.DecodeError(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(gc.EncodeError(Name, e))
}
