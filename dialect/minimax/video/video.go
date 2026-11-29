// Package video is the codec of MiniMax's video generation (Hailuo), minimax.video: POST
// /v1/video_generation starts a task from a prompt, a first frame, first and last frames, or a subject
// reference; GET /v1/query/video_generation?task_id= polls it; a finished task names the video's file
// (file_id), downloaded through MiniMax's files API: NewContent of the minimax.files API with
// that id streams the video.
//
// A finished video is Media.FileID; its width and height stay in the video's Extra. prompt_optimizer,
// fast_pretreatment and callback_url stay in Extra; a subject_reference's type (character) in the
// input's.
//
// Sources (checked 2026-11-18): https://platform.minimax.io/docs/api-reference/video-generation-t2v.md ,
// .../video-generation-i2v.md , .../video-generation-fl2v.md , .../video-generation-s2v.md ,
// .../video-generation-query.md , .../video-generation-download.md (their OpenAPI documents and examples),
// https://platform.minimax.io/docs/guides/video-generation.md .
package video

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "minimax.video"
	// Paths are relative to https://api.minimax.io (https://api.minimax.cn).
	Path      = "v1/video_generation"
	QueryPath = "v1/query/video_generation"
)

// Video is the MiniMax video generation API (minimax.video).
var Video = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the minimax.video codec.
type codec struct{}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

func (codec) Name() string { return Name }

// CheckRequest reports what the video generation body has no place for: an operation other than
// generating (Invalid), input names, inputs other than one first frame, one last frame and reference
// images by URL or data, an output location, and the fields it has none for; and, checking, what the
// catalog says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		d.Add(wire.Issue{Code: "operation_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("MiniMax's video generation only generates (not %s)", r.Operation)})
	}
	wire.UnnamedInputs(d, r.Inputs)
	var first, last bool
	for i, in := range r.Inputs {
		switch inputField(in, first, last) {
		case "first_frame_image":
			first = true
		case "last_frame_image":
			last = true
		case "":
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "MiniMax's video generation takes no %s %s input", in.Kind, in.Role))
		}
	}
	if r.Output != nil {
		d.Add(wire.Unrep("output_unrepresentable", "output", wire.ImpactRemovesSetting, "%s keeps the outputs itself", Name))
	}
	wire.UnsentFields(d, "MiniMax's video generation", r, takes, "output")
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

// takes are the request fields the body carries.
var takes = []string{"model", "operation", "prompt", "inputs", "seconds", "resolution", "extra"}

// inputField is the body field an input goes in, given whether a first and a last frame went already;
// empty for an input the body has no place for.
func inputField(in neutral.MediaInput, first, last bool) string {
	switch {
	case in.Kind != "image" || in.Voice != nil || in.Media.FileID != "":
	case in.Role == neutral.RoleFirstFrame && !first:
		return "first_frame_image"
	case in.Role == neutral.RoleLastFrame && !last:
		return "last_frame_image"
	case in.Role == neutral.RoleReference:
		return "subject_reference"
	}
	return ""
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		return nil, fmt.Errorf("%s: MiniMax's video generation only generates (not %s)", Name, r.Operation)
	}
	var b wirejson.Builder
	b.Set("model", r.Model)
	if r.Prompt != "" {
		b.Set("prompt", r.Prompt)
	}
	var refs []json.RawMessage
	for _, in := range r.Inputs {
		switch f := inputField(in, b.Has("first_frame_image"), b.Has("last_frame_image")); f {
		case "first_frame_image", "last_frame_image":
			b.Set(f, mmwire.Media(in.Media))
		case "subject_reference":
			var rb wirejson.Builder
			rb.Set("type", "character")
			rb.Set("image", []string{mmwire.Media(in.Media)})
			rb.Merge(mediawire.Wire(in.Extra, Name))
			refs = append(refs, rb.Bytes())
		}
	}
	if refs != nil {
		b.Set("subject_reference", refs)
	}
	if r.Seconds != nil {
		b.Set("duration", json.RawMessage(strconv.FormatFloat(*r.Seconds, 'f', -1, 64)))
	}
	if r.Resolution != "" {
		b.Set("resolution", r.Resolution)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(),
		Body: body.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not the video generation path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Model: o.String("model"), Operation: neutral.VideoGenerate, Prompt: o.String("prompt"),
		Resolution: o.String("resolution")}
	for _, f := range []struct {
		field string
		role  neutral.MediaRole
	}{{"first_frame_image", neutral.RoleFirstFrame}, {"last_frame_image", neutral.RoleLastFrame}} {
		if s := o.String(f.field); s != "" {
			r.Inputs = append(r.Inputs, neutral.MediaInput{Role: f.role, Kind: "image", Media: mmwire.ParseMedia(s)})
		}
	}
	var refs []map[string]json.RawMessage
	if _, err := o.Take("subject_reference", &refs); err != nil {
		return nil, fmt.Errorf("subject_reference: %w", err)
	}
	for _, ref := range refs {
		ro := wirejson.Object(ref)
		var images []string
		if _, err := ro.Take("image", &images); err != nil {
			return nil, fmt.Errorf("subject_reference.image: %w", err)
		}
		if len(images) != 1 {
			return nil, fmt.Errorf("%s: a subject reference holds one image, not %d", Name, len(images))
		}
		in := neutral.MediaInput{Role: neutral.RoleReference, Kind: "image", Media: mmwire.ParseMedia(images[0])}
		if t := ro.String("type"); t != "character" {
			in.Extra.Set(Name, "type", mediawire.JSON(t))
		}
		mediawire.Keep(&in.Extra, Name, ro.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	var d float64
	if ok, err := o.Take("duration", &d); err != nil {
		return nil, err
	} else if ok {
		r.Seconds = &d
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
	return mmwire.EncodeQuery(QueryPath, "task_id", id)
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	return mmwire.DecodeQuery(w, QueryPath, "task_id")
}

var statuses = map[string]neutral.JobStatus{"Preparing": neutral.JobPending, "Queueing": neutral.JobPending,
	"Processing": neutral.JobRunning, "Success": neutral.JobCompleted, "Fail": neutral.JobFailed}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "Queueing", neutral.JobRunning: "Processing",
	neutral.JobCompleted: "Success", neutral.JobFailed: "Fail", neutral.JobCancelled: "Fail", neutral.JobExpired: "Fail"}

// DecodeResponse reads a started task ({"task_id", "base_resp"}) or a query's answer (status, file_id,
// video_width, video_height).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	failed := mmwire.Failed(Name, w.Status, o["base_resp"])
	if failed != nil && o.String("status") == "" {
		return nil, failed // the call failed, not a task
	}
	// a task that failed: its state, with the error base_resp gives
	j := &neutral.VideoJob{Origin: Name}
	if failed != nil {
		j.Error = failed
	}
	j.ID = o.String("task_id")
	if st := o.String("status"); st != "" {
		j.Status, j.Detail = statuses[st], st
	}
	if id := o.String("file_id"); id != "" {
		v := neutral.Video{Media: neutral.Media{FileID: id}}
		for _, k := range []string{"video_width", "video_height"} {
			if raw, ok := o.TakeRaw(k); ok {
				v.Extra.Set(Name, k, raw)
			}
		}
		j.Videos = []neutral.Video{v}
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
	b.Set("task_id", j.ID)
	if j.Status != "" {
		st := j.Detail
		if statuses[st] != j.Status {
			st = wireStatuses[j.Status]
		}
		b.Set("status", st)
	}
	for _, v := range j.Videos[:min(1, len(j.Videos))] {
		if v.Media.FileID != "" {
			b.Set("file_id", v.Media.FileID)
		}
		b.Merge(mediawire.Wire(v.Extra, Name))
	}
	x := mediawire.Wire(j.Extra, Name)
	if _, ok := x["base_resp"]; !ok {
		base := mmwire.BaseOf(Name, j.Error)
		if j.Error == nil && j.Status != "" {
			base.StatusMsg = "success"
		}
		b.Set("base_resp", base)
	}
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return mmwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return mmwire.EncodeBase(Name, e) }
