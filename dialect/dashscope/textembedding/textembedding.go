// Package textembedding is the codec of Model Studio's native text embedding API,
// dashscope.text_embedding: POST api/v1/services/embeddings/text-embedding/text-embedding, relative to the
// host (https://dashscope.aliyuncs.com, https://dashscope-intl.aliyuncs.com or a workspace host).
//
// Synchronous form: {"model", "input": {"texts": [...]}, "parameters": {"text_type", "dimension",
// "output_type", "instruct"}}. Each text is one input. text_type (query or document; document when unset)
// is the purpose; dimension the dimensions; output_type dense, sparse or dense&sparse the vector types
// (float, sparse, both); instruct the instructions. The answer is {"output": {"embeddings": [{"text_index",
// "embedding", "sparse_embedding"}]}, "usage": {"total_tokens"}, "request_id"}: one record per vector an
// item carries (its dense embedding a float record, its sparse_embedding entries {index, value, token} a
// sparse record), read one at a time (wire.EmbeddingBodies). usage.total_tokens counts the input tokens
// (Usage.InputTokens); prompt_tokens, which qwen3.7-text-embedding-flash adds with the same value, stays in
// the usage's Extra.
//
// Asynchronous form (text-embedding-async-v1, -v2): the same path with X-DashScope-Async: enable and
// {"model", "input": {"url"}, "parameters": {"text_type"}}, the URL of a UTF-8 text file whose every line
// is embedded. It is a deferred request (EmbeddingRequest.Deferred) of one input, the file as a document
// part by URL. The answer starts a task (output.task_id, task_status); GET api/v1/tasks/{task_id} polls it
// (wire.Jobs), and a finished task's output.url is the link to the result file (EmbeddingResponse.Result),
// with usage.total_tokens. Cancel and list are the task API's (dsapi).
//
// Sources (read 2026-11-20):
//   - https://www.alibabacloud.com/help/en/model-studio/text-embedding-synchronous-api and
//     https://help.aliyun.com/zh/model-studio/text-embedding-synchronous-api (request fields, defaults:
//     text_type document, output_type dense, dimension 1024; instruct applies with text_type query; the
//     answer, shown as the Python SDK's object with the note that the HTTP JSON wraps embeddings in
//     output; usage)
//   - https://help.aliyun.com/en/model-studio/text-embedding-batch-api (the asynchronous form: input.url,
//     text_type, the task and its poll answer, output.url; the result file is a gzipped JSONL file)
//   - the official SDKs, for what the pages do not show of the HTTP JSON (the reference shows the SDK's
//     objects): an item names its position text_index (github.com/dashscope/dashscope-sdk-java
//     embeddings/TextEmbeddingResultItem.java, github.com/dashscope/dashscope-sdk-python
//     dashscope/resources/embeddings.py, which also reads index); input.texts is an array
//     (TextEmbeddingParam.java). The decoder takes index too and writes back the name it read.
//
// Not documented: the members of a line of the asynchronous result file (the page says each line is a JSON
// object with the input line's number and its embedding, without naming the members, and the SDKs do not
// read the file). This codec therefore does not read the result file (no wire.ResultFiles); a live sample
// is needed. Nor do the pages document text_type, dimension or output_type values for the asynchronous
// models beyond text_type: a deferred request asking for dimensions, vector types or instructions is
// refused.
package textembedding

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsembed"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.text_embedding"
	Path = "api/v1/services/embeddings/text-embedding/text-embedding"
)

// TextEmbedding is the Model Studio text embedding API (dashscope.text_embedding).
var TextEmbedding = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](codec{})

type codec struct{}

var (
	_ wire.EmbeddingCodec  = codec{}
	_ wire.EmbeddingBodies = codec{}
	_ wire.Jobs            = codec{}
	_ wire.FieldPaths      = codec{}
	_ wire.BodyPatcher     = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the API names a request's id in the body (request_id), in no documented header.
func (codec) RequestIDHeader() string { return "" }

// purposes are the text_type values the dialect defines, by registry embedding_purposes word: query and
// document, as both pages state them.
var purposes = [...][2]string{{"query", "query"}, {"document", "document"}}

// purposeValue is the text_type of a purpose word: the model's (embedding.purposes), else the registry
// dialect's, else the dialect's own table.
func purposeValue(m *catalog.Model, word string) (string, bool) {
	var e *catalog.Embedding
	if m != nil {
		e = m.Embedding
	}
	if v, ok := e.PurposeValue(nil, Name, word); ok {
		return v, true
	}
	for _, p := range purposes {
		if p[0] == word {
			return p[1], true
		}
	}
	return "", false
}

// purposeWord is the word of a text_type value, by the registry dialect's values, else the dialect's table.
func purposeWord(v string) (string, bool) {
	for _, p := range catalog.Vocabulary().Dialects[Name].EmbeddingPurposeValues {
		if p.Value == v {
			return p.Word, true
		}
	}
	for _, p := range purposes {
		if p[1] == v {
			return p[0], true
		}
	}
	return "", false
}

// outputType is the output_type of the vector types asked for; "" for none asked, ok false for a set the
// wire has no value for.
func outputType(ts []neutral.VectorType) (string, bool) {
	dense, sparse := false, false
	for _, t := range ts {
		switch t {
		case neutral.VectorFloat:
			dense = true
		case neutral.VectorSparse:
			sparse = true
		default:
			return "", false
		}
	}
	switch {
	case dense && sparse:
		return "dense&sparse", true
	case dense:
		return "dense", true
	case sparse:
		return "sparse", true
	}
	return "", true
}

func vectorTypes(v string) ([]neutral.VectorType, bool) {
	switch v {
	case "dense":
		return []neutral.VectorType{neutral.VectorFloat}, true
	case "sparse":
		return []neutral.VectorType{neutral.VectorSparse}, true
	case "dense&sparse":
		return []neutral.VectorType{neutral.VectorFloat, neutral.VectorSparse}, true
	}
	return nil, false
}

// FieldPaths are the parameters whose defaults the pages state: text_type as the purpose, output_type as
// the vector types, dimension as the dimensions.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "purpose", Field: "parameters.text_type", Value: func(v any, m *catalog.Model) (any, bool) {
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
		w, ok := purposeWord(s)
		return w, ok
	}},
	{Path: "types", Field: "parameters.output_type", Format: true, Value: func(v any, _ *catalog.Model) (any, bool) {
		s, _ := v.(string)
		ts, ok := vectorTypes(s)
		return ts, ok
	}},
	{Path: "dimensions", Field: "parameters.dimension", Format: true, Value: func(v any, _ *catalog.Model) (any, bool) {
		f, ok := v.(float64)
		if !ok || f != float64(int(f)) {
			return nil, false
		}
		return int(f), true
	}},
}

// ---------------------------------------------------------------- requests

// CheckRequest states the dialect's rules. Synchronous: every input one text. Asynchronous (Deferred):
// one input, a text file by URL; no dimensions, vector types or instructions (the page documents only
// text_type). Either: vector types float and sparse only; a purpose with a text_type; no title, token
// ids, truncation, normalization, base64 packing, output location or end-user id.
func (codec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.EmbeddingForeign(d, r, Name)
	if len(r.Inputs) == 0 {
		d.Add(wire.Issue{Code: "inputs_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "the text embedding API embeds at least one text"})
	}
	if r.Deferred {
		if len(r.Inputs) > 1 {
			d.Add(wire.InputsUnrepresentable("the asynchronous form embeds the lines of one file"))
		}
		if len(r.Inputs) > 0 && fileURL(&r.Inputs[0]) == "" {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(0), wire.ImpactRemovesInput,
				"the asynchronous form takes one text file by URL (each line one text)"))
		}
		for _, f := range [...]struct {
			set  bool
			path string
		}{{r.Dimensions != nil, "dimensions"}, {len(r.Types) > 0, "types"}, {r.Instructions != "", "instructions"}} {
			if f.set {
				d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the asynchronous form documents no %s", f.path))
			}
		}
	} else {
		for i := range r.Inputs {
			in := &r.Inputs[i]
			switch {
			case len(in.Tokens) > 0:
				d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i)+".tokens", wire.ImpactRemovesInput, "the API embeds texts, not token ids"))
			case len(in.Parts) > 1:
				d.Add(wire.InputPartsUnrepresentable(r, i, "an input of the text embedding API is one text"))
			case len(in.Parts) == 0 || in.Parts[0].Type != neutral.PartText:
				d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "the API embeds texts only"))
			}
		}
		if _, ok := outputType(r.Types); !ok {
			for i, t := range r.Types {
				if t != neutral.VectorFloat && t != neutral.VectorSparse {
					d.Add(wire.Unrep("value_unsupported", "types["+strconv.Itoa(i)+"]", wire.ImpactChangesOutputFormat,
						"output_type gives dense (float) and sparse vectors only, not %s", t))
				}
			}
		}
	}
	for i := range r.Inputs {
		if r.Inputs[i].Title != "" {
			d.Add(wire.Unrep("field_unrepresentable", wire.InputPath(i)+".title", wire.ImpactRemovesSetting, "an input has no title"))
		}
	}
	if r.Purpose != "" {
		if _, ok := purposeValue(opt.Model, r.Purpose); !ok {
			d.Add(wire.Unrep("value_unsupported", "purpose", wire.ImpactRemovesSetting, "text_type has no value for purpose %s (it takes query and document)", r.Purpose))
		}
	}
	wire.PackingJSONOnly(d, r, Name)
	for _, f := range [...]struct {
		set  bool
		path string
	}{{r.Truncate != "", "truncate"}, {r.Normalize != nil, "normalize"}, {r.Output != nil, "output"}, {r.User != "", "user"}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the text embedding API has no %s", f.path))
		}
	}
	if d.Checking() {
		wire.CheckEmbedding(Name, r, opt, d)
	}
}

// fileURL is the URL of an input that is one document part by URL; "" otherwise.
func fileURL(in *neutral.EmbeddingInput) string {
	if len(in.Parts) != 1 || len(in.Tokens) > 0 {
		return ""
	}
	p := &in.Parts[0]
	if p.Type != neutral.PartDocument || p.Media == nil || p.Media.URL == "" || p.Media.Data != nil {
		return ""
	}
	return p.Media.URL
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold): input.texts as an
// array (as a string where the request was read from one), or input.url for a deferred request, which goes
// with X-DashScope-Async: enable.
func (codec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b dsapi.EnvelopeBuilder
	h := wire.JSONHeader()
	if r.Deferred {
		if len(r.Inputs) != 1 || fileURL(&r.Inputs[0]) == "" {
			return nil, fmt.Errorf("%s: the asynchronous form takes one text file by URL", Name)
		}
		b.Input.Set("url", fileURL(&r.Inputs[0]))
		h.Set(dsapi.AsyncHeader, dsapi.Enable)
	} else {
		texts := make([]string, len(r.Inputs))
		for i := range r.Inputs {
			in := &r.Inputs[i]
			if len(in.Parts) != 1 || in.Parts[0].Type != neutral.PartText {
				return nil, fmt.Errorf("%s: %s: an input is one text", Name, wire.InputPath(i))
			}
			texts[i] = in.Parts[0].Text
		}
		if len(texts) == 1 && mediawire.Mark(r.Extra, Name, "texts") == "scalar" {
			b.Input.Set("texts", texts[0])
		} else {
			b.Input.Set("texts", texts)
		}
	}
	if r.Purpose != "" {
		v, ok := purposeValue(opt.Model, r.Purpose)
		if !ok {
			return nil, fmt.Errorf("%s: no text_type for purpose %s", Name, r.Purpose)
		}
		b.Parameters.Set("text_type", v)
	}
	if r.Dimensions != nil {
		b.Parameters.Set("dimension", *r.Dimensions)
	}
	if len(r.Types) > 0 {
		v, ok := outputType(r.Types)
		if !ok {
			return nil, fmt.Errorf("%s: no output_type gives %v", Name, r.Types)
		}
		b.Parameters.Set("output_type", v)
	}
	if r.Instructions != "" {
		b.Parameters.Set("instruct", r.Instructions)
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: h, Body: body.Bytes(b.Bytes(r.Model, r.Extra, Name))}, nil
}

// DecodeRequest reads a request: input.texts (an array, or a string) or, with X-DashScope-Async: enable,
// input.url. A member named twice (at the top, in input or in parameters) is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not a text embedding path: %s", Name, w.Path)
	}
	if err := dsembed.Unique(Name, w.Body, "input", "parameters"); err != nil {
		return nil, err
	}
	e, err := dsapi.ParseEnvelope(Name, w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingRequest{Model: e.Model}
	async := strings.EqualFold(w.Headers.Get(dsapi.AsyncHeader), dsapi.Enable)
	if raw, ok := e.Input.TakeRaw("texts"); ok {
		if err := decodeTexts(raw, r); err != nil {
			return nil, fmt.Errorf("%s request: input.texts: %w", Name, err)
		}
	}
	var u string
	if ok, err := e.Input.Take("url", &u); err != nil {
		return nil, fmt.Errorf("%s request: input.url: %w", Name, err)
	} else if ok {
		r.Inputs = append(r.Inputs, neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartDocument, Media: &neutral.Media{URL: u}}}})
		async = true
	}
	r.Deferred = async
	if v, ok := jsonscan.String(e.Parameters["text_type"]); ok {
		if word, ok := purposeWord(v); ok {
			delete(e.Parameters, "text_type")
			r.Purpose = word
		}
	}
	var dim int
	if ok, err := e.Parameters.Take("dimension", &dim); err != nil {
		return nil, fmt.Errorf("%s request: dimension: %w", Name, err)
	} else if ok {
		r.Dimensions = &dim
	}
	if v, ok := jsonscan.String(e.Parameters["output_type"]); ok {
		if ts, ok := vectorTypes(v); ok {
			delete(e.Parameters, "output_type")
			r.Types = ts
		}
	}
	if _, err := e.Parameters.Take("instruct", &r.Instructions); err != nil {
		return nil, fmt.Errorf("%s request: instruct: %w", Name, err)
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

// decodeTexts reads input.texts: an array of strings, or one string.
func decodeTexts(raw json.RawMessage, r *neutral.EmbeddingRequest) error {
	raw = bytes.TrimSpace(raw)
	text := func(s string) neutral.EmbeddingInput {
		return neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartText, Text: s}}}
	}
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		r.Inputs = []neutral.EmbeddingInput{text(s)}
		mediawire.SetMark(&r.Extra, Name, "texts", "scalar")
		return nil
	}
	var ss []string
	if err := json.Unmarshal(raw, &ss); err != nil {
		return err
	}
	r.Inputs = make([]neutral.EmbeddingInput, len(ss))
	for i, s := range ss {
		r.Inputs[i] = text(s)
	}
	return nil
}

// Peek reads the model; a body naming it twice is an error.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return peek.Body(w.Body, false) }

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

// ---------------------------------------------------------------- jobs

func (codec) EncodePoll(id string) *wire.Outbound { return dsapi.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return dsapi.DecodePoll(w) }

// ---------------------------------------------------------------- errors

func (codec) DecodeError(w *wire.Response) *neutral.Error { return dsapi.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return dsapi.EncodeError(Name, e) }

// keepObject stores the members of o left in Extra under name, as one object.
func keepObject(x *neutral.Extra, name string, o wirejson.Object) {
	if len(o) > 0 {
		raw, _ := json.Marshal(map[string]json.RawMessage(o))
		x.Set(Name, name, raw)
	}
}
