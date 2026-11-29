// Package videotemplate is the codec of MiniMax's Video Agent, minimax.video_template: POST
// /v1/video_template_generation fills a video template (template_id) with text and media inputs and
// starts a task; GET /v1/query/video_template_generation?task_id= polls it; a finished task gives the
// video's URL (valid 9 hours).
//
// A template is not a model: template_id and the template's text_inputs stay in Extra (the neutral
// Model and Prompt are not set); media_inputs are reference images, in order.
//
// Sources (checked 2026-11-18): https://platform.minimax.io/docs/api-reference/video-agent-create.md ,
// https://platform.minimax.io/docs/api-reference/video-agent-query.md (their OpenAPI document and
// examples), https://platform.minimax.io/docs/faq/video-agent-templates.md .
package videotemplate

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "minimax.video_template"
	// Paths are relative to https://api.minimax.io (https://api.minimax.cn).
	Path      = "v1/video_template_generation"
	QueryPath = "v1/query/video_template_generation"
)

// VideoTemplate is the MiniMax video template API (minimax.video_template).
var VideoTemplate = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the minimax.video_template codec.
type codec struct{}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return mmwire.TraceHeader }

func (codec) Name() string { return Name }

// CheckRequest reports what the template body has no place for: a request without a template (Required),
// an operation other than generating, input names, inputs other than images by URL or data (an image
// goes as a reference image, the one kind media_inputs holds), and the fields it has none for (a
// template is not a model and takes no prompt); and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	if _, ok := r.Extra.Of(Name)["template_id"]; !ok {
		d.Add(wire.Issue{Code: "template_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "extra[" + Name + "][template_id]",
			Message: "the request names no template (template_id in Extra)"})
	}
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		d.Add(wire.Unrep("operation_unrepresentable", "operation", wire.ImpactChangesGenerationControl, "a video template only generates (not %s)", r.Operation))
	}
	wire.UnnamedInputs(d, r.Inputs)
	for i, in := range r.Inputs {
		if !takesInput(in) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "a template takes images"))
			continue
		}
		wire.RoleAs(d, wire.InputPath(i), in, neutral.RoleReference, "media_inputs")
	}
	wire.UnsentFields(d, "a video template", r, takes)
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

// takes are the request fields the body carries (operation as generating, the one it does).
var takes = []string{"operation", "inputs", "extra"}

// takesInput reports whether an input goes in media_inputs: an image by URL or data.
func takesInput(in neutral.MediaInput) bool { return in.Kind == "image" && in.Media.FileID == "" }

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	x := mediawire.Wire(r.Extra, Name)
	if _, ok := x["template_id"]; !ok {
		return nil, fmt.Errorf("%s: the request names no template (template_id in Extra)", Name)
	}
	var b wirejson.Builder
	b.Set("template_id", x["template_id"])
	if v, ok := x["text_inputs"]; ok {
		b.Set("text_inputs", v)
	}
	var media []json.RawMessage
	for _, in := range r.Inputs {
		if !takesInput(in) {
			continue // CheckRequest reports it
		}
		var mb wirejson.Builder
		mb.Set("value", mmwire.Media(in.Media))
		mb.Merge(mediawire.Wire(in.Extra, Name))
		media = append(media, mb.Bytes())
	}
	if media != nil {
		b.Set("media_inputs", media)
	}
	b.Merge(x)
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(),
		Body: body.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not the template path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Operation: neutral.VideoGenerate}
	var media []map[string]json.RawMessage
	if _, err := o.Take("media_inputs", &media); err != nil {
		return nil, fmt.Errorf("media_inputs: %w", err)
	}
	for _, m := range media {
		mo := wirejson.Object(m)
		in := neutral.MediaInput{Role: neutral.RoleReference, Kind: "image", Media: mmwire.ParseMedia(mo.String("value"))}
		mediawire.Keep(&in.Extra, Name, mo.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return wire.Peek{}, nil }

func (codec) EncodePoll(id string) *wire.Outbound {
	return mmwire.EncodeQuery(QueryPath, "task_id", id)
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) {
	return mmwire.DecodeQuery(w, QueryPath, "task_id")
}

var statuses = map[string]neutral.JobStatus{"Preparing": neutral.JobPending, "Processing": neutral.JobRunning,
	"Success": neutral.JobCompleted, "Fail": neutral.JobFailed}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "Preparing", neutral.JobRunning: "Processing",
	neutral.JobCompleted: "Success", neutral.JobFailed: "Fail", neutral.JobCancelled: "Fail", neutral.JobExpired: "Fail"}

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
	if u := o.String("video_url"); u != "" {
		j.Videos = []neutral.Video{{Media: neutral.Media{URL: u}}}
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
	if len(j.Videos) > 0 && j.Videos[0].Media.URL != "" {
		b.Set("video_url", j.Videos[0].Media.URL)
	}
	x := mediawire.Wire(j.Extra, Name)
	if _, ok := x["base_resp"]; !ok {
		base := mmwire.BaseOf(Name, j.Error)
		if j.Error == nil {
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
