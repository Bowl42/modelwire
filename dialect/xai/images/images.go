// Package images is the codec of xAI image generation and edits, xai.images: POST images/generations,
// POST images/edits (JSON), and GET images/{request_id} for deferred requests, relative to the base URL
// https://api.x.ai/v1. Sources (checked 2026-11-18):
// https://docs.x.ai/developers/model-capabilities/images/generation ,
// https://docs.x.ai/developers/model-capabilities/images/editing ,
// https://docs.x.ai/developers/model-capabilities/images/multi-image-editing .
package images

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/xai/internal/xaiusage"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name            = "xai.images"
	GenerationsPath = "images/generations"
	EditsPath       = "images/edits"
	pollPrefix      = "images/"
)

// Images is the xAI Images API (xai.images).
var Images = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the xai.images codec: a request with source images is an edit, one without a generation; a
// deferred request answers with a request id to poll.
type codec struct{}

// DecodeUsage reads a usage object as the response decoder does (xaiusage.Read; wire.UsageDecoder). The
// images an answer holds (images_out) are a count of the answer, not of the object.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := xaiusage.Read(raw, Name)
	return u, "", err
}

var (
	_ wire.ImageCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// CheckRequest reports what keeps a request from being sent as it is to xAI's image API: inputs it takes
// none of, input names and fields it has no place for, settings it has no field for; and, checking, what
// the catalog says of the model.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if in.Role != neutral.RoleSource && in.Role != neutral.RoleReference {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "xAI image edits take no %s", in.Role))
			continue
		}
		if in.Role != neutral.RoleSource {
			wire.RoleAs(d, wire.InputPath(i), *in, neutral.RoleSource, "image")
		}
		wire.UnsentMedia(d, func() string { return wire.InputPath(i) }, "an xAI input image", &in.Media, "data", "url", "file_id", "mime_type")
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"size", r.Size != ""}, {"format", r.Format != ""}, {"background", r.Background != ""}, {"compression", r.Compression != nil},
		{"moderation", r.Moderation != ""}, {"partial_images", r.PartialImages != nil}, {"seed", r.Seed != nil}, {"stream", r.Stream}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "xAI image generation does not take it"))
		}
	}
	if d.Checking() {
		wire.CheckImage(Name, r, opt, d)
	}
}

func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var images []json.RawMessage
	for _, in := range r.Inputs {
		if in.Role == neutral.RoleSource || in.Role == neutral.RoleReference {
			images = append(images, ref(in))
		}
	}
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("prompt", r.Prompt)
	path := GenerationsPath
	switch {
	case len(images) == 1 && mediawire.Mark(r.Extra, Name, "images") != "list":
		b.Set("image", images[0])
		path = EditsPath
	case len(images) > 0:
		b.Set("images", images)
		path = EditsPath
	}
	if r.N != nil {
		b.Set("n", *r.N)
	}
	for _, f := range []struct{ name, v string }{{"aspect_ratio", r.AspectRatio}, {"resolution", r.Resolution}, {"quality", r.Quality}} {
		if f.v != "" {
			b.Set(f.name, f.v)
		}
	}
	switch r.Deliver {
	case neutral.DeliverURL:
		b.Set("response_format", "url")
	case neutral.DeliverData:
		b.Set("response_format", "b64_json")
	}
	if r.Deferred {
		b.Set("deferred", true)
	}
	if r.User != "" {
		b.Set("user", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: path, Headers: wire.JSONHeader(), Body: ibody.Bytes(b.Bytes())}, nil
}

// ref renders an input image as {"url"} (a URL or a data URL) or {"file_id"}, with fields it came with.
func ref(in neutral.MediaInput) json.RawMessage {
	var b wirejson.Builder
	if in.Media.FileID != "" {
		b.Set("file_id", in.Media.FileID)
	} else {
		b.Set("url", dataurl.Of(in.Media))
	}
	b.Merge(in.Extra.Of(Name))
	return b.Bytes()
}

func unref(raw json.RawMessage, role neutral.MediaRole) (neutral.MediaInput, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.MediaInput{}, err
	}
	in := neutral.MediaInput{Role: role, Kind: "image"}
	if id := o.String("file_id"); id != "" {
		in.Media = neutral.Media{FileID: id}
	} else {
		u := o.String("url")
		if u == "" {
			u = o.String("image_url")
		}
		in.Media = dataurl.Parse(u)
	}
	mediawire.Keep(&in.Extra, Name, o.Rest())
	return in, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.ImageRequest{Model: o.String("model"), Prompt: o.String("prompt")}
	if raw, ok := o.TakeRaw("image"); ok && string(raw) != "null" {
		in, err := unref(raw, neutral.RoleSource)
		if err != nil {
			return nil, err
		}
		r.Inputs = append(r.Inputs, in)
	}
	var list []json.RawMessage
	if _, err := o.Take("images", &list); err != nil {
		return nil, err
	}
	for _, raw := range list {
		in, err := unref(raw, neutral.RoleSource)
		if err != nil {
			return nil, err
		}
		r.Inputs = append(r.Inputs, in)
	}
	if list != nil {
		mediawire.SetMark(&r.Extra, Name, "images", "list")
	}
	var n int
	if ok, err := o.Take("n", &n); err != nil {
		return nil, err
	} else if ok {
		r.N = &n
	}
	r.AspectRatio, r.Resolution, r.Quality = o.String("aspect_ratio"), o.String("resolution"), o.String("quality")
	switch o.String("response_format") {
	case "url":
		r.Deliver = neutral.DeliverURL
	case "b64_json":
		r.Deliver = neutral.DeliverData
	}
	if _, err := o.Take("deferred", &r.Deferred); err != nil {
		return nil, err
	}
	r.User = o.String("user")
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

// EncodePoll reads a deferred request's state.
func (codec) EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: "GET", Path: pollPrefix + id}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), pollPrefix)
	if !ok || w.Method != http.MethodGet || id == "" || strings.Contains(id, "/") || id == "generations" || id == "edits" {
		return "", false
	}
	return id, true
}

var statuses = map[string]neutral.JobStatus{"pending": neutral.JobPending, "done": neutral.JobCompleted, "failed": neutral.JobFailed}

// DecodeResponse reads the images, a deferred request's id ({"request_id"}), or a poll's answer (202
// while pending; done with data or failed with an error).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.ImageResponse{Origin: Name}
	if id := o.String("request_id"); id != "" {
		r.Job = &neutral.Job{ID: id}
		if st := o.String("status"); st != "" {
			r.Job.Status, r.Job.Detail = statuses[st], st
		}
		if raw, ok := o.TakeRaw("error"); ok {
			r.Job.Error = apierror.Job(Name, raw)
		}
	}
	var data []map[string]json.RawMessage
	if _, err := o.Take("data", &data); err != nil {
		return nil, err
	}
	for _, d := range data {
		do := wirejson.Object(d)
		img := neutral.Image{}
		mime := do.String("mime_type")
		if b64 := do.String("b64_json"); b64 != "" {
			b, err := base64.StdEncoding.DecodeString(b64)
			if err != nil {
				return nil, fmt.Errorf("b64_json: %w", err)
			}
			img.Media = neutral.Media{Data: b}
		}
		img.Media.URL, img.Media.MIMEType = do.String("url"), mime
		if raw, ok := do.TakeRaw("file_output"); ok {
			var fo struct {
				FileID   string `json:"file_id"`
				Filename string `json:"filename"`
			}
			_ = json.Unmarshal(raw, &fo)
			img.Media.FileID, img.Media.Filename = fo.FileID, fo.Filename
			img.Extra.Set(Name, "file_output", raw)
		}
		mediawire.Keep(&img.Extra, Name, do.Rest())
		r.Images = append(r.Images, img)
	}
	if data != nil && len(data) == 0 {
		mediawire.SetMark(&r.Extra, Name, "data", "empty")
	}
	if raw, ok := o.TakeRaw("usage"); ok {
		if r.Usage, err = xaiusage.Read(raw, Name); err != nil {
			return nil, err
		}
		r.Usage.Raw = raw
		if len(r.Images) > 0 {
			r.Usage.Units = map[string]neutral.Decimal{"images_out": neutral.IntDecimal(len(r.Images))}
		}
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
	status := 200
	if j := r.Job; j != nil {
		b.Set("request_id", j.ID)
		if j.Status != "" {
			st := j.Detail
			if st == "" || r.Origin != Name {
				st = map[neutral.JobStatus]string{neutral.JobPending: "pending", neutral.JobRunning: "pending",
					neutral.JobCompleted: "done", neutral.JobFailed: "failed"}[j.Status]
			}
			b.Set("status", st)
			if st == "pending" {
				status = 202
			}
		}
	}
	if len(r.Images) > 0 || mediawire.Mark(r.Extra, Name, "data") == "empty" || r.Job == nil {
		data := []json.RawMessage{}
		for _, img := range r.Images {
			var ib wirejson.Builder
			if img.Media.Data != nil {
				ib.Set("b64_json", base64.StdEncoding.EncodeToString(img.Media.Data))
			}
			if img.Media.URL != "" {
				ib.Set("url", img.Media.URL)
			}
			if img.Media.MIMEType != "" {
				ib.Set("mime_type", img.Media.MIMEType)
			}
			ib.Merge(img.Extra.Of(Name))
			data = append(data, ib.Bytes())
		}
		b.Set("data", data)
	}
	if r.Job != nil && r.Job.Error != nil {
		code := r.Job.Error.Code
		if code == "" {
			code = "internal_error"
		}
		b.Set("error", map[string]string{"code": code, "message": r.Job.Error.Message})
	}
	if r.Usage != nil {
		b.Set("usage", xaiusage.Write(r.Usage, Name))
	}
	b.Merge(r.Extra.Of(Name))
	resp := wire.JSONResponse(b.Bytes())
	resp.Status = status
	return resp, nil
}

// DecodeError reads an error body; xAI documents the statuses but not the body, so the OpenAI shape
// its OpenAI-compatible endpoints use is read, and any other body becomes the message.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}
