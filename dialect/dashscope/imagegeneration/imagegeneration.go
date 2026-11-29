// Package imagegeneration is the codec of DashScope's image generation and editing task API,
// dashscope.image_generation: POST /api/v1/services/aigc/image-generation/generation with
// X-DashScope-Async: enable starts a task (HTTP calls are asynchronous only; the synchronous form of these
// models is the multimodal generation path, dashscope.multimodal_generation); GET /api/v1/tasks/{task_id}
// polls it. Models: wan2.7-image-pro, wan2.7-image, wan2.6-image, wan2.6-t2i.
//
// Read from Alibaba Cloud Model Studio's pages (checked 2026-11-18):
//   - https://help.aliyun.com/zh/model-studio/wan-image-generation-and-editing-api-reference (wan2.7:
//     request, start, poll and error bodies; size as 1K/2K/4K or W*H; n, enable_sequential, bbox_list,
//     thinking_mode, color_palette, watermark, seed)
//   - https://help.aliyun.com/zh/model-studio/wan-image-generation-api-reference (wan2.6-image: editing and
//     interleaved text-and-image output, enable_interleave, max_images, negative_prompt, prompt_extend)
//   - https://help.aliyun.com/zh/model-studio/text-to-image-v2-api-reference (wan2.6-t2i on this path)
//
// The request is one user message: its text item is the prompt, its image items the source images
// (Inputs with RoleSource; references are written the same way, in order). Where the text sat among the
// images is the marker "@text_at", so the message encodes back as it came; without it the text goes
// last. Parameters other than n, size and seed stay in Extra. The answer is the choices form of package
// dsimage: image items are the images, text items of interleaved output stay in the "@choices" marker.
package imagegeneration

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsimage"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Path is relative to the host, the base URL of DashScope's native APIs.
const (
	Name = "dashscope.image_generation"
	Path = "api/v1/services/aigc/image-generation/generation"
)

// ImageGeneration is the DashScope image generation API (dashscope.image_generation).
var ImageGeneration = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the dashscope.image_generation codec.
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

// CheckRequest reports the inputs the message cannot carry (other than images, by file id), reference
// images (the message's images are the images to edit), and what package dsimage reports.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	gone := dsimage.Check(Name, r, opt, d)
	wire.UnnamedInputs(d, r.Inputs)
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if gone[i] {
			continue
		}
		if !takes(in) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "DashScope image generation takes no %s %s input", in.Kind, in.Role))
			continue
		}
		if dsapi.ByFileID(in) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "DashScope takes images by URL or inline data, not by file id"))
			continue
		}
		dsapi.MediaInput(d, Name, i, in, true)
		if in.Role != neutral.RoleSource {
			wire.RoleAs(d, wire.InputPath(i), *in, neutral.RoleSource, "the message's images")
		}
	}
}

// takes reports whether the message carries an input: an image to edit or a reference image (written the
// same way).
func takes(in *neutral.MediaInput) bool {
	return in.Kind == "image" && (in.Role == neutral.RoleSource || in.Role == neutral.RoleReference) && !dsapi.ByFileID(in)
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold): the message's images,
// and its text where it sat among them.
func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var images []json.RawMessage
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if !takes(in) {
			continue
		}
		var ib wirejson.Builder
		ib.Set("image", dataurl.Of(in.Media))
		ib.Merge(in.Extra.Of(Name))
		images = append(images, ib.Bytes())
	}
	at := len(images)
	if s := mediawire.Mark(r.Extra, Name, "text_at"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n <= len(images) {
			at = n
		}
	}
	var content []json.RawMessage
	content = append(content, images[:at]...)
	if r.Prompt != "" {
		content = append(content, mediawire.JSON(map[string]string{"text": r.Prompt}))
	}
	content = append(content, images[at:]...)
	var mb wirejson.Builder
	role := mediawire.Mark(r.Extra, Name, "role")
	if role == "" {
		role = "user"
	}
	mb.Set("role", role)
	mb.Set("content", content)
	if raw, ok := r.Extra.Of(Name)["@message"]; ok {
		var rest map[string]json.RawMessage
		if json.Unmarshal(raw, &rest) == nil {
			mb.Merge(rest)
		}
	}
	var b dsapi.EnvelopeBuilder
	b.Input.Set("messages", []json.RawMessage{mb.Bytes()})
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
	r := &neutral.ImageRequest{Model: e.Model}
	var msgs []json.RawMessage
	if _, err := e.Input.Take("messages", &msgs); err != nil {
		return nil, fmt.Errorf("%s: messages: %w", Name, err)
	}
	if len(msgs) != 1 {
		return nil, fmt.Errorf("%s: %d messages; the API takes one user message", Name, len(msgs))
	}
	mo, err := wirejson.Parse(msgs[0])
	if err != nil {
		return nil, fmt.Errorf("%s: message: %w", Name, err)
	}
	if role := mo.String("role"); role != "user" {
		mediawire.SetMark(&r.Extra, Name, "role", role)
	}
	var content []json.RawMessage
	if _, err := mo.Take("content", &content); err != nil {
		return nil, fmt.Errorf("%s: content: %w", Name, err)
	}
	if rest := mo.Rest(); rest != nil {
		r.Extra.Set(Name, "@message", mediawire.JSON(rest))
	}
	images := 0
	for _, it := range content {
		o, err := wirejson.Parse(it)
		if err != nil {
			return nil, fmt.Errorf("%s: content: %w", Name, err)
		}
		if _, ok := o["text"]; ok && r.Prompt == "" {
			r.Prompt = o.String("text")
			if images != len(content)-1 {
				mediawire.SetMark(&r.Extra, Name, "text_at", strconv.Itoa(images))
			}
			continue
		}
		if _, ok := o["image"]; !ok {
			return nil, fmt.Errorf("%s: a content item without text or image", Name)
		}
		in := neutral.MediaInput{Role: neutral.RoleSource, Kind: "image", Media: dataurl.Parse(o.String("image"))}
		mediawire.Keep(&in.Extra, Name, o.Rest())
		r.Inputs = append(r.Inputs, in)
		images++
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

// DecodeResponse reads a task's start, a poll's answer, or a synchronous answer of the same models.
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
	return dsimage.EncodeResponse(Name, dsimage.FormChoices, r)
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return dsapi.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return dsapi.EncodeError(Name, e) }
