// Package videos is the codec of xAI's asynchronous video API, xai.videos: POST videos/generations,
// videos/edits and videos/extensions start a job; GET videos/{request_id} polls it, relative to the base
// URL https://api.x.ai/v1. The finished job carries the video's URL. Sources (checked 2026-11-18):
// https://docs.x.ai/developers/model-capabilities/video/generation ,
// https://docs.x.ai/developers/model-capabilities/video/editing ,
// https://docs.x.ai/developers/model-capabilities/video/extension .
package videos

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/xai/internal/xaiusage"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name           = "xai.videos"
	GenerationPath = "videos/generations"
	EditPath       = "videos/edits"
	ExtensionPath  = "videos/extensions"
	pollPrefix     = "videos/"
)

// Videos is the xAI Videos API (xai.videos).
var Videos = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the xai.videos codec.
type codec struct{}

// DecodeUsage reads a usage object as the poll decoder does (xaiusage.Read; wire.UsageDecoder). The
// video's duration (video_out_seconds) is a count of the answer, not of the object.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := xaiusage.Read(raw, Name)
	return u, "", err
}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

var paths = map[neutral.VideoOperation]string{neutral.VideoGenerate: GenerationPath, "": GenerationPath,
	neutral.VideoEdit: EditPath, neutral.VideoExtend: ExtensionPath}

// field is the body field an input goes in on a path ("" none): video, image and last_frame take one
// input each, keyframes, reference_images and reference_audios a list.
func field(in neutral.MediaInput, generate bool) string {
	switch {
	case in.Role == neutral.RoleSource && in.Kind == "video" && !generate:
		return "video"
	case generate && in.Role == neutral.RoleFirstFrame:
		return "image"
	case generate && in.Role == neutral.RoleLastFrame:
		return "last_frame"
	case generate && in.Role == neutral.RoleKeyframe && in.At != nil:
		return "keyframes"
	case generate && in.Role == neutral.RoleReference && in.Kind == "image":
		return "reference_images"
	case generate && in.Role == neutral.RoleReference && in.Kind == "audio":
		return "reference_audios"
	}
	return ""
}

// CheckRequest reports what keeps a request from being sent as it is to xAI's video API: inputs a path
// takes none of (or one of, where several are given), settings it has no field for, an edit or extension
// without its video, an operation it has no path for; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	if r.Output != nil {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "%s keeps the outputs itself", Name))
	}
	path, ok := paths[r.Operation]
	if !ok {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("xAI has no %s operation", r.Operation)})
		return
	}
	generate := path == GenerationPath
	// the body takes one video, image and last_frame: the last of each is sent
	video, image, last := -1, -1, -1
	for i, in := range r.Inputs {
		switch field(in, generate) {
		case "video":
			video = i
		case "image":
			image = i
		case "last_frame":
			last = i
		}
	}
	for i := range r.Inputs {
		in := &r.Inputs[i]
		switch f := field(*in, generate); f {
		case "":
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "xAI video %s takes no %s %s input", path, in.Kind, in.Role))
			continue
		case "video", "image", "last_frame":
			if i != video && i != image && i != last {
				d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "xAI video %s takes one %s; a later input is sent there", path, f))
				continue
			}
		}
		f := field(*in, generate)
		switch {
		case in.Voice != nil && f != "reference_audios":
			d.Add(wire.Unrep("input_field_unrepresentable", wire.InputPath(i)+".voice", wire.ImpactRemovesSetting, "only a reference audio names a voice"))
		case in.Voice != nil && (in.Media.URL != "" || in.Media.Data != nil || in.Media.FileID != ""):
			d.Add(wire.Unrep("media_field_unrepresentable", wire.InputPath(i)+".media", wire.ImpactRemovesInput, "a voice reference carries the voice id only"))
			continue
		}
		wire.UnsentMedia(d, func() string { return wire.InputPath(i) }, "an xAI video input", &in.Media, "data", "url", "file_id", "mime_type")
	}
	if !generate && video < 0 {
		d.Add(wire.Issue{Code: "source_video_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "an edit or extension needs the source video"})
	}
	if r.Seconds != nil && path == EditPath {
		d.Add(wire.Unrep("field_unrepresentable", "seconds", wire.ImpactRemovesSetting, "a video edit keeps the source's length"))
	}
	if r.User != "" && path == ExtensionPath {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "xAI video %s does not take it", path))
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"aspect_ratio", !generate && r.AspectRatio != ""}, {"audio", !generate && r.Audio != nil}, {"resolution", !generate && r.Resolution != ""},
		{"seed", r.Seed != nil}, {"size", r.Size != ""}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "xAI video %s does not take it", path))
		}
	}
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	path, ok := paths[r.Operation]
	if !ok {
		return nil, fmt.Errorf("%s: unknown operation %q", Name, r.Operation)
	}
	generate := path == GenerationPath
	var b wirejson.Builder
	b.Set("model", r.Model)
	if r.Prompt != "" {
		b.Set("prompt", r.Prompt)
	}
	var keyframes, refImages, refAudios []json.RawMessage
	for _, in := range r.Inputs {
		switch f := field(in, generate); f {
		case "video", "image", "last_frame":
			b.Set(f, ref(in))
		case "keyframes":
			keyframes = append(keyframes, mediawire.JSON(map[string]any{"image": ref(in), "timestamp_s": *in.At}))
		case "reference_images":
			refImages = append(refImages, ref(in))
		case "reference_audios":
			if in.Voice != nil {
				refAudios = append(refAudios, mediawire.JSON(map[string]string{"voice_id": in.Voice.ID}))
			} else {
				refAudios = append(refAudios, ref(in))
			}
		}
	}
	if !generate && !b.Has("video") {
		return nil, fmt.Errorf("%s: an edit or extension needs the source video", Name)
	}
	if keyframes != nil {
		b.Set("keyframes", keyframes)
	}
	if refImages != nil {
		b.Set("reference_images", refImages)
	}
	if refAudios != nil {
		b.Set("reference_audios", refAudios)
	}
	if r.Seconds != nil && path != EditPath {
		field, v := "duration", seconds(*r.Seconds)
		if mediawire.Mark(r.Extra, Name, "duration_field") == "seconds" {
			field = "seconds"
		}
		if mediawire.Mark(r.Extra, Name, "duration_string") == "true" {
			v = mediawire.JSON(string(v))
		}
		b.Set(field, v)
	}
	if generate {
		for _, f := range []struct{ name, v string }{{"aspect_ratio", r.AspectRatio}, {"resolution", r.Resolution}} {
			if f.v != "" {
				b.Set(f.name, f.v)
			}
		}
		if r.Audio != nil {
			b.Set("generate_audio", *r.Audio)
		}
	}
	if r.User != "" && path != ExtensionPath {
		b.Set("user", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: path, Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, nil
}

// seconds writes seconds as a JSON number, whole seconds as an integer.
func seconds(s float64) json.RawMessage {
	return json.RawMessage(strconv.FormatFloat(s, 'f', -1, 64))
}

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

func unref(raw json.RawMessage, role neutral.MediaRole, kind string) (neutral.MediaInput, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.MediaInput{}, err
	}
	in := neutral.MediaInput{Role: role, Kind: kind}
	switch {
	case o["voice_id"] != nil:
		in.Voice = &neutral.VoiceRef{ID: o.String("voice_id"), Origin: Name}
	case o["file_id"] != nil:
		in.Media = neutral.Media{FileID: o.String("file_id")}
	default:
		u := o.String("url")
		if u == "" {
			u = o.String("image_url")
		}
		in.Media = dataurl.Parse(u)
	}
	mediawire.Keep(&in.Extra, Name, o.Rest())
	return in, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Model: o.String("model"), Prompt: o.String("prompt")}
	switch strings.TrimPrefix(w.Path, "/") {
	case EditPath:
		r.Operation = neutral.VideoEdit
	case ExtensionPath:
		r.Operation = neutral.VideoExtend
	case GenerationPath:
		r.Operation = neutral.VideoGenerate
	default:
		return nil, fmt.Errorf("%s: not a video request path: %s", Name, w.Path)
	}
	add := func(field string, role neutral.MediaRole, kind string) error {
		if raw, ok := o.TakeRaw(field); ok && string(raw) != "null" {
			in, err := unref(raw, role, kind)
			if err != nil {
				return fmt.Errorf("%s: %w", field, err)
			}
			r.Inputs = append(r.Inputs, in)
		}
		return nil
	}
	for _, f := range []struct {
		field string
		role  neutral.MediaRole
		kind  string
	}{{"video", neutral.RoleSource, "video"}, {"image", neutral.RoleFirstFrame, "image"}, {"last_frame", neutral.RoleLastFrame, "image"}} {
		if err := add(f.field, f.role, f.kind); err != nil {
			return nil, err
		}
	}
	var kfs []struct {
		Image      json.RawMessage `json:"image"`
		TimestampS float64         `json:"timestamp_s"`
	}
	if _, err := o.Take("keyframes", &kfs); err != nil {
		return nil, err
	}
	for _, k := range kfs {
		in, err := unref(k.Image, neutral.RoleKeyframe, "image")
		if err != nil {
			return nil, err
		}
		at := k.TimestampS
		in.At = &at
		r.Inputs = append(r.Inputs, in)
	}
	for _, f := range []struct{ field, kind string }{{"reference_images", "image"}, {"reference_audios", "audio"}} {
		var list []json.RawMessage
		if _, err := o.Take(f.field, &list); err != nil {
			return nil, err
		}
		for _, raw := range list {
			in, err := unref(raw, neutral.RoleReference, f.kind)
			if err != nil {
				return nil, err
			}
			r.Inputs = append(r.Inputs, in)
		}
	}
	for _, field := range []string{"duration", "seconds"} {
		raw, ok := o.TakeRaw(field)
		if !ok || string(raw) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			raw = json.RawMessage(s) // the API takes "8" as 8
			mediawire.SetMark(&r.Extra, Name, "duration_string", "true")
		}
		v, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		r.Seconds = &v
		if field == "seconds" {
			mediawire.SetMark(&r.Extra, Name, "duration_field", "seconds")
		}
	}
	r.AspectRatio, r.Resolution, r.User = o.String("aspect_ratio"), o.String("resolution"), o.String("user")
	var audio bool
	if ok, err := o.Take("generate_audio", &audio); err != nil {
		return nil, err
	} else if ok {
		r.Audio = &audio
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

func (codec) EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: "GET", Path: pollPrefix + id}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), pollPrefix)
	if !ok || w.Method != http.MethodGet || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

var statuses = map[string]neutral.JobStatus{"pending": neutral.JobPending, "done": neutral.JobCompleted,
	"failed": neutral.JobFailed, "expired": neutral.JobExpired}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "pending", neutral.JobRunning: "pending",
	neutral.JobCompleted: "done", neutral.JobFailed: "failed", neutral.JobExpired: "expired", neutral.JobCancelled: "failed"}

// DecodeResponse reads a job's start ({"request_id"}) or a poll's answer (status, progress, video,
// usage, error); the video's seconds count as the video_out_seconds meter.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	j := &neutral.VideoJob{Origin: Name, Model: o.String("model")}
	j.ID = o.String("request_id")
	if st := o.String("status"); st != "" {
		j.Status, j.Detail = statuses[st], st
	}
	var progress int
	if ok, err := o.Take("progress", &progress); err != nil {
		return nil, err
	} else if ok {
		j.Progress = &progress
		if j.Status == neutral.JobPending && progress > 0 {
			j.Status = neutral.JobRunning
		}
	}
	if raw, ok := o.TakeRaw("error"); ok {
		j.Error = apierror.Job(Name, raw)
	}
	var duration neutral.Decimal    // the video's length as the API wrote it: the video_out_seconds billed
	var badDuration json.RawMessage // a duration that is no number of seconds: unread, kept as it came
	if raw, ok := o.TakeRaw("video"); ok && string(raw) != "null" {
		vo, err := wirejson.Parse(raw)
		if err != nil {
			return nil, err
		}
		v := neutral.Video{Media: neutral.Media{URL: vo.String("url")}}
		if d, ok := vo["duration"]; ok && !jsonscan.IsNull(d) {
			if x, err := neutral.ParseDecimal(string(d)); err != nil || x.Sign() < 0 {
				badDuration = d
			} else {
				delete(vo, "duration")
				duration = x
				secs, _ := duration.Rat().Float64()
				v.Seconds = &secs
			}
		} else {
			delete(vo, "duration")
		}
		mediawire.Keep(&v.Extra, Name, vo.Rest())
		j.Videos = []neutral.Video{v}
	}
	if raw, ok := o.TakeRaw("usage"); ok {
		if j.Usage, err = xaiusage.Read(raw, Name); err != nil {
			return nil, err
		}
		j.Usage.Raw = raw
	}
	if len(j.Videos) == 1 && (duration != "" || badDuration != nil) {
		if j.Usage == nil {
			j.Usage = &neutral.Usage{}
			mediawire.SetMark(&j.Extra, Name, "usage", "-")
		}
		if badDuration != nil {
			j.Usage.AddUnread("video.duration", badDuration, neutral.CountIn(neutral.UsageUnits, "video_out_seconds"))
		} else {
			j.Usage.Units = map[string]neutral.Decimal{"video_out_seconds": duration}
		}
	}
	mediawire.Keep(&j.Extra, Name, o.Rest())
	return j, nil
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
	var b wirejson.Builder
	if j.Status == "" {
		b.Set("request_id", j.ID)
		b.Merge(j.Extra.Of(Name))
		return wire.JSONResponse(b.Bytes()), nil
	}
	st := j.Detail
	if st == "" || j.Origin != Name {
		st = wireStatuses[j.Status]
	}
	b.Set("status", st)
	for _, v := range j.Videos[:min(1, len(j.Videos))] {
		var vb wirejson.Builder
		vb.Set("url", v.Media.URL)
		if v.Seconds != nil {
			vb.Set("duration", seconds(*v.Seconds))
		}
		vb.Merge(v.Extra.Of(Name))
		b.Set("video", json.RawMessage(vb.Bytes()))
	}
	if j.Model != "" {
		b.Set("model", j.Model)
	}
	if j.Progress != nil {
		b.Set("progress", *j.Progress)
	}
	if j.Error != nil {
		code := j.Error.Code
		if code == "" || j.Error.Origin != Name {
			code = "internal_error"
		}
		b.Set("error", map[string]string{"code": code, "message": j.Error.Message})
	}
	if j.Usage != nil && mediawire.Mark(j.Extra, Name, "usage") != "-" {
		b.Set("usage", xaiusage.Write(j.Usage, Name))
	}
	b.Merge(j.Extra.Of(Name))
	return wire.JSONResponse(b.Bytes()), nil
}

// DecodeError reads an error body (see the xai.images codec: the body is not documented).
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}
