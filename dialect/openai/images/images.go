// Package images is the codec of the OpenAI Images API: openai.images_generations (POST
// images/generations, JSON) and openai.images_edits (POST images/edits, JSON or multipart/form-data),
// relative to the base URL https://api.openai.com/v1, with their server-sent event streams of partial
// images. Sources (checked 2026-11-18):
// https://developers.openai.com/api/reference/resources/images/methods/generate ,
// https://developers.openai.com/api/reference/resources/images/methods/edit ,
// https://developers.openai.com/api/docs/guides/image-generation (streaming).
package images

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	GenerationsName = "openai.images_generations"
	EditsName       = "openai.images_edits"
	GenerationsPath = "images/generations"
	EditsPath       = "images/edits"
)

// Generations is the OpenAI image generations API (openai.images_generations).
var Generations = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// Edits is the OpenAI image edits API (openai.images_edits).
var Edits = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{Edit: true})

// codec is one of the two Images API endpoints: generations, or edits when Edit.
type codec struct{ Edit bool }

var (
	_ wire.ImageCodec   = codec{}
	_ wire.ImageStreams = codec{}
)

func (codec) RequestIDHeader() string { return "x-request-id" }

func (c codec) Name() string {
	if c.Edit {
		return EditsName
	}
	return GenerationsName
}

func (c codec) path() string {
	if c.Edit {
		return EditsPath
	}
	return GenerationsPath
}

// ---------------------------------------------------------------- requests

// CheckRequest reports what keeps a request from being sent as it is on the Images API: inputs a
// generation takes none of, inputs an edit has no field for, names and fields an image entry has no place
// for, settings the API has no field for, more than one mask or markup; and, checking, what the catalog
// says of the model.
func (c codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	name := c.Name()
	wire.ForeignMedia(d, r.Extra, r.Inputs, name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	form := c.Edit && multipart(r)
	masks, markups := 0, 0
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if x := mediawire.Wire(in.Extra, name); len(x) > 0 {
			for _, k := range wire.SortedKeys(x) {
				d.Add(wire.Unrep("input_field_unrepresentable", wire.InputPath(i)+".extra["+name+"]["+k+"]", wire.ImpactRemovesSetting,
					"an image entry carries the image only; it has no %s", k))
			}
		}
		switch {
		case !c.Edit:
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "image generation takes no input images"))
			continue
		case in.Role == neutral.RoleSource || in.Role == neutral.RoleReference:
			if in.Role != neutral.RoleSource {
				wire.RoleAs(d, wire.InputPath(i), *in, neutral.RoleSource, "image")
			}
		case in.Role == neutral.RoleMask:
			if masks++; masks > 1 {
				d.Add(oneOf(i, "mask"))
			}
		case in.Role == neutral.RoleMarkup:
			if markups++; markups > 1 {
				d.Add(oneOf(i, "markup"))
			}
		default:
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "an image edit takes no %s input", in.Role))
			continue
		}
		at := func() string { return wire.InputPath(i) }
		if form {
			wire.UnsentMedia(d, at, "an Images API input image", &in.Media, "data", "url", "file_id", "mime_type", "filename")
		} else {
			wire.UnsentMedia(d, at, "an Images API input image", &in.Media, "data", "url", "file_id", "mime_type")
		}
	}
	if r.AspectRatio != "" {
		d.Add(wire.Unrep("field_unrepresentable", "aspect_ratio", wire.ImpactRemovesSetting, "the Images API takes a size instead"))
	}
	if r.Resolution != "" {
		d.Add(wire.Unrep("field_unrepresentable", "resolution", wire.ImpactRemovesSetting, "the Images API takes a size instead"))
	}
	if r.Seed != nil {
		d.Add(wire.Unrep("field_unrepresentable", "seed", wire.ImpactRemovesSetting, "the Images API takes no seed"))
	}
	if r.Deferred {
		d.Add(wire.Unrep("field_unrepresentable", "deferred", wire.ImpactRemovesSetting, "the Images API does not defer"))
	}
	if d.Checking() {
		wire.CheckImage(name, r, opt, d)
	}
}

// oneOf is the issue of a second mask or markup: an edit takes one of each.
func oneOf(i int, role string) wire.Issue {
	path := wire.InputPath(i)
	return wire.Issue{Code: "input_repeated", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: path,
		Message: "an edit takes one " + role, Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, path)}}
}

// EncodeRequest writes JSON, or for an edit whose input images all carry bytes, a multipart form with
// the images as files (unless the request was decoded from JSON, which it then stays).
func (c codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	name := c.Name()
	var sources, masks, markups []neutral.MediaInput
	if c.Edit {
		for _, in := range r.Inputs {
			switch in.Role {
			case neutral.RoleSource, neutral.RoleReference:
				sources = append(sources, in)
			case neutral.RoleMask:
				masks = append(masks, in)
			case neutral.RoleMarkup:
				markups = append(markups, in)
			}
		}
	}
	if len(masks) > 1 || len(markups) > 1 {
		return nil, fmt.Errorf("%s: an edit takes one mask and one markup", name)
	}
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("prompt", r.Prompt)
	setStr(&b, "background", r.Background)
	setStr(&b, "moderation", r.Moderation)
	if r.N != nil {
		b.Set("n", *r.N)
	}
	if r.Compression != nil {
		b.Set("output_compression", *r.Compression)
	}
	setStr(&b, "output_format", r.Format)
	if r.PartialImages != nil {
		b.Set("partial_images", *r.PartialImages)
	}
	setStr(&b, "quality", r.Quality)
	switch r.Deliver {
	case neutral.DeliverURL:
		b.Set("response_format", "url")
	case neutral.DeliverData:
		b.Set("response_format", "b64_json")
	}
	setStr(&b, "safety_identifier", r.User)
	setStr(&b, "size", r.Size)
	if r.Stream {
		b.Set("stream", true)
	}
	extra := mediawire.Wire(r.Extra, name)
	if c.Edit && multipart(r) {
		return c.encodeForm(r, &b, extra, sources, masks, markups)
	}
	if c.Edit {
		var imgs []json.RawMessage
		for _, s := range sources {
			imgs = append(imgs, ref(s.Media))
		}
		b.Set("images", imgs)
		if len(masks) == 1 {
			b.Set("mask", ref(masks[0].Media))
		}
		if len(markups) == 1 {
			b.Set("markup", ref(markups[0].Media))
		}
	}
	b.Merge(extra)
	return &wire.Outbound{Method: "POST", Path: c.path(), Headers: wire.JSONHeader(), Body: ibody.Bytes(b.Bytes())}, nil
}

func setStr(b *wirejson.Builder, name, v string) {
	if v != "" {
		b.Set(name, v)
	}
}

// ref renders an input image as {"file_id"} or {"image_url"}.
func ref(m neutral.Media) json.RawMessage {
	if m.FileID != "" {
		return mediawire.JSON(map[string]string{"file_id": m.FileID})
	}
	return mediawire.JSON(map[string]string{"image_url": dataurl.Of(m)})
}

// multipart reports whether an edit goes as a form: as it was decoded, else when it has input images and
// every image an edit sends carries bytes.
func multipart(r *neutral.ImageRequest) bool {
	form := ""
	if len(r.Extra) > 0 {
		form = mediawire.Mark(r.Extra, EditsName, "form")
	}
	switch form {
	case "json":
		return false
	case "multipart":
	default:
		if !hasSource(r.Inputs) {
			return false
		}
	}
	for _, in := range r.Inputs {
		switch in.Role {
		case neutral.RoleSource, neutral.RoleReference, neutral.RoleMask, neutral.RoleMarkup:
			if in.Media.Data == nil {
				return false
			}
		}
	}
	return true
}

func hasSource(in []neutral.MediaInput) bool {
	for _, x := range in {
		if x.Role == neutral.RoleSource || x.Role == neutral.RoleReference {
			return true
		}
	}
	return false
}

func (c codec) encodeForm(r *neutral.ImageRequest, b *wirejson.Builder, extra map[string]json.RawMessage,
	sources, masks, markups []neutral.MediaInput) (*wire.Outbound, error) {
	b.Merge(extra)
	o, err := wirejson.Parse(b.Bytes())
	if err != nil {
		return nil, err
	}
	var f form.Form
	field := mediawire.Mark(r.Extra, EditsName, "image_field")
	if field == "" {
		field = "image"
		if len(sources) > 1 {
			field = "image[]"
		}
	}
	// the fields in the order the builder set them, files after model and prompt as the docs show
	order := mediawire.Keys(b.Bytes())
	for _, k := range order {
		if k == "model" || k == "prompt" {
			f.Add(k, mediawire.FormValue(o[k]))
		}
	}
	for i, s := range sources {
		f.AddFile(field, mediawire.FileName(s.Media, "image"+strconv.Itoa(i)), s.Media.MIMEType, s.Media.Data)
	}
	if len(masks) == 1 {
		f.AddFile("mask", mediawire.FileName(masks[0].Media, "mask"), masks[0].Media.MIMEType, masks[0].Media.Data)
	}
	if len(markups) == 1 {
		f.AddFile("markup", mediawire.FileName(markups[0].Media, "markup"), markups[0].Media.MIMEType, markups[0].Media.Data)
	}
	for _, k := range order {
		if k != "model" && k != "prompt" {
			f.Add(k, mediawire.FormValue(o[k]))
		}
	}
	body, ct, err := f.Encode()
	if err != nil {
		return nil, err
	}
	return &wire.Outbound{Method: "POST", Path: c.path(), Headers: http.Header{"Content-Type": {ct}}, Body: body}, nil
}

func (c codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	if form.IsMultipart(w.Headers.Get("Content-Type")) {
		return c.decodeForm(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", c.Name(), err)
	}
	r := &neutral.ImageRequest{}
	if err := c.decodeFields(o, r); err != nil {
		return nil, err
	}
	if c.Edit {
		var imgs []json.RawMessage
		if _, err := o.Take("images", &imgs); err != nil {
			return nil, err
		}
		for _, raw := range imgs {
			m, err := unref(raw)
			if err != nil {
				return nil, err
			}
			r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.RoleSource, Kind: "image", Media: m})
		}
		for _, role := range []neutral.MediaRole{neutral.RoleMask, neutral.RoleMarkup} {
			if raw, ok := o.TakeRaw(string(role)); ok && string(raw) != "null" {
				m, err := unref(raw)
				if err != nil {
					return nil, err
				}
				r.Inputs = append(r.Inputs, neutral.MediaInput{Role: role, Kind: "image", Media: m})
			}
		}
		mediawire.SetMark(&r.Extra, EditsName, "form", "json")
	}
	mediawire.Keep(&r.Extra, c.Name(), o.Rest())
	return r, nil
}

func unref(raw json.RawMessage) (neutral.Media, error) {
	var x struct {
		FileID   string `json:"file_id"`
		ImageURL string `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &x); err != nil {
		return neutral.Media{}, err
	}
	if x.FileID != "" {
		return neutral.Media{FileID: x.FileID}, nil
	}
	return dataurl.Parse(x.ImageURL), nil
}

// decodeFields takes the fields both endpoints and both encodings share.
func (c codec) decodeFields(o wirejson.Object, r *neutral.ImageRequest) error {
	r.Model, r.Prompt = o.String("model"), o.String("prompt")
	r.Background, r.Moderation = o.String("background"), o.String("moderation")
	r.Format, r.Quality, r.Size = o.String("output_format"), o.String("quality"), o.String("size")
	r.User = o.String("safety_identifier")
	for name, p := range map[string]**int{"n": &r.N, "output_compression": &r.Compression, "partial_images": &r.PartialImages} {
		var n int
		if ok, err := o.Take(name, &n); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		} else if ok {
			*p = &n
		}
	}
	switch o.String("response_format") {
	case "url":
		r.Deliver = neutral.DeliverURL
	case "b64_json":
		r.Deliver = neutral.DeliverData
	}
	if _, err := o.Take("stream", &r.Stream); err != nil {
		return err
	}
	return nil
}

// formOptions are the rules an edit's form is read with: several source images come as image[] (or
// image) given once each.
var formOptions = form.Options{Repeatable: []string{"image", "image[]"}}

func (c codec) decodeForm(w *wire.Inbound) (*neutral.ImageRequest, error) {
	parts, err := form.Scan(nil, w.Headers.Get("Content-Type"), w.Body, formOptions)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", c.Name(), err)
	}
	o := wirejson.Object{}
	r := &neutral.ImageRequest{}
	for i := range parts {
		x := &parts[i]
		name := string(x.Name)
		switch {
		case x.File() && (name == "image" || name == "image[]"):
			r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.RoleSource, Kind: "image",
				Media: neutral.Media{MIMEType: string(x.ContentType), Data: x.Value, Filename: x.BaseName()}})
			mediawire.SetMark(&r.Extra, EditsName, "image_field", name)
			continue
		case x.File() && (name == "mask" || name == "markup"):
			r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.MediaRole(name), Kind: "image",
				Media: neutral.Media{MIMEType: string(x.ContentType), Data: x.Value, Filename: x.BaseName()}})
			continue
		case x.File():
			return nil, fmt.Errorf("%s request: unexpected file field %q", c.Name(), name)
		}
		v, err := x.Text()
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", c.Name(), err)
		}
		if name == "model" || name == "prompt" || name == "size" || name == "quality" {
			o[name] = mediawire.JSON(v)
		} else {
			o[name] = mediawire.FormJSON(v)
		}
	}
	if err := c.decodeFields(o, r); err != nil {
		return nil, err
	}
	mediawire.SetMark(&r.Extra, EditsName, "form", "multipart")
	mediawire.Keep(&r.Extra, c.Name(), o.Rest())
	return r, nil
}

func (c codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	r, err := c.DecodeRequest(w)
	if err != nil {
		return wire.Peek{}, err
	}
	return wire.Peek{Model: r.Model, Stream: r.Stream}, nil
}

// ---------------------------------------------------------------- responses

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder): its token
// counts. The images an answer holds are a count of the answer, not of its usage object (withImages).
func (c codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := readUsage(raw, c.Name())
	return u, "", err
}

// withImages adds to a usage read from an answer the images the answer holds (Units images_out).
func withImages(u *neutral.Usage, images int) {
	if u != nil && images > 0 {
		u.Units = map[string]neutral.Decimal{"images_out": neutral.IntDecimal(images)}
	}
}

// readUsage reads a usage object: its token counts, by modality where it details them (image_tokens,
// text_tokens), integers (https://platform.openai.com/docs/api-reference/images/object, usage). A count
// that is no count (a string, a fraction, 5.0 too, a negative number) is left out, named in
// Unread and kept as it came; members it does not read, in the details objects too, stay as they came.
func readUsage(raw json.RawMessage, name string) (*neutral.Usage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{}
	// a required member the usage leaves out is marked, so that it is not reported when the usage is
	// written again (requiredUsage)
	for i, m := range requiredUsage {
		a, b, nested := strings.Cut(m, ".")
		v, ok := o[a]
		if ok && nested && len(v) > 0 && v[0] == '{' {
			_, ok = jsonscan.Find(v, b)
		}
		if !ok && (!nested || o[a] != nil) {
			u.Marks.Set(name, usageNo(i))
		}
	}
	// Reported: input_tokens and output_tokens where present (not null)
	for _, c := range [...]struct {
		name string
		n    *int
		f    neutral.UsageFields
	}{{"input_tokens", &u.InputTokens, neutral.UsageInputTokens}, {"output_tokens", &u.OutputTokens, neutral.UsageOutputTokens}} {
		if v, ok := o[c.name]; ok && wire.ReadCount(u, c.name, v, c.n, neutral.CountOf(c.f)) {
			delete(o, c.name) // null, or no count, stays as it came
		}
	}
	for _, d := range [...]struct {
		field string
		dst   *map[string]int
		m     neutral.UsageMap
	}{{"input_tokens_details", &u.InputByModality, neutral.UsageInputByModality}, {"output_tokens_details", &u.OutputByModality, neutral.UsageOutputByModality}} {
		v, ok := o[d.field]
		if !ok || jsonscan.IsNull(v) {
			delete(o, d.field)
			continue
		}
		if rest := modalities(u, name, d.field, v, d.dst, d.m); rest == nil {
			delete(o, d.field)
		} else {
			o[d.field] = rest
		}
	}
	// the total is written again from the counts where both are read and agree with it, nothing unread
	if t, ok := o["total_tokens"]; ok {
		const both = neutral.UsageInputTokens | neutral.UsageOutputTokens
		if n, ok := jsonscan.Int(t); ok && n == u.InputTokens+u.OutputTokens && u.Reported&both == both && len(u.Unread) == 0 {
			delete(o, "total_tokens")
		}
	}
	mediawire.Keep(&u.Extra, name, o.Rest())
	return u, nil
}

// has reports whether the usage object raw states the member at path ("a" or "a.b"), as any value; a
// member of an object raw leaves out is not missing (the object is).
func has(raw []byte, path string) bool {
	a, b, nested := strings.Cut(path, ".")
	v, ok := jsonscan.Find(raw, a)
	if !ok && nested {
		return true
	}
	if ok && nested {
		if v = bytes.TrimSpace(v); len(v) == 0 || v[0] != '{' {
			return true // a details object that is none: its members are not missing, it is as it came
		}
		_, ok = jsonscan.Find(v, b)
	}
	return ok
}

// modalities reads the counts of a details object v (field) into dst, the count map m (made where v is an object, a
// count stated a key, 0 too); a count stated as null is marked, to be written back so. It returns the
// members left (those it does not know, counts that are none) as an object, nil where none are; a v that
// is no object is unread whole, and returned.
func modalities(u *neutral.Usage, name, field string, v []byte, dst *map[string]int, mk neutral.UsageMap) json.RawMessage {
	if v[0] != '{' {
		u.AddUnread(field, v, neutral.UsageCount{})
		return v
	}
	m := map[string]int{}
	var nulls []string
	left := false
	it := jsonscan.Open(v)
	for {
		mb, ok := it.Next()
		if !ok {
			break
		}
		k := ""
		switch {
		case mb.Is("image_tokens"):
			k = "image"
		case mb.Is("text_tokens"):
			k = "text"
		default:
			left = true
			continue
		}
		x := v[mb.Start:mb.End]
		var n int
		switch {
		case jsonscan.IsNull(x):
			nulls = append(nulls, k+"_tokens") // a count stated as null is no count of 0: kept to be written back
		case wire.ReadCountIn(u, field, k+"_tokens", x, &n, neutral.CountIn(mk, k)):
			m[k] = n
		default:
			left = true
		}
	}
	if it.Err() != nil {
		u.AddUnread(field, v, neutral.UsageCount{})
		return v
	}
	*dst = m
	if nulls != nil {
		sort.Strings(nulls)
		u.Extra.Set(name, "@"+field+"_null", mediawire.JSON(nulls))
	}
	if !left {
		return nil
	}
	o, _ := wirejson.Parse(v)
	for k := range m {
		delete(o, k+"_tokens")
	}
	for _, k := range nulls {
		delete(o, k)
	}
	return mediawire.JSON(map[string]json.RawMessage(o))
}

// usageNo is the mark (neutral.Usage.Marks) of requiredUsage[i] left out by the usage it was read from:
// written again without it.
func usageNo(i int) uint32 { return 1 << i }

// requiredUsage are the members of a usage object the API's schema requires, as paths
// (https://github.com/openai/openai-openapi, components.schemas.ImageGenUsage, the answer's usage, and
// ImagesUsage, the completed events': input_tokens, output_tokens, total_tokens and input_tokens_details,
// integers and an object; input_tokens_details requires text_tokens and image_tokens, integers
// (ImageGenInputUsageDetails); checked 2026-11-22). The answer's usage is optional, the completed
// events' required.
var requiredUsage = [...]string{"input_tokens", "output_tokens", "total_tokens", "input_tokens_details",
	"input_tokens_details.text_tokens", "input_tokens_details.image_tokens"}

// writeUsage writes the counts the usage states (neutral.Usage.States); a count that came as no count
// (Unread, not stated since) is written as it came (kept in Extra), never as 0, and one nobody stated is
// left out. The total is written only of counts both stated, nothing unread, else as it came. The
// details objects' members it does not read are merged back. A required member (requiredUsage) it does
// not write, that the usage it was read from did not leave out (its usageNo mark), is left out and reported
// (wire.UsageUnstated): the error a stream encoder returns where the caller does not allow it.
func writeUsage(u *neutral.Usage, name string, opt wire.ResponseOptions) (json.RawMessage, error) {
	var b wirejson.Builder
	extra := u.Extra.Of(name)
	in := u.States(neutral.CountOf(neutral.UsageInputTokens))
	out := u.States(neutral.CountOf(neutral.UsageOutputTokens))
	if in {
		b.Set("input_tokens", u.InputTokens)
	}
	if d := details(u.InputByModality, extra["@input_tokens_details_null"], extra["input_tokens_details"]); d != nil {
		b.Set("input_tokens_details", d)
	}
	if out {
		b.Set("output_tokens", u.OutputTokens)
	}
	if in && out && len(u.Unread) == 0 {
		b.Set("total_tokens", u.InputTokens+u.OutputTokens)
	}
	if d := details(u.OutputByModality, extra["@output_tokens_details_null"], extra["output_tokens_details"]); d != nil {
		b.Set("output_tokens_details", d)
	}
	if t, ok := extra["total_tokens"]; ok {
		b.Set("total_tokens", t)
	}
	b.Merge(extra)
	w := b.Bytes()
	var lost error
	for i, m := range requiredUsage {
		if !has(w, m) && !u.Marks.Has(name, usageNo(i)) {
			if err := wire.UsageUnstated(opt, "usage."+m); err != nil && lost == nil {
				lost = err
			}
		}
	}
	return w, lost
}

// details is a details object of counts by modality, with the members read as null (nulls, a JSON list of
// their names) written as null again and the members kept (an object of those it does not read, as they
// came); nil where there is none of them. A details object kept that is no object is written as it came.
func details(m map[string]int, nulls, kept json.RawMessage) any {
	var names []string
	_ = json.Unmarshal(nulls, &names)
	var rest map[string]json.RawMessage
	if kept != nil && json.Unmarshal(kept, &rest) != nil {
		if m == nil && names == nil {
			return kept
		}
		rest = nil
	}
	if m == nil && names == nil && rest == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(m)+len(names)+len(rest))
	for k, v := range rest {
		out[k] = v
	}
	for k, v := range m {
		out[k+"_tokens"] = mediawire.JSON(v)
	}
	for _, k := range names {
		if _, counted := out[k]; !counted { // a count merged in later stands over the null
			out[k] = json.RawMessage("null")
		}
	}
	return out
}

// mimeOf is the MIME type of an output format.
func mimeOf(format string) string {
	switch format {
	case "":
		return ""
	case "svg":
		return "image/svg+xml"
	case "jpg":
		return "image/jpeg"
	}
	return "image/" + format
}

func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", c.Name(), err)
	}
	r := &neutral.ImageResponse{Origin: c.Name()}
	if _, err := o.Take("created", &r.Created); err != nil {
		return nil, err
	}
	r.Background, r.Format, r.Quality, r.Size = o.String("background"), o.String("output_format"), o.String("quality"), o.String("size")
	var data []map[string]json.RawMessage
	if _, err := o.Take("data", &data); err != nil {
		return nil, err
	}
	for _, d := range data {
		img, err := readImage(d, c.Name(), mimeOf(r.Format))
		if err != nil {
			return nil, err
		}
		r.Images = append(r.Images, img)
	}
	if raw, ok := o.TakeRaw("usage"); ok {
		if jsonscan.IsNull(raw) {
			r.Extra.Set(c.Name(), "usage", raw) // as it came
		}
		if r.Usage, err = readUsage(raw, c.Name()); err != nil {
			return nil, err
		}
		if r.Usage != nil {
			withImages(r.Usage, len(r.Images))
			r.Usage.Raw = raw
		}
	}
	mediawire.Keep(&r.Extra, c.Name(), o.Rest())
	return r, nil
}

func readImage(d map[string]json.RawMessage, name, mime string) (neutral.Image, error) {
	o := wirejson.Object(d)
	img := neutral.Image{RevisedPrompt: o.String("revised_prompt")}
	if b64 := o.String("b64_json"); b64 != "" {
		b, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return img, fmt.Errorf("b64_json: %w", err)
		}
		img.Media = neutral.Media{MIMEType: mime, Data: b}
	}
	img.Media.URL = o.String("url")
	mediawire.Keep(&img.Extra, name, o.Rest())
	return img, nil
}

func writeImage(img neutral.Image, name string) json.RawMessage {
	var b wirejson.Builder
	if img.Media.Data != nil {
		b.Set("b64_json", base64.StdEncoding.EncodeToString(img.Media.Data))
	}
	setStr(&b, "revised_prompt", img.RevisedPrompt)
	setStr(&b, "url", img.Media.URL)
	b.Merge(img.Extra.Of(name))
	return b.Bytes()
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.ImageResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r, opt)
	if err == nil {
		wire.Unread(c.Name(), r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(r *neutral.ImageResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	name := c.Name()
	var b wirejson.Builder
	b.Set("created", r.Created)
	setStr(&b, "background", r.Background)
	data := []json.RawMessage{}
	for _, img := range r.Images {
		data = append(data, writeImage(img, name))
	}
	b.Set("data", data)
	setStr(&b, "output_format", r.Format)
	setStr(&b, "quality", r.Quality)
	setStr(&b, "size", r.Size)
	if r.Usage != nil {
		u, _ := writeUsage(r.Usage, name, opt) // a loss refused is read from opt.Diag
		b.Set("usage", u)
	}
	b.Merge(r.Extra.Of(name))
	return wire.JSONResponse(b.Bytes()), nil
}

// ---------------------------------------------------------------- errors

func (c codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(c.Name(), w)
}

func (c codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(c.Name(), e))
}

// ---------------------------------------------------------------- streams

func (c codec) eventPrefix() string {
	if c.Edit {
		return "image_edit."
	}
	return "image_generation."
}

// NewEventDecoder reads the stream of a request with stream: true: partial_image events, then a
// completed event per image.
func (c codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.ImageEvent] {
	return &decoder{c: c, r: sse.NewReader(r, sc.Buffers())}
}

type decoder struct {
	c         codec
	r         *sse.Reader
	raw       wire.RawEvent
	completed bool
	done      bool
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *decoder) Close() { d.r.Close() }

func (d *decoder) Raw() wire.RawEvent { return d.raw }

func (d *decoder) Next() (neutral.ImageEvent, error) {
	for {
		if d.done {
			return neutral.ImageEvent{}, io.EOF
		}
		ev, err := d.r.Next()
		if err == io.EOF {
			if d.completed {
				return neutral.ImageEvent{}, io.EOF
			}
			return neutral.ImageEvent{}, wire.Truncated(d.c.Name(), d.c.eventPrefix()+"completed")
		}
		if err != nil {
			return neutral.ImageEvent{}, err
		}
		if ev.Comment {
			continue // a heartbeat: image events have no form for it
		}
		d.raw = wire.RawEvent{Name: ev.Name, Data: ev.Data}
		if string(ev.Data) == "[DONE]" {
			d.done = true
			continue
		}
		e, err := decodeEvent(ev.Data, d.c.Name(), d.c.eventPrefix())
		if err != nil {
			return e, err
		}
		if e.Type == neutral.ImageCompleted || e.Type == neutral.ImageError {
			d.completed = true
		}
		return e, nil
	}
}

func decodeEvent(data []byte, name, prefix string) (neutral.ImageEvent, error) {
	o, err := wirejson.Parse(data)
	if err != nil {
		return neutral.ImageEvent{}, fmt.Errorf("%s event: %w", name, err)
	}
	typ := o.String("type")
	var e neutral.ImageEvent
	switch strings.TrimPrefix(typ, prefix) {
	case "partial_image":
		e.Type = neutral.ImagePartial
		if _, err := o.Take("partial_image_index", &e.Index); err != nil {
			return e, err
		}
	case "completed":
		e.Type = neutral.ImageCompleted
	case "error":
		e.Type, e.Error = neutral.ImageError, apierror.Event(name, data)
		return e, nil
	default:
		return e, fmt.Errorf("%s: unknown event %q", name, typ)
	}
	if _, err := o.Take("created_at", &e.Created); err != nil {
		return e, err
	}
	e.Size, e.Quality, e.Background, e.Format = o.String("size"), o.String("quality"), o.String("background"), o.String("output_format")
	if b64 := o.String("b64_json"); b64 != "" {
		b, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return e, fmt.Errorf("b64_json: %w", err)
		}
		e.Image = &neutral.Image{Media: neutral.Media{MIMEType: mimeOf(e.Format), Data: b}}
	}
	raw, ok := o.TakeRaw("usage")
	switch {
	case !ok && e.Type == neutral.ImageCompleted:
		mediawire.SetMark(&e.Extra, name, "no_usage", "true") // left out: not reported when written again
	case ok && jsonscan.IsNull(raw):
		e.Extra.Set(name, "usage", raw) // as it came
	}
	if ok {
		images := 0
		if e.Type == neutral.ImageCompleted {
			images = 1
		}
		if e.Usage, err = readUsage(raw, name); err != nil {
			return e, err
		}
		if e.Usage != nil {
			withImages(e.Usage, images)
			e.Usage.Raw = raw
		}
	}
	mediawire.Keep(&e.Extra, name, o.Rest())
	return e, nil
}

// NewEventEncoder writes image events as the endpoint streams them.
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (c codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.ImageEvent] {
	return &encoder{c: c, w: sse.NewWriter(w), opt: opt}
}

type encoder struct {
	c   codec
	w   *sse.Writer
	opt wire.ResponseOptions
}

func (e *encoder) Write(ev neutral.ImageEvent) error {
	name, prefix := e.c.Name(), e.c.eventPrefix()
	var b wirejson.Builder
	var typ string
	switch ev.Type {
	case neutral.ImagePartial:
		typ = prefix + "partial_image"
	case neutral.ImageCompleted:
		typ = prefix + "completed"
	case neutral.ImageError:
		_, body := apierror.Encode(name, ev.Error)
		var o map[string]json.RawMessage
		_ = json.Unmarshal(body, &o)
		b.Set("type", "error")
		b.Set("error", o["error"])
		return e.w.Write("error", b.Bytes())
	default:
		return nil // the endpoint streams no text
	}
	b.Set("type", typ)
	if ev.Image != nil && ev.Image.Media.Data != nil {
		b.Set("b64_json", base64.StdEncoding.EncodeToString(ev.Image.Media.Data))
	}
	if ev.Created != 0 {
		b.Set("created_at", ev.Created)
	}
	setStr(&b, "size", ev.Size)
	setStr(&b, "quality", ev.Quality)
	setStr(&b, "background", ev.Background)
	setStr(&b, "output_format", ev.Format)
	if ev.Type == neutral.ImagePartial {
		b.Set("partial_image_index", ev.Index)
	}
	switch {
	case ev.Usage != nil:
		u, err := writeUsage(ev.Usage, name, e.opt)
		if err != nil {
			return err // a required count the caller does not allow left out: nothing of the event is written
		}
		b.Set("usage", u)
	case ev.Type == neutral.ImageCompleted && ev.Extra.Of(name)["usage"] == nil && mediawire.Mark(ev.Extra, name, "no_usage") == "":
		// the completed event's usage is required (requiredUsage)
		if err := wire.UsageUnstated(e.opt, "usage"); err != nil {
			return err
		}
	}
	b.Merge(ev.Extra.Of(name))
	return e.w.Write(typ, b.Bytes())
}

func (e *encoder) Close() error { return nil }

// ReadMeta reads the rate-limit headers OpenAI documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenAI(h)
	return m
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *decoder) Buffered() int { return d.r.Buffered() }

// Ready reports whether Next returns without reading: only once the stream is done (an image event may
// follow comments and markers Next reads past, so a buffered event does not tell).
func (d *decoder) Ready() bool { return d.done }
