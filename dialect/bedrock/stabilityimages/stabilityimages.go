// Package stabilityimages is the codec of Stability AI image bodies on Bedrock InvokeModel,
// bedrock.stability_images, read from the Bedrock user guide's Stability AI pages (checked 2026-11-18):
// https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-diffusion-stable-ultra-text-image-request-response.html,
// model-parameters-diffusion-3-5-large.html,
// model-parameters-diffusion-stable-image-core-text-image-request-response.html and
// stable-image-services.html.
//
// Every model takes a flat JSON body; which fields it takes is the model's (its service: generation,
// upscale, inpaint, outpaint, erase, background removal, search and replace or recolor, control sketch
// or structure, style guide or transfer). The codec maps the fields they share: prompt, the source image
// (image, or init_image for style transfer), mask, style_image (a reference), aspect_ratio,
// output_format and seed; every other field (negative_prompt, mode, strength, creativity,
// control_strength, search_prompt, select_prompt, grow_mask, left/right/up/down, fidelity, ...) travels
// in Extra. The answer is {"seeds", "finish_reasons", "images"} with base64 images.
package stabilityimages

import (
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const Name = "bedrock.stability_images"

// Images is Stability image bodies on Bedrock (bedrock.stability_images).
var Images = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the bedrock.stability_images codec.
type codec struct{}

var _ wire.ImageCodec = codec{}

func (codec) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (codec) Name() string { return Name }

// imageFields are the body's image fields and the roles they play.
var imageFields = []struct {
	field string
	role  neutral.MediaRole
}{{"image", neutral.RoleSource}, {"init_image", neutral.RoleSource}, {"mask", neutral.RoleMask}, {"style_image", neutral.RoleReference}}

// field is the body field an input goes in ("": none): the one it came in, else its role's.
func field(in neutral.MediaInput) string {
	if in.Kind != "image" {
		return ""
	}
	if in.Extra.Of(Name)["@field"] != nil {
		if f := mediawire.Mark(in.Extra, Name, "field"); f != "" {
			return f
		}
	}
	switch in.Role {
	case neutral.RoleSource:
		return "image"
	case neutral.RoleMask:
		return "mask"
	case neutral.RoleReference:
		return "style_image"
	}
	return ""
}

// CheckRequest reports what keeps a request from being a Stability AI body: a model id for the path,
// inputs other than the source image, mask and style image (inline, one in each field), the fields the
// body has no place for; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	runtime.ModelRequired(d, r.Model)
	for i := range r.Inputs {
		in := &r.Inputs[i]
		at := func() string { return wire.InputPath(i) }
		f := field(*in)
		switch {
		case f == "":
			d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "Stability AI bodies take no %s %s input", in.Kind, in.Role))
			continue
		case in.Media.Data == nil:
			d.Add(wire.Issue{Code: "media_source_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "images go inline (base64)"})
			continue
		}
		for _, x := range r.Inputs[:i] {
			if field(x) == f {
				d.Add(wire.Issue{Code: "input_field_taken", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "a second " + f})
				break
			}
		}
		wire.UnsentMedia(d, at, "a Stability AI image", &in.Media, "data", "mime_type")
		if in.At != nil {
			d.Add(wire.Unrep("input_field_unrepresentable", at()+".at", wire.ImpactRemovesSetting, "an image input has no time"))
		}
		if in.Voice != nil {
			d.Add(wire.Unrep("input_field_unrepresentable", at()+".voice", wire.ImpactRemovesSetting, "an image input names no voice"))
		}
	}
	wire.UnsentFields(d, Name, r, []string{"model", "prompt", "inputs", "aspect_ratio", "format", "seed"}, "extra")
	if d.Checking() {
		wire.CheckImage(Name, r, opt, d)
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", Name)
	}
	var b wirejson.Builder
	if r.Prompt != "" {
		b.Set("prompt", r.Prompt)
	}
	for i, in := range r.Inputs {
		f := field(in)
		if f == "" {
			continue // CheckRequest reports it
		}
		path := wire.InputPath(i)
		if in.Media.Data == nil {
			return nil, fmt.Errorf("%s: %s: images go inline (base64)", Name, path)
		}
		if b.Has(f) {
			return nil, fmt.Errorf("%s: %s: a second %s", Name, path, f)
		}
		b.Set(f, base64.StdEncoding.EncodeToString(in.Media.Data))
	}
	if r.AspectRatio != "" {
		b.Set("aspect_ratio", r.AspectRatio)
	}
	if r.Format != "" {
		b.Set("output_format", r.Format)
	}
	if r.Seed != nil {
		b.Set("seed", *r.Seed)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return runtime.InvokeRequest(r.Model, false, b.Bytes()), nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	if err != nil {
		return nil, err
	}
	if stream {
		return nil, fmt.Errorf("%s: the models do not stream", Name)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.ImageRequest{Model: model, Prompt: o.String("prompt")}
	for _, f := range imageFields {
		var s string
		if ok, err := o.Take(f.field, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", f.field, err)
		} else if !ok {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.field, err)
		}
		in := neutral.MediaInput{Role: f.role, Kind: "image", Media: neutral.Media{Data: data}}
		if f.field == "init_image" {
			mediawire.SetMark(&in.Extra, Name, "field", f.field)
		}
		r.Inputs = append(r.Inputs, in)
	}
	r.AspectRatio, r.Format = o.String("aspect_ratio"), o.String("output_format")
	var seed int64
	if ok, err := o.Take("seed", &seed); err != nil {
		return nil, err
	} else if ok {
		r.Seed = &seed
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, _, err := runtime.ParseInvoke(w.Path)
	return wire.Peek{Model: model}, err
}

// DecodeResponse reads the images; seeds and finish_reasons (null for an image made, a filter reason
// for one withheld) stay in Extra as they came.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.ImageResponse{Origin: Name}
	var images []string
	if ok, err := o.Take("images", &images); err != nil {
		return nil, fmt.Errorf("images: %w", err)
	} else if ok {
		r.Images = []neutral.Image{}
	}
	for i, s := range images {
		data, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf("images[%d]: %w", i, err)
		}
		r.Images = append(r.Images, neutral.Image{Media: neutral.Media{Data: data}})
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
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
	if r.Images != nil {
		images := make([]string, len(r.Images))
		for i, im := range r.Images {
			if im.Media.Data == nil {
				return nil, fmt.Errorf("%s: images[%d]: the API returns images inline", Name, i)
			}
			images[i] = base64.StdEncoding.EncodeToString(im.Media.Data)
		}
		b.Set("images", images)
	}
	extra := mediawire.Wire(r.Extra, Name)
	if r.Origin != Name && r.Images != nil {
		reasons := make([]json.RawMessage, len(r.Images))
		for i := range reasons {
			reasons[i] = json.RawMessage("null")
		}
		b.Set("finish_reasons", reasons)
	}
	b.Merge(extra)
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return runtime.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return runtime.EncodeError(Name, e) }
