// Package multimodalembeddings is the codec of Volcano Engine Ark's (and BytePlus ModelArk's) multimodal
// embeddings, ark.multimodal_embeddings: POST embeddings/multimodal, relative to
// https://ark.cn-beijing.volces.com/api/v3 (BytePlus: https://ark.ap-southeast.bytepluses.com/api/v3).
//
// Request: {"model", "input": [...], "dimensions", "encoding_format", "instructions", "sparse_embedding",
// "multi_embedding"}. An input item is {"type": "text", "text"}, {"type": "image_url", "image_url": {"url"}}
// or {"type": "video_url", "video_url": {"url", "fps", "max_frame_tokens", "max_video_tokens",
// "min_frame_tokens", "min_frames"}}; a URL may be a base64 data: URL. Every item of a request is embedded
// as a whole, into one vector: the request is one neutral input whose parts are the items (several inputs
// are inputs_unrepresentable: neutral.SplitEmbeddings(req, 1) makes one request each). The members of an
// image_url or video_url object besides url (the frame sampling settings) stay in the part's Extra. Inline
// images and videos go as data: URLs whose base64 is encoded only when the body is read. dimensions (1024
// or 2048; 2048 when unset) is the dimensions; encoding_format float (the default) or base64 the packing;
// instructions the instructions; sparse_embedding {"type": "enabled"} asks a sparse vector beside the dense
// one (vector types float and sparse; text-only inputs); multi_embedding (token-level vectors, Volcano
// Engine only) stays in Extra.
//
// Answer: {"created", "data": {"embedding", "sparse_embedding", "multi_embedding", "object"}, "id", "model",
// "object", "usage"}: one data object, the fused vector, a float record of Input 0, and with it a sparse
// record (entries {index, value}) where the answer has one, read as the body arrives (wire.EmbeddingBodies).
// data.multi_embedding stays in the float record's Extra. usage.prompt_tokens is the input tokens,
// prompt_tokens_details' text_tokens and image_tokens their split (InputByModality); a total_tokens other
// than prompt_tokens stays in the usage's Extra.
//
// Sources (read 2026-11-20): https://www.volcengine.com/docs/82379/1521766 (which redirects to
// https://www.volcengine.com/docs/82379/1523520, read as
// https://docs.volcengine.com/docs/zh/ark/multimodal-vectorization-api.md, updated 2026-09-09) and BytePlus
// https://docs.byteplus.com/en/docs/ModelArk/1523520 (read as
// https://docs.byteplus.com/docs/en/modelark/multimodal-vectorization-api.md; the same API without
// multi_embedding, its models skylark-embedding-vision-*). Not on the pages: the layout of a base64
// embedding; it is little-endian float32 values, from the official SDK github.com/volcengine/volcengine-go-sdk
// service/arkruntime/model/embeddings.go (base64String.Decode), which the reference page does not state.
// The page lists null among encoding_format's values without saying what it returns: a request naming it
// keeps it in Extra.
package multimodalembeddings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/ark/internal/arkerr"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "ark.multimodal_embeddings"
	Path = "embeddings/multimodal"
)

// MultimodalEmbeddings is the Ark multimodal embeddings API (ark.multimodal_embeddings).
var MultimodalEmbeddings = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](codec{})

type codec struct{}

var (
	_ wire.EmbeddingCodec  = codec{}
	_ wire.EmbeddingBodies = codec{}
	_ wire.FieldPaths      = codec{}
	_ wire.BodyPatcher     = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the page names none (the answer's id is in the body).
func (codec) RequestIDHeader() string { return "" }

// FieldPaths are the fields whose defaults the page states: encoding_format (float) as the packing, and
// dimensions (2048).
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "packing", Field: "encoding_format", Value: func(v any, _ *catalog.Model) (any, bool) {
		switch v {
		case "float":
			return neutral.PackJSON, true
		case "base64":
			return neutral.PackBase64, true
		}
		return nil, false
	}},
	{Path: "dimensions", Field: "dimensions", Format: true, Value: func(v any, _ *catalog.Model) (any, bool) {
		f, ok := v.(float64)
		if !ok || f != float64(int(f)) {
			return nil, false
		}
		return int(f), true
	}},
}

// ---------------------------------------------------------------- requests

// CheckRequest states the dialect's rules: one input (every item of a request is one vector) of text,
// image and video parts; vector types float, or float and sparse (for a text-only input); no purpose,
// title, token ids, truncation, normalization, output location, deferral or end-user id.
func (codec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.EmbeddingForeign(d, r, Name)
	switch {
	case len(r.Inputs) == 0:
		d.Add(wire.Issue{Code: "inputs_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "the multimodal embeddings API embeds one input"})
	case len(r.Inputs) > 1:
		d.Add(wire.InputsUnrepresentable("the multimodal embeddings API embeds every item of a request into one vector: one input per request"))
	}
	textOnly := true
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if len(in.Tokens) > 0 {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i)+".tokens", wire.ImpactRemovesInput, "the API embeds contents, not token ids"))
		}
		if len(in.Parts) == 0 && len(in.Tokens) == 0 {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "an input without content"))
		}
		for j := range in.Parts {
			p := &in.Parts[j]
			switch p.Type {
			case neutral.PartText:
			case neutral.PartImage, neutral.PartVideo:
				textOnly = false
				if p.Media == nil || p.Media.URL == "" && p.Media.Data == nil {
					d.Add(wire.Unrep("input_unrepresentable", partPath(i, j), wire.ImpactRemovesInput, "media goes by URL or inline data, not by file id"))
				}
			default:
				textOnly = false
				d.Add(wire.Unrep("input_unrepresentable", partPath(i, j), wire.ImpactRemovesInput, "the API embeds text, images and videos, not %s", p.Type))
			}
		}
		if in.Title != "" {
			d.Add(wire.Unrep("field_unrepresentable", wire.InputPath(i)+".title", wire.ImpactRemovesSetting, "an input has no title"))
		}
	}
	dense, sparse := false, false
	for i, t := range r.Types {
		switch t {
		case neutral.VectorFloat:
			dense = true
		case neutral.VectorSparse:
			sparse = true
			if !textOnly {
				d.Add(wire.Unrep("value_unsupported", "types["+strconv.Itoa(i)+"]", wire.ImpactChangesOutputFormat, "sparse_embedding is for text-only input"))
			}
		default:
			d.Add(wire.Unrep("value_unsupported", "types["+strconv.Itoa(i)+"]", wire.ImpactChangesOutputFormat, "the API gives float and sparse vectors, not %s", t))
		}
	}
	if sparse && !dense {
		d.Add(wire.Unrep("value_unsupported", "types", wire.ImpactChangesOutputFormat, "a sparse vector comes with the dense one: ask float and sparse"))
	}
	for _, f := range [...]struct {
		set  bool
		path string
	}{{r.Purpose != "", "purpose"}, {r.Truncate != "", "truncate"}, {r.Normalize != nil, "normalize"}, {r.Output != nil, "output"},
		{r.Deferred, "deferred"}, {r.User != "", "user"}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the multimodal embeddings API has no %s", f.path))
		}
	}
	if d.Checking() {
		wire.CheckEmbedding(Name, r, opt, d)
	}
}

func partPath(i, j int) string { return wire.InputPath(i) + ".parts[" + strconv.Itoa(j) + "]" }

func hasType(ts []neutral.VectorType, t neutral.VectorType) bool {
	for _, x := range ts {
		if x == t {
			return true
		}
	}
	return false
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if len(r.Inputs) != 1 {
		return nil, fmt.Errorf("%s: one input per request, not %d", Name, len(r.Inputs))
	}
	var lazy lazyMedia
	var items bytes.Buffer
	items.WriteByte('[')
	for j := range r.Inputs[0].Parts {
		if j > 0 {
			items.WriteByte(',')
		}
		if err := writeItem(&items, &r.Inputs[0].Parts[j], &lazy); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", Name, partPath(0, j), err)
		}
	}
	items.WriteByte(']')
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("input", json.RawMessage(items.Bytes()))
	switch r.Packing {
	case neutral.PackJSON:
		b.Set("encoding_format", "float")
	case neutral.PackBase64:
		b.Set("encoding_format", "base64")
	}
	if r.Dimensions != nil {
		b.Set("dimensions", *r.Dimensions)
	}
	if r.Instructions != "" {
		b.Set("instructions", r.Instructions)
	}
	if hasType(r.Types, neutral.VectorSparse) {
		b.Set("sparse_embedding", json.RawMessage(`{"type":"enabled"}`))
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	bd, err := lazy.body(b.Bytes())
	if err != nil {
		return nil, err
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: bd}, nil
}

// writeItem writes one input item; a media part's kept members go into its url object.
func writeItem(o *bytes.Buffer, p *neutral.Part, lazy *lazyMedia) error {
	kind := ""
	switch p.Type {
	case neutral.PartText:
		o.WriteString(`{"type":"text","text":`)
		o.Write(wire.AppendJSONString(nil, []byte(p.Text)))
		o.WriteByte('}')
		return nil
	case neutral.PartImage:
		kind = "image_url"
	case neutral.PartVideo:
		kind = "video_url"
	default:
		return fmt.Errorf("no item takes a %s part", p.Type)
	}
	if p.Media == nil {
		return fmt.Errorf("a %s part without media", p.Type)
	}
	o.WriteString(`{"type":"` + kind + `","` + kind + `":{"url":`)
	if p.Media.URL != "" || p.Media.Data == nil {
		o.Write(wire.AppendJSONString(nil, []byte(p.Media.URL)))
	} else {
		o.Write(lazy.media("data:"+p.Media.MIMEType+";base64,", p.Media.Data))
	}
	kept := mediawire.Wire(p.Extra, Name)
	for _, k := range mediawire.SortedKeys(kept) {
		o.WriteByte(',')
		o.Write(wire.AppendJSONString(nil, []byte(k)))
		o.WriteByte(':')
		o.Write(kept[k])
	}
	o.WriteString("}}")
	return nil
}

// DecodeRequest reads a request: one input of the items' parts. A member named twice (at the top, in an
// item or in its url object) is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	if err := unique(w.Body); err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.EmbeddingRequest{Model: o.String("model")}
	var items []json.RawMessage
	if _, err := o.Take("input", &items); err != nil {
		return nil, fmt.Errorf("%s request: input: %w", Name, err)
	}
	in := neutral.EmbeddingInput{Parts: make([]neutral.Part, 0, len(items))}
	for k, raw := range items {
		p, err := readItem(raw)
		if err != nil {
			return nil, fmt.Errorf("%s request: input[%d]: %w", Name, k, err)
		}
		in.Parts = append(in.Parts, p)
	}
	r.Inputs = []neutral.EmbeddingInput{in}
	if v, ok := jsonscan.String(o["encoding_format"]); ok {
		switch v {
		case "float":
			r.Packing = neutral.PackJSON
		case "base64":
			r.Packing = neutral.PackBase64
		}
		if r.Packing != "" {
			delete(o, "encoding_format")
		}
	}
	var dim int
	if ok, err := o.Take("dimensions", &dim); err != nil {
		return nil, fmt.Errorf("%s request: dimensions: %w", Name, err)
	} else if ok {
		r.Dimensions = &dim
	}
	if _, err := o.Take("instructions", &r.Instructions); err != nil {
		return nil, fmt.Errorf("%s request: instructions: %w", Name, err)
	}
	if raw, ok := o["sparse_embedding"]; ok {
		// {"type": "enabled"} alone is the sparse type; anything else (disabled) stays as it is
		if so, err := wirejson.Parse(raw); err == nil && len(so) == 1 && so.String("type") == "enabled" {
			delete(o, "sparse_embedding")
			r.Types = []neutral.VectorType{neutral.VectorFloat, neutral.VectorSparse}
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// readItem reads one input item.
func readItem(raw json.RawMessage) (neutral.Part, error) {
	if err := unique(raw); err != nil {
		return neutral.Part{}, err
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Part{}, err
	}
	t := o.String("type")
	var p neutral.Part
	switch t {
	case "text":
		var s string
		if ok, err := o.Take("text", &s); err != nil || !ok {
			return p, fmt.Errorf("text: missing or not a string")
		}
		p = neutral.Part{Type: neutral.PartText, Text: s}
	case "image_url", "video_url":
		obj, ok := o.TakeRaw(t)
		if !ok {
			return p, fmt.Errorf("%s missing", t)
		}
		if err := unique(obj); err != nil {
			return p, fmt.Errorf("%s: %w", t, err)
		}
		u, err := wirejson.Parse(obj)
		if err != nil {
			return p, fmt.Errorf("%s: %w", t, err)
		}
		var url string
		if ok, err := u.Take("url", &url); err != nil || !ok {
			return p, fmt.Errorf("%s.url: missing or not a string", t)
		}
		md := dataurl.Parse(url)
		p = neutral.Part{Type: neutral.PartImage, Media: &md}
		if t == "video_url" {
			p.Type = neutral.PartVideo
		}
		mediawire.Keep(&p.Extra, Name, u.Rest())
	default:
		return p, fmt.Errorf("type %q", t)
	}
	if len(o) > 0 {
		return p, fmt.Errorf("members the page does not document: %v", mediawire.SortedKeys(o))
	}
	return p, nil
}

// unique checks that the JSON object b names no member twice.
func unique(b []byte) error {
	var seen []string
	it := jsonscan.Open(b)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		name := m.Name()
		for _, s := range seen {
			if s == name {
				return fmt.Errorf("%s named twice", name)
			}
		}
		seen = append(seen, name)
	}
	return it.Err()
}

// Peek reads the model; a body naming it twice is an error.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return peek.Body(w.Body, false) }

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

// ---------------------------------------------------------------- errors

// DecodeError reads {"error": {"code", "message", "param", "type"}}.
func (codec) DecodeError(w *wire.Response) *neutral.Error { return arkerr.Decode(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return arkerr.Encode(Name, e) }

// ---------------------------------------------------------------- lazy media

// lazyMedia puts media into the JSON body as base64 encoded only when the body is read: media gives the
// value to write, with a raw NUL byte (which no JSON text holds) where the base64 goes; body splits there.
type lazyMedia struct{ data [][]byte }

func (l *lazyMedia) media(prefix string, data []byte) []byte {
	l.data = append(l.data, data)
	out := wire.AppendJSONString(nil, []byte(prefix))
	return append(append(out[:len(out)-1], 0), '"')
}

func (l *lazyMedia) body(js []byte) (body.Body, error) {
	if len(l.data) == 0 {
		return body.Bytes(js), nil
	}
	segs := make([]body.Segment, 0, 2*len(l.data)+1)
	rest := js
	for _, m := range l.data {
		i := bytes.IndexByte(rest, 0)
		if i < 0 {
			return body.Body{}, fmt.Errorf("%s: a media value was not written", Name)
		}
		segs = append(segs, body.Raw(rest[:i]), body.Base64(m))
		rest = rest[i+1:]
	}
	if bytes.IndexByte(rest, 0) >= 0 {
		return body.Body{}, fmt.Errorf("%s: a NUL byte outside a media value", Name)
	}
	return body.New(append(segs, body.Raw(rest))...), nil
}
