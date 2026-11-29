// Package image2video is the codec of DashScope's asynchronous image-to-video synthesis, dashscope.image2video:
// POST /api/v1/services/aigc/image2video/video-synthesis with X-DashScope-Async: enable starts a task
// (VideoRetalk lip sync, and the portrait and character animation models served on the same path); GET
// /api/v1/tasks/{task_id} polls it. The finished task carries the video's URL (valid 24 hours). Paths
// are relative to the host, as the catalog's DashScope endpoints are.
//
// Read from https://help.aliyun.com/zh/model-studio/videoretalk-api (request, start and poll answers,
// task statuses PRE-PROCESSING and POST-PROCESSING, error codes) and
// https://help.aliyun.com/zh/model-studio/error-code (checked 2026-11-18).
//
// The input fields are flat, one per media: video_url is the source video (the request is an edit),
// audio_url the source (driving) audio, ref_image_url a reference image (the face to match), image_url
// the source image; first_frame_url and last_frame_url are the frames of the keyframe models
// (https://help.aliyun.com/zh/model-studio/legacy-image-to-video-by-first-and-last-frame-api-reference).
// A first frame goes in first_frame_url where the catalog model's request_fields says the model takes it
// (a last frame only then), in image_url otherwise; input.prompt, parameters.resolution, duration (the
// seconds) and seed are written where the model takes them.
// Without a model, a request decoded from this dialect is written as it came. Other input fields (and an
// input field sent empty) and the parameters (video_extension, query_face_threshold) stay in Extra. The answers and the usage are those of video
// synthesis (internal/dsvideo): video_duration counts as video_out_seconds; size, video_ratio and fps
// stay in the usage's Extra.
package image2video

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsvideo"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.image2video"
	Path = "api/v1/services/aigc/image2video/video-synthesis"
)

// Image2Video is the DashScope image-to-video API (dashscope.image2video).
var Image2Video = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the dashscope.image2video codec.
type codec struct{}

// DecodeUsage reads a usage object as the task decoder does (dsvideo.VideoUsage; wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := dsvideo.DecodeVideoUsage(Name, raw)
	return u, "", err
}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// fields are the input fields, each one media of a role.
var fields = []struct {
	field string
	role  neutral.MediaRole
	kind  string
}{
	{"image_url", neutral.RoleSource, "image"}, {"video_url", neutral.RoleSource, "video"},
	{"audio_url", neutral.RoleSource, "audio"}, {"ref_image_url", neutral.RoleReference, "image"},
	{"first_frame_url", neutral.RoleFirstFrame, "image"}, {"last_frame_url", neutral.RoleLastFrame, "image"},
}

// fieldOf is the input field of a media: with frames, the frame fields take the first and last frames;
// without, a first frame is the source image and a last frame has no field.
func fieldOf(in neutral.MediaInput, frames bool) string {
	role := in.Role
	if !frames && role == neutral.RoleFirstFrame && in.Kind == "image" {
		role = neutral.RoleSource
	}
	for _, f := range fields {
		if f.role == role && f.kind == in.Kind && (frames || (f.role != neutral.RoleFirstFrame && f.role != neutral.RoleLastFrame)) {
			return f.field
		}
	}
	return ""
}

// shape is how a request is written for the model (dsapi.Shape): whether the frame fields take the first
// and last frames, whether input.prompt is written, and which parameters.
type shape struct {
	frames, prompt             bool
	resolution, duration, seed bool
}

func shapeOf(r *neutral.VideoRequest, opt wire.EncodeOptions) shape {
	takes := func(field string) bool {
		return dsapi.Shape(opt.Model, r.Extra, Name, "parameters."+field, dsapi.Form{Name: field, Field: "parameters." + field}) == field
	}
	return shape{
		frames: dsapi.Shape(opt.Model, r.Extra, Name, "frame_field", dsapi.Form{Name: "first_frame_url", Field: "input.first_frame_url"},
			dsapi.Form{Name: "image_url", Field: "input.image_url"}) == "first_frame_url",
		prompt:     dsapi.Shape(opt.Model, r.Extra, Name, "prompt", dsapi.Form{Name: "prompt", Field: "input.prompt"}) == "prompt",
		resolution: takes("resolution"), duration: takes("duration"), seed: takes("seed"),
	}
}

// slot is the index in fields of an input field.
func slot(field string) int {
	for i, f := range fields {
		if f.field == field {
			return i
		}
	}
	return -1
}

// CheckRequest reports the inputs no field takes (and those of a field taken already), an extension (the
// API makes a video from the inputs), an edit without the source video, the settings the model is not
// written with, and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	var gone map[int]bool
	if d.Checking() {
		n := len(d.Issues)
		wire.CheckVideo(Name, r, opt, d)
		gone = dsapi.Gone(d, n)
	}
	wire.UnnamedInputs(d, r.Inputs)
	if r.Output != nil {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "%s keeps the outputs itself", Name))
	}
	sh := shapeOf(r, opt)
	var taken [8]bool
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if gone[i] {
			continue
		}
		f := fieldOf(*in, sh.frames)
		switch {
		case f == "":
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "DashScope image-to-video takes no %s %s input", in.Kind, in.Role))
			continue
		case taken[slot(f)]:
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "DashScope image-to-video takes one %s", f))
			continue
		}
		taken[slot(f)] = true
		if dsapi.ByFileID(in) {
			d.Add(wire.Issue{Code: "input_media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: wire.InputPath(i),
				Message: "DashScope takes media by URL or inline data, not by file id"})
			continue
		}
		dsapi.MediaInput(d, Name, i, in, false)
	}
	switch r.Operation {
	case neutral.VideoExtend:
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "operation",
			Message: "DashScope image-to-video does not extend videos; it makes one from the inputs",
			Actions: []wire.Action{wire.Set("as_generate", wire.ImpactChangesGenerationControl, "operation", neutral.VideoGenerate)}})
	case neutral.VideoEdit:
		if !taken[slot("video_url")] {
			d.Add(wire.Issue{Code: "source_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs", Message: "an edit needs the source video"})
		}
	}
	for _, f := range [...]struct {
		path string
		set  bool
	}{{"prompt", r.Prompt != "" && !sh.prompt}, {"seconds", r.Seconds != nil && !sh.duration}, {"aspect_ratio", r.AspectRatio != ""},
		{"resolution", r.Resolution != "" && !sh.resolution}, {"size", r.Size != ""}, {"audio", r.Audio != nil},
		{"seed", r.Seed != nil && !sh.seed}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "DashScope image-to-video does not take it for this model"))
		}
	}
	if r.User != "" {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "DashScope image-to-video takes no end-user id"))
	}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b dsapi.EnvelopeBuilder
	sh := shapeOf(r, opt)
	if r.Prompt != "" && sh.prompt {
		b.Input.Set("prompt", r.Prompt)
	}
	for _, in := range r.Inputs {
		if f := fieldOf(in, sh.frames); f != "" && !b.Input.Has(f) {
			b.Input.Set(f, dataurl.Of(in.Media))
		}
	}
	if r.Operation == neutral.VideoEdit && !b.Input.Has("video_url") {
		return nil, fmt.Errorf("%s: an edit needs the source video", Name)
	}
	if r.Resolution != "" && sh.resolution {
		b.Parameters.Set("resolution", r.Resolution)
	}
	if r.Seconds != nil && sh.duration {
		b.Parameters.Set("duration", dsapi.Number(*r.Seconds, "duration", r.Extra, Name))
	}
	if r.Seed != nil && sh.seed {
		b.Parameters.Set("seed", *r.Seed)
	}
	return &wire.Outbound{Method: "POST", Path: Path,
		Headers: http.Header{wire.HeaderContentType: {"application/json"}, dsapi.AsyncHeader: {dsapi.Enable}},
		Body:    body.Bytes(b.Bytes(r.Model, r.Extra, Name))}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not an image-to-video path: %s", Name, w.Path)
	}
	e, err := dsapi.ParseEnvelope(Name, w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.VideoRequest{Model: e.Model, Operation: neutral.VideoGenerate}
	if p := e.Input.String("prompt"); p != "" {
		delete(e.Input, "prompt")
		r.Prompt = p
		mediawire.SetMark(&r.Extra, Name, "prompt", "prompt")
	}
	if v := e.Parameters.String("resolution"); v != "" {
		delete(e.Parameters, "resolution")
		r.Resolution = v
		mediawire.SetMark(&r.Extra, Name, "parameters.resolution", "resolution")
	}
	if v, ok := dsapi.TakeNumber(e.Parameters, "duration", &r.Extra, Name); ok {
		r.Seconds = &v
		mediawire.SetMark(&r.Extra, Name, "parameters.duration", "duration")
	}
	var seed int64
	if ok, err := e.Parameters.Take("seed", &seed); err != nil {
		return nil, fmt.Errorf("%s: seed: %w", Name, err)
	} else if ok {
		r.Seed = &seed
		mediawire.SetMark(&r.Extra, Name, "parameters.seed", "seed")
	}
	if _, ok := e.Input["first_frame_url"]; ok {
		mediawire.SetMark(&r.Extra, Name, "frame_field", "first_frame_url")
	}
	for _, f := range fields {
		var u string
		if json.Unmarshal(e.Input[f.field], &u) != nil || u == "" {
			continue // absent, empty or not a string: kept as it came
		}
		delete(e.Input, f.field)
		r.Inputs = append(r.Inputs, neutral.MediaInput{Role: f.role, Kind: f.kind, Media: dataurl.Parse(u)})
		if f.field == "video_url" {
			r.Operation = neutral.VideoEdit
		}
	}
	e.Keep(&r.Extra, Name)
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	return peek.Body(w.Body, false)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

func (codec) EncodePoll(id string) *wire.Outbound { return dsapi.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return dsapi.DecodePoll(w) }

// DecodeResponse reads a task's start or a poll's answer.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return dsvideo.Decode(Name, w.Body, dsvideo.Hooks{})
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(j *neutral.VideoJob, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(j, opt)
	if err == nil {
		wire.Unread(c.Name(), j, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(j *neutral.VideoJob, opt wire.ResponseOptions) (*wire.Response, error) {
	return wire.JSONResponse(dsvideo.Encode(Name, j, dsvideo.Hooks{})), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return dsapi.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return dsapi.EncodeError(Name, e) }
