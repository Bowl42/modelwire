// Package predictlongrunning is the codec of google.predict_long_running: Veo video generation on the
// Gemini Enterprise Agent Platform (Google Cloud's platform for its models, formerly Vertex AI). Paths
// are relative to the base URL https://{region}-aiplatform.googleapis.com/v1/projects/{project}/locations/{region}:
// POST publishers/google/models/{model}:predictLongRunning starts a long-running operation and answers
// with its name; POST publishers/google/models/{model}:fetchPredictOperation with {"operationName"}
// polls it. A job's id is the operation's full name
// (projects/{project}/locations/{region}/publishers/google/models/{model}/operations/{id}); the poll is
// sent to the model the name names, and an id that names no model is put where the model goes. The
// request carries one instance (prompt, image: the first frame, lastFrame, video: the source of an
// extension, or of an edit with a mask, referenceImages) and parameters; instance fields this codec
// does not model stay in Extra as "instance.<field>", other parameters under their own names, other
// members of the body as "request.<member>". A done
// operation's response lists the videos: gs:// URIs where the request set storageUri (Output), else
// base64 bytes; downloading a gs:// URI needs Google Cloud Storage access, not this API. The pages
// document no cancel or list of these operations, so the codec has none.
//
// Sources (checked 2026-11-18):
// https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/video/generate-videos-from-text ,
// .../models/video/generate-videos-from-an-image , .../models/video/generate-videos-from-first-and-last-frames ,
// .../models/video/generate-videos-from-references , .../models/video/extend-videos ,
// .../reference/rest/Shared.Types/VideoGenerationModelInstance , .../VideoGenerationModelParams ,
// .../VideoGenerationModelResult .
package predictlongrunning

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/google/internal/gcpwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name   = "google.predict_long_running"
	method = "predictLongRunning"
	poll   = "fetchPredictOperation"
	// instancePrefix marks Extra fields of the request's instance.
	instancePrefix = "instance."
	// requestPrefix marks Extra fields of the request body beside instances and parameters.
	requestPrefix = "request."
	// responsePrefix marks Extra fields of a done operation's response.
	responsePrefix = "response."
	// responseType is the @type of a video generation operation's response.
	responseType = "type.googleapis.com/cloud.ai.large_models.vision.GenerateVideoResponse"
)

// PredictLongRunning is the Veo predictLongRunning API (google.predict_long_running).
var PredictLongRunning = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the google.predict_long_running codec.
type codec struct{}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: the pages name no request id header.
func (codec) RequestIDHeader() string { return "" }

// veoField is the instance field an input goes in for an operation ("" a reference image), and false
// for an input Veo does not take.
func veoField(in neutral.MediaInput, op neutral.VideoOperation) (string, bool) {
	switch {
	case in.Role == neutral.RoleFirstFrame && in.Kind == "image" && op == neutral.VideoGenerate:
		return "image", true
	case in.Role == neutral.RoleLastFrame && in.Kind == "image" && op == neutral.VideoGenerate:
		return "lastFrame", true
	case in.Role == neutral.RoleSource && in.Kind == "video" && op != neutral.VideoGenerate:
		return "video", true
	case in.Role == neutral.RoleMask && op == neutral.VideoEdit:
		return "mask", true
	case in.Role == neutral.RoleReference && in.Kind == "image" && op == neutral.VideoGenerate:
		return "", true
	}
	return "", false
}

// writable reports whether Veo can carry an input's media: base64 bytes or a gs:// URI.
func writable(m neutral.Media) bool { return m.Data != nil || strings.HasPrefix(m.URL, "gs://") }

// operation is a request's operation, generate where it names none.
func operation(r *neutral.VideoRequest) neutral.VideoOperation {
	if r.Operation == "" {
		return neutral.VideoGenerate
	}
	return r.Operation
}

// CheckRequest reports what keeps a request from being sent as it is to Veo's predictLongRunning: what
// its body has no place for, the model its path names, the source video and the mask an operation needs;
// and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model", Message: "the model goes in the path"})
	}
	op := operation(r)
	if op != neutral.VideoGenerate && op != neutral.VideoExtend && op != neutral.VideoEdit {
		d.Add(wire.Issue{Code: "operation_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "operation", Message: fmt.Sprintf("Veo has no %s operation", op)})
		return
	}
	video, mask := false, false
	fields := [...]string{"image", "lastFrame", "video", "mask"}
	last := [len(fields)]int{-1, -1, -1, -1} // the input that fills each instance field: a later one replaces an earlier
	for i := range r.Inputs {
		in := &r.Inputs[i]
		field, ok := veoField(*in, op)
		switch {
		case !ok:
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "Veo %s takes no %s %s input", op, in.Kind, in.Role))
			continue
		case !writable(in.Media):
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "Veo takes media as base64 bytes or a gs:// URI"))
			continue
		}
		at := func() string { return wire.InputPath(i) }
		sent := "url"
		if in.Media.Data != nil {
			sent = "data"
		}
		wire.UnsentMedia(d, at, "a Veo input", &in.Media, sent, "mime_type")
		if field == "" {
			continue
		}
		for k, f := range fields {
			if f != field {
				continue
			}
			if j := last[k]; j >= 0 {
				d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(j), wire.ImpactRemovesInput, "Veo takes one %s; %s replaces this one", field, wire.InputPath(i)))
			}
			last[k] = i
		}
		video = video || field == "video"
		mask = mask || field == "mask"
	}
	wire.UnnamedInputs(d, r.Inputs)
	if op != neutral.VideoGenerate && !video {
		d.Add(wire.Issue{Code: "source_video_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs", Message: fmt.Sprintf("an %s needs the source video", op)})
	}
	if op == neutral.VideoEdit && !mask {
		d.Add(wire.Issue{Code: "mask_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs", Message: "an edit needs a mask"})
	}
	if r.Output != nil && !strings.HasPrefix(r.Output.URL, "gs://") {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "Veo writes outputs to a gs:// location only"))
	}
	if r.Size != "" {
		d.Add(wire.Unrep("field_unrepresentable", "size", wire.ImpactRemovesSetting, "Veo takes an aspect ratio and a resolution, not a size"))
	}
	if r.User != "" {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "Veo takes no user"))
	}
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the model goes in the path; none given", Name)
	}
	op := operation(r)
	if op != neutral.VideoGenerate && op != neutral.VideoExtend && op != neutral.VideoEdit {
		return nil, fmt.Errorf("%s: Veo has no %s operation", Name, op)
	}
	var inst, params wirejson.Builder
	if r.Prompt != "" {
		inst.Set("prompt", r.Prompt)
	}
	var refs []json.RawMessage
	for _, in := range r.Inputs {
		field, ok := veoField(in, op)
		if !ok {
			continue // CheckRequest reports it
		}
		x := mediawire.Wire(in.Extra, Name)
		if field == "" { // a reference image: {image, referenceType}
			img, ok := gcpwire.WriteMedia(in.Media, nil)
			if !ok {
				continue // CheckRequest reports it
			}
			var rb wirejson.Builder
			rb.Set("image", img)
			if _, set := x["referenceType"]; !set {
				rb.Set("referenceType", "asset")
			}
			rb.Merge(x)
			refs = append(refs, rb.Bytes())
			continue
		}
		m, ok := gcpwire.WriteMedia(in.Media, x)
		if !ok {
			continue // CheckRequest reports it
		}
		inst.Set(field, m)
	}
	if refs != nil {
		inst.Set("referenceImages", refs)
	}
	if op != neutral.VideoGenerate && !inst.Has("video") {
		return nil, fmt.Errorf("%s: an %s needs the source video", Name, op)
	}
	if op == neutral.VideoEdit && !inst.Has("mask") {
		return nil, fmt.Errorf("%s: an edit needs a mask", Name)
	}
	if r.Output != nil && strings.HasPrefix(r.Output.URL, "gs://") {
		params.Set("storageUri", r.Output.URL)
	}
	if r.Seconds != nil {
		params.Set("durationSeconds", json.RawMessage(strconv.FormatFloat(*r.Seconds, 'f', -1, 64)))
	}
	if r.Seed != nil {
		params.Set("seed", *r.Seed)
	}
	if r.AspectRatio != "" {
		params.Set("aspectRatio", r.AspectRatio)
	}
	if r.Resolution != "" {
		params.Set("resolution", r.Resolution)
	}
	if r.Audio != nil {
		params.Set("generateAudio", *r.Audio)
	}
	var body wirejson.Builder
	body.Set("instances", nil) // first, as the API documents it
	extra := mediawire.Wire(r.Extra, Name)
	for _, k := range mediawire.SortedKeys(extra) {
		v := extra[k]
		switch {
		case strings.HasPrefix(k, instancePrefix):
			inst.Set(strings.TrimPrefix(k, instancePrefix), v)
		case strings.HasPrefix(k, requestPrefix):
			body.Set(strings.TrimPrefix(k, requestPrefix), v)
		default:
			params.Set(k, v)
		}
	}
	body.Set("instances", []json.RawMessage{inst.Bytes()})
	if p := params.Bytes(); string(p) != "{}" || mediawire.Mark(r.Extra, Name, "parameters") == "empty" {
		body.Set("parameters", json.RawMessage(p))
	}
	return &wire.Outbound{Method: http.MethodPost, Path: gcpwire.ModelPath(r.Model, method),
		Headers: wire.JSONHeader(), Body: ibody.Bytes(body.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	model, m, ok := gcpwire.SplitPath(w.Path)
	if !ok || m != method {
		return nil, fmt.Errorf("%s: not a %s path: %s", Name, method, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Model: model}
	var instances []json.RawMessage
	if _, err := o.Take("instances", &instances); err != nil {
		return nil, err
	}
	if len(instances) != 1 {
		return nil, fmt.Errorf("%s: %d instances; the codec takes one", Name, len(instances))
	}
	inst, err := wirejson.Parse(instances[0])
	if err != nil {
		return nil, err
	}
	r.Prompt = inst.String("prompt")
	delete(inst, "prompt")
	add := func(field string, role neutral.MediaRole, kind string) error {
		raw, ok := inst.TakeRaw(field)
		if !ok {
			return nil
		}
		media, rest, err := gcpwire.ReadMedia(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
		if kind == "" { // a mask is an image or a video
			kind = "image"
			if strings.HasPrefix(media.MIMEType, "video/") {
				kind = "video"
			}
		}
		in := neutral.MediaInput{Role: role, Kind: kind, Media: media}
		mediawire.Keep(&in.Extra, Name, rest)
		r.Inputs = append(r.Inputs, in)
		return nil
	}
	for _, f := range []struct {
		field string
		role  neutral.MediaRole
		kind  string
	}{{"image", neutral.RoleFirstFrame, "image"}, {"lastFrame", neutral.RoleLastFrame, "image"},
		{"video", neutral.RoleSource, "video"}, {"mask", neutral.RoleMask, ""}} {
		if err := add(f.field, f.role, f.kind); err != nil {
			return nil, err
		}
	}
	var refs []json.RawMessage
	if _, err := inst.Take("referenceImages", &refs); err != nil {
		return nil, err
	}
	for _, raw := range refs {
		ro, err := wirejson.Parse(raw)
		if err != nil {
			return nil, err
		}
		img, _ := ro.TakeRaw("image")
		media, _, err := gcpwire.ReadMedia(img)
		if err != nil {
			return nil, fmt.Errorf("referenceImages: %w", err)
		}
		in := neutral.MediaInput{Role: neutral.RoleReference, Kind: "image", Media: media}
		mediawire.Keep(&in.Extra, Name, ro.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	switch {
	case len(neutral.Inputs(r.Inputs, neutral.RoleSource)) > 0 && len(neutral.Inputs(r.Inputs, neutral.RoleMask)) > 0:
		r.Operation = neutral.VideoEdit
	case len(neutral.Inputs(r.Inputs, neutral.RoleSource)) > 0:
		r.Operation = neutral.VideoExtend
	default:
		r.Operation = neutral.VideoGenerate
	}
	for k, v := range inst.Rest() {
		r.Extra.Set(Name, instancePrefix+k, v)
	}
	if raw, ok := o.TakeRaw("parameters"); ok && string(raw) != "null" {
		p, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("parameters: %w", err)
		}
		if len(p) == 0 {
			mediawire.SetMark(&r.Extra, Name, "parameters", "empty")
		}
		if u := p.String("storageUri"); u != "" {
			delete(p, "storageUri")
			r.Output = &neutral.Media{URL: u}
		}
		var secs float64
		if ok, err := p.Take("durationSeconds", &secs); err != nil {
			return nil, fmt.Errorf("durationSeconds: %w", err)
		} else if ok {
			r.Seconds = &secs
		}
		var seed int64
		if ok, err := p.Take("seed", &seed); err != nil {
			return nil, fmt.Errorf("seed: %w", err)
		} else if ok {
			r.Seed = &seed
		}
		r.AspectRatio, r.Resolution = p.String("aspectRatio"), p.String("resolution")
		delete(p, "aspectRatio")
		delete(p, "resolution")
		var audio bool
		if ok, err := p.Take("generateAudio", &audio); err != nil {
			return nil, fmt.Errorf("generateAudio: %w", err)
		} else if ok {
			r.Audio = &audio
		}
		mediawire.Keep(&r.Extra, Name, p.Rest())
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, requestPrefix+k, v)
	}
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, _, ok := gcpwire.SplitPath(w.Path)
	if !ok {
		return wire.Peek{}, fmt.Errorf("%s: no model in the path %s", Name, w.Path)
	}
	return wire.Peek{Model: model}, nil
}

// modelOf reads the model an operation name names; ok is false for a name that names none.
func modelOf(name string) (string, bool) {
	_, rest, ok := strings.Cut("/"+name, "/"+gcpwire.ModelPrefix)
	if !ok {
		return "", false
	}
	model, _, ok := strings.Cut(rest, "/operations/")
	return model, ok && model != ""
}

// EncodePoll is POST publishers/google/models/{model}:fetchPredictOperation with {"operationName": id}.
func (codec) EncodePoll(id string) *wire.Outbound {
	model, ok := modelOf(id)
	if !ok {
		model = id
	}
	b, _ := json.Marshal(map[string]string{"operationName": id})
	return &wire.Outbound{Method: http.MethodPost, Path: gcpwire.ModelPath(model, poll),
		Headers: wire.JSONHeader(), Body: ibody.Bytes(b)}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	_, m, ok := gcpwire.SplitPath(w.Path)
	if !ok || m != poll || w.Method != http.MethodPost {
		return "", false
	}
	var x struct {
		OperationName string `json:"operationName"`
	}
	if json.Unmarshal(w.Body, &x) != nil || x.OperationName == "" {
		return "", false
	}
	return x.OperationName, true
}

// DecodeResponse reads an operation: {"name"} when it starts, then {"name", "done", "response" |
// "error", "metadata"}.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	j := &neutral.VideoJob{Origin: Name}
	j.ID = o.String("name")
	delete(o, "name")
	j.Model, _ = modelOf(j.ID)
	var done bool
	if ok, err := o.Take("done", &done); err != nil {
		return nil, err
	} else if ok && !done {
		mediawire.SetMark(&j.Extra, Name, "done", "false")
	}
	j.Status = neutral.JobPending
	if done {
		j.Status = neutral.JobCompleted
	}
	if raw, ok := o.TakeRaw("error"); ok && string(raw) != "null" {
		if j.Error, err = gcpwire.DecodeStatus(Name, raw); err != nil {
			return nil, fmt.Errorf("error: %w", err)
		}
		j.Status = neutral.JobFailed
	}
	if raw, ok := o.TakeRaw("response"); ok && string(raw) != "null" {
		resp, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("response: %w", err)
		}
		var videos []json.RawMessage
		if _, err := resp.Take("videos", &videos); err != nil {
			return nil, err
		}
		for _, v := range videos {
			media, rest, err := gcpwire.ReadMedia(v)
			if err != nil {
				return nil, fmt.Errorf("videos: %w", err)
			}
			video := neutral.Video{Media: media}
			mediawire.Keep(&video.Extra, Name, rest)
			j.Videos = append(j.Videos, video)
		}
		for k, v := range resp.Rest() {
			j.Extra.Set(Name, responsePrefix+k, v)
		}
		if len(videos) == 0 {
			mediawire.SetMark(&j.Extra, Name, "response", "present")
		}
	}
	mediawire.Keep(&j.Extra, Name, o.Rest())
	return j, nil
}

// EncodeResponse writes the operation; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(j *neutral.VideoJob, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(j)
	if err == nil {
		wire.Unread(c.Name(), j, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(j *neutral.VideoJob) (*wire.Response, error) {
	var b, resp wirejson.Builder
	b.Set("name", j.ID)
	switch j.Status {
	case neutral.JobCompleted, neutral.JobFailed, neutral.JobCancelled, neutral.JobExpired:
		b.Set("done", true)
	default:
		if mediawire.Mark(j.Extra, Name, "done") == "false" {
			b.Set("done", false)
		}
	}
	switch {
	case j.Error != nil:
		b.Set("error", gcpwire.EncodeStatus(Name, j.Error))
	case j.Status == neutral.JobFailed || j.Status == neutral.JobExpired:
		b.Set("error", gcpwire.EncodeStatus(Name, &neutral.Error{Kind: neutral.ErrOther, Message: string(j.Status)}))
	case j.Status == neutral.JobCancelled:
		b.Set("error", map[string]any{"code": 1, "message": "cancelled"})
	}
	var videos []json.RawMessage
	for _, v := range j.Videos {
		if m, ok := gcpwire.WriteMedia(v.Media, mediawire.Wire(v.Extra, Name)); ok {
			videos = append(videos, m) // a video by an http URL has no form here: Unread reports it
		}
	}
	x := mediawire.Wire(j.Extra, Name)
	rest := map[string]json.RawMessage{}
	hasResponse := videos != nil || mediawire.Mark(j.Extra, Name, "response") == "present"
	for _, k := range mediawire.SortedKeys(x) {
		v := x[k]
		if name, ok := strings.CutPrefix(k, responsePrefix); ok {
			resp.Set(name, v)
			hasResponse = true
		} else {
			rest[k] = v
		}
	}
	if hasResponse {
		if !resp.Has("@type") && j.Origin != Name {
			resp.Set("@type", responseType)
		}
		if videos != nil {
			resp.Set("videos", videos)
		}
		b.Set("response", json.RawMessage(resp.Bytes()))
	}
	b.Merge(rest)
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return gcpwire.DecodeError(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(gcpwire.EncodeError(Name, e))
}
