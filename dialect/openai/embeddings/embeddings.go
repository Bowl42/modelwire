// Package embeddings is the codec of the OpenAI Embeddings API, openai.embeddings: POST embeddings,
// JSON, relative to https://api.openai.com/v1, its answers read whole or one vector record at a time
// (wire.EmbeddingBodies), with the variations the APIs serving the same wire state. Sources, read
// 2026-11-20:
//
//   - https://developers.openai.com/api/reference/resources/embeddings/methods/create (input a string, an
//     array of strings, an array of token ids or an array of them, ≤2048 items, ≤8192 tokens each,
//     ≤300,000 tokens a request; dimensions on text-embedding-3 and later; encoding_format float|base64,
//     default float; user; the answer {object, data [{object, embedding, index}], model, usage
//     {prompt_tokens, total_tokens}}, the embedding a list of floats or base64);
//   - https://developers.openai.com/api/docs/guides/embeddings (1536 and 3072 dimensions by default);
//   - https://www.volcengine.com/docs/82379/1302003 (Ark text embeddings: no dimensions, encoding_format
//     float|base64; the answer adds id and created);
//   - https://docs.bigmodel.cn/api-reference/模型-api/文本嵌入 (Zhipu embedding-2 and embedding-3: input a
//     string or strings, dimensions 256|512|1024|2048 on embedding-3, default 2048, fixed 1024 on
//     embedding-2; usage adds completion_tokens. The page's own example sends dimensions 2, outside its
//     enum);
//   - https://help.aliyun.com/zh/model-studio/embedding-interfaces-compatible-with-openai (DashScope's
//     compatible mode: the example answers usage {total_tokens} only, and an id);
//   - https://openrouter.ai/openapi.json, POST /embeddings (input also as documents of chunks, string[][],
//     and as multimodal items {content: [text | image_url | input_audio | input_video | input_file]};
//     input_type, provider, session_id, trace; data items may carry document_index; usage adds cost (in
//     credits), cost_details, is_byok, prompt_tokens_details).
//
// Inputs: a text is an input of one text part; token ids an input of Tokens; an OpenRouter multimodal item
// an input of its parts (text, image, audio, video, document: a file part), each media inline (a data URL,
// or base64 with a format word, kept in the part's Extra) or by URL, written back lazily as base64. A
// request of documents of chunks (string[][]) is not modelled: its input stays in Extra as it came, and
// so do input_type and the other members the codec does not know. Usage: prompt_tokens is InputTokens,
// Zhipu's completion_tokens OutputTokens (both Reported when present), OpenRouter's prompt_tokens_details
// InputByModality (its file_tokens the document modality) and cost Usage.Cost in credits; a total_tokens
// other than their sum stays in Extra, and is never read as input tokens (DashScope states only the
// total). A count written as none is left out and named in Usage.Unread, kept in Extra as it came.
//
// Not documented: a request id header on the pages other than OpenAI's (x-request-id); purposes
// (input_type is OpenRouter's, its values examples only), so Purpose has no wire value here.
package embeddings

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/internal/audiowire"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "openai.embeddings"
	Path = "embeddings"
)

// Embeddings is the OpenAI Embeddings API (openai.embeddings).
var Embeddings = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](codec{})

type codec struct{}

var (
	_ wire.EmbeddingCodec  = codec{}
	_ wire.EmbeddingBodies = codec{}
	_ wire.FieldPaths      = codec{}
)

func (codec) Name() string            { return Name }
func (codec) RequestIDHeader() string { return "x-request-id" }

// FieldPaths are the request fields whose defaults the reference states: encoding_format (float) as the
// packing it is.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{{Path: "packing", Field: "encoding_format", Value: func(v any, _ *catalog.Model) (any, bool) {
	switch v {
	case "float":
		return neutral.PackJSON, true
	case "base64":
		return neutral.PackBase64, true
	}
	return nil, false
}}}

// ---------------------------------------------------------------- requests

// partTypes are the wire types of a multimodal item's parts, by neutral part type.
var partTypes = map[neutral.PartType]string{neutral.PartImage: "image_url", neutral.PartAudio: "input_audio", neutral.PartVideo: "input_video",
	neutral.PartDocument: "input_file"}

// textInput reports whether an input is one text part.
func textInput(in *neutral.EmbeddingInput) bool {
	return len(in.Parts) == 1 && in.Parts[0].Type == neutral.PartText && len(in.Parts[0].Extra) == 0
}

// CheckRequest reports what the Embeddings API has no place for: an input of both token ids and parts,
// token ids mixed with other inputs, parts of a type a multimodal item has no form for, media by file id,
// vector types other than float, and the settings it has no field for. With d.Check, also what the
// catalog says (wire.CheckEmbedding: which models take images, fused inputs, token ids).
func (codec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.EmbeddingForeign(d, r, Name, opt.Dialect)
	if len(r.Inputs) == 0 && r.Extra.Of(Name)["input"] == nil {
		d.Add(wire.Issue{Code: "inputs_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "the Embeddings API embeds at least one input"})
	}
	if len(r.Inputs) > 0 && r.Extra.Of(Name)["input"] != nil {
		d.Add(wire.Issue{Code: "field_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "the request has inputs and an input kept in Extra"})
	}
	tokens, others := 0, 0
	for i := range r.Inputs {
		in := &r.Inputs[i]
		// the input's path is made only for an issue: a request of 2048 well-formed inputs makes none
		switch {
		case len(in.Tokens) > 0 && len(in.Parts) > 0:
			d.Add(wire.Unrep("input_parts_unrepresentable", wire.InputPath(i)+".parts", wire.ImpactRemovesInput, "an input is token ids or parts, not both"))
		case len(in.Tokens) > 0:
			tokens++
		case len(in.Parts) == 0:
			d.Add(wire.Issue{Code: "input_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: wire.InputPath(i), Message: "an input embeds something"})
		default:
			others++
			checkParts(in, i, d)
		}
		if in.Title != "" {
			d.Add(wire.Unrep("field_unrepresentable", wire.InputPath(i)+".title", wire.ImpactRemovesSetting, "an input has no title"))
		}
	}
	if tokens > 0 && others > 0 {
		d.Add(wire.InputsUnrepresentable("input is token ids, or texts and multimodal items, not a mix"))
	}
	for i, t := range r.Types {
		if t != neutral.VectorFloat {
			d.Add(wire.Issue{Code: "value_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: fmt.Sprintf("types[%d]", i),
				Message: "the Embeddings API gives float vectors only", Actions: []wire.Action{wire.Remove(wire.ImpactChangesOutputFormat, fmt.Sprintf("types[%d]", i))}})
		}
	}
	for _, f := range [...]struct {
		set  bool
		path string
	}{{r.Purpose != "", "purpose"}, {r.Instructions != "", "instructions"}, {r.Truncate != "", "truncate"},
		{r.Normalize != nil, "normalize"}, {r.Output != nil, "output"}, {r.Deferred, "deferred"}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the Embeddings API has no %s", f.path))
		}
	}
	if d.Checking() {
		wire.CheckEmbedding(Name, r, opt, d)
	}
}

// checkParts checks the parts of an input other than token ids: each a text, or media inline or by URL.
func checkParts(in *neutral.EmbeddingInput, i int, d *wire.Diagnosis) {
	for j := range in.Parts {
		p := &in.Parts[j]
		if p.Type == neutral.PartText {
			continue
		}
		path := func() string { return fmt.Sprintf("%s.parts[%d]", wire.InputPath(i), j) }
		if _, ok := partTypes[p.Type]; !ok || p.Media == nil {
			d.Add(wire.Unrep("input_unrepresentable", path(), wire.ImpactRemovesInput, "an input's parts are texts, images, audio, video and files"))
			continue
		}
		if p.Media.Data == nil && p.Media.URL == "" {
			d.Add(wire.Issue{Code: "media_source_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path(),
				Message: "media go inline or by URL"})
		}
		if p.Type == neutral.PartImage {
			wire.UnsentMedia(d, path, "an image part", p.Media, "data", "url", "mime_type", "detail")
		} else {
			wire.UnsentMedia(d, path, "a media part", p.Media, "data", "url", "mime_type")
		}
	}
}

// EncodeRequest writes model, input (a string where the request was read from one, else an array of
// strings; a token array, or an array of them; multimodal items where an input is anything but one
// text), dimensions, encoding_format, user, then Extra in name order.
func (codec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	var lazy audiowire.Lazy
	b.Set("model", r.Model)
	if len(r.Inputs) > 0 {
		input, err := encodeInput(r, &lazy)
		if err != nil {
			return nil, err
		}
		b.Set("input", input)
	}
	if r.Dimensions != nil {
		b.Set("dimensions", *r.Dimensions)
	}
	switch r.Packing {
	case neutral.PackBase64:
		b.Set("encoding_format", "base64")
	case neutral.PackJSON:
		b.Set("encoding_format", "float")
	}
	if r.User != "" {
		b.Set("user", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	body, err := lazy.Body(b.Bytes())
	if err != nil {
		return nil, err
	}
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(), Body: body}, nil
}

func encodeInput(r *neutral.EmbeddingRequest, lazy *audiowire.Lazy) (json.RawMessage, error) {
	scalar := mediawire.Mark(r.Extra, Name, "input") == "scalar" && len(r.Inputs) == 1
	if len(r.Inputs[0].Tokens) > 0 {
		if scalar {
			return mediawire.JSON(r.Inputs[0].Tokens), nil
		}
		out := make([][]int, len(r.Inputs))
		for i, in := range r.Inputs {
			if len(in.Tokens) == 0 {
				return nil, fmt.Errorf("%s: %s: input is token ids or texts, not a mix", Name, wire.InputPath(i))
			}
			out[i] = in.Tokens
		}
		return mediawire.JSON(out), nil
	}
	multimodal := mediawire.Mark(r.Extra, Name, "input") == "multimodal"
	for i := range r.Inputs {
		multimodal = multimodal || !textInput(&r.Inputs[i])
	}
	if multimodal {
		items := make([]json.RawMessage, len(r.Inputs))
		for i := range r.Inputs {
			it, err := encodeItem(&r.Inputs[i], lazy)
			if err != nil {
				return nil, fmt.Errorf("%s: %s: %w", Name, wire.InputPath(i), err)
			}
			items[i] = it
		}
		return audiowire.Array(items), nil
	}
	out := make([]string, len(r.Inputs))
	for i := range r.Inputs {
		out[i] = r.Inputs[i].Parts[0].Text
	}
	if scalar {
		return mediawire.JSON(out[0]), nil
	}
	return mediawire.JSON(out), nil
}

// encodeItem writes a multimodal item {content: [...]}: each part as its type's object, media inline as
// a data URL (base64 with the part's format word where it has no media type) or by URL.
func encodeItem(in *neutral.EmbeddingInput, lazy *audiowire.Lazy) (json.RawMessage, error) {
	parts := make([]json.RawMessage, len(in.Parts))
	for j := range in.Parts {
		p := &in.Parts[j]
		var pb wirejson.Builder
		if p.Type == neutral.PartText {
			pb.Set("type", "text")
			pb.Set("text", p.Text)
		} else {
			typ, ok := partTypes[p.Type]
			if !ok || p.Media == nil {
				return nil, fmt.Errorf("parts[%d]: a %s part has no form", j, p.Type)
			}
			pb.Set("type", typ)
			var mb wirejson.Builder
			m := p.Media
			key := "data"
			if p.Type == neutral.PartImage {
				key = "url"
			}
			switch {
			case m.Data != nil && (m.MIMEType != "" || p.Type == neutral.PartImage):
				mb.Set(key, lazy.Media("data:"+m.MIMEType+";base64,", m.Data))
			case m.Data != nil:
				mb.Set(key, lazy.Media("", m.Data))
			case m.URL != "":
				mb.Set(key, m.URL)
			default:
				return nil, fmt.Errorf("parts[%d]: media go inline or by URL", j)
			}
			x := p.Extra.Of(Name)
			if f, ok := x["format"]; ok && p.Type != neutral.PartImage {
				mb.Set("format", f)
			}
			if m.Detail != "" && p.Type == neutral.PartImage {
				mb.Set("detail", m.Detail)
			}
			pb.Set(typ, json.RawMessage(mb.Bytes()))
		}
		x := mediawire.Wire(p.Extra, Name)
		delete(x, "format")
		pb.Merge(x)
		parts[j] = pb.Bytes()
	}
	var ib wirejson.Builder
	ib.Set("content", audiowire.Array(parts))
	ib.Merge(mediawire.Wire(in.Extra, Name))
	return ib.Bytes(), nil
}

// DecodeRequest reads a request strictly (a member named twice is an error).
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	o, err := audiowire.Parse(Name+" request", w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingRequest{Model: o.String("model"), User: o.String("user")}
	if raw, ok := o["input"]; ok {
		taken, err := decodeInput(raw, r)
		if err != nil {
			return nil, fmt.Errorf("%s request: input: %w", Name, err)
		}
		if taken {
			delete(o, "input")
		}
	}
	var dims int
	if ok, err := o.Take("dimensions", &dims); err != nil {
		return nil, fmt.Errorf("%s request: dimensions: %w", Name, err)
	} else if ok {
		r.Dimensions = &dims
	}
	switch f := o.String("encoding_format"); f {
	case "":
	case "float":
		r.Packing = neutral.PackJSON
	case "base64":
		r.Packing = neutral.PackBase64
	default:
		return nil, fmt.Errorf("%s request: encoding_format %q", Name, f)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// decodeInput reads input: a string, an array of strings, of token ids, of arrays of them, or of
// multimodal items; false (input kept in Extra) for OpenRouter's documents of chunks.
func decodeInput(raw json.RawMessage, r *neutral.EmbeddingRequest) (bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false, fmt.Errorf("missing")
	}
	text := func(s string) neutral.EmbeddingInput {
		return neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartText, Text: s}}}
	}
	switch raw[0] {
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return false, err
		}
		r.Inputs = []neutral.EmbeddingInput{text(s)}
		mediawire.SetMark(&r.Extra, Name, "input", "scalar")
		return true, nil
	case '[':
	default:
		return false, fmt.Errorf("not a string or an array")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return false, err
	}
	if len(items) == 0 {
		return false, fmt.Errorf("an empty array")
	}
	first := bytes.TrimSpace(items[0])
	switch {
	case first[0] == '{':
		r.Inputs = make([]neutral.EmbeddingInput, len(items))
		for i, it := range items {
			if err := decodeItem(it, &r.Inputs[i]); err != nil {
				return false, fmt.Errorf("[%d]: %w", i, err)
			}
		}
		mediawire.SetMark(&r.Extra, Name, "input", "multimodal")
		return true, nil
	case first[0] == '[':
		inner := bytes.TrimSpace(first[1:])
		if len(inner) > 0 && inner[0] == '"' {
			return false, nil // documents of chunks: kept as they came
		}
	case first[0] != '"':
		var toks []int
		if err := json.Unmarshal(raw, &toks); err != nil {
			return false, err
		}
		r.Inputs = []neutral.EmbeddingInput{{Tokens: toks}}
		mediawire.SetMark(&r.Extra, Name, "input", "scalar")
		return true, nil
	}
	r.Inputs = make([]neutral.EmbeddingInput, len(items))
	for i, it := range items {
		var err error
		if bytes.TrimSpace(it)[0] == '"' {
			var s string
			err = json.Unmarshal(it, &s)
			r.Inputs[i] = text(s)
		} else {
			err = json.Unmarshal(it, &r.Inputs[i].Tokens)
		}
		if err != nil {
			return false, fmt.Errorf("[%d]: %w", i, err)
		}
	}
	return true, nil
}

// wireParts are the neutral part types of a multimodal item's part types.
var wireParts = map[string]neutral.PartType{"image_url": neutral.PartImage, "input_audio": neutral.PartAudio, "input_video": neutral.PartVideo,
	"input_file": neutral.PartDocument}

// decodeItem reads a multimodal item {content: [...]}: members besides content in the input's Extra.
func decodeItem(raw json.RawMessage, in *neutral.EmbeddingInput) error {
	o, err := audiowire.Parse("item", raw)
	if err != nil {
		return err
	}
	var parts []json.RawMessage
	if ok, err := o.Take("content", &parts); err != nil || !ok {
		return fmt.Errorf("an item without content")
	}
	in.Parts = make([]neutral.Part, len(parts))
	for j, pr := range parts {
		if err := decodePart(pr, &in.Parts[j]); err != nil {
			return fmt.Errorf("content[%d]: %w", j, err)
		}
	}
	mediawire.Keep(&in.Extra, Name, o.Rest())
	return nil
}

func decodePart(raw json.RawMessage, p *neutral.Part) error {
	o, err := audiowire.Parse("part", raw)
	if err != nil {
		return err
	}
	typ := o.String("type")
	if typ == "text" {
		p.Type = neutral.PartText
		if ok, err := o.Take("text", &p.Text); err != nil || !ok {
			return fmt.Errorf("a text part without a text")
		}
		mediawire.Keep(&p.Extra, Name, o.Rest())
		return nil
	}
	pt, ok := wireParts[typ]
	if !ok {
		return fmt.Errorf("a part of type %q", typ)
	}
	p.Type = pt
	mo, err := audiowire.Parse(typ, o[typ])
	if err != nil {
		return err
	}
	delete(o, typ)
	key := "data"
	if pt == neutral.PartImage {
		key = "url"
	}
	var s string
	if ok, err := mo.Take(key, &s); err != nil || !ok {
		return fmt.Errorf("%s without %s", typ, key)
	}
	m := &neutral.Media{}
	switch {
	case strings.HasPrefix(s, "data:"):
		if *m = dataurl.Parse(s); m.Data == nil {
			return fmt.Errorf("%s: a data URL that is not base64", typ)
		}
	case pt == neutral.PartImage:
		m.URL = s
	default:
		if m.Data, err = base64.StdEncoding.DecodeString(s); err != nil {
			m = &neutral.Media{URL: s} // not base64: a URL
		}
	}
	if pt == neutral.PartImage {
		m.Detail = mo.String("detail")
	} else if f, ok := mo["format"]; ok {
		p.Extra.Set(Name, "format", f)
		delete(mo, "format")
	}
	if len(mo) > 0 {
		return fmt.Errorf("%s has members the codec does not read", typ)
	}
	p.Media = m
	mediawire.Keep(&p.Extra, Name, o.Rest())
	return nil
}

// Peek reads the model without decoding the inputs; a body naming it twice is an error.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var p wire.Peek
	seen := false
	it := jsonscan.Open(w.Body)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		if m.Is("model") {
			if seen {
				return p, fmt.Errorf("%s request: model named twice", Name)
			}
			seen = true
			if s, ok := jsonscan.String(w.Body[m.Start:m.End]); ok {
				p.Model = s
			}
		}
	}
	if err := it.Err(); err != nil {
		return p, fmt.Errorf("%s request: %w", Name, err)
	}
	return p, nil
}

// ---------------------------------------------------------------- responses

// DecodeResponse reads a body held whole, with the reader of NewEmbeddingBodyReader: every record is an
// owned copy.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.EmbeddingResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	br := newBodyReader(bytes.NewReader(w.Body), wire.BodyLimits{})
	var vs []neutral.Vector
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
	if r.Vectors == nil {
		r.Vectors = []neutral.Vector{}
	}
	return r, nil
}

// decodeRest reads the members of a response but its data (kept by the body reader).
func decodeRest(body []byte, packing neutral.Packing) (*neutral.EmbeddingResponse, error) {
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.EmbeddingResponse{Model: o.String("model"), Packing: packing, Origin: Name}
	if obj, ok := o["object"]; ok && string(obj) == `"list"` {
		delete(o, "object")
	} else {
		mediawire.SetMark(&r.Extra, Name, "object", "none")
	}
	switch raw, ok := o.TakeRaw("usage"); {
	case !ok:
		mediawire.SetMark(&r.Extra, Name, "no_usage", "true") // left out: not written again, nor reported (requiredUsage)
	case jsonscan.IsNull(raw):
		r.Extra.Set(Name, "usage", raw) // as it came
	default:
		if r.Usage, err = decodeUsage(raw); err != nil {
			return nil, fmt.Errorf("%s response: usage: %w", Name, err)
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// DecodeUsage reads a usage object as the response decoder does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

// decodeUsage reads the usage object: prompt_tokens (InputTokens) and completion_tokens (OutputTokens),
// Reported where present; prompt_tokens_details by modality; a cost in credits; a total_tokens other than
// their sum, and members it does not know, stay in Extra. The counts are integers
// (https://platform.openai.com/docs/api-reference/embeddings/create, the response's usage). A count that
// is no count (a string, a fraction, 5.0 too, a negative number) is left out, named in Unread and kept in
// Extra as it came; only an object that cannot be read at all is an error.
func decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{Raw: raw[:len(raw):len(raw)]}
	var has [len(requiredUsage)]bool
	for i, m := range requiredUsage {
		_, has[i] = o[m]
	}
	if v, ok := o["prompt_tokens"]; ok && wire.ReadCount(u, "prompt_tokens", v, &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens)) {
		delete(o, "prompt_tokens")
	}
	if v, ok := o["completion_tokens"]; ok && wire.ReadCount(u, "completion_tokens", v, &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens)) {
		delete(o, "completion_tokens")
	}
	if d, ok := o["prompt_tokens_details"]; ok && !jsonscan.IsNull(d) {
		if rest := modalityTokens(u, d); rest == nil {
			delete(o, "prompt_tokens_details")
		} else {
			o["prompt_tokens_details"] = rest
		}
	}
	if c, ok := o["cost"]; ok && !jsonscan.IsNull(c) {
		if d, err := neutral.ParseDecimal(string(c)); err != nil {
			u.AddUnread("cost", c, neutral.CountIn(neutral.UsageCost, "")) // a charge written otherwise is none; it stays as it came
		} else {
			u.Cost = &neutral.Cost{Amount: string(d), Currency: "credits"}
			delete(o, "cost")
		}
	}
	// the total is written again from the counts where they agree with it and nothing is unread
	if t, ok := o["total_tokens"]; ok {
		if n, ok := jsonscan.Int(t); ok && u.Reported != 0 && n == u.InputTokens+u.OutputTokens && len(u.Unread) == 0 {
			delete(o, "total_tokens")
		}
	}
	// a required member the answer leaves out (DashScope states only the total) is marked, so that it is
	// not reported when the answer is written again (requiredUsage)
	for i := range requiredUsage {
		if !has[i] {
			u.Marks.Set(Name, usageNo(i))
		}
	}
	mediawire.Keep(&u.Extra, Name, o.Rest())
	return u, nil
}

// modalities are OpenRouter's prompt_tokens_details members and the modalities they count.
var modalities = [...]struct{ member, modality string }{
	{"text_tokens", "text"}, {"image_tokens", "image"}, {"audio_tokens", "audio"},
	{"video_tokens", "video"}, {"file_tokens", "document"},
}

// modalityTokens reads the modalities' counts of prompt_tokens_details d into u.InputByModality (a count
// stated is a key, 0 too); it returns the members left (those it does not know, counts that are none,
// nulls) as an object, nil where none are. A d that is no object is unread whole, and returned.
func modalityTokens(u *neutral.Usage, d json.RawMessage) json.RawMessage {
	if d[0] != '{' {
		u.AddUnread("prompt_tokens_details", d, neutral.UsageCount{})
		return d
	}
	it := jsonscan.Open(d)
	left := false
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		i := 0
		for i < len(modalities) && !m.Is(modalities[i].member) {
			i++
		}
		var n int
		if i == len(modalities) || !wire.ReadCountIn(u, "prompt_tokens_details", modalities[i].member, d[m.Start:m.End], &n,
			neutral.CountIn(neutral.UsageInputByModality, modalities[i].modality)) {
			left = true
			continue
		}
		if u.InputByModality == nil {
			u.InputByModality = make(map[string]int, len(modalities))
		}
		u.InputByModality[modalities[i].modality] = n
	}
	if it.Err() != nil {
		u.AddUnread("prompt_tokens_details", d, neutral.UsageCount{})
		return d
	}
	if !left {
		return nil
	}
	o, _ := wirejson.Parse(d)
	for _, m := range modalities {
		if _, ok := u.InputByModality[m.modality]; ok {
			delete(o, m.member)
		}
	}
	b, _ := json.Marshal(map[string]json.RawMessage(o))
	return b
}

// requiredUsage are the members of the answer's usage the API's schema requires
// (https://github.com/openai/openai-openapi, components.schemas.CreateEmbeddingResponse: usage is
// required, and its prompt_tokens and total_tokens, integers; checked 2026-11-22).
var requiredUsage = [...]string{"prompt_tokens", "total_tokens"}

// usageNo is the mark (neutral.Usage.Marks) of requiredUsage[i] left out by the answer the usage was read
// from: written again without it.
func usageNo(i int) uint32 { return 1 << i }

// encodeUsage writes prompt_tokens, completion_tokens (each where the usage states it: neutral.Usage.States),
// prompt_tokens_details (the modalities' counts, then its members kept), total_tokens (the total kept,
// else their sum where the input is stated, the output is not unread and nothing is), cost (credits), then
// Extra: a count that came as no count is there as it came, never written as 0. A required member it
// writes no value for, that the answer it was read from did not leave out (its usageNo mark), is left out and
// reported (wire.UsageUnstated).
func encodeUsage(u *neutral.Usage, opt wire.ResponseOptions) json.RawMessage {
	var b wirejson.Builder
	in := u.States(neutral.CountOf(neutral.UsageInputTokens))
	out := u.States(neutral.CountOf(neutral.UsageOutputTokens))
	if in {
		b.Set("prompt_tokens", u.InputTokens)
	}
	if out {
		b.Set("completion_tokens", u.OutputTokens)
	}
	extra := u.Extra.Of(Name)
	if len(u.InputByModality) > 0 {
		var det wirejson.Builder
		for _, m := range modalities {
			if n, ok := u.InputByModality[m.modality]; ok {
				det.Set(m.member, n)
			}
		}
		for _, k := range wire.SortedKeys(u.InputByModality) {
			if !det.Has(k+"_tokens") && k != "document" {
				det.Set(k+"_tokens", u.InputByModality[k])
			}
		}
		if kept, err := wirejson.Parse(extra["prompt_tokens_details"]); err == nil {
			det.Merge(kept)
		}
		b.Set("prompt_tokens_details", json.RawMessage(det.Bytes()))
	}
	switch t, ok := extra["total_tokens"]; {
	case ok:
		b.Set("total_tokens", t)
	case in && !u.Unstated(neutral.CountOf(neutral.UsageOutputTokens)) && len(u.Unread) == 0:
		total := u.InputTokens
		if out {
			total += u.OutputTokens // Zhipu's; the others state no output
		}
		b.Set("total_tokens", total)
	}
	for i, m := range requiredUsage {
		if _, kept := extra[m]; !b.Has(m) && !kept && !u.Marks.Has(Name, usageNo(i)) {
			_ = wire.UsageUnstated(opt, "usage."+m) // refused from opt.Diag
		}
	}
	if c := u.Cost; c != nil && c.Currency == "credits" {
		b.Set("cost", json.RawMessage(c.Amount))
	}
	b.Merge(extra)
	return b.Bytes()
}

// EncodeResponse writes the records as data, each a float vector, packed as r.Packing says (base64:
// little-endian float32 bytes); what the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r, opt)
	if err == nil {
		wire.Unread(Name, r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (codec) encodeResponse(r *neutral.EmbeddingResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	if r.Job != nil {
		return nil, fmt.Errorf("%s: the Embeddings API answers at once, not with a job", Name)
	}
	var buf bytes.Buffer
	if mediawire.Mark(r.Extra, Name, "object") != "none" {
		buf.WriteString(`{"object":"list","data":[`)
	} else {
		buf.WriteString(`{"data":[`)
	}
	var b64 []byte
	for i := range r.Vectors {
		v := &r.Vectors[i]
		if v.Type != neutral.VectorFloat {
			return nil, fmt.Errorf("%s: vectors[%d]: the Embeddings API carries float vectors only, not %s", Name, i, v.Type)
		}
		if i > 0 {
			buf.WriteByte(',')
		}
		fmt.Fprintf(&buf, `{"object":"embedding","index":%d,"embedding":`, v.Input)
		if r.Packing == neutral.PackBase64 {
			b64 = wire.AppendLittleEndianFloats(b64[:0], v.Float)
			buf.WriteByte('"')
			enc := base64.NewEncoder(base64.StdEncoding, &buf)
			enc.Write(b64)
			enc.Close()
			buf.WriteByte('"')
		} else {
			f, _ := json.Marshal(v.Float)
			if v.Float == nil {
				f = []byte("[]")
			}
			buf.Write(f)
		}
		x := v.Extra.Of(Name)
		for _, k := range mediawire.SortedKeys(x) {
			buf.WriteByte(',')
			buf.Write(wire.AppendJSONString(nil, []byte(k)))
			buf.WriteByte(':')
			buf.Write(x[k])
		}
		buf.WriteByte('}')
	}
	buf.WriteByte(']')
	var b wirejson.Builder
	b.Set("model", r.Model)
	switch x := r.Extra.Of(Name); {
	case r.Usage != nil:
		b.Set("usage", encodeUsage(r.Usage, opt))
	case x["usage"] == nil && mediawire.Mark(r.Extra, Name, "no_usage") == "":
		_ = wire.UsageUnstated(opt, "usage") // required (requiredUsage); refused from opt.Diag
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	if rest := b.Bytes(); len(rest) > 2 {
		buf.WriteByte(',')
		buf.Write(rest[1 : len(rest)-1])
	}
	buf.WriteByte('}')
	return wire.JSONResponse(buf.Bytes()), nil
}

// ---------------------------------------------------------------- errors

func (codec) DecodeError(w *wire.Response) *neutral.Error { return apierror.DecodeResponse(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}
