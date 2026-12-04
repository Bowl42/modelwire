// Package tasks is the codec of Volcano Engine Ark (and BytePlus ModelArk) content generation tasks,
// ark.tasks: POST /api/v3/contents/generations/tasks starts a video task (Seedance) and answers {"id"};
// GET /api/v3/contents/generations/tasks/{id} polls it. The finished task carries content.video_url (and
// last_frame_url).
//
// Wire format read from Ark's own reference (checked 2026-11-18):
//   - https://docs.volcengine.com/docs/zh/ark/create-video-generation-task-api.md and
//     https://docs.volcengine.com/docs/zh/ark/get-video-generation-task-api.md (video tasks)
//   - https://docs.volcengine.com/docs/zh/ark/error-codes.md (error body and codes; a failed task's
//     error.code carries them, and internal/arkerr gives its reason, checked 2026-11-20)
//   - https://docs.byteplus.com/en/docs/ModelArk/1520757 (BytePlus ModelArk, the same API)
//
// Listing tasks (GET with filter and page query) and cancelling or deleting one (DELETE on the task's
// path) are served: NewList and ReadJobs, NewCancel and ReadCancelled (jobs.go).
//
// Mapping of the request's content items:
//   - the text item is Prompt;
//   - image_url with role first_frame, last_frame or reference_image is a first-frame, last-frame or
//     reference image input; one without a role is a RoleSource image (the image an image-to-video task
//     works from);
//   - video_url (reference_video) and audio_url (reference_audio) are reference inputs; with
//     omni_reference_task_type edit or extend (Operation edit, extend) the first video is the source;
//   - a draft_task item (the draft video a final one is made from) is a RoleSource video input without
//     media, the item kept in its Extra.
//
// resolution is Resolution, ratio AspectRatio, duration Seconds (-1, "the model chooses", AutoSeconds),
// generate_audio Audio, seed Seed, safety_identifier User; the rest (frames, watermark,
// output_format, camera_fixed, return_last_frame, draft, service_tier, callback_url,
// execution_expires_after, priority, tools, reasoning_effort) stays in
// Extra. The poll's status words map to job states (queued pending, succeeded completed, ...);
// content.video_url is the video, with the task's duration as its Seconds and last_frame_url in its
// Extra. usage.completion_tokens is the video_tokens meter (Units), not OutputTokens: the get-task reference
// (checked 2026-11-19) calls it the tokens the model consumed generating the video, the basis of billing,
// with input tokens 0 and total_tokens = completion_tokens, and the catalog prices
// Seedance by video_tokens (registry: "Tokens a video generation bills, counted by the publisher's
// formula"); tool_usage.web_search is the web_search tool use.
//
// codec bookkeeping in Extra (never sent): "@text" the index of the text item when it is not first;
// "@content" "-" when the poll had no content object. A usage whose total_tokens came as null is marked
// in its Marks (usageNoTotalTokens).
package tasks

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
	"github.com/Bowl42/modelwire/dialect/ark/internal/arkerr"
	"github.com/Bowl42/modelwire/dialect/ark/internal/arkusage"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Paths are relative to the base URL Ark documents for its SDKs, https://ark.cn-beijing.volces.com/api/v3
// (BytePlus: https://ark.ap-southeast.bytepluses.com/api/v3).
const (
	Name = "ark.tasks"
	Path = "contents/generations/tasks"
)

// Tasks is the Ark content generation tasks API (ark.tasks).
var Tasks = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the ark.tasks codec.
type codec struct{}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

// usageNoTotalTokens is the mark (neutral.Usage.Marks, of Name) of a usage whose total_tokens came as
// null: not written again as a sum.
const usageNoTotalTokens uint32 = 1

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// AutoSeconds: duration -1 lets the model choose the length
// (https://docs.volcengine.com/docs/zh/ark/create-video-generation-task-api.md; wire.AutoSeconds).
func (codec) AutoSeconds() {}

var roles = map[neutral.MediaRole]string{neutral.RoleFirstFrame: "first_frame", neutral.RoleLastFrame: "last_frame"}

// itemOf is the content item an input goes as: its type and role; typ "" where Ark takes no such input
// (or none without media), "draft_task" for a draft task item.
func itemOf(in neutral.MediaInput) (typ, role string) {
	if _, ok := in.Extra.Of(Name)["draft_task"]; ok {
		return "draft_task", ""
	}
	switch {
	case dataurl.Of(in.Media) == "":
		return "", ""
	case in.Kind == "image" && in.Role == neutral.RoleSource:
		return "image_url", ""
	case in.Kind == "image" && roles[in.Role] != "":
		return "image_url", roles[in.Role]
	case in.Kind == "image" && in.Role == neutral.RoleReference:
		return "image_url", "reference_image"
	case in.Kind == "video" && (in.Role == neutral.RoleReference || in.Role == neutral.RoleSource):
		return "video_url", "reference_video"
	case in.Kind == "audio" && in.Role == neutral.RoleReference && in.Voice == nil:
		return "audio_url", "reference_audio"
	}
	return "", ""
}

// CheckRequest reports what keeps a request from being sent as it is to Ark content generation
// (https://docs.volcengine.com/docs/zh/ark/create-video-generation-task-api.md, checked 2026-11-18):
// inputs it takes no such way, what a reference_video reads back as, input names, an output location, a
// size, an unknown operation, what other dialects keep in Extra; and, checking, what the catalog says of
// the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	if r.Output != nil {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "%s keeps the outputs itself; it takes no output location", Name))
	}
	videoSeen := false
	for i := range r.Inputs {
		in := &r.Inputs[i]
		typ, _ := itemOf(*in)
		switch typ {
		case "draft_task":
			continue
		case "":
			if dataurl.Of(in.Media) == "" {
				d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "Ark takes inputs by URL or data"))
			} else {
				d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "Ark content generation takes no %s %s input", in.Kind, in.Role))
			}
			continue
		case "video_url":
			// the first video of an edit or extension reads back as its source, the others as references
			as := neutral.RoleReference
			if (r.Operation == neutral.VideoEdit || r.Operation == neutral.VideoExtend) && !videoSeen {
				as = neutral.RoleSource
			}
			videoSeen = true
			if in.Role != as {
				wire.RoleAs(d, wire.InputPath(i), *in, as, "a reference_video")
			}
		}
		at := func() string { return wire.InputPath(i) }
		if in.Media.URL != "" {
			wire.UnsentMedia(d, at, "an Ark content item", &r.Inputs[i].Media, "url")
		} else {
			wire.UnsentMedia(d, at, "an Ark content item", &r.Inputs[i].Media, "data", "mime_type")
		}
	}
	switch r.Operation {
	case "", neutral.VideoGenerate, neutral.VideoEdit, neutral.VideoExtend:
	default:
		d.Add(wire.Issue{Code: "operation_unknown", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("unknown operation %q", r.Operation)})
	}
	if r.Size != "" {
		d.Add(wire.Unrep("field_unrepresentable", "size", wire.ImpactRemovesSetting, "Ark takes resolution and ratio, not a size"))
	}
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	b.Set("model", r.Model)
	var content []json.RawMessage
	for _, in := range r.Inputs {
		extra := mediawire.Wire(in.Extra, Name)
		typ, role := itemOf(in)
		switch typ {
		case "":
			continue
		case "draft_task":
			var ib wirejson.Builder
			ib.Set("type", "draft_task")
			ib.Merge(extra)
			content = append(content, ib.Bytes())
			continue
		}
		var mb wirejson.Builder
		mb.Set("url", dataurl.Of(in.Media))
		var inner map[string]json.RawMessage
		if raw, ok := in.Extra.Of(Name)["@media"]; ok {
			_ = json.Unmarshal(raw, &inner)
		}
		mb.Merge(inner)
		var ib wirejson.Builder
		ib.Set("type", typ)
		ib.Set(typ, json.RawMessage(mb.Bytes()))
		if role != "" {
			ib.Set("role", role)
		}
		ib.Merge(extra)
		content = append(content, ib.Bytes())
	}
	if r.Prompt != "" {
		text := mediawire.JSON(map[string]string{"type": "text", "text": r.Prompt})
		at := 0
		if s := mediawire.Mark(r.Extra, Name, "text"); s != "" {
			at, _ = strconv.Atoi(s)
		}
		at = min(at, len(content))
		content = append(content[:at], append([]json.RawMessage{text}, content[at:]...)...)
	}
	if content == nil {
		content = []json.RawMessage{}
	}
	b.Set("content", content)
	switch r.Operation {
	case neutral.VideoEdit, neutral.VideoExtend:
		b.Set("omni_reference_task_type", string(r.Operation))
	case "", neutral.VideoGenerate:
	default:
		return nil, fmt.Errorf("%s: unknown operation %q", Name, r.Operation)
	}
	if r.Resolution != "" {
		b.Set("resolution", r.Resolution)
	}
	if r.AspectRatio != "" {
		b.Set("ratio", r.AspectRatio)
	}
	if r.Seconds != nil {
		b.Set("duration", json.RawMessage(strconv.FormatFloat(*r.Seconds, 'f', -1, 64)))
	} else if r.AutoSeconds {
		b.Set("duration", json.RawMessage("-1"))
	}
	if r.Audio != nil {
		b.Set("generate_audio", *r.Audio)
	}
	if r.Seed != nil {
		b.Set("seed", *r.Seed)
	}
	if r.User != "" {
		b.Set("safety_identifier", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(),
		Body: body.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path {
		return nil, fmt.Errorf("%s: not a task request path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Model: o.String("model")}
	if op := unquote(o["omni_reference_task_type"]); op == "edit" || op == "extend" {
		o.String("omni_reference_task_type")
		r.Operation = neutral.VideoOperation(op)
	}
	var content []json.RawMessage
	if _, err := o.Take("content", &content); err != nil {
		return nil, fmt.Errorf("%s: content: %w", Name, err)
	}
	source := r.Operation != ""
	for i, raw := range content {
		item, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: content[%d]: %w", Name, i, err)
		}
		typ := item.String("type")
		if typ == "text" {
			if r.Prompt != "" {
				return nil, fmt.Errorf("%s: more than one text item", Name)
			}
			r.Prompt = item.String("text")
			if len(r.Inputs) > 0 {
				mediawire.SetMark(&r.Extra, Name, "text", strconv.Itoa(len(r.Inputs)))
			}
			if rest := item.Rest(); rest != nil {
				return nil, fmt.Errorf("%s: content[%d]: text item with other fields", Name, i)
			}
			continue
		}
		in := neutral.MediaInput{}
		role := item.String("role")
		switch typ {
		case "image_url":
			in.Kind = "image"
			switch role {
			case "":
				in.Role = neutral.RoleSource
			case "first_frame":
				in.Role = neutral.RoleFirstFrame
			case "last_frame":
				in.Role = neutral.RoleLastFrame
			case "reference_image":
				in.Role = neutral.RoleReference
			default:
				return nil, fmt.Errorf("%s: content[%d]: unknown image role %q", Name, i, role)
			}
		case "video_url", "audio_url":
			in.Kind, in.Role = strings.TrimSuffix(typ, "_url"), neutral.RoleReference
			if typ == "video_url" && source {
				in.Role, source = neutral.RoleSource, false
			}
			if want := "reference_" + in.Kind; role != want {
				return nil, fmt.Errorf("%s: content[%d]: role %q, want %s", Name, i, role, want)
			}
		case "draft_task":
			in.Kind, in.Role = "video", neutral.RoleSource
			mediawire.Keep(&in.Extra, Name, item.Rest())
			r.Inputs = append(r.Inputs, in)
			continue
		default:
			return nil, fmt.Errorf("%s: content[%d]: unknown type %q", Name, i, typ)
		}
		inner, err := wirejson.Parse(item[typ])
		if err != nil {
			return nil, fmt.Errorf("%s: content[%d].%s: %w", Name, i, typ, err)
		}
		delete(item, typ)
		in.Media = dataurl.Parse(inner.String("url"))
		if rest := inner.Rest(); rest != nil {
			in.Extra.Set(Name, "@media", mediawire.JSON(rest))
		}
		mediawire.Keep(&in.Extra, Name, item.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	r.Resolution, r.AspectRatio, r.User = o.String("resolution"), o.String("ratio"), o.String("safety_identifier")
	if raw, ok := o["duration"]; ok {
		var s float64
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("%s: duration: %w", Name, err)
		}
		if s == -1 {
			r.AutoSeconds = true
		} else {
			r.Seconds = &s
		}
		delete(o, "duration")
	}
	var audio *bool
	if _, err := o.Take("generate_audio", &audio); err != nil {
		return nil, err
	}
	r.Audio = audio
	var seed *int64
	if _, err := o.Take("seed", &seed); err != nil {
		return nil, err
	}
	r.Seed = seed
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func unquote(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	return peek.Body(w.Body, false)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, false)
}

func (codec) EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: Path + "/" + id}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), Path+"/")
	if !ok || w.Method != http.MethodGet || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// ---------------------------------------------------------------- responses

var statuses = map[string]neutral.JobStatus{"queued": neutral.JobPending, "running": neutral.JobRunning,
	"succeeded": neutral.JobCompleted, "failed": neutral.JobFailed, "cancelled": neutral.JobCancelled,
	"expired": neutral.JobExpired}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "queued", neutral.JobRunning: "running",
	neutral.JobCompleted: "succeeded", neutral.JobFailed: "failed", neutral.JobCancelled: "cancelled",
	neutral.JobExpired: "expired"}

var _ wire.JobStarts = codec{}

// JobStart reads the id and status of the answer starting a task (wire.JobStart).
func (codec) JobStart(body []byte) (*neutral.Job, error) { return wire.JobStart(Name, body, statuses) }

// DecodeResponse reads a task's start ({"id"}) or a poll's answer.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	j := &neutral.VideoJob{Origin: Name, Model: o.String("model")}
	j.ID = o.String("id")
	if st := o.String("status"); st != "" {
		s, ok := statuses[st]
		if !ok {
			return nil, fmt.Errorf("%s: unknown status %q", Name, st)
		}
		j.Status, j.Detail = s, st
	}
	if raw, ok := o.TakeRaw("error"); ok {
		j.Error = arkerr.Job(Name, raw)
	}
	if raw, ok := o.TakeRaw("content"); ok && string(raw) != "null" {
		co, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: content: %w", Name, err)
		}
		if u := co.String("video_url"); u != "" {
			v := neutral.Video{Media: neutral.Media{URL: u}}
			if raw, ok := o["duration"]; ok {
				var s float64
				if json.Unmarshal(raw, &s) == nil && s >= 0 {
					delete(o, "duration")
					v.Seconds = &s
				}
			}
			if lf, ok := co.TakeRaw("last_frame_url"); ok {
				v.Extra.Set(Name, "last_frame_url", lf)
			}
			j.Videos = []neutral.Video{v}
		}
		if rest := co.Rest(); rest != nil {
			j.Extra.Set(Name, "@content", mediawire.JSON(rest))
		}
	} else if j.Status != "" {
		mediawire.SetMark(&j.Extra, Name, "content", "-")
	}
	if raw, ok := o.TakeRaw("usage"); ok && string(raw) != "null" {
		if j.Usage, err = readUsage(raw); err != nil {
			return nil, err
		}
		if j.Usage != nil {
			j.Usage.Raw = raw
		}
	}
	mediawire.Keep(&j.Extra, Name, o.Rest())
	return j, nil
}

// DecodeUsage reads a usage object as the poll decoder does (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := readUsage(raw)
	return u, "", err
}

// readUsage reads the counts of a usage object the neutral form holds (prompt_tokens, completion_tokens
// as the video_tokens unit, tool_usage); the other members stay in Extra, as do counts that are not one
// (arkusage): those are named in Unread, the others read. Only a usage that is not an object is an
// error.
func readUsage(raw json.RawMessage) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{}
	// Reported: prompt_tokens where present and not null (completion_tokens is a unit, not a count)
	arkusage.Count(u, o, "prompt_tokens", "prompt_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	var video int
	hasVideo := arkusage.Count(u, o, "completion_tokens", "completion_tokens", &video, neutral.CountIn(neutral.UsageUnits, "video_tokens"))
	if hasVideo {
		u.Units = map[string]neutral.Decimal{"video_tokens": neutral.IntDecimal(video)}
	}
	if kept := arkusage.Tools(u, o, "tool_usage"); kept != nil {
		u.Extra.Set(Name, "@tool_usage", kept)
	}
	// total_tokens is no count of the neutral form: one that is not a count stays as it came
	switch t, stated, ok := jsonscan.Count(o["total_tokens"]); {
	case !ok:
	case !stated:
		delete(o, "total_tokens")
		u.Marks.Set(Name, usageNoTotalTokens)
	case t != u.InputTokens+video || len(u.Unread) > 0 || !hasVideo:
		// kept where writeUsage would not make it again
		delete(o, "total_tokens")
		u.Extra.Set(Name, "total_tokens", mediawire.JSON(t))
	default:
		delete(o, "total_tokens")
	}
	mediawire.Keep(&u.Extra, Name, o.Rest())
	return u, nil
}

// writeUsage writes the counts the usage states (arkusage.Stated), and the members kept as they came
// (counts unread among them); total_tokens is the one that came, else the sum where the usage has no
// unread count and states completion_tokens.
func writeUsage(u *neutral.Usage) json.RawMessage {
	var b wirejson.Builder
	in, hasIn := arkusage.Stated(u, u.InputTokens, neutral.UsageInputTokens)
	if hasIn {
		b.Set("prompt_tokens", in)
	}
	// a usage from another dialect may count the video's tokens as OutputTokens
	out, hasOut := arkusage.UnitCount(u, "video_tokens")
	if _, unit := u.Units["video_tokens"]; !unit {
		out, hasOut = arkusage.Stated(u, u.OutputTokens, neutral.UsageOutputTokens)
	}
	if hasOut {
		b.Set("completion_tokens", out)
	}
	if t, ok := u.Extra.Of(Name)["total_tokens"]; ok {
		b.Set("total_tokens", t)
	} else if !u.Marks.Has(Name, usageNoTotalTokens) && len(u.Unread) == 0 && hasOut && (hasIn || u.InputTokens == 0) {
		b.Set("total_tokens", in+out)
	}
	if t := arkusage.WriteTools(u.ToolUses, u.Extra.Of(Name)["@tool_usage"]); t != nil {
		b.Set("tool_usage", t)
	}
	b.Merge(mediawire.Wire(u.Extra, Name))
	return b.Bytes()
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
	b.Set("id", j.ID)
	if j.Status == "" {
		b.Merge(mediawire.Wire(j.Extra, Name))
		return wire.JSONResponse(b.Bytes()), nil
	}
	if j.Model != "" {
		b.Set("model", j.Model)
	}
	st := j.Detail
	if st == "" || j.Origin != Name {
		st = wireStatuses[j.Status]
	}
	b.Set("status", st)
	if j.Error != nil {
		code := j.Error.Code
		if code == "" || j.Error.Origin != Name {
			code = "InternalServiceError"
		}
		b.Set("error", map[string]string{"code": code, "message": j.Error.Message})
	}
	if mediawire.Mark(j.Extra, Name, "content") != "-" {
		var cb wirejson.Builder
		for _, v := range j.Videos[:min(1, len(j.Videos))] {
			cb.Set("video_url", v.Media.URL)
			cb.Merge(mediawire.Wire(v.Extra, Name))
			if v.Seconds != nil {
				b.Set("duration", json.RawMessage(strconv.FormatFloat(*v.Seconds, 'f', -1, 64)))
			}
		}
		var rest map[string]json.RawMessage
		if raw, ok := j.Extra.Of(Name)["@content"]; ok {
			_ = json.Unmarshal(raw, &rest)
		}
		cb.Merge(rest)
		b.Set("content", json.RawMessage(cb.Bytes()))
	}
	if j.Usage != nil {
		b.Set("usage", writeUsage(j.Usage))
	}
	b.Merge(mediawire.Wire(j.Extra, Name))
	return wire.JSONResponse(b.Bytes()), nil
}

// DecodeError reads {"error": {"code", "message", "param", "type"}}.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return arkerr.Decode(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return arkerr.Encode(Name, e)
}
