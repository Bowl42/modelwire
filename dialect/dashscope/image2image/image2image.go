// Package image2image is the codec of DashScope's asynchronous image-to-image task API,
// dashscope.image2image: POST /api/v1/services/aigc/image2image/image-synthesis with X-DashScope-Async:
// enable starts a task; GET /api/v1/tasks/{task_id} polls it. Models: wanx2.1-imageedit,
// wan2.5-i2i-preview, image-erase-completion, qwen-mt-image, qwen-mt-image-2.0, wanx-x-painting,
// wanx-sketch-to-image-lite, image-instance-segmentation.
//
// Read from Alibaba Cloud Model Studio's pages (checked 2026-11-18):
//   - https://help.aliyun.com/zh/model-studio/wanx-image-edit (wanx2.1-imageedit: input.function, prompt,
//     base_image_url, mask_image_url; poll bodies)
//   - https://help.aliyun.com/zh/model-studio/wan-image-edit (wan2.5-i2i-preview: input.prompt,
//     input.images; start and poll bodies)
//   - https://help.aliyun.com/zh/model-studio/image-erase-completion-api-reference (input.image_url,
//     mask_url, foreground_url; output.output_image_url; running and failed polls)
//   - https://help.aliyun.com/zh/model-studio/qwen-mt-image-api (input.image_url, source_lang,
//     target_lang, ext; output.image_url, a note in message on success)
//   - https://help.aliyun.com/zh/model-studio/wanx-sketch-to-image-api-reference (input.sketch_image_url)
//
// The models name their inputs four ways (the catalog model's request_fields says which: input.images,
// input.base_image_url, input.image_url or input.sketch_image_url):
//   - "images": input.images, the source images in order;
//   - "base_image_url": base_image_url (the source) and mask_image_url (a RoleMask input);
//   - "image_url": image_url (the source), mask_url (the area to erase, RoleMask) and foreground_url (the
//     area to keep: a RoleMask input named "foreground");
//   - "sketch_image_url": sketch_image_url, the source sketch.
//
// Without a model, a request decoded from this dialect is written the way it came; any other with a mask
// the base_image_url way, without one the images way. function,
// source_lang, target_lang and the other fields stay in Extra. The answer is the results,
// output_image_url or image_url form of package dsimage, as it came.
package image2image

import (
	"fmt"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsimage"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/neutral"
)

// Path is relative to the host, the base URL of DashScope's native APIs.
const (
	Name = "dashscope.image2image"
	Path = "api/v1/services/aigc/image2image/image-synthesis"
)

// The ways a request names its inputs.
const (
	InputsImages       = "images"
	InputsBaseImageURL = "base_image_url"
	InputsImageURL     = "image_url"
	InputsSketchURL    = "sketch_image_url"
)

// Image2Image is the DashScope image-to-image API (dashscope.image2image).
var Image2Image = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the dashscope.image2image codec.
type codec struct{}

// DecodeUsage reads a usage object as the answer decoder does (dsimage.DecodeUsage; wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := dsimage.DecodeUsage(Name, raw)
	return u, "", err
}

var (
	_ wire.ImageCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

const foreground = "foreground"

// formOf is the way a request names its inputs: the model's (dsapi.Shape), else the base_image_url way
// with a mask (of the inputs not gone), else the images way.
func formOf(r *neutral.ImageRequest, opt wire.EncodeOptions, gone map[int]bool) string {
	form := dsapi.Shape(opt.Model, r.Extra, Name, "inputs", dsapi.Form{Name: InputsImages, Field: "input.images"},
		dsapi.Form{Name: InputsBaseImageURL, Field: "input.base_image_url"}, dsapi.Form{Name: InputsImageURL, Field: "input.image_url"},
		dsapi.Form{Name: InputsSketchURL, Field: "input.sketch_image_url"})
	if form != "" {
		return form
	}
	for i, in := range r.Inputs {
		if in.Role == neutral.RoleMask && !gone[i] {
			return InputsBaseImageURL
		}
	}
	return InputsImages
}

// place is the input field an image input goes in, the way form, source telling whether the source went
// already: "images" (a source of the images way), the source field of the way, a mask field; "" where
// the way has no place for it.
func place(form string, in *neutral.MediaInput, source bool) string {
	switch {
	case in.Role == neutral.RoleSource || (in.Role == neutral.RoleReference && form == InputsImages):
		switch {
		case form == InputsImages:
			return "images"
		case source:
			return ""
		case form == InputsBaseImageURL || form == InputsSketchURL:
			return form
		}
		return "image_url"
	case in.Role == neutral.RoleMask && form == InputsBaseImageURL && in.Name != foreground:
		return "mask_image_url"
	case in.Role == neutral.RoleMask && form == InputsImageURL && in.Name == foreground:
		return "foreground_url"
	case in.Role == neutral.RoleMask && form == InputsImageURL:
		return "mask_url"
	}
	return ""
}

// CheckRequest reports the inputs the request's way has no field for (other than images, by file id, a
// second source, a mask where the way has none), input names other than the foreground mask's, reference
// images of the images way (the images to edit), a request without a source image, and what package
// dsimage reports.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	gone := dsimage.Check(Name, r, opt, d)
	form := formOf(r, opt, gone)
	source, images := false, false
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if gone[i] {
			continue
		}
		if in.Kind != "image" {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "the %s way takes no %s %s input", form, in.Kind, in.Role))
			continue
		}
		if dsapi.ByFileID(in) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "DashScope takes images by URL or inline data, not by file id"))
			continue
		}
		if in.Name != "" && !(in.Role == neutral.RoleMask && in.Name == foreground) {
			d.Add(wire.Unrep("input_name_unrepresentable", wire.InputPath(i)+".name", wire.ImpactRemovesMetadata, "DashScope names one input only, the foreground mask"))
		}
		switch f := place(form, in, source); f {
		case "":
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "the %s way takes no %s %s input", form, in.Kind, in.Role))
			continue
		case "images":
			images = true
			if in.Role != neutral.RoleSource {
				wire.RoleAs(d, wire.InputPath(i), *in, neutral.RoleSource, "input.images")
			}
		case InputsBaseImageURL, InputsSketchURL, "image_url":
			source = true
		}
		dsapi.MediaInput(d, Name, i, in, false)
	}
	if !source && !images {
		d.Add(wire.Issue{Code: "source_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs", Message: "DashScope image-to-image requires a source image"})
	}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	form := formOf(r, opt, nil)
	var b dsapi.EnvelopeBuilder
	if r.Prompt != "" {
		b.Input.Set("prompt", r.Prompt)
	}
	var images []string
	source := false
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if in.Kind != "image" || dsapi.ByFileID(in) {
			continue
		}
		u := dataurl.Of(in.Media)
		switch f := place(form, in, source); f {
		case "":
		case "images":
			images = append(images, u)
		case InputsBaseImageURL, InputsSketchURL, "image_url":
			b.Input.Set(f, u)
			source = true
		default:
			b.Input.Set(f, u)
		}
	}
	if images != nil {
		b.Input.Set("images", images)
	}
	if !source && images == nil {
		return nil, fmt.Errorf("%s: no source image", Name)
	}
	dsimage.EncodeParameters(r, &b.Parameters)
	return &wire.Outbound{Method: "POST", Path: Path, Headers: dsimage.Headers(),
		Body: body.Bytes(b.Bytes(r.Model, r.Extra, Name))}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	if err := dsimage.CheckPath(Name, Path, w); err != nil {
		return nil, err
	}
	e, err := dsapi.ParseEnvelope(Name, w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.ImageRequest{Model: e.Model, Prompt: e.Input.String("prompt")}
	add := func(field string, role neutral.MediaRole, name string) {
		if u := e.Input.String(field); u != "" {
			r.Inputs = append(r.Inputs, neutral.MediaInput{Role: role, Kind: "image", Media: dataurl.Parse(u), Name: name})
		}
	}
	var form string
	var images []string
	if ok, err := e.Input.Take("images", &images); err != nil {
		return nil, fmt.Errorf("%s: images: %w", Name, err)
	} else if ok {
		form = InputsImages
		for _, u := range images {
			r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.RoleSource, Kind: "image", Media: dataurl.Parse(u)})
		}
	}
	if _, ok := e.Input["base_image_url"]; ok {
		form = InputsBaseImageURL
		add("base_image_url", neutral.RoleSource, "")
		add("mask_image_url", neutral.RoleMask, "")
	}
	if _, ok := e.Input["image_url"]; ok {
		form = InputsImageURL
		add("image_url", neutral.RoleSource, "")
		add("mask_url", neutral.RoleMask, "")
		add("foreground_url", neutral.RoleMask, foreground)
	}
	if _, ok := e.Input["sketch_image_url"]; ok {
		form = InputsSketchURL
		add("sketch_image_url", neutral.RoleSource, "")
	}
	if form == "" {
		return nil, fmt.Errorf("%s: no source image (images, base_image_url, image_url or sketch_image_url)", Name)
	}
	// The way the inputs came is marked unless the encoder would choose it anyway.
	masked := len(neutral.Inputs(r.Inputs, neutral.RoleMask)) > 0
	if !(form == InputsImages && !masked) && !(form == InputsBaseImageURL && masked) {
		mediawire.SetMark(&r.Extra, Name, "inputs", form)
	}
	if err := dsimage.DecodeParameters(Name, e, r); err != nil {
		return nil, err
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return dsimage.Peek(w) }

func (codec) EncodePoll(id string) *wire.Outbound { return dsapi.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return dsapi.DecodePoll(w) }

// DecodeResponse reads a task's start or a poll's answer.
func (codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	return dsimage.DecodeResponse(Name, w)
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
	return dsimage.EncodeResponse(Name, dsimage.FormResults, r)
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return dsapi.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return dsapi.EncodeError(Name, e) }
