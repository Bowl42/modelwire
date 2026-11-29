// Package embed is the codec of the TwelveLabs Embed API v2 (TwelveLabs' own API, not Bedrock),
// twelvelabs.embed, relative to the base URL https://api.twelvelabs.io/v1.3: POST embed-v2 embeds at once
// (synchronous); POST embed-v2/tasks starts an asynchronous task (a request with Deferred), polled with
// GET embed-v2/tasks/{task_id} and listed with GET embed-v2/tasks. Requests and answers are JSON;
// authentication is the x-api-key header.
//
// Sources (read 2026-11-20):
//   - https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2.md (which endpoint embeds what);
//   - https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2/create-embeddings.md (the
//     synchronous request {input_type, model_name, auto_truncate, embedding_uncertainty,
//     embedding_dimension, text | image | text_image | audio | video | multi_input}, the answer {data,
//     usage, metadata}, the error {code, message}, and the examples the tests copy);
//   - https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2/create-async-embedding-task.md
//     (the task request {input_type audio | video | document | image, model_name, embedding_uncertainty,
//     embedding_dimension, audio | video | document | image} and its 202 answer {_id, status, data,
//     metadata});
//   - https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2/retrieve-embeddings.md (the task
//     {_id, status processing | ready | failed, data, created_at, updated_at, usage, metadata, error
//     {message}});
//   - https://docs.twelvelabs.io/v1.3/api-reference/create-embeddings-v2/list-async-embedding-tasks.md
//     (query started_at, ended_at, status, page, page_limit; the answer {data [MediaEmbeddingTask],
//     page_info {limit_per_page, page, total_page, total_results}});
//   - https://docs.twelvelabs.io/v1.3/api-reference/error-codes.md (error codes).
//
// One request embeds one input (several: inputs_unrepresentable). Its parts are the content of the input
// type the request names, which the codec chooses: a decoded request's input_type where it was not the
// one the codec would choose is marked on the request (Extra "@input_type") and chosen again while the
// input still fits it. Otherwise: a task (Deferred) is audio, video, document or image of exactly one
// part (a fused input: input_parts_unrepresentable; text: input_unrepresentable, the task embeds files);
// a synchronous request with model_name marengo3.0 takes the individual types (text; image; text_image a
// text and an image; audio; video), as the reference says Marengo 3.0 does, and multi_input where none
// fits; any other model multi_input ("With Marengo 3.5, this method accepts only the multi_input input
// type"). multi_input is one fused input: at most one text (input_text, written first whatever its place
// among the parts: the wire orders no text among the media) and up to 10 media sources, each an image,
// video, audio or document part, its name (the <@name> the text cites it by) and other members in the
// part's Extra.
//
// A media source is exactly one of url (Media.URL), base64_string (Media.Data, written as a lazy base64
// segment) and asset_id (Media.FileID: an uploaded asset); the media type is not written (the platform
// reads it from the file). A media_source's other members (a null url beside an asset_id) are kept in
// the part's Extra "media_source". The members of an input-type object the neutral form has no place for
// (start_sec, end_sec, segmentation, embedding_option, embedding_scope, embedding_type,
// time_based_metadata) are the input's Extra, written back in the reference's order; the request's other
// members (embedding_uncertainty) its Extra. model_name is the model (the reference marks it required and
// also gives it the default marengo3.0: the codec requires it); embedding_dimension is Dimensions (128,
// 256 or 512; default 512); auto_truncate is Truncate auto (true: the text is cut to fit, the side not
// stated) or none (false, the default: an over-long text is an error). The task request has no
// auto_truncate. Vectors are float, in JSON numbers.
//
// The answer: each element of data is one float vector record for input 0, in the body's order (the
// reference: "Read this field rather than the position of the element in the data array, which provides
// no ordering guarantee" of chunk_index). embedding_option names Modality where it names one (audio,
// text; fused is fusion); visual and transcription (the modality of the file or the speech in it) stay in
// the record's Extra. start_sec and end_sec are its Span; embedding_scope, start_page_number,
// end_page_number, quadrant, chunk_index and embedding_uncertainty stay in its Extra. usage.input_tokens
// maps content types (video, audio, image, document, text) to token counts: each is InputByModality,
// reported by its key (the reference: "The number of tokens the request used. Each key names a type of
// content ..."); it states no total, so InputTokens is not claimed; truncated and truncation_reason stay in the usage's Extra.
// Answers name no model. A task's answers are its Job (processing running, ready completed, failed
// failed, its error.message the job's error); a ready task carries its vectors too (the results are in
// the poll answer, not a linked file). created_at, updated_at and metadata stay in Extra.
//
// Not documented: a response header carrying a request id; the error code of a 500 (an error of another
// origin whose kind has no documented code is written without one); the side auto_truncate cuts.
package embed

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name is the dialect of the TwelveLabs Embed API v2.
const Name = "twelvelabs.embed"

// Paths, relative to https://api.twelvelabs.io/v1.3.
const (
	PathSync  = "embed-v2"
	PathTasks = "embed-v2/tasks"
)

// Embeddings is the TwelveLabs Embed API v2 (twelvelabs.embed).
var Embeddings = apis.New[neutral.EmbeddingRequest, neutral.EmbeddingResponse, dialect.NoEvent](codec{})

type codec struct{}

var (
	_ wire.EmbeddingCodec  = codec{}
	_ wire.EmbeddingBodies = codec{}
	_ wire.Jobs            = codec{}
	_ wire.Lists           = codec{}
	_ wire.FieldPaths      = codec{}
	_ wire.BodyPatcher     = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the reference documents none.
func (codec) RequestIDHeader() string { return "" }

// Wire words.
const (
	memberInputType   = "input_type"
	memberModel       = "model_name"
	memberDimension   = "embedding_dimension"
	memberTruncate    = "auto_truncate"
	memberUncertainty = "embedding_uncertainty"
	memberText        = "input_text"
	memberSource      = "media_source"
	memberSources     = "media_sources"
	memberMediaType   = "media_type"
	memberName        = "name"
	memberURL         = "url"
	memberBase64      = "base64_string"
	memberAsset       = "asset_id"

	typeText      = "text"
	typeImage     = "image"
	typeTextImage = "text_image"
	typeAudio     = "audio"
	typeVideo     = "video"
	typeMulti     = "multi_input"
	typeDocument  = "document"

	markInputType = "input_type"

	// model30 is the model_name of Marengo 3.0, which takes the individual input types.
	model30 = "marengo3.0"

	maxSources = 10
)

// dimensions are the values embedding_dimension takes.
var dimensions = [...]int{128, 256, 512}

// Member orders of the input-type objects, as the reference lists them (media_source first).
var (
	orderTimed    = []string{"start_sec", "end_sec", "segmentation", "embedding_option", "embedding_scope", "embedding_type", "time_based_metadata"}
	orderDocument = []string{"segmentation", "embedding_option", "embedding_type", "embedding_scope"}
	orderImage    = []string{"embedding_option", "embedding_type", "embedding_scope"}
)

func memberOrder(t string) []string {
	switch t {
	case typeAudio, typeVideo:
		return orderTimed
	case typeDocument:
		return orderDocument
	case typeImage:
		return orderImage
	}
	return nil
}

// mediaTypes are the media_type words and the part types they are.
var mediaTypes = [...]struct {
	word string
	typ  neutral.PartType
}{{typeImage, neutral.PartImage}, {typeVideo, neutral.PartVideo}, {typeAudio, neutral.PartAudio}, {typeDocument, neutral.PartDocument}}

func mediaWord(t neutral.PartType) string {
	for _, m := range mediaTypes {
		if m.typ == t {
			return m.word
		}
	}
	return ""
}

func partType(word string) (neutral.PartType, bool) {
	for _, m := range mediaTypes {
		if m.word == word {
			return m.typ, true
		}
	}
	return "", false
}

// FieldPaths: embedding_dimension (default 512) and auto_truncate (default false), as the reference states.
func (codec) FieldPaths() []wire.FieldPath { return fieldPaths }

var fieldPaths = []wire.FieldPath{
	{Path: "dimensions", Field: memberDimension, Format: true, Value: func(v any, _ *catalog.Model) (any, bool) {
		f, ok := v.(float64)
		if !ok || f != float64(int(f)) {
			return nil, false
		}
		return int(f), true
	}},
	{Path: "truncate", Field: memberTruncate, Value: func(v any, _ *catalog.Model) (any, bool) {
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

// ---------------------------------------------------------------- the input's shape

// shape is what an input holds: its text parts, its media parts by type, and whether a part has no form.
type shape struct {
	texts, media int
	first        neutral.PartType // the first media part's type
	same         bool             // every media part has the first's type
	other        bool             // a part that is neither text nor image, video, audio, document
}

func shapeOf(in *neutral.EmbeddingInput) shape {
	s := shape{same: true}
	for i := range in.Parts {
		p := &in.Parts[i]
		switch {
		case p.Type == neutral.PartText:
			s.texts++
		case mediaWord(p.Type) != "":
			if s.media == 0 {
				s.first = p.Type
			} else if p.Type != s.first {
				s.same = false
			}
			s.media++
		default:
			s.other = true
		}
	}
	return s
}

// fits reports whether an input of shape s is content of input type t (sync: the synchronous types,
// else the task's).
func (s shape) fits(t string, deferred bool) bool {
	if s.other {
		return false
	}
	if deferred {
		switch t {
		case typeAudio, typeVideo, typeDocument, typeImage:
			return s.texts == 0 && s.media == 1 && mediaWord(s.first) == t
		}
		return false
	}
	switch t {
	case typeText:
		return s.texts == 1 && s.media == 0
	case typeImage, typeAudio, typeVideo:
		return s.texts == 0 && s.media == 1 && mediaWord(s.first) == t
	case typeTextImage:
		return s.texts == 1 && s.media == 1 && s.first == neutral.PartImage
	case typeMulti:
		return s.texts <= 1 && s.texts+s.media > 0 && s.media <= maxSources
	}
	return false
}

// choose is the input type the codec writes an input of shape s as (see the package doc); "" for none.
func choose(s shape, model string, deferred bool, mark string) string {
	if mark != "" && s.fits(mark, deferred) {
		return mark
	}
	if deferred {
		if w := mediaWord(s.first); s.fits(w, true) {
			return w
		}
		return ""
	}
	if model == model30 {
		for _, t := range [...]string{typeText, typeImage, typeTextImage, typeAudio, typeVideo} {
			if s.fits(t, false) {
				return t
			}
		}
	}
	if s.fits(typeMulti, false) {
		return typeMulti
	}
	return ""
}

func inputMark(r *neutral.EmbeddingRequest) string {
	return mediawire.Mark(r.Extra, Name, markInputType)
}

// ---------------------------------------------------------------- requests

// CheckRequest reports what keeps a request from being one Embed API v2 body: one input of a shape an
// input type holds, media from one source each, the settings the body has no place for, embedding_dimension
// values, and float vectors in JSON. With d.Checking(), also what the catalog says (wire.CheckEmbedding).
func (codec) CheckRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.EmbeddingForeign(d, r, Name)
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model", Message: "model_name is required"})
	}
	switch len(r.Inputs) {
	case 0:
		d.Add(wire.Issue{Code: "inputs_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs", Message: Name + " embeds one input"})
	case 1:
		checkInput(r, d)
	default:
		d.Add(wire.InputsUnrepresentable("%s embeds one input per request, not %d", Name, len(r.Inputs)))
	}
	for _, f := range [...]struct {
		set  bool
		path string
	}{{r.Purpose != "", "purpose"}, {r.Instructions != "", "instructions"}, {r.Normalize != nil, "normalize"},
		{r.Output != nil, "output"}, {r.User != "", "user"}, {r.Deferred && r.Truncate != "", "truncate"}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the body of %s has no field for %s", Name, f.path))
		}
	}
	if !r.Deferred && r.Truncate != "" && r.Truncate != "auto" && r.Truncate != "none" {
		d.Add(wire.Unrep("value_unrepresentable", "truncate", wire.ImpactRemovesSetting,
			"auto_truncate truncates as the API chooses (auto) or not at all (none); it has no %s", r.Truncate))
	}
	if r.Dimensions != nil && !validDimension(*r.Dimensions) {
		is := wire.Unrep("value_unrepresentable", "dimensions", wire.ImpactChangesOutputFormat, "embedding_dimension takes 128, 256 or 512, not %d", *r.Dimensions)
		is.Actions = []wire.Action{wire.Remove(wire.ImpactChangesOutputFormat, "dimensions")}
		d.Add(is)
	}
	for i, t := range r.Types {
		if t != neutral.VectorFloat {
			p := "types[" + strconv.Itoa(i) + "]"
			d.Add(wire.Issue{Code: "value_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: p,
				Message: Name + " gives float vectors only", Actions: []wire.Action{wire.Remove(wire.ImpactChangesOutputFormat, p)}})
		}
	}
	wire.PackingJSONOnly(d, r, Name)
	if d.Checking() {
		wire.CheckEmbedding(Name, r, opt, d)
	}
}

func validDimension(n int) bool {
	for _, v := range dimensions {
		if v == n {
			return true
		}
	}
	return false
}

// checkInput checks the one input.
func checkInput(r *neutral.EmbeddingRequest, d *wire.Diagnosis) {
	in := &r.Inputs[0]
	if len(in.Tokens) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "inputs[0].tokens", wire.ImpactRemovesInput, "%s takes no token ids", Name))
	}
	if in.Title != "" {
		d.Add(wire.Unrep("field_unrepresentable", "inputs[0].title", wire.ImpactRemovesSetting, "an input of %s has no title", Name))
	}
	if len(in.Parts) == 0 {
		if len(in.Tokens) == 0 {
			d.Add(wire.Issue{Code: "input_empty", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "inputs[0]", Message: "an input needs a part"})
		}
		return
	}
	s := shapeOf(in)
	texts := 0
	for j := range in.Parts {
		p := &in.Parts[j]
		at := func() string { return "inputs[0].parts[" + strconv.Itoa(j) + "]" }
		switch {
		case p.Type == neutral.PartText:
			texts++
			switch {
			case r.Deferred:
				d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "the task of %s embeds files: audio, video, documents and images, not text", Name))
			case texts > 1:
				d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "an input of %s has one text", Name))
			}
		case mediaWord(p.Type) == "":
			d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "%s embeds text, images, video, audio and documents, not %s", Name, p.Type))
		default:
			checkSource(d, at, p)
		}
	}
	if s.other || texts > 1 || r.Deferred && s.texts > 0 {
		return
	}
	switch {
	case r.Deferred && len(in.Parts) > 1:
		d.Add(wire.InputPartsUnrepresentable(r, 0, "the task of %s embeds one file per request, not %d fused parts", Name, len(in.Parts)))
	case !r.Deferred && s.media > maxSources:
		d.Add(wire.Issue{Code: "count_over_limit", Kind: wire.OverLimit, Scope: wire.ScopeDialect, Path: "inputs[0].parts",
			Message: fmt.Sprintf("multi_input takes up to %d media sources, not %d", maxSources, s.media)})
	}
	if !r.Deferred && texts == 1 && in.Parts[0].Type != neutral.PartText {
		d.Note("text_first", "inputs[0].parts", "input_text is written apart from the media sources: the text's place among the parts is not written")
	}
}

// checkSource checks a media part: exactly one source, and no media fields the body has no place for.
func checkSource(d *wire.Diagnosis, at func() string, p *neutral.Part) {
	m := p.Media
	if m == nil {
		if p.Extra.Of(Name)[memberSource] == nil {
			d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "a part without media"})
		}
		return
	}
	n := 0
	if m.Data != nil {
		n++
	}
	if m.URL != "" {
		n++
	}
	if m.FileID != "" {
		n++
	}
	if n != 1 {
		d.Add(wire.Unrep("media_source_unrepresentable", at(), wire.ImpactRemovesInput, "a media source is exactly one of url, base64_string and asset_id"))
	}
	wire.UnsentMedia(d, at, "a media source", m, "data", "url", "file_id", "mime_type")
	if m.Data != nil && m.MIMEType != "" {
		// base64_string carries the bytes only: the platform reads their format from them
		d.Note("media_type_from_bytes", at()+".media.mime_type", "base64_string carries the file's bytes only: the API reads its format from them")
	}
}

// EncodeRequest renders the request as it is: POST embed-v2, or POST embed-v2/tasks for a deferred one.
func (codec) EncodeRequest(r *neutral.EmbeddingRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if len(r.Inputs) != 1 {
		return nil, fmt.Errorf("%s: the body embeds one input, not %d", Name, len(r.Inputs))
	}
	in := &r.Inputs[0]
	t := choose(shapeOf(in), r.Model, r.Deferred, inputMark(r))
	if t == "" {
		return nil, fmt.Errorf("%s: no input type holds the input's parts", Name)
	}
	x := r.Extra.Of(Name)
	var w writer
	w.open('{')
	w.member(memberInputType, t)
	w.member(memberModel, r.Model)
	if v, ok := x[memberUncertainty]; ok {
		w.member(memberUncertainty, v)
	}
	if r.Dimensions != nil {
		w.member(memberDimension, *r.Dimensions)
	}
	switch r.Truncate {
	case "":
	case "auto", "none":
		if r.Deferred {
			return nil, fmt.Errorf("%s: the task request has no auto_truncate", Name)
		}
		w.member(memberTruncate, r.Truncate == "auto")
	default:
		return nil, fmt.Errorf("%s: auto_truncate has no %s", Name, r.Truncate)
	}
	w.key(t)
	if err := writeInput(&w, t, in); err != nil {
		return nil, err
	}
	w.ordered(x, nil, memberUncertainty, t)
	w.close('}')
	path := PathSync
	if r.Deferred {
		path = PathTasks
	}
	return &wire.Outbound{Method: http.MethodPost, Path: path, Headers: wire.JSONHeader(), Body: w.body()}, nil
}

// writeInput writes the input-type object of t.
func writeInput(w *writer, t string, in *neutral.EmbeddingInput) error {
	ix := in.Extra.Of(Name)
	w.open('{')
	switch t {
	case typeMulti:
		for i := range in.Parts {
			if p := &in.Parts[i]; p.Type == neutral.PartText {
				w.member(memberText, p.Text)
			}
		}
		n := 0
		for i := range in.Parts {
			p := &in.Parts[i]
			if p.Type == neutral.PartText {
				continue
			}
			if n == 0 {
				w.key(memberSources)
				w.open('[')
			}
			n++
			w.elem()
			if err := writeSourceItem(w, p); err != nil {
				return err
			}
		}
		if n > 0 {
			w.close(']')
		}
		w.ordered(ix, nil, memberText, memberSources)
	default:
		var text *neutral.Part
		var media *neutral.Part
		for i := range in.Parts {
			if p := &in.Parts[i]; p.Type == neutral.PartText {
				text = p
			} else {
				media = p
			}
		}
		if media != nil {
			w.key(memberSource)
			if err := writeSourceObject(w, media); err != nil {
				return err
			}
		}
		if text != nil {
			w.member(memberText, text.Text)
		}
		w.ordered(ix, memberOrder(t), memberSource, memberText)
	}
	w.close('}')
	return nil
}

// writeSource writes the source member of a media part: asset_id, url or base64_string.
func writeSource(w *writer, m *neutral.Media) error {
	switch {
	case m == nil:
		return nil
	case m.FileID != "":
		w.member(memberAsset, m.FileID)
	case m.URL != "":
		w.member(memberURL, m.URL)
	case m.Data != nil:
		w.key(memberBase64)
		w.base64String(m.Data)
	default:
		return fmt.Errorf("%s: a media part with no url, data or file id", Name)
	}
	return nil
}

// writeSourceObject writes media_source: the source, then its members kept.
func writeSourceObject(w *writer, p *neutral.Part) error {
	kept := object(p.Extra.Of(Name)[memberSource])
	if p.Media == nil && kept == nil {
		return fmt.Errorf("%s: a %s part without media", Name, p.Type)
	}
	w.open('{')
	if err := writeSource(w, p.Media); err != nil {
		return err
	}
	w.ordered(kept, nil)
	w.close('}')
	return nil
}

// writeSourceItem writes a media_sources item: media_type, name, the source, then the part's other members.
func writeSourceItem(w *writer, p *neutral.Part) error {
	word := mediaWord(p.Type)
	if word == "" {
		return fmt.Errorf("%s: a media source of type %s", Name, p.Type)
	}
	if p.Media == nil {
		return fmt.Errorf("%s: a %s part without media", Name, p.Type)
	}
	x := p.Extra.Of(Name)
	w.open('{')
	w.member(memberMediaType, word)
	if v, ok := x[memberName]; ok {
		w.member(memberName, v)
	}
	if err := writeSource(w, p.Media); err != nil {
		return err
	}
	w.ordered(x, nil, memberName)
	w.close('}')
	return nil
}

// object reads a kept JSON object (nil for none).
func object(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// DecodeRequest reads a synchronous request (POST embed-v2) or a task request (POST embed-v2/tasks);
// with no path, a document is the task's and anything else synchronous.
func (codec) DecodeRequest(w *wire.Inbound) (*neutral.EmbeddingRequest, error) {
	p, _, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	if p != "" && p != PathSync && p != PathTasks {
		return nil, fmt.Errorf("%s: not its path: %s", Name, w.Path)
	}
	o, err := strictObject("request", w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.EmbeddingRequest{}
	var t string
	if ok, err := take(o, memberInputType, &t); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("%s request: no input_type", Name)
	}
	switch p {
	case PathTasks:
		r.Deferred = true
	case "":
		r.Deferred = t == typeDocument
	}
	if _, err := take(o, memberModel, &r.Model); err != nil {
		return nil, err
	}
	var dims int
	if ok, err := take(o, memberDimension, &dims); err != nil {
		return nil, err
	} else if ok {
		r.Dimensions = &dims
	}
	var trunc bool
	if ok, err := take(o, memberTruncate, &trunc); err != nil {
		return nil, err
	} else if ok {
		r.Truncate = "none"
		if trunc {
			r.Truncate = "auto"
		}
	}
	raw, ok := o.TakeRaw(t)
	if !ok {
		return nil, fmt.Errorf("%s request: input_type %s without its %s object", Name, t, t)
	}
	in, err := decodeInput(t, r.Deferred, raw)
	if err != nil {
		return nil, err
	}
	r.Inputs = []neutral.EmbeddingInput{in}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	if choose(shapeOf(&in), r.Model, r.Deferred, "") != t {
		mediawire.SetMark(&r.Extra, Name, markInputType, t)
	}
	return r, nil
}

// decodeInput reads the input-type object of t.
func decodeInput(t string, deferred bool, raw []byte) (neutral.EmbeddingInput, error) {
	var in neutral.EmbeddingInput
	switch t {
	case typeText, typeTextImage, typeMulti, typeImage, typeAudio, typeVideo, typeDocument:
	default:
		return in, fmt.Errorf("%s request: input_type %q", Name, t)
	}
	if deferred && (t == typeText || t == typeTextImage || t == typeMulti) {
		return in, fmt.Errorf("%s request: the task takes no input_type %s", Name, t)
	}
	if !deferred && t == typeDocument {
		return in, fmt.Errorf("%s request: input_type document is the task's", Name)
	}
	o, err := strictObject(t, raw)
	if err != nil {
		return in, err
	}
	var text string
	hasText := false
	if t == typeText || t == typeTextImage || t == typeMulti {
		if hasText, err = take(o, memberText, &text); err != nil {
			return in, err
		}
		if !hasText && t != typeMulti {
			return in, fmt.Errorf("%s request: %s without input_text", Name, t)
		}
	}
	if hasText {
		in.Parts = append(in.Parts, neutral.Part{Type: neutral.PartText, Text: text})
	}
	switch t {
	case typeText:
	case typeMulti:
		if raw, ok := o.TakeRaw(memberSources); ok {
			var items []json.RawMessage
			if err := json.Unmarshal(raw, &items); err != nil {
				return in, fmt.Errorf("%s request: media_sources: %w", Name, err)
			}
			for _, it := range items {
				p, err := decodeSourceItem(it)
				if err != nil {
					return in, err
				}
				in.Parts = append(in.Parts, p)
			}
		}
	default:
		raw, ok := o.TakeRaw(memberSource)
		if !ok {
			return in, fmt.Errorf("%s request: %s without media_source", Name, t)
		}
		typ := neutral.PartImage
		if t != typeTextImage {
			typ, _ = partType(t)
		}
		p := neutral.Part{Type: typ}
		so, err := strictObject(memberSource, raw)
		if err != nil {
			return in, err
		}
		if p.Media, err = decodeSource(so); err != nil {
			return in, err
		}
		if rest := so.Rest(); rest != nil {
			p.Extra.Set(Name, memberSource, mediawire.JSON(rest))
		}
		in.Parts = append(in.Parts, p)
	}
	mediawire.Keep(&in.Extra, Name, o.Rest())
	return in, nil
}

// decodeSource takes the source of a media source: exactly one of url, base64_string and asset_id not
// null (the others, null, stay in o).
func decodeSource(o wirejson.Object) (*neutral.Media, error) {
	m := &neutral.Media{}
	n := 0
	for _, k := range [...]string{memberURL, memberBase64, memberAsset} {
		raw, ok := o[k]
		if !ok || jsonscan.IsNull(raw) {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("%s request: %s: %w", Name, k, err)
		}
		delete(o, k)
		n++
		switch k {
		case memberURL:
			m.URL = s
		case memberAsset:
			m.FileID = s
		case memberBase64:
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return nil, fmt.Errorf("%s request: base64_string: %w", Name, err)
			}
			m.Data = b
		}
	}
	if n != 1 {
		return nil, fmt.Errorf("%s request: a media source names %d of url, base64_string and asset_id, not one", Name, n)
	}
	return m, nil
}

// decodeSourceItem reads a media_sources item: media_type, the source; name and the rest in the part's Extra.
func decodeSourceItem(raw []byte) (neutral.Part, error) {
	var p neutral.Part
	o, err := strictObject(memberSources, raw)
	if err != nil {
		return p, err
	}
	var word string
	if _, err := take(o, memberMediaType, &word); err != nil {
		return p, err
	}
	typ, ok := partType(word)
	if !ok {
		return p, fmt.Errorf("%s request: media_type %q", Name, word)
	}
	p.Type = typ
	if p.Media, err = decodeSource(o); err != nil {
		return p, err
	}
	mediawire.Keep(&p.Extra, Name, o.Rest())
	return p, nil
}

// Peek reads model_name (named twice: an error); the API does not stream.
func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var pk wire.Peek
	seen := false
	it := jsonscan.Open(w.Body)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		if m.Is(memberModel) {
			if seen {
				return pk, fmt.Errorf("%s request: model_name named twice", Name)
			}
			seen = true
			if s, ok := jsonscan.String(w.Body[m.Start:m.End]); ok {
				pk.Model = s
			}
		}
	}
	if err := it.Err(); err != nil {
		return pk, fmt.Errorf("%s request: %w", Name, err)
	}
	return pk, nil
}

// ---------------------------------------------------------------- strict JSON

// strictObject reads a JSON object strictly: a member named twice is an error, and so is a value that is
// not an object. Values are the slices of b they span.
func strictObject(what string, b []byte) (wirejson.Object, error) {
	i := jsonscan.SkipSpace(b, 0)
	if i >= len(b) || b[i] != '{' {
		return nil, fmt.Errorf("%s %s: not a JSON object", Name, what)
	}
	it := jsonscan.Open(b)
	o := wirejson.Object{}
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		n := m.Name()
		if _, dup := o[n]; dup {
			return nil, fmt.Errorf("%s %s: member %q named twice", Name, what, n)
		}
		o[n] = json.RawMessage(b[m.Start:m.End:m.End])
	}
	if err := it.Err(); err != nil {
		return nil, fmt.Errorf("%s %s: %w", Name, what, err)
	}
	return o, nil
}

// take decodes the member name of o into v, removing it.
func take(o wirejson.Object, name string, v any) (bool, error) {
	ok, err := o.Take(name, v)
	if err != nil {
		return ok, fmt.Errorf("%s: %s: %w", Name, name, err)
	}
	return ok, nil
}
