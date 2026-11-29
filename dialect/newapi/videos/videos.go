// Package videos is the codec of new-api's own video task API, newapi.videos, as new-api relays serve it
// under their /v1 base (https://<relay>/v1): POST video/generations starts a task, GET
// video/generations/{task_id} polls it. A relay dialect (README, Relays and local servers): no catalog
// model is served with it. Sources (checked 2026-11-19):
// https://docs.newapi.ai/en/docs/api/ai-model/videos/createvideogeneration ,
// https://docs.newapi.ai/en/docs/api/ai-model/videos/getvideogeneration ,
// https://doc.newapi.pro/en/api/generate-video/ , https://doc.newapi.pro/en/api/query-video/ .
//
// Only the fields those pages show are mapped: model, prompt, image (the first frame, a URL or base64)
// as a RoleFirstFrame input, duration Seconds, width and height (or size, as the pages' examples send
// it) Size, seed Seed, user User; fps, n, response_format and metadata (the upstream model's own
// parameters: negative_prompt, image_tail, aspect_ratio, ...) stay in Extra, sent as they came. What
// the format has no field for (aspect ratio, resolution, audio, last frames, references) is an issue whose
// action removes it: metadata keys are the upstream model's, so the codec cannot choose one.
//
// The answer to a start is {"task_id", "status"} (with id, object, model and created_at on
// doc.newapi.pro); a poll's is {"task_id", "status", "url", "format", "metadata", "error"}. The status
// words are queued, in_progress, completed and failed (docs.newapi.ai), and processing and succeeded
// (doc.newapi.pro); url is the video, with metadata.duration as its Seconds.
package videos

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "newapi.videos"
	// Path is relative to the relay's /v1 base.
	Path = "video/generations"
)

// Videos is the new-api video API (newapi.videos).
var Videos = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the newapi.videos codec.
type codec struct{}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

func number(v float64) json.RawMessage { return json.RawMessage(strconv.FormatFloat(v, 'f', -1, 64)) }

// frameOf is the index of the input image takes: the first first-frame image by URL or bytes; -1 where
// there is none.
func frameOf(in []neutral.MediaInput) int {
	for i, x := range in {
		if x.Role == neutral.RoleFirstFrame && x.Kind == "image" && x.Voice == nil && x.Media.FileID == "" {
			return i
		}
	}
	return -1
}

// CheckRequest reports what keeps a request from being sent as it is in new-api's video format: an
// operation other than generating, inputs other than one first-frame image, settings it has no field
// for; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("new-api's video format generates videos; it has no %s operation", r.Operation)})
	}
	if r.Output != nil {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "%s keeps the outputs itself", Name))
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"aspect_ratio", r.AspectRatio != ""}, {"audio", r.Audio != nil}, {"resolution", r.Resolution != ""}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting,
				"new-api's video format has no field for it (the upstream model's may be sent in metadata)"))
		}
	}
	frame := frameOf(r.Inputs)
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if i != frame {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "new-api's video format takes one first-frame image; this is a %s %s input", in.Kind, in.Role))
			continue
		}
		wire.UnsentMedia(d, func() string { return wire.InputPath(i) }, "new-api's image", &in.Media, "data", "url", "mime_type")
	}
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		return nil, fmt.Errorf("%s: new-api's video format generates videos; it has no %s operation", Name, r.Operation)
	}
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("prompt", r.Prompt)
	if i := frameOf(r.Inputs); i >= 0 {
		in := r.Inputs[i]
		if mediawire.Mark(in.Extra, Name, "base64") == "raw" && in.Media.Data != nil {
			b.Set("image", base64.StdEncoding.EncodeToString(in.Media.Data))
		} else {
			b.Set("image", dataurl.Of(in.Media))
		}
	}
	if r.Seconds != nil {
		b.Set("duration", number(*r.Seconds))
	}
	if r.Size != "" {
		w, h, ok := strings.Cut(r.Size, "x")
		wn, err1 := strconv.Atoi(w)
		hn, err2 := strconv.Atoi(h)
		switch {
		case mediawire.Mark(r.Extra, Name, "size") == "size" || !ok || err1 != nil || err2 != nil:
			b.Set("size", r.Size)
		default:
			b.Set("width", wn)
			b.Set("height", hn)
		}
	}
	if r.Seed != nil {
		b.Set("seed", *r.Seed)
	}
	if r.User != "" {
		b.Set("user", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	if p := strings.Trim(strings.SplitN(w.Path, "?", 2)[0], "/"); p != Path {
		return nil, fmt.Errorf("%s: not a video request path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Model: o.String("model"), Prompt: o.String("prompt"), User: o.String("user"), Operation: neutral.VideoGenerate}
	if s := o.String("image"); s != "" {
		o.TakeRaw("image")
		in := neutral.MediaInput{Role: neutral.RoleFirstFrame, Kind: "image", Media: dataurl.Parse(s)}
		if in.Media.Data == nil && !strings.Contains(s, ":") {
			// bare base64, as the pages allow beside URLs
			if data, err := base64.StdEncoding.DecodeString(s); err == nil {
				in.Media = neutral.Media{Data: data}
				mediawire.SetMark(&in.Extra, Name, "base64", "raw")
			}
		}
		r.Inputs = append(r.Inputs, in)
	}
	var dur float64
	if ok, err := o.Take("duration", &dur); err != nil {
		return nil, fmt.Errorf("%s: duration: %w", Name, err)
	} else if ok {
		r.Seconds = &dur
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
		r.Size = strconv.Itoa(wd) + "x" + strconv.Itoa(ht)
	case okW:
		r.Extra.Set(Name, "width", mediawire.JSON(wd))
	case okH:
		r.Extra.Set(Name, "height", mediawire.JSON(ht))
	}
	if s := o.String("size"); s != "" && r.Size == "" {
		o.TakeRaw("size")
		r.Size = s
		mediawire.SetMark(&r.Extra, Name, "size", "size")
	}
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
	return peek.Body(w.Body, false)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

func (codec) EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: Path + "/" + url.PathEscape(id)}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	p, _, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	id, ok := strings.CutPrefix(p, Path+"/")
	if !ok || w.Method != http.MethodGet || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	id, err := url.PathUnescape(id)
	return id, err == nil
}

var statuses = map[string]neutral.JobStatus{"queued": neutral.JobPending, "in_progress": neutral.JobRunning,
	"processing": neutral.JobRunning, "completed": neutral.JobCompleted, "succeeded": neutral.JobCompleted,
	"failed": neutral.JobFailed}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "queued", neutral.JobRunning: "in_progress",
	neutral.JobCompleted: "completed", neutral.JobFailed: "failed", neutral.JobCancelled: "failed", neutral.JobExpired: "failed"}

// DecodeResponse reads a started task or a poll's answer.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	j := &neutral.VideoJob{Origin: Name, Model: o.String("model")}
	j.ID = o.String("task_id")
	if st := o.String("status"); st != "" {
		j.Status, j.Detail = statuses[st], st
	}
	if raw, ok := o.TakeRaw("error"); ok {
		if string(raw) == "null" {
			mediawire.SetMark(&j.Extra, Name, "error", "null")
		} else {
			j.Error = apierror.Job(Name, raw)
			j.Extra.Set(Name, "@error", raw) // written back as it came (a numeric code)
		}
	}
	if u := o.String("url"); u != "" {
		o.TakeRaw("url")
		v := neutral.Video{Media: neutral.Media{URL: u}}
		if raw, ok := o.TakeRaw("metadata"); ok {
			md, err := wirejson.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("%s: metadata: %w", Name, err)
			}
			var d float64
			if ok, err := md.Take("duration", &d); err != nil {
				return nil, fmt.Errorf("%s: metadata.duration: %w", Name, err)
			} else if ok {
				v.Seconds = &d
			}
			j.Extra.Set(Name, "metadata", mediawire.JSON(md.Rest()))
		}
		j.Videos = []neutral.Video{v}
	}
	mediawire.Keep(&j.Extra, Name, o.Rest())
	return j, nil
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(j *neutral.VideoJob, opt wire.ResponseOptions) (*wire.Response, error) {
	var b wirejson.Builder
	b.Set("task_id", j.ID)
	st := j.Detail
	if st == "" || j.Origin != Name {
		st = wireStatuses[j.Status]
	}
	if st != "" {
		b.Set("status", st)
	}
	if j.Model != "" {
		b.Set("model", j.Model)
	}
	switch {
	case j.Error != nil && j.Error.Origin == Name && j.Extra.Of(Name)["@error"] != nil:
		b.Set("error", j.Extra.Of(Name)["@error"])
	case j.Error != nil:
		code := j.Error.Code
		if code == "" || j.Error.Origin != Name {
			code = "internal_error"
		}
		b.Set("error", map[string]string{"code": code, "message": j.Error.Message})
	case mediawire.Mark(j.Extra, Name, "error") == "null":
		b.Set("error", nil)
	}
	x := mediawire.Wire(j.Extra, Name)
	if x == nil {
		x = map[string]json.RawMessage{}
	}
	if len(j.Videos) > 0 {
		v := j.Videos[0]
		b.Set("url", v.Media.URL)
		if v.Seconds != nil {
			md := map[string]json.RawMessage{}
			_ = json.Unmarshal(x["metadata"], &md)
			md["duration"] = number(*v.Seconds)
			x["metadata"] = mediawire.JSON(md)
		}
	}
	b.Merge(x)
	w := wire.JSONResponse(b.Bytes())
	wire.Unread(c.Name(), j, w, c.DecodeResponse, opt)
	return w, nil
}

// DecodeError reads {"error": {"message", "type", "param", "code"}}, or the flat form doc.newapi.pro
// shows.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}
