// Package videos is the codec of OpenRouter's asynchronous video API, openrouter.videos (under
// https://openrouter.ai/api/v1): POST /videos starts a job, GET /videos/{jobId} polls it, GET
// /videos/{jobId}/content?index=N downloads an output. Source (checked 2026-11-18):
// https://openrouter.ai/docs/api_reference/videos.md . A failed job's error is a string without a code
// (VideoGenerationResponse.error in https://openrouter.ai/openapi.json, checked 2026-11-20), so it has no
// reason; an error response is classified by internal/apierror.
package videos

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openrouter/internal/orusage"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "openrouter.videos"
	// Path is relative to https://openrouter.ai/api/v1.
	Path = "videos"
)

// Videos is the OpenRouter Videos API (openrouter.videos).
var Videos = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the openrouter.videos codec: it generates from a prompt, frame images and references (image,
// audio, video); it has no edit or extend operation.
type codec struct{}

// DecodeUsage reads a usage object as the poll decoder does (orusage.Read; wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := orusage.Read(raw, Name)
	return u, "", err
}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
	_ wire.Contents   = codec{}
)

func (codec) RequestIDHeader() string { return "" }

// AutoSeconds: duration -1 lets the provider choose the length, "e.g. following an input video", on the
// models that list -1 in supported_durations
// (https://openrouter.ai/docs/api/api-reference/video-generation/create-videos, read 2026-12-01;
// wire.AutoSeconds).
func (codec) AutoSeconds() {}

func (codec) Name() string { return Name }

func part(kind string, m neutral.Media) json.RawMessage {
	return mediawire.JSON(map[string]any{"type": kind + "_url", kind + "_url": map[string]string{"url": dataurl.Of(m)}})
}

// CheckRequest reports what keeps a request from being sent as it is to OpenRouter's video API: an
// operation other than generating, inputs it takes none of (by file id or voice, of a role it has no
// field for), input names, a fraction of a second; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	if r.Output != nil {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "%s keeps the outputs itself", Name))
	}
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("OpenRouter generates videos; it has no %s operation", r.Operation)})
	}
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if in.Media.FileID != "" || in.Voice != nil {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "OpenRouter takes media by URL or inline"))
			continue
		}
		switch in.Role {
		case neutral.RoleFirstFrame, neutral.RoleLastFrame, neutral.RoleReference:
			wire.UnsentMedia(d, func() string { return wire.InputPath(i) }, "an OpenRouter input", &in.Media, "data", "url", "mime_type")
		default:
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "OpenRouter video generation takes no %s", in.Role))
		}
	}
	if r.Seconds != nil && *r.Seconds != float64(int(*r.Seconds)) {
		d.Add(wire.Issue{Code: "value_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "seconds",
			Message: "OpenRouter takes whole seconds",
			Actions: []wire.Action{wire.Set("round_down", wire.ImpactChangesGenerationControl, "seconds", float64(int(*r.Seconds)))}})
	}
	if r.AspectRatio != "" && !aspectRatios[r.AspectRatio] {
		d.Add(wire.Unrep("aspect_ratio_unrepresentable", "aspect_ratio", wire.ImpactRemovesSetting,
			"OpenRouter takes the aspect ratios 16:9, 9:16, 1:1, 4:3, 3:4, 3:2, 2:3, 21:9, 9:21, 2:1 and 5:2, not %q", r.AspectRatio))
	}
	if d.Checking() {
		framesWithReferences(r, d)
		wire.CheckVideo(Name, r, opt, d)
	}
}

// aspectRatios are the aspect ratios the request schema allows
// (https://openrouter.ai/docs/api/api-reference/video-generation/create-videos, read 2026-12-01): one
// that another API takes ("adaptive", Ark's ratio that follows the inputs) has no place here.
var aspectRatios = map[string]bool{"16:9": true, "9:16": true, "1:1": true, "4:3": true, "3:4": true, "3:2": true,
	"2:3": true, "21:9": true, "9:21": true, "2:1": true, "5:2": true}

// framesWithReferences reports frame images given with references: "Combining frame_images with
// input_references is provider-specific: some models reject the combination" (the same page). Whether
// the model does is not known: the issue is Undecided, and offers no action, which inputs to keep being
// the caller's.
func framesWithReferences(r *neutral.VideoRequest, d *wire.Diagnosis) {
	frames, refs := false, false
	for _, in := range r.Inputs {
		switch in.Role {
		case neutral.RoleFirstFrame, neutral.RoleLastFrame:
			frames = true
		case neutral.RoleReference:
			refs = true
		}
	}
	if frames && refs {
		d.Add(wire.Issue{Code: "frames_with_references", Kind: wire.Undecided, Scope: wire.ScopeModel, Path: "inputs",
			Message: "frame images with references: some models reject the combination, as OpenRouter says"})
	}
}

func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		return nil, fmt.Errorf("%s: OpenRouter generates videos; it has no %s operation", Name, r.Operation)
	}
	var b wirejson.Builder
	b.Set("model", r.Model)
	if r.Prompt != "" {
		b.Set("prompt", r.Prompt)
	}
	var frames, refs []json.RawMessage
	for _, in := range r.Inputs {
		if in.Media.FileID != "" || in.Voice != nil {
			continue
		}
		switch in.Role {
		case neutral.RoleFirstFrame, neutral.RoleLastFrame:
			var fb wirejson.Builder
			fb.Set("type", "image_url")
			fb.Set("image_url", map[string]string{"url": dataurl.Of(in.Media)})
			fb.Set("frame_type", string(in.Role))
			frames = append(frames, fb.Bytes())
		case neutral.RoleReference:
			refs = append(refs, part(in.Kind, in.Media))
		}
	}
	if frames != nil {
		b.Set("frame_images", frames)
	}
	if refs != nil {
		b.Set("input_references", refs)
	}
	for _, f := range []struct{ name, v string }{{"aspect_ratio", r.AspectRatio}, {"resolution", r.Resolution},
		{"size", r.Size}, {"user", r.User}} {
		if f.v != "" {
			b.Set(f.name, f.v)
		}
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
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(), Body: ibody.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Model: o.String("model"), Prompt: o.String("prompt"), Operation: neutral.VideoGenerate}
	var frames []struct {
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
		FrameType string `json:"frame_type"`
	}
	if _, err := o.Take("frame_images", &frames); err != nil {
		return nil, err
	}
	for _, f := range frames {
		r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.MediaRole(f.FrameType), Kind: "image", Media: dataurl.Parse(f.ImageURL.URL)})
	}
	var refs []map[string]json.RawMessage
	if _, err := o.Take("input_references", &refs); err != nil {
		return nil, err
	}
	for _, ref := range refs {
		var typ string
		_ = json.Unmarshal(ref["type"], &typ)
		kind, ok := strings.CutSuffix(typ, "_url")
		if !ok {
			return nil, fmt.Errorf("%s: unknown input reference %q", Name, typ)
		}
		var u struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(ref[typ], &u); err != nil {
			return nil, err
		}
		r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.RoleReference, Kind: kind, Media: dataurl.Parse(u.URL)})
	}
	r.AspectRatio, r.Resolution, r.Size, r.User = o.String("aspect_ratio"), o.String("resolution"), o.String("size"), o.String("user")
	var dur int
	if ok, err := o.Take("duration", &dur); err != nil {
		return nil, err
	} else if ok && dur == -1 {
		r.AutoSeconds = true
	} else if ok {
		s := float64(dur)
		r.Seconds = &s
	}
	var audio bool
	if ok, err := o.Take("generate_audio", &audio); err != nil {
		return nil, err
	} else if ok {
		r.Audio = &audio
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
	return &wire.Outbound{Method: "GET", Path: Path + "/" + url.PathEscape(id)}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), Path+"/")
	if !ok || w.Method != http.MethodGet || id == "" || strings.ContainsAny(id, "/?") || id == "models" {
		return "", false
	}
	id, err := url.PathUnescape(id)
	return id, err == nil
}

// EncodeContent downloads output index of a job; the response body is the video.
func (codec) EncodeContent(id string, index int) *wire.Outbound {
	p := Path + "/" + url.PathEscape(id) + "/content"
	if index != 0 {
		p += "?index=" + strconv.Itoa(index)
	}
	return &wire.Outbound{Method: "GET", Path: p}
}

func (codec) DecodeContent(w *wire.Inbound) (string, int, bool) {
	p, query, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	rest, ok := strings.CutPrefix(p, Path+"/")
	if !ok || w.Method != http.MethodGet {
		return "", 0, false
	}
	id, ok := strings.CutSuffix(rest, "/content")
	if !ok || id == "" || strings.Contains(id, "/") {
		return "", 0, false
	}
	id, err := url.PathUnescape(id)
	if err != nil {
		return "", 0, false
	}
	index := 0
	if q, err := url.ParseQuery(query); err == nil && q.Get("index") != "" {
		if index, err = strconv.Atoi(q.Get("index")); err != nil {
			return "", 0, false
		}
	}
	return id, index, true
}

var statuses = map[string]neutral.JobStatus{"pending": neutral.JobPending, "in_progress": neutral.JobRunning,
	"completed": neutral.JobCompleted, "failed": neutral.JobFailed, "cancelled": neutral.JobCancelled, "expired": neutral.JobExpired}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "pending", neutral.JobRunning: "in_progress",
	neutral.JobCompleted: "completed", neutral.JobFailed: "failed", neutral.JobCancelled: "cancelled", neutral.JobExpired: "expired"}

var _ wire.JobStarts = codec{}

// JobStart reads the id and status of the answer starting a job (wire.JobStart).
func (codec) JobStart(body []byte) (*neutral.Job, error) { return wire.JobStart(Name, body, statuses) }

// DecodeResponse reads a job: its outputs are the unsigned_urls (they need the API key); the signed urls
// and polling_url stay in Extra.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	j := &neutral.VideoJob{Origin: Name}
	j.ID = o.String("id")
	st := o.String("status")
	j.Status, j.Detail = statuses[st], st
	if msg := o.String("error"); msg != "" {
		j.Error = apierror.Classify(&neutral.Error{Message: msg, Origin: Name})
	}
	if _, err := o.Take("expires_at", &j.ExpiresAt); err != nil {
		return nil, err
	}
	var urls []string
	if _, err := o.Take("unsigned_urls", &urls); err != nil {
		return nil, err
	}
	for _, u := range urls {
		j.Videos = append(j.Videos, neutral.Video{Media: neutral.Media{URL: u}})
	}
	if urls != nil && len(urls) == 0 {
		mediawire.SetMark(&j.Extra, Name, "unsigned_urls", "empty")
	}
	if raw, ok := o["usage"]; ok {
		// a usage that is not one is no usage: the job's state and outputs stand, the block kept as it came
		if u, err := orusage.Read(raw, Name); err == nil {
			delete(o, "usage")
			j.Usage, u.Raw = u, raw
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
	if j.ExpiresAt != 0 {
		b.Set("expires_at", j.ExpiresAt)
	}
	if j.Error != nil {
		b.Set("error", j.Error.Message)
	}
	x := j.Extra.Of(Name)
	if g, ok := x["generation_id"]; ok {
		b.Set("generation_id", g)
	}
	b.Set("id", j.ID)
	if p, ok := x["polling_url"]; ok {
		b.Set("polling_url", p)
	} else {
		b.Set("polling_url", "/api/v1/"+Path+"/"+url.PathEscape(j.ID)) // absolute, as the API writes it
	}
	st := j.Detail
	if st == "" || j.Origin != Name {
		st = wireStatuses[j.Status]
	}
	b.Set("status", st)
	if len(j.Videos) > 0 || mediawire.Mark(j.Extra, Name, "unsigned_urls") == "empty" {
		urls := []string{}
		for _, v := range j.Videos {
			urls = append(urls, v.Media.URL)
		}
		b.Set("unsigned_urls", urls)
	}
	if j.Usage != nil {
		u, _ := orusage.Write(j.Usage, Name, nil, opt) // the video usage requires no member
		b.Set("usage", u)
	}
	b.Merge(x)
	resp := wire.JSONResponse(b.Bytes())
	if _, kept := x["usage"]; j.Status == neutral.JobPending && len(j.Videos) == 0 && j.Usage == nil && !kept {
		resp.Status = 202 // the answer to the request that starts the job
	}
	return resp, nil
}

// DecodeError reads {"error": {"code": <status>, "message"}}.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.EncodeNumeric(Name, e))
}

// ReadMeta reads the rate-limit headers OpenRouter documents for its own 429s (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenRouter(h)
	return m
}

// SessionPlaces: OpenRouter takes a session_id in the body, ahead of its x-session-id header
// (https://openrouter.ai/docs/guides/best-practices/prompt-caching, checked 2026-11-19).
func (codec) SessionPlaces() wire.SessionPlaces { return wire.SessionPlaces{SessionID: true} }
