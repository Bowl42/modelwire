// Package images is the codec of Zhipu's image generation, zhipu.images: POST /images/generations makes
// an image and answers with its URL; POST /async/images/generations (glm-image) starts a task, polled at
// GET /async-result/{id}, whose result lists the images in image_result.
//
// Sources (checked 2026-11-18): https://docs.bigmodel.cn/api-reference/模型-api/图像生成 ,
// https://docs.bigmodel.cn/api-reference/模型-api/图像生成异步 ,
// https://docs.bigmodel.cn/api-reference/模型-api/查询异步结果 , https://docs.z.ai/api-reference/image/generate-image ,
// and the OpenAPI documents behind them.
package images

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/zhipu/internal/zpwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "zhipu.images"
	// Paths are relative to https://open.bigmodel.cn/api/paas/v4.
	Path      = "images/generations"
	AsyncPath = "async/images/generations"
)

// Images is the Zhipu image API (zhipu.images).
var Images = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the zhipu.images codec. Images come back as URLs; content_filter and watermark_enabled stay
// in Extra.
type codec struct{}

var (
	_ wire.ImageCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// CheckRequest reports what keeps a request from being sent as it is to Zhipu's image generation: input
// images (it takes a prompt only) and settings it has no field for, with notes on what it does as asked
// without being told; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	for i := range r.Inputs {
		d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "Zhipu's image generation takes a prompt only"))
	}
	if r.N != nil && *r.N == 1 {
		wire.AsAsked(d, "n", "Zhipu makes one image a request")
	}
	if r.Deliver == neutral.DeliverURL {
		wire.AsAsked(d, "deliver", "Zhipu answers with URLs")
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"aspect_ratio", r.AspectRatio != ""}, {"background", r.Background != ""}, {"compression", r.Compression != nil},
		{"deliver", r.Deliver == neutral.DeliverData}, {"format", r.Format != ""}, {"moderation", r.Moderation != ""},
		{"n", r.N != nil && *r.N != 1}, {"partial_images", r.PartialImages != nil}, {"resolution", r.Resolution != ""},
		{"seed", r.Seed != nil}, {"stream", r.Stream}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "Zhipu's image generation does not take it"))
		}
	}
	if d.Checking() {
		wire.CheckImage(Name, r, opt, d)
	}
}

func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	path := Path
	if r.Deferred {
		path = AsyncPath
	}
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("prompt", r.Prompt)
	if r.Quality != "" {
		b.Set("quality", r.Quality)
	}
	if r.Size != "" {
		b.Set("size", r.Size)
	}
	if r.User != "" {
		b.Set("user_id", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return zpwire.JSONRequest(path, b.Bytes()), nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.ImageRequest{Model: o.String("model"), Prompt: o.String("prompt"), Quality: o.String("quality"),
		Size: o.String("size"), User: o.String("user_id")}
	switch strings.TrimPrefix(w.Path, "/") {
	case AsyncPath:
		r.Deferred = true
	case Path, "":
	default:
		return nil, fmt.Errorf("%s: not an image generation path: %s", Name, w.Path)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	m, err := zpwire.Model(w.Body)
	return wire.Peek{Model: m}, err
}

func (codec) EncodePoll(id string) *wire.Outbound { return zpwire.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return zpwire.DecodePoll(w) }

// DecodeResponse reads the images of a request ({"created", "data"}), the task an asynchronous request
// started ({"model", "id", "request_id", "task_status"}) or a poll's answer (task_status, image_result).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.ImageResponse{Origin: Name}
	if _, ok := o["task_status"]; ok {
		r.Model = o.String("model") // a task's model; a synchronous answer names none
	}
	if _, err := o.Take("created", &r.Created); err != nil {
		return nil, err
	}
	if raw, ok := o["task_status"]; ok {
		var st string
		_ = json.Unmarshal(raw, &st)
		delete(o, "task_status")
		r.Job = zpwire.JobOf(o.String("id"), st)
	}
	field := "data"
	if r.Job != nil {
		field = "image_result"
	}
	var data []map[string]json.RawMessage
	if ok, err := o.Take(field, &data); err != nil {
		return nil, err
	} else if ok && len(data) == 0 {
		mediawire.SetMark(&r.Extra, Name, "images", "empty")
	}
	for _, d := range data {
		do := wirejson.Object(d)
		img := neutral.Image{Media: neutral.Media{URL: do.String("url")}}
		mediawire.Keep(&img.Extra, Name, do.Rest())
		r.Images = append(r.Images, img)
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
	field := "data"
	if j := r.Job; j != nil {
		field = "image_result"
		if r.Model != "" {
			b.Set("model", r.Model)
		}
		if j.ID != "" {
			b.Set("id", j.ID)
		}
		b.Set("task_status", zpwire.WireStatus(j))
	}
	if r.Created != 0 {
		b.Set("created", r.Created)
	}
	if len(r.Images) > 0 || mediawire.Mark(r.Extra, Name, "images") == "empty" || r.Job == nil {
		data := []json.RawMessage{}
		for _, img := range r.Images {
			var ib wirejson.Builder
			ib.Set("url", img.Media.URL)
			ib.Merge(mediawire.Wire(img.Extra, Name))
			data = append(data, ib.Bytes())
		}
		b.Set(field, data)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return zpwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return zpwire.Encode(Name, e) }
