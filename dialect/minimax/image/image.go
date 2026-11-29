// Package image is the codec of MiniMax's image generation, minimax.image: POST /v1/image_generation
// (image-01, image-01-live) makes up to nine images from a prompt, with subject_reference portraits for
// image to image, and answers with URLs (valid 24 hours) or base64.
//
// width and height are the neutral Size (WIDTHxHEIGHT); a subject_reference is a reference image whose
// type (character) stays in the input's Extra; prompt_optimizer stays in Extra. metadata.success_count
// counts as the images_out meter.
//
// Sources (checked 2026-11-18): https://platform.minimax.io/docs/api-reference/image-generation-t2i.md ,
// https://platform.minimax.io/docs/api-reference/image-generation-i2i.md (their OpenAPI documents and
// examples), https://platform.minimax.io/docs/api-reference/errorcode.md .
package image

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "minimax.image"
	// Path is relative to https://api.minimax.io (https://api.minimax.cn).
	Path = "v1/image_generation"
)

// Image is the MiniMax image generation API (minimax.image).
var Image = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the minimax.image codec.
type codec struct{}

var _ wire.ImageCodec = codec{}

func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

func (codec) Name() string { return Name }

// CheckRequest reports what the MiniMax image generation body has no place for: input names, inputs
// other than reference images sent by URL or data, a size that is not WIDTHxHEIGHT, and the fields it
// has none for; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	for i, in := range r.Inputs {
		if !referenceImage(in) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "MiniMax image generation takes reference images only"))
		}
	}
	if r.Size != "" {
		if _, _, ok := sizeOf(r.Size); !ok {
			d.Add(wire.Unrep("size_unrepresentable", "size", wire.ImpactRemovesSetting, "MiniMax takes a size as width and height"))
		}
	}
	wire.UnsentFields(d, "MiniMax image generation", r, takes)
	if d.Checking() {
		wire.CheckImage(Name, r, opt, d)
	}
}

// takes are the request fields the body carries.
var takes = []string{"model", "prompt", "inputs", "size", "aspect_ratio", "seed", "n", "deliver", "extra"}

// referenceImage reports whether an input goes as a subject_reference: a reference image by URL or data.
func referenceImage(in neutral.MediaInput) bool {
	return in.Role == neutral.RoleReference && in.Kind == "image" && in.Media.FileID == ""
}

// sizeOf reads a WIDTHxHEIGHT size.
func sizeOf(s string) (int, int, bool) {
	w, h, ok := strings.Cut(s, "x")
	wi, err1 := strconv.Atoi(w)
	hi, err2 := strconv.Atoi(h)
	return wi, hi, ok && err1 == nil && err2 == nil
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("prompt", r.Prompt)
	var refs []json.RawMessage
	for _, in := range r.Inputs {
		if !referenceImage(in) {
			continue // CheckRequest reports it
		}
		var rb wirejson.Builder
		rb.Set("type", "character")
		rb.Set("image_file", dataurl.Of(in.Media))
		rb.Merge(mediawire.Wire(in.Extra, Name))
		refs = append(refs, rb.Bytes())
	}
	if refs != nil {
		b.Set("subject_reference", refs)
	}
	if r.AspectRatio != "" {
		b.Set("aspect_ratio", r.AspectRatio)
	}
	if w, h, ok := sizeOf(r.Size); ok {
		b.Set("width", w)
		b.Set("height", h)
	}
	switch r.Deliver {
	case neutral.DeliverData:
		b.Set("response_format", "base64")
	case neutral.DeliverURL:
		b.Set("response_format", "url")
	}
	if r.Seed != nil {
		b.Set("seed", *r.Seed)
	}
	if r.N != nil {
		b.Set("n", *r.N)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(),
		Body: body.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.ImageRequest{Model: o.String("model"), Prompt: o.String("prompt"), AspectRatio: o.String("aspect_ratio")}
	var refs []map[string]json.RawMessage
	if _, err := o.Take("subject_reference", &refs); err != nil {
		return nil, fmt.Errorf("subject_reference: %w", err)
	}
	for _, ref := range refs {
		ro := wirejson.Object(ref)
		in := neutral.MediaInput{Role: neutral.RoleReference, Kind: "image", Media: dataurl.Parse(ro.String("image_file"))}
		if t := ro.String("type"); t != "character" {
			in.Extra.Set(Name, "type", mediawire.JSON(t))
		}
		mediawire.Keep(&in.Extra, Name, ro.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	var wd, ht int
	okW, err := o.Take("width", &wd)
	if err != nil {
		return nil, err
	}
	okH, err := o.Take("height", &ht)
	if err != nil {
		return nil, err
	}
	switch {
	case okW && okH:
		r.Size = fmt.Sprintf("%dx%d", wd, ht)
	case okW:
		r.Extra.Set(Name, "width", mediawire.JSON(wd))
	case okH:
		r.Extra.Set(Name, "height", mediawire.JSON(ht))
	}
	switch f := o.String("response_format"); f {
	case "base64":
		r.Deliver = neutral.DeliverData
	case "url":
		r.Deliver = neutral.DeliverURL
	case "":
	default:
		r.Extra.Set(Name, "response_format", mediawire.JSON(f))
	}
	var seed int64
	if ok, err := o.Take("seed", &seed); err != nil {
		return nil, err
	} else if ok {
		r.Seed = &seed
	}
	var n int
	if ok, err := o.Take("n", &n); err != nil {
		return nil, err
	} else if ok {
		r.N = &n
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	return peek.Body(w.Body, false)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if e := mmwire.Failed(Name, w.Status, o["base_resp"]); e != nil {
		return nil, e
	}
	r := &neutral.ImageResponse{Origin: Name}
	if raw, ok := o.TakeRaw("data"); ok && string(raw) != "null" {
		do, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("data: %w", err)
		}
		var urls, b64 []string
		if _, err := do.Take("image_urls", &urls); err != nil {
			return nil, err
		}
		if _, err := do.Take("image_base64", &b64); err != nil {
			return nil, err
		}
		for _, u := range urls {
			r.Images = append(r.Images, neutral.Image{Media: neutral.Media{URL: u}})
		}
		for _, s := range b64 {
			data, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return nil, fmt.Errorf("image_base64: %w", err)
			}
			r.Images = append(r.Images, neutral.Image{Media: neutral.Media{Data: data}})
		}
		r.Extra.Set(Name, "@data", mediawire.JSON(do.Rest()))
	}
	if raw, ok := o["metadata"]; ok && string(raw) != "null" {
		n, bad, err := successCount(raw)
		if err != nil {
			return nil, fmt.Errorf("%s response: metadata: %w", Name, err)
		}
		switch {
		case bad != nil:
			// no count of images: left out (metadata stays in Extra as it came), the usage partial
			r.Usage = &neutral.Usage{}
			r.Usage.AddUnread("metadata.success_count", bad, neutral.CountIn(neutral.UsageUnits, "images_out"))
		case n != "":
			r.Usage = &neutral.Usage{Units: map[string]neutral.Decimal{"images_out": n}}
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// successCount reads metadata.success_count, the images billed: MiniMax writes it as a string of digits
// ("3"), a relay may write the number; "" where absent or null. Any other value (not an integer of 0 or
// more, a fraction too) is no count, never no images: bad is it as written. A metadata that is not an
// object is an error.
func successCount(raw json.RawMessage) (n neutral.Decimal, bad []byte, err error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", nil, err
	}
	v, ok := m["success_count"]
	if !ok || string(v) == "null" {
		return "", nil, nil
	}
	s := string(v)
	if len(v) > 0 && v[0] == '"' && json.Unmarshal(v, &s) != nil {
		return "", v, nil
	}
	// an integer (https://platform.minimax.io/docs/api-reference/image-generation-t2i.md, metadata.success_count
	// type integer, checked 2026-11-22; its example writes it as a string of digits): a fraction is no count
	if n, ok := mmwire.Integer([]byte(s)); ok {
		return n, nil, nil
	}
	return "", v, nil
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
	var b wirejson.Builder
	x := mediawire.Wire(r.Extra, Name)
	if v, ok := x["id"]; ok {
		b.Set("id", v)
	}
	var d wirejson.Builder
	var urls, b64 []string
	for _, img := range r.Images {
		if img.Media.URL != "" {
			urls = append(urls, img.Media.URL)
		} else if img.Media.Data != nil {
			b64 = append(b64, base64.StdEncoding.EncodeToString(img.Media.Data))
		}
	}
	if urls != nil {
		d.Set("image_urls", urls)
	}
	if b64 != nil {
		d.Set("image_base64", b64)
	}
	var rest map[string]json.RawMessage
	_ = json.Unmarshal(r.Extra.Of(Name)["@data"], &rest)
	d.Merge(rest)
	b.Set("data", json.RawMessage(d.Bytes()))
	// an unread success_count is written as it came, or not at all: never the count kept from before
	if raw, ok := x["metadata"]; ok && r.Usage != nil && r.Usage.Unstated(neutral.CountIn(neutral.UsageUnits, "images_out")) {
		if m, err := wirejson.Parse(raw); err == nil {
			delete(m, "success_count")
			if v, ok := r.Usage.UnreadValue(neutral.CountIn(neutral.UsageUnits, "images_out")); ok {
				m["success_count"] = v
			}
			b.Set("metadata", mediawire.JSON(map[string]json.RawMessage(m)))
		}
	}
	if _, ok := x["metadata"]; !ok && r.Usage != nil {
		if n, ok := mmwire.Unit(r.Usage, "images_out"); ok {
			b.Set("metadata", map[string]string{"success_count": string(n)})
		}
	}
	if _, ok := x["base_resp"]; !ok {
		b.Set("base_resp", mmwire.BaseOf(Name, nil))
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return mmwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return mmwire.EncodeBase(Name, e) }
