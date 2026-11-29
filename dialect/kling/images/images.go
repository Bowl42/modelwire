// Package images is the codec of Kling's image generation API that names the model in the path,
// kling.images, relative to the base URL https://api-singapore.klingai.com (https://api-beijing.klingai.com
// in China): POST image-generation/{model} (single images or a series) or long-image-generation/{model}
// (one long image: settings.skill ecommerce or webpage) starts a task; GET tasks?task_ids={id} polls it;
// POST tasks lists tasks. Every answer comes in {"code", "message", "request_id", "data"}; images come
// back as URLs.
//
// A request's inputs are a contents list: refer_image references, style_refer_image and
// subject_refer_image (long images: references whose type stays in the input's Extra), and element ids
// (Kling's element library: inputs of no stated role). Each input's id, the name the prompt cites it by,
// is the input's Name. settings.n is N; settings.result_type, series_amount, skill and length stay in
// Extra under dotted names, as do options.
//
// Sources (checked 2026-11-18): https://kling.ai/document-api/api/image/4-0/image-generation ,
// https://kling.ai/document-api/api/image/4-0/long-image-generation .
package images

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/kling/internal/klwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const Name = "kling.images"

// The operations, the first segment of a request's path.
const (
	ImageGeneration     = "image-generation"
	LongImageGeneration = "long-image-generation"
)

// Images is the Kling image API (kling.images).
var Images = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the kling.images codec.
type codec struct{}

var (
	_ wire.ImageCodec = codec{}
	_ wire.Jobs       = codec{}
	_ wire.Lists      = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

func contentType(in neutral.MediaInput) string {
	if len(in.Extra) > 0 {
		if t := mediawire.Mark(in.Extra, Name, "type"); t != "" {
			return t
		}
	}
	switch {
	case in.Role == neutral.RoleReference && in.Kind == "image":
		return "refer_image"
	case in.Role == neutral.RoleUnspecified && in.Media.FileID != "":
		return "element"
	}
	return ""
}

// CheckRequest reports what keeps a request from being sent as it is to Kling's image generation: no
// model (it is part of the path), inputs the contents list has no member for, media fields a member does
// not carry, settings it has no field for, with notes on what it does as asked and on types read from the
// bytes; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	klwire.InlineTypes(d, r.Inputs)
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "the model is part of the path; none given"})
	}
	for i := range r.Inputs {
		in := &r.Inputs[i]
		typ := contentType(*in)
		if typ == "" {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "Kling image generation takes no %s %s input", in.Kind, in.Role))
			continue
		}
		klwire.CheckMember(d, i, in, typ)
	}
	if r.Deliver == neutral.DeliverURL {
		wire.AsAsked(d, "deliver", "Kling answers with URLs")
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"background", r.Background != ""}, {"compression", r.Compression != nil}, {"deliver", r.Deliver == neutral.DeliverData},
		{"format", r.Format != ""}, {"moderation", r.Moderation != ""}, {"partial_images", r.PartialImages != nil},
		{"quality", r.Quality != ""}, {"seed", r.Seed != nil}, {"size", r.Size != ""}, {"stream", r.Stream}, {"user", r.User != ""}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "Kling image generation does not take it"))
		}
	}
	if d.Checking() {
		wire.CheckImage(Name, r, opt, d)
	}
}

func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the model is part of the path; none given", Name)
	}
	op := mediawire.Mark(r.Extra, Name, "operation")
	if op == "" {
		op = ImageGeneration
	}
	var contents []json.RawMessage
	if r.Prompt != "" {
		var pb wirejson.Builder
		pb.Set("type", "prompt")
		pb.Set("text", r.Prompt)
		x := r.Extra.Of(Name)
		for _, k := range mediawire.SortedKeys(x) {
			if f, ok := strings.CutPrefix(k, "@prompt."); ok {
				pb.Set(f, x[k])
			}
		}
		contents = append(contents, pb.Bytes())
	}
	for _, in := range r.Inputs {
		if typ := contentType(in); typ != "" {
			contents = append(contents, klwire.Member(in, typ, Name))
		}
	}
	if at := mediawire.Mark(r.Extra, Name, "prompt_at"); at != "" && len(contents) > 1 && r.Prompt != "" {
		if n, err := strconv.Atoi(at); err == nil && n > 0 && n < len(contents) {
			p := contents[0]
			contents = append(contents[1:n+1:n+1], append([]json.RawMessage{p}, contents[n+1:]...)...)
		}
	}
	var b wirejson.Builder
	b.Set("contents", contents)
	if r.N != nil {
		b.SetPath("settings.n", *r.N)
	}
	if r.Resolution != "" {
		b.SetPath("settings.resolution", r.Resolution)
	}
	if r.AspectRatio != "" {
		b.SetPath("settings.aspect_ratio", r.AspectRatio)
	}
	klwire.MergeExtra(&b, r.Extra, Name)
	return klwire.JSONRequest(http.MethodPost, op+"/"+r.Model, b.Bytes()), nil
}

func splitPath(p string) (op, model string, ok bool) {
	p, _, _ = strings.Cut(strings.TrimPrefix(p, "/"), "?")
	op, model, ok = strings.Cut(p, "/")
	if op != ImageGeneration && op != LongImageGeneration {
		return "", "", false
	}
	return op, model, ok && model != "" && !strings.Contains(model, "/")
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	op, model, ok := splitPath(w.Path)
	if !ok {
		return nil, fmt.Errorf("%s: not an image request path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.ImageRequest{Model: model, Deferred: true}
	mediawire.SetMark(&r.Extra, Name, "operation", op)
	if raw, ok := o.TakeRaw("contents"); ok {
		cs, err := klwire.ReadContents(raw)
		if err != nil {
			return nil, fmt.Errorf("%s contents: %w", Name, err)
		}
		for i, c := range cs {
			switch c.Type {
			case "prompt":
				r.Prompt = c.Raw.String("text")
				if i > 0 {
					mediawire.SetMark(&r.Extra, Name, "prompt_at", strconv.Itoa(i))
				}
				for k, v := range c.Raw {
					r.Extra.Set(Name, "@prompt."+k, v)
				}
			case "element":
				r.Inputs = append(r.Inputs, klwire.Input(c, neutral.RoleUnspecified, "image", Name, "element"))
			default:
				r.Inputs = append(r.Inputs, klwire.Input(c, neutral.RoleReference, "image", Name, "refer_image"))
			}
		}
	}
	if raw, ok := o.TakeRaw("settings"); ok {
		s, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s settings: %w", Name, err)
		}
		r.Resolution, r.AspectRatio = s.String("resolution"), s.String("aspect_ratio")
		var n int
		if ok, err := s.Take("n", &n); err != nil {
			return nil, fmt.Errorf("%s settings.n: %w", Name, err)
		} else if ok {
			r.N = &n
		}
		for k, v := range s {
			r.Extra.Set(Name, "settings."+k, v)
		}
	}
	if raw, ok := o.TakeRaw("options"); ok {
		klwire.KeepNested(&r.Extra, Name, "options", raw)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	_, model, ok := splitPath(w.Path)
	if !ok {
		return wire.Peek{}, fmt.Errorf("%s: not an image request path: %s", Name, w.Path)
	}
	return wire.Peek{Model: model}, nil
}

func (codec) EncodePoll(id string) *wire.Outbound { return klwire.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return klwire.DecodePoll(w) }

func (codec) EncodeList(q *neutral.JobQuery) *wire.Outbound {
	return klwire.EncodeList(q, Name, "image")
}

func (codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) {
	return klwire.DecodeList(w, Name, "image")
}

// DecodeResponse reads a task's creation ({"data": task}) or a poll's answer ({"data": [task]}) with its
// image outputs.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	env, err := klwire.Open(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	raw, list, err := klwire.TaskData(env.Data)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	t, err := klwire.ReadTask(raw, Name, "image")
	if err != nil {
		return nil, err
	}
	job := t.Job
	r := &neutral.ImageResponse{Job: &job, Usage: t.Usage, Origin: Name}
	env.Keep(&r.Extra, Name)
	if list {
		mediawire.SetMark(&r.Extra, Name, "list", "true")
	}
	for _, o := range t.Outputs {
		img := neutral.Image{Media: klwire.ParseMedia(o.String("url"))}
		mediawire.Keep(&img.Extra, Name, o.Rest())
		r.Images = append(r.Images, img)
	}
	if t.Others != nil {
		r.Extra.Set(Name, "@other_outputs", mediawire.JSON(t.Others))
	}
	mediawire.Keep(&r.Extra, Name, t.Rest)
	return r, nil
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.ImageResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r)
	if err == nil {
		wire.Unread(c.Name(), r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(r *neutral.ImageResponse) (*wire.Response, error) {
	own := r.Origin == Name
	job := r.Job
	if job == nil {
		job = &neutral.Job{Status: neutral.JobCompleted}
	}
	var outs []json.RawMessage
	for _, img := range r.Images {
		var b wirejson.Builder
		b.Set("type", "image")
		b.Set("url", klwire.MediaString(img.Media))
		b.Merge(mediawire.Wire(img.Extra, Name))
		outs = append(outs, b.Bytes())
	}
	var others []json.RawMessage
	if raw, ok := r.Extra.Of(Name)["@other_outputs"]; ok {
		_ = json.Unmarshal(raw, &others)
		if others == nil {
			others = []json.RawMessage{}
		}
	}
	var usage *neutral.Usage
	if klwire.HasUsage(r.Usage) && own {
		usage = r.Usage
	}
	task := klwire.WriteTask(job, own, outs, others, usage, Name, mediawire.Wire(r.Extra, Name))
	var data any = task
	if mediawire.Mark(r.Extra, Name, "list") == "true" || !own && (job.Status != neutral.JobPending || len(r.Images) > 0) {
		data = []json.RawMessage{task}
	}
	return wire.JSONResponse(klwire.Seal(data, r.Extra, Name)), nil
}

func (c codec) DecodeJobs(w *wire.Response) (*neutral.JobPage, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	env, err := klwire.Open(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s list: %w", Name, err)
	}
	p, err := klwire.ReadPage(env.Data, Name, func(raw json.RawMessage) (neutral.ListedJob, error) {
		return klwire.ListedTask(raw, Name)
	})
	if err != nil {
		return nil, err
	}
	env.Keep(&p.Extra, Name)
	return p, nil
}

func (codec) EncodeJobs(p *neutral.JobPage) (*wire.Response, error) {
	var items []json.RawMessage
	for _, j := range p.Jobs {
		items = append(items, klwire.WriteListed(j, Name))
	}
	return wire.JSONResponse(klwire.Seal(klwire.WritePage(p, Name, items), p.Extra, Name)), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return klwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return klwire.Encode(Name, e) }
