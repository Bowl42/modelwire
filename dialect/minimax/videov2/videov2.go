// Package videov2 is the codec of MiniMax's video generation v2 (MiniMax-H3), minimax.video_v2:
//
//   - POST /v2/video_generation starts a generation task from a content array (one text item, the
//     prompt, and images, videos and audio with their roles: first_frame, last_frame, reference_image,
//     reference_video, reference_audio);
//   - POST /v2/video_regeneration remakes a finished 768P video at 2K, from its base_video and inputs
//     (neutral VideoRegenerate, the base video a RoleSource input) or from source_task_id (kept in Extra);
//   - POST /v2/h3_context_ir runs the prompt enhancement alone (neutral VideoRevisePrompt): the finished
//     task's content is the enhanced prompt (VideoJob.RevisedPrompt);
//   - GET /v2/query/video_generation/{task_id} polls a task: {"task": {...}}, or the task's fields at the
//     top level when the request asked for response_format flat.
//
// DELETE /v2/video_generation/{task_id} cancels or deletes a task, and GET /v2/query/video_generation
// lists them (NewCancel, NewList; see jobs.go); the delete's answer ({"task_id", "action",
// "status"}) decodes as a cancelled job.
//
// Usage: output_seconds is the video_out_seconds meter, input_seconds video_in_seconds, input_image_count
// images_in; prompt_tokens and completion_tokens (the seconds and images converted) are the token counts;
// total_seconds, input_audio_seconds and a total_tokens that is not their sum stay in the usage's Extra.
//
// Sources (checked 2026-11-18): https://platform.minimax.io/docs/api-reference/video-generation-v2-create.md ,
// .../video-generation-v2-query.md , .../video-generation-v2-h3-context-ir.md ,
// .../video-generation-v2-regeneration.md , .../video-generation-v2-delete.md ,
// .../video-generation-v2-list.md (their OpenAPI document and examples),
// https://platform.minimax.io/docs/guides/video-generation.md .
package videov2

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
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "minimax.video_v2"
	// Paths are relative to https://api.minimax.io (https://api.minimax.cn).
	GenerationPath   = "v2/video_generation"
	RegenerationPath = "v2/video_regeneration"
	ContextIRPath    = "v2/h3_context_ir"
	queryPrefix      = "v2/query/video_generation/"
)

// VideoV2 is the MiniMax video generation API v2 (minimax.video_v2).
var VideoV2 = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the minimax.video_v2 codec.
type codec struct{}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

func (codec) Name() string { return Name }

var paths = map[neutral.VideoOperation]string{"": GenerationPath, neutral.VideoGenerate: GenerationPath,
	neutral.VideoRegenerate: RegenerationPath, neutral.VideoRevisePrompt: ContextIRPath}

// roles maps content roles to the neutral role and kind.
var roles = map[string]struct {
	role neutral.MediaRole
	kind string
}{"first_frame": {neutral.RoleFirstFrame, "image"}, "last_frame": {neutral.RoleLastFrame, "image"},
	"reference_image": {neutral.RoleReference, "image"}, "reference_video": {neutral.RoleReference, "video"},
	"reference_audio": {neutral.RoleReference, "audio"}, "base_video": {neutral.RoleSource, "video"}}

func wireRole(in neutral.MediaInput) string {
	for k, v := range roles {
		if v.role == in.Role && v.kind == in.Kind {
			return k
		}
	}
	return ""
}

// CheckRequest reports what the v2 bodies have no place for: an operation they have no path for
// (Invalid), input names, inputs without a content role (a base video only to regenerate, and only
// there), an output location, and the fields they have none for; and, checking, what the catalog says of
// the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	path, ok := paths[r.Operation]
	if !ok {
		d.Add(wire.Issue{Code: "operation_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("MiniMax video v2 has no %s operation", r.Operation)})
	}
	wire.UnnamedInputs(d, r.Inputs)
	for i, in := range r.Inputs {
		if ok && !takesInput(in, path) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "MiniMax video v2 takes no %s %s input here", in.Kind, in.Role))
		}
	}
	if r.Output != nil {
		d.Add(wire.Unrep("output_unrepresentable", "output", wire.ImpactRemovesSetting, "%s keeps the outputs itself", Name))
	}
	wire.UnsentFields(d, "MiniMax video v2", r, takes, "output")
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

// takes are the request fields the bodies carry.
var takes = []string{"model", "operation", "prompt", "inputs", "seconds", "aspect_ratio", "resolution", "audio", "extra"}

// takesInput reports whether an input goes in the content of a request to path: one with a content role,
// a base video only to regenerate.
func takesInput(in neutral.MediaInput, path string) bool {
	role := wireRole(in)
	return role != "" && in.Voice == nil && (role == "base_video") == (path == RegenerationPath)
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	path, ok := paths[r.Operation]
	if !ok {
		return nil, fmt.Errorf("%s: no %s operation", Name, r.Operation)
	}
	var b wirejson.Builder
	b.Set("model", r.Model)
	content := []json.RawMessage{}
	if r.Prompt != "" {
		content = append(content, mediawire.JSON(map[string]string{"type": "text", "text": r.Prompt}))
	}
	for _, in := range r.Inputs {
		if !takesInput(in, path) {
			continue // CheckRequest reports it
		}
		role := wireRole(in)
		field := in.Kind + "_url"
		var ib wirejson.Builder
		ib.Set("type", field)
		ib.Set(field, map[string]string{"url": mmwire.Media(in.Media)})
		if mediawire.Mark(in.Extra, Name, "role") != "-" {
			ib.Set("role", role)
		}
		ib.Merge(mediawire.Wire(in.Extra, Name))
		content = append(content, ib.Bytes())
	}
	if len(content) > 0 {
		b.Set("content", content)
	}
	if r.Resolution != "" {
		b.Set("resolution", r.Resolution)
	}
	if r.Seconds != nil {
		b.Set("duration", json.RawMessage(strconv.FormatFloat(*r.Seconds, 'f', -1, 64)))
	}
	if r.AspectRatio != "" {
		b.Set("ratio", r.AspectRatio)
	}
	if r.Audio != nil {
		b.Set("generate_audio", *r.Audio)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: http.MethodPost, Path: path, Headers: wire.JSONHeader(),
		Body: body.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	r := &neutral.VideoRequest{}
	switch strings.TrimPrefix(w.Path, "/") {
	case GenerationPath, "":
		r.Operation = neutral.VideoGenerate
	case RegenerationPath:
		r.Operation = neutral.VideoRegenerate
	case ContextIRPath:
		r.Operation = neutral.VideoRevisePrompt
	default:
		return nil, fmt.Errorf("%s: not a video v2 path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r.Model, r.Resolution, r.AspectRatio = o.String("model"), o.String("resolution"), o.String("ratio")
	var content []map[string]json.RawMessage
	if _, err := o.Take("content", &content); err != nil {
		return nil, fmt.Errorf("content: %w", err)
	}
	for i, c := range content {
		co := wirejson.Object(c)
		typ := co.String("type")
		if typ == "text" && r.Prompt == "" && i == 0 {
			r.Prompt = co.String("text")
			if len(co) > 0 {
				return nil, fmt.Errorf("%s: a text item with more than its text", Name)
			}
			continue
		}
		kind, ok := strings.CutSuffix(typ, "_url")
		if !ok {
			return nil, fmt.Errorf("%s: content[%d]: type %q is not a media item after the prompt", Name, i, typ)
		}
		var u struct {
			URL string `json:"url"`
		}
		if _, err := co.Take(typ, &u); err != nil {
			return nil, fmt.Errorf("content[%d]: %w", i, err)
		}
		in := neutral.MediaInput{Kind: kind, Media: mmwire.ParseMedia(u.URL)}
		role := co.String("role")
		if role == "" {
			// a single image without a role is the first frame
			in.Role = neutral.RoleFirstFrame
			mediawire.SetMark(&in.Extra, Name, "role", "-")
		} else if x, ok := roles[role]; ok && x.kind == kind {
			in.Role = x.role
		} else {
			return nil, fmt.Errorf("%s: content[%d]: role %q of a %s", Name, i, role, kind)
		}
		mediawire.Keep(&in.Extra, Name, co.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	var d float64
	if ok, err := o.Take("duration", &d); err != nil {
		return nil, err
	} else if ok {
		r.Seconds = &d
	}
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
	return &wire.Outbound{Method: http.MethodGet, Path: queryPrefix + id}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), queryPrefix)
	if !ok || w.Method != http.MethodGet || id == "" || strings.ContainsAny(id, "/?") {
		return "", false
	}
	return id, true
}

var statuses = map[string]neutral.JobStatus{"queued": neutral.JobPending, "running": neutral.JobRunning,
	"succeeded": neutral.JobCompleted, "failed": neutral.JobFailed, "cancelled": neutral.JobCancelled,
	"deleted": neutral.JobCancelled}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "queued", neutral.JobRunning: "running",
	neutral.JobCompleted: "succeeded", neutral.JobFailed: "failed", neutral.JobCancelled: "cancelled", neutral.JobExpired: "failed"}

// meters maps usage fields to the meters they count.
var meters = []struct{ field, meter string }{{"output_seconds", "video_out_seconds"}, {"input_seconds", "video_in_seconds"},
	{"input_image_count", "images_in"}}

// DecodeUsage reads a usage object as the poll decoder does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := readUsage(raw)
	return u, "", err
}

// readUsage reads the usage object: the meters and the token counts (mmwire.TakeTokens). A meter or a
// count that is not one is left out, kept in Extra as it came, and named in Unread, the others read; only
// a usage that is not a JSON object is an error.
func readUsage(raw json.RawMessage) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("usage: %w", err)
	}
	u := &neutral.Usage{}
	for _, m := range meters {
		v, ok := o[m.field]
		if !ok {
			continue
		}
		if jsonscan.IsNull(v) {
			delete(o, m.field)
			continue
		}
		// the meters are integers (https://platform.minimax.io/docs/api-reference/video-generation-v2-query.md,
		// VideoTaskUsage, checked 2026-11-22): a fraction is no count of them
		d, ok := mmwire.Integer(v)
		if !ok {
			u.AddUnread(m.field, v, neutral.CountIn(neutral.UsageUnits, m.meter))
			continue
		}
		if u.Units == nil {
			u.Units = map[string]neutral.Decimal{}
		}
		u.Units[m.meter] = d
		delete(o, m.field)
	}
	mmwire.TakeTokens(o, u, Name, "prompt_tokens", "completion_tokens")
	mediawire.Keep(&u.Extra, Name, o.Rest())
	return u, nil
}

func writeUsage(u *neutral.Usage) json.RawMessage {
	var b wirejson.Builder
	x := mediawire.Wire(u.Extra, Name)
	if v, ok := x["total_seconds"]; ok {
		b.Set("total_seconds", v)
	}
	for _, m := range meters {
		if v, ok := mmwire.Unit(u, m.meter); ok {
			b.Set(m.field, v)
		}
	}
	if v, ok := x["input_audio_seconds"]; ok {
		b.Set("input_audio_seconds", v)
	}
	mmwire.PutTokens(&b, u, x, Name, "prompt_tokens", "completion_tokens")
	b.Merge(x)
	return b.Bytes()
}

// DecodeResponse reads a started task ({"task_id"}), a poll's answer ({"task": {...}} or flat) or a
// delete's ({"task_id", "action", "status"}).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if e := mmwire.Failed(Name, w.Status, o["base_resp"]); e != nil {
		return nil, e
	}
	j := &neutral.VideoJob{Origin: Name}
	t := o
	if raw, ok := o.TakeRaw("task"); ok {
		if t, err = wirejson.Parse(raw); err != nil {
			return nil, fmt.Errorf("task: %w", err)
		}
		mediawire.SetMark(&j.Extra, Name, "form", "nested")
	}
	if id := t.String("id"); id != "" {
		j.ID = id
	} else {
		j.ID = t.String("task_id")
		mediawire.SetMark(&j.Extra, Name, "id", "task_id")
	}
	j.Model = t.String("model")
	if st := t.String("status"); st != "" {
		j.Status, j.Detail = statuses[st], st
	}
	if raw, ok := t.TakeRaw("error"); ok && string(raw) != "null" {
		var e struct{ Code, Message string }
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, fmt.Errorf("error: %w", err)
		}
		n, _ := strconv.Atoi(e.Code)
		j.Error = mmwire.FromCode(Name, 0, n, e.Message)
		j.Error.Code = e.Code
	}
	if raw, ok := t.TakeRaw("content"); ok && string(raw) != "null" {
		co, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("content: %w", err)
		}
		j.RevisedPrompt = co.String("prompt")
		if u := co.String("url"); u != "" {
			v := neutral.Video{Media: neutral.Media{URL: u}}
			var d float64
			if ok, err := t.Take("duration", &d); err != nil {
				return nil, err
			} else if ok {
				v.Seconds = &d
			}
			j.Videos = []neutral.Video{v}
		}
		j.Extra.Set(Name, "@content", mediawire.JSON(co.Rest()))
	}
	if raw, ok := t.TakeRaw("usage"); ok && string(raw) != "null" {
		if j.Usage, err = readUsage(raw); err != nil {
			return nil, err
		}
		if j.Usage != nil {
			j.Usage.Raw = raw
		}
	}
	if mediawire.Mark(j.Extra, Name, "form") == "nested" {
		j.Extra.Set(Name, "@task", mediawire.JSON(t.Rest()))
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
	var t wirejson.Builder
	idField := "id"
	if mediawire.Mark(j.Extra, Name, "id") == "task_id" {
		idField = "task_id"
	}
	t.Set(idField, j.ID)
	if j.Model != "" {
		t.Set("model", j.Model)
	}
	if j.Status != "" {
		st := j.Detail
		if statuses[st] != j.Status {
			st = wireStatuses[j.Status]
		}
		t.Set("status", st)
	}
	if j.Error != nil {
		code := j.Error.Code
		if j.Error.Origin != Name || code == "" {
			code = strconv.Itoa(mmwire.Code(Name, j.Error))
		}
		t.Set("error", map[string]string{"code": code, "message": j.Error.Message})
	}
	if raw, ok := j.Extra.Of(Name)["@task"]; ok {
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(raw, &rest)
		for _, k := range []string{"created_at", "updated_at"} {
			if v, ok := rest[k]; ok {
				t.Set(k, v)
			}
		}
	}
	raw, hasContent := j.Extra.Of(Name)["@content"]
	if hasContent || len(j.Videos) > 0 || j.RevisedPrompt != "" {
		var c wirejson.Builder
		if len(j.Videos) > 0 && j.Videos[0].Media.URL != "" {
			c.Set("url", j.Videos[0].Media.URL)
		}
		if j.RevisedPrompt != "" {
			c.Set("prompt", j.RevisedPrompt)
		}
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(raw, &rest)
		c.Merge(rest)
		t.Set("content", json.RawMessage(c.Bytes()))
	}
	if raw, ok := j.Extra.Of(Name)["@task"]; ok {
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(raw, &rest)
		if v, ok := rest["resolution"]; ok {
			t.Set("resolution", v)
		}
	}
	if len(j.Videos) > 0 && j.Videos[0].Seconds != nil {
		t.Set("duration", json.RawMessage(strconv.FormatFloat(*j.Videos[0].Seconds, 'f', -1, 64)))
	}
	if j.Usage != nil {
		t.Set("usage", writeUsage(j.Usage))
	}
	var b wirejson.Builder
	if mediawire.Mark(j.Extra, Name, "form") == "nested" {
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(j.Extra.Of(Name)["@task"], &rest)
		t.Merge(rest)
		b.Set("task", json.RawMessage(t.Bytes()))
		b.Merge(mediawire.Wire(j.Extra, Name))
		return wire.JSONResponse(b.Bytes()), nil
	}
	t.Merge(mediawire.Wire(j.Extra, Name))
	return wire.JSONResponse(t.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return mmwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return mmwire.EncodeTyped(Name, e) }
