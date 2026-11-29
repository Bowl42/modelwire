// Package videos is the codec of fal's Queue API for video endpoints, fal.queue_videos, under the base URL
// https://queue.fal.run: POST {endpoint id} submits the endpoint's own input (the model is the path, not a
// body field); GET {job id}/status polls the queue status; GET {job id} reads the result once the status is
// COMPLETED (NewResult); PUT {job id}/cancel cancels. A job id is {owner}/{app}/requests/{request_id},
// the submit answer's response_url under the base (see dialect/fal/internal/queue).
//
// Every fal endpoint has its own input schema. The codec writes the neutral request in the field names fal's
// video endpoint schemas use: prompt, duration, aspect_ratio, resolution, seed, generate_audio, and the media
// inputs by role:
//
//	first frame       image_url, start_image_url, first_frame_url
//	last frame        end_image_url, last_frame_url, tail_image_url
//	reference image   image_urls, reference_image_urls, input_image_urls
//	reference video   video_urls, reference_video_urls
//	reference audio   audio_url, audio_urls, reference_audio_urls
//	source video      video_url
//
// Where several spellings exist, the catalog model (an offer's parameters, which the fal package reads from
// each endpoint's OpenAPI schema) says which the endpoint takes; without a model the first is written. A
// duration is written as the model's duration parameter shows it (a number; a string; a string with an
// "s" suffix, as Veo's "8s"), without a model as a number. What an endpoint takes beyond these
// (negative_prompt, cfg_scale, safety_tolerance, ...) stays in Extra. The operation (generate, edit,
// extend) is the endpoint's: it is chosen by the model id, never by the body.
//
// A result is the endpoint's output, {"video": {url, content_type, file_name, file_size}} and fields of its
// own; the X-Fal-Billable-Units header counts as the billing_units meter. The per-endpoint OpenAPI
// documents list status, result and cancel paths under the full endpoint id, while the Inference API page
// says they use only the owner and the app; the codec uses the response_url fal returns, as that page asks.
// Sources (checked 2026-11-19): https://fal.ai/docs/api-reference/inference-api/index.md ,
// https://fal.ai/models/fal-ai/veo3.1/llms.txt and the other endpoint pages the testdata cite.
package videos

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/fal/internal/queue"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const Name = "fal.queue_videos"

// Videos is fal's queue for video models (fal.queue_videos).
var Videos = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the fal.queue_videos codec.
type codec struct{}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
	_ wire.Results    = codec{}
	_ wire.Cancels    = codec{}
)

func (codec) Name() string { return Name }

// RequestIDHeader: fal names a request's id in x-fal-request-id.
func (codec) RequestIDHeader() string { return "x-fal-request-id" }

type slot struct {
	role       neutral.MediaRole
	kind       string
	candidates []string
}

var slots = []slot{
	{neutral.RoleFirstFrame, "image", []string{"image_url", "start_image_url", "first_frame_url"}},
	{neutral.RoleLastFrame, "image", []string{"end_image_url", "last_frame_url", "tail_image_url"}},
	{neutral.RoleReference, "image", []string{"image_urls", "reference_image_urls", "input_image_urls"}},
	{neutral.RoleReference, "video", []string{"video_urls", "reference_video_urls"}},
	{neutral.RoleReference, "audio", []string{"audio_url", "audio_urls", "reference_audio_urls"}},
	{neutral.RoleSource, "video", []string{"video_url"}},
}

func hasSlot(in neutral.MediaInput) bool { _, ok := slotOf(in); return ok }

func slotOf(in neutral.MediaInput) (slot, bool) {
	for _, s := range slots {
		if s.role == in.Role && s.kind == in.Kind {
			return s, true
		}
	}
	return slot{}, false
}

// fieldOf is the endpoint's input field an input goes in; "" where none takes it.
func fieldOf(in neutral.MediaInput, m *catalog.Model) string {
	s, ok := slotOf(in)
	if !ok || !byURL(in) {
		return ""
	}
	return queue.Field(Name, m, in.Extra, s.candidates...)
}

// byURL reports whether an input is media a URL field can carry (not a voice, not a file id).
func byURL(in neutral.MediaInput) bool { return in.Voice == nil && in.Media.FileID == "" }

// taken reports whether one of the inputs goes in field.
func taken(in []neutral.MediaInput, field string, m *catalog.Model) bool {
	for _, x := range in {
		if fieldOf(x, m) == field {
			return true
		}
	}
	return false
}

// CheckRequest reports what keeps a request from being sent as it is to a fal video endpoint: no model
// (the endpoint id is the path), inputs no field of the endpoint takes (or a single field takes already),
// input names, settings fal's video endpoints have no field for, with a note on the operation (the
// endpoint's own); and, checking, what the catalog says of the model, the duration in the spelling the
// endpoint's parameter shows ("8s").
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "the model (the endpoint id) is the request path; none given"})
	}
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		d.Note("operation_by_endpoint", "operation", "a fal endpoint's operation is the endpoint's own (the model id); %s is not written in the body", r.Operation)
	}
	m := opt.Model
	for i := range r.Inputs {
		in := &r.Inputs[i]
		f := fieldOf(*in, m)
		switch {
		case f == "" && (!byURL(*in) || !hasSlot(*in)):
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "fal video endpoints take no %s %s input by URL here", in.Kind, in.Role))
			continue
		case f == "":
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "%s takes no %s %s input", m.ID, in.Kind, in.Role))
			continue
		case !queue.IsList(f) && taken(r.Inputs[:i], f, m):
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "%s takes one input", f))
			continue
		}
		if in.Name != "" {
			d.Add(wire.Unrep("input_name_unrepresentable", wire.InputPath(i)+".name", wire.ImpactRemovesMetadata, "fal video endpoints name no inputs"))
		}
		wire.UnsentMedia(d, func() string { return wire.InputPath(i) }, "a fal media URL", &in.Media, "data", "url", "mime_type")
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"output", r.Output != nil}, {"size", r.Size != ""}, {"user", r.User != ""}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "fal video endpoints have no such field"))
		}
	}
	if d.Checking() {
		checkDuration(r, opt, d)
	}
}

// checkDuration reports a duration the model's parameter does not take, in the spelling the parameter
// shows, and what else the catalog says of the model against the request (wire.CheckVideo, which does
// not see the duration: its spelling is the endpoint's).
func checkDuration(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	if s := r.Seconds; s != nil {
		if p := queue.Param(opt.Model, "duration"); p != nil && len(p.When) == 0 {
			if takes, known := p.Takes(unquote(duration(*s, durationForm(r.Extra, opt)))); known && !takes {
				d.Add(wire.Issue{Code: "value_unsupported", Kind: wire.Unsupported, Scope: wire.ScopeModel, Path: "seconds",
					Message: fmt.Sprintf("%s does not take %g seconds", opt.Model.ID, *s), Source: wire.FactSource(opt.Model, "parameters.duration", nil),
					Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, "seconds")}})
			}
		}
	}
	rest := *r
	rest.Seconds = nil
	wire.CheckVideo(Name, &rest, opt, d)
}

func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the model (the endpoint id) is the request path; none given", Name)
	}
	var b wirejson.Builder
	if r.Prompt != "" {
		b.Set("prompt", r.Prompt)
	}
	var us queue.URLs
	for _, in := range r.Inputs {
		if f := fieldOf(in, opt.Model); f != "" && !us.Has(f) {
			us.Add(f, in)
		}
	}
	us.Write(&b)
	if r.Seconds != nil {
		b.Set("duration", duration(*r.Seconds, durationForm(r.Extra, opt)))
	}
	for _, f := range []struct{ name, v string }{{"aspect_ratio", r.AspectRatio}, {"resolution", r.Resolution}} {
		if f.v != "" {
			b.Set(f.name, f.v)
		}
	}
	if r.Audio != nil {
		b.Set("generate_audio", *r.Audio)
	}
	if r.Seed != nil {
		b.Set("seed", *r.Seed)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return queue.Submit(r.Model, b.Bytes()), nil
}

// durationForm is how the duration is written: as decoded, else as the model's parameter shows it.
func durationForm(x neutral.Extra, opt wire.EncodeOptions) string {
	if len(x) > 0 {
		if f := mediawire.Mark(x, Name, "duration"); f != "" {
			return f
		}
	}
	p := queue.Param(opt.Model, "duration")
	switch {
	case p == nil || p.Integer:
		return "number"
	case len(p.Values) > 0:
		for _, v := range p.Values {
			if strings.HasSuffix(v, "s") {
				return "s"
			}
		}
		return "string"
	}
	return "number"
}

// unquote is a JSON string's text, or a number's.
func unquote(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func duration(s float64, form string) json.RawMessage {
	n := strconv.FormatFloat(s, 'f', -1, 64)
	switch form {
	case "s":
		return mediawire.JSON(n + "s")
	case "string":
		return mediawire.JSON(n)
	}
	return json.RawMessage(n)
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	if !queue.IsSubmit(w) {
		return nil, fmt.Errorf("%s: not a submit request: %s %s", Name, w.Method, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Model: queue.ModelOf(w.Path), Prompt: o.String("prompt")}
	for _, s := range slots {
		for _, f := range s.candidates {
			us, err := queue.TakeURLs(o, f)
			if err != nil {
				return nil, err
			}
			for _, u := range us {
				r.Inputs = append(r.Inputs, queue.Input(Name, f, s.role, s.kind, u))
			}
		}
	}
	if raw, ok := o.TakeRaw("duration"); ok && string(raw) != "null" {
		form, v := "number", string(raw)
		var s string
		if json.Unmarshal(raw, &s) == nil {
			form, v = "string", s
			if t, ok := strings.CutSuffix(s, "s"); ok {
				form, v = "s", t
			}
		}
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			r.Seconds = &n
			if form != "number" {
				mediawire.SetMark(&r.Extra, Name, "duration", form)
			}
		} else {
			r.Extra.Set(Name, "duration", raw) // "auto": the endpoint decides
		}
	}
	r.AspectRatio, r.Resolution = o.String("aspect_ratio"), o.String("resolution")
	var audio bool
	if ok, err := o.Take("generate_audio", &audio); err != nil {
		return nil, err
	} else if ok {
		r.Audio = &audio
	}
	var seed int64
	if raw, ok := o["seed"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &seed) == nil {
			delete(o, "seed")
			r.Seed = &seed
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	if !queue.IsSubmit(w) {
		return wire.Peek{}, fmt.Errorf("%s: not a submit request: %s", Name, w.Path)
	}
	return wire.Peek{Model: queue.ModelOf(w.Path)}, nil
}

func (codec) EncodePoll(id string) *wire.Outbound         { return queue.Poll(id) }
func (codec) DecodePoll(w *wire.Inbound) (string, bool)   { return queue.DecodePoll(w) }
func (codec) EncodeResult(id string) *wire.Outbound       { return queue.Result(id) }
func (codec) DecodeResult(w *wire.Inbound) (string, bool) { return queue.DecodeResult(w) }
func (codec) EncodeCancel(id string) *wire.Outbound       { return queue.Cancel(id) }
func (codec) DecodeCancel(w *wire.Inbound) (string, bool) { return queue.DecodeCancel(w) }
func (codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	return queue.DecodeCancelled(Name, w)
}
func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	return queue.EncodeCancelled(Name, c), nil
}

// DecodeResponse reads a queue status (the submit answer and each poll) or a result (the endpoint's
// output, whose video completes the job).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	u := queue.Usage(w)
	j := &neutral.VideoJob{Origin: Name, Usage: u}
	queue.StatusCode(w, &j.Extra, Name)
	if queue.IsStatus(o) {
		j.Job = queue.ReadStatus(Name, o, &j.Extra)
		mediawire.Keep(&j.Extra, Name, o.Rest())
		return j, nil
	}
	j.Status = neutral.JobCompleted
	mediawire.SetMark(&j.Extra, Name, "result", "true")
	if raw, ok := o.TakeRaw("video"); ok && string(raw) != "null" {
		v := neutral.Video{}
		if v.Media, err = queue.ReadFile(Name, raw, &v.Extra); err != nil {
			return nil, fmt.Errorf("video: %w", err)
		}
		j.Videos = []neutral.Video{v}
	}
	mediawire.Keep(&j.Extra, Name, o.Rest())
	return j, nil
}

// EncodeResponse writes a result where the job has its video (or came as one), else a queue status.
func (c codec) EncodeResponse(j *neutral.VideoJob, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(j)
	if err == nil {
		wire.Unread(c.Name(), j, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(j *neutral.VideoJob) (*wire.Response, error) {
	var b wirejson.Builder
	result := len(j.Videos) > 0 || (j.Origin == Name && mediawire.Mark(j.Extra, Name, "result") == "true")
	if result {
		for _, v := range j.Videos[:min(1, len(j.Videos))] {
			b.Set("video", queue.WriteFile(Name, v.Media, v.Extra))
		}
	} else {
		queue.WriteStatus(Name, &b, &j.Job, j.Origin, j.Extra)
	}
	b.Merge(mediawire.Wire(j.Extra, Name))
	w := queue.Respond(b.Bytes(), j.Extra, Name)
	queue.WriteUsage(w, j.Usage)
	return w, nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return queue.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return queue.EncodeError(Name, e) }

// ReadMeta reads fal's retry hint (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.Retryable = ratelimit.FalNeedsRetry(h)
	return m
}
