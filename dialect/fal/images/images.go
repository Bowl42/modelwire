// Package images is the codec of fal's Queue API for image endpoints, fal.queue_images, under the base URL
// https://queue.fal.run: POST {endpoint id} submits the endpoint's own input; GET {job id}/status polls the
// queue status; GET {job id} reads the result once the status is COMPLETED (NewResult); PUT
// {job id}/cancel cancels. A job id is {owner}/{app}/requests/{request_id}, the submit answer's
// response_url under the base (see dialect/fal/internal/queue). Every request is deferred: a submit
// answers with the queued job (ImageResponse.Job), the result with the images.
//
// The neutral request is written in the field names fal's image endpoint schemas use: prompt, num_images,
// image_size (WIDTHxHEIGHT as {"width", "height"}; auto; fal's named sizes such as square_hd stay in Extra), aspect_ratio, resolution,
// output_format, seed, sync_mode (true: the images come back inline as data URIs), and the images an edit
// works on in image_urls or image_url (a reference goes there too, its role set to source), a mask in mask_url, as the catalog model's parameters say (without a
// model: image_urls). The rest of an endpoint's input stays in Extra. A result is {"images": [file]} (or
// {"image": file}) with fields of the endpoint's own; the X-Fal-Billable-Units header counts as the
// billing_units meter. Sources (checked 2026-11-19): https://fal.ai/docs/api-reference/inference-api/index.md ,
// https://fal.ai/models/bytedance/seedream/v5.5/text-to-image/llms.txt ,
// https://fal.ai/models/bytedance/seedream/v5.5/edit/llms.txt .
package images

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/fal/internal/queue"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const Name = "fal.queue_images"

// Images is fal's queue for image models (fal.queue_images).
var Images = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the fal.queue_images codec.
type codec struct{}

var (
	_ wire.ImageCodec = codec{}
	_ wire.Jobs       = codec{}
	_ wire.Results    = codec{}
	_ wire.Cancels    = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: fal names a request's id in x-fal-request-id.
func (codec) RequestIDHeader() string { return "x-fal-request-id" }

var (
	imageFields = []string{"image_urls", "image_url"}
	maskFields  = []string{"mask_url"}
)

// fieldOf is the endpoint's input field an input goes in; "" where none takes it.
func fieldOf(in neutral.MediaInput, m *catalog.Model) string {
	cands := imageFields
	switch {
	case in.Kind != "image" || in.Media.FileID != "":
		return ""
	case in.Role == neutral.RoleMask:
		cands = maskFields
	case in.Role != neutral.RoleSource && in.Role != neutral.RoleReference:
		return ""
	}
	return queue.Field(Name, m, in.Extra, cands...)
}

// untaken says why no field takes an input.
func untaken(in neutral.MediaInput, m *catalog.Model) string {
	switch {
	case in.Kind != "image" || in.Media.FileID != "":
		return fmt.Sprintf("fal image endpoints take no %s input of this form", in.Kind)
	case in.Role != neutral.RoleMask && in.Role != neutral.RoleSource && in.Role != neutral.RoleReference:
		return fmt.Sprintf("fal image endpoints take no %s", in.Role)
	}
	return fmt.Sprintf("%s takes no %s image", m.ID, in.Role)
}

// CheckRequest reports what keeps a request from being sent as it is to a fal image endpoint: no model
// (the endpoint id is the path), inputs no field of the endpoint takes (or a single field takes already),
// input names, settings fal's image endpoints have no common field for; and, checking, what the catalog
// says of the model.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "the model (the endpoint id) is the request path; none given"})
	}
	for i := range r.Inputs {
		in := &r.Inputs[i]
		f := fieldOf(*in, opt.Model)
		if f == "" {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "%s", untaken(*in, opt.Model)))
			continue
		}
		if !queue.IsList(f) && taken(r.Inputs[:i], f, opt.Model) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "%s takes one image", f))
			continue
		}
		if in.Name != "" {
			d.Add(wire.Unrep("input_name_unrepresentable", wire.InputPath(i)+".name", wire.ImpactRemovesMetadata, "fal image endpoints name no inputs"))
		}
		if in.Role == neutral.RoleReference {
			wire.RoleAs(d, wire.InputPath(i), *in, neutral.RoleSource, "the endpoint's image field")
		}
		wire.UnsentMedia(d, func() string { return wire.InputPath(i) }, "a fal image URL", &in.Media, "data", "url", "mime_type")
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"background", r.Background != ""}, {"compression", r.Compression != nil}, {"moderation", r.Moderation != ""},
		{"partial_images", r.PartialImages != nil}, {"quality", r.Quality != ""}, {"stream", r.Stream}, {"user", r.User != ""}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting,
				"fal image endpoints have no common field for it (send the endpoint's own field in Extra)"))
		}
	}
	if d.Checking() {
		wire.CheckImage(Name, r, opt, d)
	}
}

// taken reports whether one of the inputs goes in field.
func taken(in []neutral.MediaInput, field string, m *catalog.Model) bool {
	for _, x := range in {
		if fieldOf(x, m) == field {
			return true
		}
	}
	return false
}

func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the model (the endpoint id) is the request path; none given", Name)
	}
	var b wirejson.Builder
	b.Set("prompt", r.Prompt)
	var us queue.URLs
	for _, in := range r.Inputs {
		if f := fieldOf(in, opt.Model); f != "" && !us.Has(f) {
			us.Add(f, in)
		}
	}
	us.Write(&b)
	if r.N != nil {
		b.Set("num_images", *r.N)
	}
	if r.Size != "" {
		if w, h, ok := dims(r.Size); ok {
			b.Set("image_size", map[string]int{"width": w, "height": h})
		} else {
			b.Set("image_size", r.Size)
		}
	}
	for _, f := range []struct{ name, v string }{{"aspect_ratio", r.AspectRatio}, {"resolution", r.Resolution},
		{"output_format", r.Format}} {
		if f.v != "" {
			b.Set(f.name, f.v)
		}
	}
	if r.Seed != nil {
		b.Set("seed", *r.Seed)
	}
	switch r.Deliver {
	case neutral.DeliverData:
		b.Set("sync_mode", true)
	case neutral.DeliverURL:
		b.Set("sync_mode", false)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return queue.Submit(r.Model, b.Bytes()), nil
}

// dims reads WIDTHxHEIGHT.
func dims(s string) (int, int, bool) {
	a, b, ok := strings.Cut(s, "x")
	w, err1 := strconv.Atoi(a)
	h, err2 := strconv.Atoi(b)
	return w, h, ok && err1 == nil && err2 == nil && w > 0 && h > 0
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	if !queue.IsSubmit(w) {
		return nil, fmt.Errorf("%s: not a submit request: %s %s", Name, w.Method, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	// Every queue request answers with a job.
	r := &neutral.ImageRequest{Model: queue.ModelOf(w.Path), Prompt: o.String("prompt"), Deferred: true}
	for _, f := range imageFields {
		us, err := queue.TakeURLs(o, f)
		if err != nil {
			return nil, err
		}
		for _, u := range us {
			r.Inputs = append(r.Inputs, queue.Input(Name, f, neutral.RoleSource, "image", u))
		}
	}
	for _, f := range maskFields {
		us, err := queue.TakeURLs(o, f)
		if err != nil {
			return nil, err
		}
		for _, u := range us {
			r.Inputs = append(r.Inputs, queue.Input(Name, f, neutral.RoleMask, "image", u))
		}
	}
	var n int
	if ok, err := o.Take("num_images", &n); err != nil {
		return nil, err
	} else if ok {
		r.N = &n
	}
	if raw, ok := o.TakeRaw("image_size"); ok && string(raw) != "null" {
		var s string
		var d struct {
			Width  *int `json:"width"`
			Height *int `json:"height"`
		}
		switch {
		case json.Unmarshal(raw, &s) == nil && s == "auto":
			r.Size = s
		case json.Unmarshal(raw, &d) == nil && d.Width != nil && d.Height != nil && wirejson.Equal(raw,
			mediawire.JSON(map[string]int{"width": *d.Width, "height": *d.Height})):
			r.Size = fmt.Sprintf("%dx%d", *d.Width, *d.Height)
		default:
			r.Extra.Set(Name, "image_size", raw)
		}
	}
	r.AspectRatio, r.Resolution, r.Format = o.String("aspect_ratio"), o.String("resolution"), o.String("output_format")
	var seed int64
	if raw, ok := o["seed"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &seed) == nil {
			delete(o, "seed")
			r.Seed = &seed
		}
	}
	var sync bool
	if ok, err := o.Take("sync_mode", &sync); err != nil {
		return nil, err
	} else if ok {
		r.Deliver = neutral.DeliverURL
		if sync {
			r.Deliver = neutral.DeliverData
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	if !queue.IsSubmit(w) {
		return wire.Peek{}, fmt.Errorf("%s: not a submit request: %s", Name, w.Path)
	}
	return wire.Peek{Model: queue.ModelOf(w.Path)}, nil
}

func (codec) EncodePoll(id string) *wire.Outbound         { return queue.Poll(id) }
func (codec) DecodePoll(w *wire.Inbound) (string, bool)   { return queue.DecodePoll(w) }
func (codec) EncodeResult(id string) *wire.Outbound       { return queue.Result(id) }
func (codec) DecodeResult(w *wire.Inbound) (string, bool) { return queue.DecodeResult(w) }
func (codec) EncodeCancel(id string) *wire.Outbound       { return queue.Cancel(id) }
func (codec) DecodeCancel(w *wire.Inbound) (string, bool) { return queue.DecodeCancel(w) }
func (codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	return queue.DecodeCancelled(Name, w)
}
func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	return queue.EncodeCancelled(Name, c), nil
}

// DecodeResponse reads a queue status (the submit answer and each poll: Job) or a result (the images).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	u := queue.Usage(w)
	r := &neutral.ImageResponse{Origin: Name, Usage: u}
	queue.StatusCode(w, &r.Extra, Name)
	if queue.IsStatus(o) {
		j := queue.ReadStatus(Name, o, &r.Extra)
		r.Job = &j
		mediawire.Keep(&r.Extra, Name, o.Rest())
		return r, nil
	}
	var files []json.RawMessage
	if raw, ok := o.TakeRaw("image"); ok && string(raw) != "null" {
		files = []json.RawMessage{raw}
		mediawire.SetMark(&r.Extra, Name, "images", "single")
	}
	if _, err := o.Take("images", &files); err != nil {
		return nil, err
	}
	if files == nil {
		mediawire.SetMark(&r.Extra, Name, "result", "true")
	}
	for i, raw := range files {
		img := neutral.Image{}
		if img.Media, err = queue.ReadFile(Name, raw, &img.Extra); err != nil {
			return nil, fmt.Errorf("images[%d]: %w", i, err)
		}
		r.Images = append(r.Images, img)
	}
	if files != nil && len(files) == 0 {
		mediawire.SetMark(&r.Extra, Name, "images", "empty")
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// EncodeResponse writes a queue status where the answer is a job without images, else a result.
func (c codec) EncodeResponse(r *neutral.ImageResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(c.Name(), r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(r *neutral.ImageResponse) (*wire.Response, error) {
	var b wirejson.Builder
	mark := func(n string) string {
		if r.Origin != Name {
			return ""
		}
		return mediawire.Mark(r.Extra, Name, n)
	}
	if r.Job != nil && len(r.Images) == 0 && mark("images") == "" && mark("result") == "" {
		queue.WriteStatus(Name, &b, r.Job, r.Origin, r.Extra)
	} else {
		var files []json.RawMessage
		for _, img := range r.Images {
			files = append(files, queue.WriteFile(Name, img.Media, img.Extra))
		}
		switch {
		case mark("images") == "single" && len(files) == 1:
			b.Set("image", files[0])
		case len(files) > 0 || mark("images") == "empty" || mark("result") == "":
			if files == nil {
				files = []json.RawMessage{}
			}
			b.Set("images", files)
		}
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	w := queue.Respond(b.Bytes(), r.Extra, Name)
	queue.WriteUsage(w, r.Usage)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return queue.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return queue.EncodeError(Name, e) }

// ReadMeta reads fal's retry hint (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.Retryable = ratelimit.FalNeedsRetry(h)
	return m
}
