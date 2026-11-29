// Package videosynthesis is the codec of DashScope's asynchronous video synthesis, dashscope.video_synthesis:
// POST /api/v1/services/aigc/video-generation/video-synthesis with X-DashScope-Async: enable starts a
// task; GET /api/v1/tasks/{task_id} polls it. The finished task carries the video's URL (valid 24 hours).
//
// Read from Alibaba Cloud Model Studio's pages (checked 2026-11-18):
//   - https://help.aliyun.com/zh/model-studio/happyhorse-text-to-video-api-reference (request, start and
//     poll responses, usage)
//   - https://help.aliyun.com/zh/model-studio/happyhorse-image-to-video-api-reference,
//     https://help.aliyun.com/zh/model-studio/happyhorse-reference-to-video-api-reference and
//     https://help.aliyun.com/zh/model-studio/happyhorse-video-edit-api-reference (input.media types
//     first_frame, reference_image, video)
//   - https://help.aliyun.com/zh/model-studio/image-to-video-general-api-reference (wan2.7: first_frame,
//     last_frame, driving_audio, first_clip) and
//     https://help.aliyun.com/zh/model-studio/wan-video-to-video-api-reference (reference_image,
//     reference_video, reference_voice)
//   - https://help.aliyun.com/zh/model-studio/text-to-video-guide and
//     https://help.aliyun.com/zh/model-studio/image-to-video-guide (wan2.6 and earlier: input.img_url,
//     input.audio_url, input.reference_urls, parameters.size as W*H, audio, shot_type)
//
// Inputs map to input.media items by role: first_frame and last_frame images; the source video is "video"
// for an edit and "first_clip" for an extension; a source audio is "driving_audio"; references are
// reference_image and reference_video (an item's reference_voice stays in its Extra). Older models take
// the input fields img_url (or first_frame_url), last_frame_url, audio_url and reference_urls instead:
// the form is the one whose field (input.media, input.img_url, input.first_frame_url, ...) the catalog
// model's request_fields says the model takes; without a model, a request decoded from this dialect is
// written back in the form it came in, and any other in input.media. Usage: output_video_duration (video_duration on
// older models) counts as video_out_seconds, input_video_duration as video_in_seconds, video_count as
// videos_out; duration (the billed total), SR and ratio stay in the usage's Extra.
package videosynthesis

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
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "dashscope.video_synthesis"
	Path = "api/v1/services/aigc/video-generation/video-synthesis"
)

// VideoSynthesis is the DashScope video synthesis API (dashscope.video_synthesis).
var VideoSynthesis = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the dashscope.video_synthesis codec.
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

type mediaType struct {
	role neutral.MediaRole
	kind string
}

var mediaTypes = map[string]mediaType{
	"first_frame": {neutral.RoleFirstFrame, "image"}, "last_frame": {neutral.RoleLastFrame, "image"},
	"driving_audio": {neutral.RoleSource, "audio"}, "first_clip": {neutral.RoleSource, "video"},
	"video": {neutral.RoleSource, "video"}, "reference_image": {neutral.RoleReference, "image"},
	"reference_video": {neutral.RoleReference, "video"},
}

func wireType(in neutral.MediaInput, op neutral.VideoOperation) string {
	switch {
	case in.Role == neutral.RoleFirstFrame && in.Kind == "image":
		return "first_frame"
	case in.Role == neutral.RoleLastFrame && in.Kind == "image":
		return "last_frame"
	case in.Role == neutral.RoleSource && in.Kind == "audio":
		return "driving_audio"
	case in.Role == neutral.RoleSource && in.Kind == "video" && op == neutral.VideoEdit:
		return "video"
	case in.Role == neutral.RoleSource && in.Kind == "video" && op == neutral.VideoExtend:
		return "first_clip"
	case in.Role == neutral.RoleReference && (in.Kind == "image" || in.Kind == "video"):
		return "reference_" + in.Kind
	}
	return ""
}

// fieldsForm reports whether the model takes the older input fields rather than input.media, and which
// field takes the first frame.
func fieldsForm(r *neutral.VideoRequest, opt wire.EncodeOptions) (fields bool, frameField string) {
	fields = dsapi.Shape(opt.Model, r.Extra, Name, "inputs", dsapi.Form{Name: "media", Field: "input.media"},
		dsapi.Form{Name: "fields", Field: "input.img_url"}, dsapi.Form{Name: "fields", Field: "input.first_frame_url"},
		dsapi.Form{Name: "fields", Field: "input.reference_urls"}, dsapi.Form{Name: "fields", Field: "input.audio_url"}) == "fields"
	if !fields {
		return false, ""
	}
	return true, dsapi.Shape(opt.Model, r.Extra, Name, "frame_field", dsapi.Form{Name: "img_url", Field: "input.img_url"},
		dsapi.Form{Name: "first_frame_url", Field: "input.first_frame_url"})
}

// olderField reports whether the older input fields take a media type.
func olderField(t string) bool {
	switch t {
	case "first_frame", "last_frame", "driving_audio", "reference_image", "reference_video":
		return true
	}
	return false
}

// CheckRequest reports the inputs no media type takes for the operation (or no older input field), an
// edit or extension without the source video, the output location (the API keeps the outputs), and,
// checking, what the catalog says of the model.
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
	fields, _ := fieldsForm(r, opt)
	hasSource := false
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if gone[i] {
			continue
		}
		t := wireType(*in, r.Operation)
		if t == "" {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "DashScope video synthesis takes no %s %s input for %s", in.Kind, in.Role, op(r.Operation)))
			continue
		}
		hasSource = hasSource || t == "video" || t == "first_clip"
		if fields && !olderField(t) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "the older input fields take no %s", t))
			continue
		}
		if dsapi.ByFileID(in) {
			d.Add(wire.Issue{Code: "input_media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: wire.InputPath(i),
				Message: "DashScope takes media by URL or inline data, not by file id"})
			continue
		}
		dsapi.MediaInput(d, Name, i, in, !fields)
	}
	if (r.Operation == neutral.VideoEdit || r.Operation == neutral.VideoExtend) && !hasSource {
		d.Add(wire.Issue{Code: "source_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs", Message: fmt.Sprintf("an %s needs the source video", r.Operation)})
	}
	if r.User != "" {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "DashScope video synthesis takes no end-user id"))
	}
}

// EncodeRequest renders the request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b dsapi.EnvelopeBuilder
	if r.Prompt != "" {
		b.Input.Set("prompt", r.Prompt)
	}
	fields, frameField := fieldsForm(r, opt)
	var media, refs []json.RawMessage
	hasSource := false
	for _, in := range r.Inputs {
		t := wireType(in, r.Operation)
		if t == "" {
			continue
		}
		hasSource = hasSource || t == "video" || t == "first_clip"
		u := dataurl.Of(in.Media)
		if fields {
			switch t {
			case "first_frame":
				field := "img_url"
				if frameField == "first_frame_url" {
					field = "first_frame_url"
				}
				b.Input.Set(field, u)
			case "last_frame":
				b.Input.Set("last_frame_url", u)
			case "driving_audio":
				b.Input.Set("audio_url", u)
			case "reference_image", "reference_video":
				refs = append(refs, mediawire.JSON(u))
			}
			continue
		}
		var mb wirejson.Builder
		mb.Set("type", t)
		mb.Set("url", u)
		mb.Merge(in.Extra.Of(Name))
		media = append(media, mb.Bytes())
	}
	if (r.Operation == neutral.VideoEdit || r.Operation == neutral.VideoExtend) && !hasSource {
		return nil, fmt.Errorf("%s: an %s needs the source video", Name, r.Operation)
	}
	if media != nil {
		b.Input.Set("media", media)
	}
	if refs != nil {
		b.Input.Set("reference_urls", refs)
	}
	if r.Resolution != "" {
		b.Parameters.Set("resolution", r.Resolution)
	}
	if r.AspectRatio != "" {
		b.Parameters.Set("ratio", r.AspectRatio)
	}
	if r.Size != "" {
		b.Parameters.Set("size", strings.Replace(r.Size, "x", "*", 1))
	}
	if r.Seconds != nil {
		b.Parameters.Set("duration", dsapi.Number(*r.Seconds, "duration", r.Extra, Name))
	}
	if r.Audio != nil {
		b.Parameters.Set("audio", *r.Audio)
	}
	if r.Seed != nil {
		b.Parameters.Set("seed", *r.Seed)
	}
	return &wire.Outbound{Method: "POST", Path: Path,
		Headers: http.Header{wire.HeaderContentType: {"application/json"}, dsapi.AsyncHeader: {dsapi.Enable}},
		Body:    body.Bytes(b.Bytes(r.Model, r.Extra, Name))}, nil
}

func op(o neutral.VideoOperation) string {
	if o == "" {
		return string(neutral.VideoGenerate)
	}
	return string(o)
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not a video synthesis path: %s", Name, w.Path)
	}
	e, err := dsapi.ParseEnvelope(Name, w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.VideoRequest{Model: e.Model, Prompt: e.Input.String("prompt"), Operation: neutral.VideoGenerate}
	var media []json.RawMessage
	if _, err := e.Input.Take("media", &media); err != nil {
		return nil, fmt.Errorf("%s: media: %w", Name, err)
	}
	for _, raw := range media {
		o, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: media: %w", Name, err)
		}
		t := o.String("type")
		mt, ok := mediaTypes[t]
		if !ok {
			return nil, fmt.Errorf("%s: unknown media type %q", Name, t)
		}
		switch t {
		case "video":
			r.Operation = neutral.VideoEdit
		case "first_clip":
			r.Operation = neutral.VideoExtend
		}
		in := neutral.MediaInput{Role: mt.role, Kind: mt.kind, Media: dataurl.Parse(o.String("url"))}
		mediawire.Keep(&in.Extra, Name, o.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	field := func(name string, role neutral.MediaRole, kind string) {
		if u := e.Input.String(name); u != "" {
			r.Inputs = append(r.Inputs, neutral.MediaInput{Role: role, Kind: kind, Media: dataurl.Parse(u)})
			mediawire.SetMark(&r.Extra, Name, "inputs", "fields")
		}
	}
	field("img_url", neutral.RoleFirstFrame, "image")
	if _, ok := e.Input["first_frame_url"]; ok {
		mediawire.SetMark(&r.Extra, Name, "frame_field", "first_frame_url")
	}
	field("first_frame_url", neutral.RoleFirstFrame, "image")
	field("last_frame_url", neutral.RoleLastFrame, "image")
	field("audio_url", neutral.RoleSource, "audio")
	var refs []string
	if _, err := e.Input.Take("reference_urls", &refs); err != nil {
		return nil, fmt.Errorf("%s: reference_urls: %w", Name, err)
	}
	for _, u := range refs {
		kind := "image"
		if l := strings.ToLower(strings.SplitN(u, "?", 2)[0]); strings.HasSuffix(l, ".mp4") || strings.HasSuffix(l, ".mov") {
			kind = "video"
		}
		r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.RoleReference, Kind: kind, Media: dataurl.Parse(u)})
		mediawire.SetMark(&r.Extra, Name, "inputs", "fields")
	}
	r.Resolution, r.AspectRatio = e.Parameters.String("resolution"), e.Parameters.String("ratio")
	if s := e.Parameters.String("size"); s != "" {
		r.Size = strings.Replace(s, "*", "x", 1)
	}
	if v, ok := dsapi.TakeNumber(e.Parameters, "duration", &r.Extra, Name); ok {
		r.Seconds = &v
	}
	var audio bool
	if ok, err := e.Parameters.Take("audio", &audio); err != nil {
		return nil, err
	} else if ok {
		r.Audio = &audio
	}
	var seed int64
	if ok, err := e.Parameters.Take("seed", &seed); err != nil {
		return nil, err
	} else if ok {
		r.Seed = &seed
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
