// Package multimodalembedding is the codec of Model Studio's multimodal embedding API,
// dashscope.multimodal_embedding: POST api/v1/services/embeddings/multimodal-embedding/multimodal-embedding,
// relative to the host.
//
// Request: {"model", "input": {"contents": [...]}, "parameters": {"dimension", "fps", "instruct",
// "enable_fusion", "output_type"}}. A contents item is {"text"} (or the bare string), {"image"} (a URL or a
// base64 data: URL), {"video"} (a URL only) or {"multi_images": [...]} (an image sequence, one vector).
// Without enable_fusion every item is embedded apart: one input per item, an item of several images (a
// multi_images item) one input of several image parts. With enable_fusion true every item is fused into one
// vector: the request is one input of every item's parts; the parts of a multi_images item share a Group.
// An input of several image parts is written as a multi_images item unless the request was read fused, or
// the catalog model takes enable_fusion (request_fields parameters.enable_fusion) and not multi_images
// (input.contents.multi_images). Inline images go as data: URLs whose base64 is encoded only when the body
// is read. dimension is the dimensions, instruct the instructions, output_type dense (the only value) the
// float type; fps stays in Extra.
//
// Answer: {"output": {"embeddings": [{"index", "embedding", "type"}]}, "usage", "request_id"}, one float
// record per item (one for a fused request, Input 0), read one at a time (wire.EmbeddingBodies). type is
// the record's Modality (text, image, video, fusion; multi_images is image); a type that is not a modality
// word as it is (multi_images, vl) stays in the record's Extra. Usage, as the page states it per model:
// with input_tokens_details (the tongyi-embedding-vision models) input_tokens counts every input token,
// split as text_tokens and image_tokens (InputByModality text and image) and output_tokens is reported;
// with a top-level image_tokens (qwen3-vl-embedding, multimodal-embedding-v1) input_tokens counts text
// only, so InputTokens is input_tokens + image_tokens (InputByModality image); image_tokens counts the
// tokens of images and of video frames alike, as the page names it. image_count is Units images_in and
// duration (seconds of video) Units video_in_seconds, exact. total_tokens stays in the usage's Extra.
//
// Source (read 2026-11-20): https://www.alibabacloud.com/help/en/model-studio/multimodal-embedding-api-reference
// (and its Chinese version https://help.aliyun.com/zh/model-studio/multimodal-embedding-api-reference).
// Its tongyi usage example contradicts its text (input_tokens 10 beside text_tokens 7 and image_tokens
// 896, total 906): the decoder follows the text and reads the counts as they are, computing none of them
// from the others. Not documented: an audio item (the Java SDK has one) and any item member besides the
// four modality keys: such an item is an error.
package multimodalembedding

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
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.multimodal_embedding"
	Path = "api/v1/services/embeddings/multimodal-embedding/multimodal-embedding"
)

// MultimodalEmbedding is the Model Studio multimodal embedding API (dashscope.multimodal_embedding).
var MultimodalEmbedding = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](codec{})

type codec struct{}

var (
	_ wire.EmbeddingCodec  = codec{}
	_ wire.EmbeddingBodies = codec{}
	_ wire.BodyPatcher     = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the API names a request's id in the body (request_id), in no documented header.
func (codec) RequestIDHeader() string { return "" }

// ---------------------------------------------------------------- requests

// imagesOnly reports whether every part of an input is an image (an input of several such is a
// multi_images item).
func imagesOnly(in *neutral.EmbeddingInput) bool {
	for i := range in.Parts {
		if in.Parts[i].Type != neutral.PartImage {
			return false
		}
	}
	return len(in.Parts) > 0
}

// fused reports whether the request is written with enable_fusion: one input of several parts that is not
// one image sequence, or one the request was read fused or the model fuses rather than takes sequences.
func fused(r *neutral.EmbeddingRequest, m *catalog.Model) bool {
	if len(r.Inputs) != 1 {
		return false
	}
	if mediawire.Mark(r.Extra, Name, "fusion") == "true" {
		return true
	}
	if len(r.Inputs[0].Parts) < 2 {
		return false
	}
	if !imagesOnly(&r.Inputs[0]) || groups(r.Inputs[0].Parts) > 1 {
		return true
	}
	if m != nil {
		fuses, known := m.Field("parameters.enable_fusion")
		seq, seqKnown := m.Field("input.contents.multi_images")
		return known && fuses && !(seqKnown && seq)
	}
	return false
}

// groups counts the runs of image parts a fused input's items are (a multi_images item each, by Group;
// any other part an item of its own).
func groups(ps []neutral.Part) int {
	n := 0
	for i := range ps {
		if i == 0 || ps[i].Type != neutral.PartImage || ps[i-1].Type != neutral.PartImage || ps[i].Group != ps[i-1].Group {
			n++
		}
	}
	return n
}

// CheckRequest states the dialect's rules: inputs of text, image and video parts (a video by URL); several
// inputs each one item (one part, or an image sequence); the float type only; no purpose, title, token
// ids, truncation, normalization, base64 packing, output location, deferral or end-user id.
func (codec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.EmbeddingForeign(d, r, Name)
	if len(r.Inputs) == 0 {
		d.Add(wire.Issue{Code: "inputs_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "the multimodal embedding API embeds at least one content"})
	}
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
			case neutral.PartImage:
				if p.Media == nil || p.Media.URL == "" && p.Media.Data == nil {
					d.Add(wire.Unrep("input_unrepresentable", partPath(i, j), wire.ImpactRemovesInput, "an image goes by URL or inline data, not by file id"))
				}
			case neutral.PartVideo:
				if p.Media == nil || p.Media.URL == "" {
					d.Add(wire.Unrep("input_unrepresentable", partPath(i, j), wire.ImpactRemovesInput, "a video goes by URL only"))
				}
			default:
				d.Add(wire.Unrep("input_unrepresentable", partPath(i, j), wire.ImpactRemovesInput, "the API embeds text, images and videos, not %s", p.Type))
			}
		}
		if len(r.Inputs) > 1 && len(in.Parts) > 1 && !imagesOnly(in) {
			d.Add(wire.InputPartsUnrepresentable(r, i, "fusion makes one vector of the whole request: with several inputs, each is one content or one image sequence"))
		}
		if in.Title != "" {
			d.Add(wire.Unrep("field_unrepresentable", wire.InputPath(i)+".title", wire.ImpactRemovesSetting, "an input has no title"))
		}
	}
	for i, t := range r.Types {
		if t != neutral.VectorFloat {
			d.Add(wire.Unrep("value_unsupported", "types["+strconv.Itoa(i)+"]", wire.ImpactChangesOutputFormat, "output_type gives dense (float) vectors only, not %s", t))
		}
	}
	wire.PackingJSONOnly(d, r, Name)
	for _, f := range [...]struct {
		set  bool
		path string
	}{{r.Purpose != "", "purpose"}, {r.Truncate != "", "truncate"}, {r.Normalize != nil, "normalize"}, {r.Output != nil, "output"},
		{r.Deferred, "deferred"}, {r.User != "", "user"}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the multimodal embedding API has no %s", f.path))
		}
	}
	if d.Checking() {
		wire.CheckEmbedding(Name, r, opt, d)
	}
}

// sequence reports whether an image part was one of a multi_images item (its Group set), so that a
// sequence of one image is written back as one.
func sequence(p *neutral.Part) bool { return p.Type == neutral.PartImage && p.Group != "" }

func partPath(i, j int) string { return wire.InputPath(i) + ".parts[" + strconv.Itoa(j) + "]" }

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b dsapi.EnvelopeBuilder
	var lazy dsembed.Lazy
	fuse := fused(r, opt.Model)
	var items []json.RawMessage
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if fuse {
			for j := 0; j < len(in.Parts); {
				k := j + 1
				for k < len(in.Parts) && in.Parts[j].Group != "" && in.Parts[k].Group == in.Parts[j].Group &&
					in.Parts[j].Type == neutral.PartImage && in.Parts[k].Type == neutral.PartImage {
					k++
				}
				it, err := item(in.Parts[j:k], k-j > 1 || sequence(&in.Parts[j]), &lazy)
				if err != nil {
					return nil, fmt.Errorf("%s: %s: %w", Name, wire.InputPath(i), err)
				}
				items = append(items, it)
				j = k
			}
			continue
		}
		if len(in.Parts) > 1 && !imagesOnly(in) {
			return nil, fmt.Errorf("%s: %s: an input of several contents is fused only alone", Name, wire.InputPath(i))
		}
		it, err := item(in.Parts, len(in.Parts) > 1 || len(in.Parts) == 1 && sequence(&in.Parts[0]), &lazy)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", Name, wire.InputPath(i), err)
		}
		items = append(items, it)
	}
	// joined by hand: a lazy media value holds a placeholder that encoding/json would refuse
	b.Input.Set("contents", json.RawMessage(append(bytes.Join(append([][]byte{{'['}}, joinItems(items)...), nil), ']')))
	if r.Dimensions != nil {
		b.Parameters.Set("dimension", *r.Dimensions)
	}
	if len(r.Types) > 0 {
		b.Parameters.Set("output_type", "dense")
	}
	if r.Instructions != "" {
		b.Parameters.Set("instruct", r.Instructions)
	}
	if fuse {
		b.Parameters.Set("enable_fusion", true)
	}
	bd, err := lazy.Body(b.Bytes(r.Model, r.Extra, Name))
	if err != nil {
		return nil, err
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: bd}, nil
}

// joinItems is the items with commas between them.
func joinItems(items []json.RawMessage) [][]byte {
	out := make([][]byte, 0, 2*len(items))
	for i, it := range items {
		if i > 0 {
			out = append(out, []byte{','})
		}
		out = append(out, it)
	}
	return out
}

// item is one contents item: a text, an image or a video part, or (seq) image parts as multi_images; with
// its parts' kept members (the first part's).
func item(ps []neutral.Part, seq bool, lazy *dsembed.Lazy) (json.RawMessage, error) {
	if len(ps) == 0 {
		return nil, fmt.Errorf("no content")
	}
	p := &ps[0]
	if !seq && p.Type == neutral.PartText && mediawire.Mark(p.Extra, Name, "form") == "string" {
		return mediawire.JSON(p.Text), nil
	}
	var o bytes.Buffer
	o.WriteByte('{')
	switch {
	case seq:
		o.WriteString(`"multi_images":[`)
		for i := range ps {
			if ps[i].Type != neutral.PartImage || ps[i].Media == nil {
				return nil, fmt.Errorf("an image sequence of an image and a %s", ps[i].Type)
			}
			if i > 0 {
				o.WriteByte(',')
			}
			o.Write(mediaURL(*ps[i].Media, lazy))
		}
		o.WriteByte(']')
	case p.Type == neutral.PartText:
		o.WriteString(`"text":`)
		o.Write(mediawire.JSON(p.Text))
	case p.Type == neutral.PartImage && p.Media != nil:
		o.WriteString(`"image":`)
		o.Write(mediaURL(*p.Media, lazy))
	case p.Type == neutral.PartVideo && p.Media != nil && p.Media.URL != "":
		o.WriteString(`"video":`)
		o.Write(mediawire.JSON(p.Media.URL))
	default:
		return nil, fmt.Errorf("no item takes a %s part", p.Type)
	}
	o.WriteByte('}')
	return o.Bytes(), nil
}

// mediaURL is an image as the API takes it: its URL, or a base64 data: URL encoded when the body is read.
func mediaURL(m neutral.Media, lazy *dsembed.Lazy) json.RawMessage {
	if m.URL != "" || m.Data == nil {
		return mediawire.JSON(m.URL)
	}
	return lazy.Media("data:"+m.MIMEType+";base64,", m.Data)
}

// DecodeRequest reads a request; a member named twice (at the top, in input or in parameters) is an error.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not a multimodal embedding path: %s", Name, w.Path)
	}
	if err := dsembed.Unique(Name, w.Body, "input", "parameters"); err != nil {
		return nil, err
	}
	e, err := dsapi.ParseEnvelope(Name, w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingRequest{Model: e.Model}
	fuse := false
	if raw, ok := e.Parameters["enable_fusion"]; ok && string(bytes.TrimSpace(raw)) == "true" {
		delete(e.Parameters, "enable_fusion")
		fuse = true
		mediawire.SetMark(&r.Extra, Name, "fusion", "true")
	}
	var items []json.RawMessage
	if _, err := e.Input.Take("contents", &items); err != nil {
		return nil, fmt.Errorf("%s request: input.contents: %w", Name, err)
	}
	if fuse {
		r.Inputs = []neutral.EmbeddingInput{{}}
	}
	for k, raw := range items {
		parts, err := readItem(raw, k)
		if err != nil {
			return nil, fmt.Errorf("%s request: input.contents[%d]: %w", Name, k, err)
		}
		if fuse {
			r.Inputs[0].Parts = append(r.Inputs[0].Parts, parts...)
		} else {
			r.Inputs = append(r.Inputs, neutral.EmbeddingInput{Parts: parts})
		}
	}
	var dim int
	if ok, err := e.Parameters.Take("dimension", &dim); err != nil {
		return nil, fmt.Errorf("%s request: dimension: %w", Name, err)
	} else if ok {
		r.Dimensions = &dim
	}
	if v, ok := jsonscan.String(e.Parameters["output_type"]); ok && v == "dense" {
		delete(e.Parameters, "output_type")
		r.Types = []neutral.VectorType{neutral.VectorFloat}
	}
	if _, err := e.Parameters.Take("instruct", &r.Instructions); err != nil {
		return nil, fmt.Errorf("%s request: instruct: %w", Name, err)
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

// readItem reads one contents item into its parts; the images of a multi_images item share the Group
// "k" (the item's position).
func readItem(raw json.RawMessage, k int) ([]neutral.Part, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		s, ok := jsonscan.String(raw)
		if !ok {
			return nil, fmt.Errorf("not a string")
		}
		p := neutral.Part{Type: neutral.PartText, Text: s}
		mediawire.SetMark(&p.Extra, Name, "form", "string")
		return []neutral.Part{p}, nil
	}
	var parts []neutral.Part
	it := jsonscan.Open(raw)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		if parts != nil {
			return nil, fmt.Errorf("an item of more than one content")
		}
		v := raw[m.Start:m.End]
		switch name := m.Name(); name {
		case "text":
			s, ok := jsonscan.String(v)
			if !ok {
				return nil, fmt.Errorf("text is not a string")
			}
			parts = []neutral.Part{{Type: neutral.PartText, Text: s}}
		case "image", "video":
			s, ok := jsonscan.String(v)
			if !ok {
				return nil, fmt.Errorf("%s is not a string", name)
			}
			md := dataurl.Parse(s)
			t := neutral.PartImage
			if name == "video" {
				t = neutral.PartVideo
			}
			parts = []neutral.Part{{Type: t, Media: &md}}
		case "multi_images":
			var us []string
			if err := json.Unmarshal(v, &us); err != nil {
				return nil, fmt.Errorf("multi_images: %w", err)
			}
			g := strconv.Itoa(k)
			parts = make([]neutral.Part, 0, len(us))
			for _, u := range us {
				md := dataurl.Parse(u)
				parts = append(parts, neutral.Part{Type: neutral.PartImage, Media: &md, Group: g})
			}
			if len(parts) == 0 {
				return nil, fmt.Errorf("an empty multi_images")
			}
		default:
			return nil, fmt.Errorf("a member %q the API does not document", name)
		}
	}
	if err := it.Err(); err != nil {
		return nil, err
	}
	if parts == nil {
		return nil, fmt.Errorf("an empty item")
	}
	return parts, nil
}

// Peek reads the model; a body naming it twice is an error.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return peek.Body(w.Body, false) }

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return dsapi.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return dsapi.EncodeError(Name, e) }
