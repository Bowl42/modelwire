// Package v1images holds the codecs of Kling's image APIs that name the model in the body (model_name),
// relative to the base URL https://api-singapore.klingai.com (https://api-beijing.klingai.com in China):
//
//   - kling.images_generations: POST v1/images/generations (prompt, negative_prompt, one reference image
//     with image_reference, element_list);
//   - kling.omni_image: POST v1/images/omni-image (image_list, element_list, single images or a series);
//   - kling.multi_image2image: POST v1/images/multi-image2image (subject_image_list, scene_image,
//     style_image).
//
// Each starts a task, polled at GET {path}/{id} (a task_id or an external_task_id) and listed at GET
// {path}?pageNum=&pageSize=. Every answer comes in {"code", "message", "request_id", "data"}; a finished
// task lists its images in task_result.images. Images are taken as a URL or Base64 without a data:
// prefix; element ids (Kling's element library) are inputs of no stated role. scene_image and style_image
// are references whose field stays in the input's Extra; other fields stay in the request's Extra.
//
// These APIs also take the access key / secret key JWT (auth.JWTHS256) besides an API key.
//
// Sources (checked 2026-11-18): https://kling.ai/document-api/api/image/3-0-omni/image-generation ,
// .../image/2-1/image-generation , .../image/3-0-omni/image-omni , .../image/o1/image-generation ,
// .../image/2-1/multi-image-to-image (under https://kling.ai/document-api/api/).
package v1images

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/kling/internal/klwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// The dialects and their paths.
const (
	Generations      = "kling.images_generations"
	OmniImage        = "kling.omni_image"
	MultiImage2Image = "kling.multi_image2image"
)

var paths = map[string]string{Generations: "v1/images/generations", OmniImage: "v1/images/omni-image",
	MultiImage2Image: "v1/images/multi-image2image"}

// The three APIs: kling.images_generations, kling.omni_image, kling.multi_image2image.
var (
	GenerationsAPI      = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{name: Generations})
	OmniImageAPI        = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{name: OmniImage})
	MultiImage2ImageAPI = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{name: MultiImage2Image})
)

// codec is the codec of one of the three APIs.
type codec struct{ name string }

// forName returns the codec of a dialect of this package.
func forName(name string) codec { return codec{name: name} }

var (
	_ wire.ImageCodec = codec{}
	_ wire.Jobs       = codec{}
	_ wire.Lists      = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (c codec) Name() string { return c.name }

func (c codec) path() string { return paths[c.name] }

// isElement reports whether an input is an element of Kling's library (its id the file id).
func isElement(in neutral.MediaInput) bool {
	return in.Role == neutral.RoleUnspecified && in.Media.FileID != ""
}

// isImage reports whether an input is a reference image the endpoints take.
func isImage(in neutral.MediaInput) bool {
	return in.Role == neutral.RoleReference && in.Kind == "image" && in.Media.FileID == ""
}

// field is the body field a reference image goes in on multi-image2image: scene_image or style_image as
// decoded, else "" (subject_image_list).
func (c codec) field(in neutral.MediaInput) string {
	if c.name != MultiImage2Image || len(in.Extra) == 0 {
		return ""
	}
	switch f := mediawire.Mark(in.Extra, c.name, "field"); f {
	case "scene_image", "style_image":
		return f
	}
	return ""
}

// CheckRequest reports what keeps a request from being sent as it is to a Kling v1 image endpoint: inputs
// it has no field for (a second image on generations, an earlier scene or style image, elements on
// multi-image2image), input names, settings it has no field for, with notes on what it does as asked and
// on types read from the bytes; and, checking, what the catalog says of the model.
func (c codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, c.name, opt.Dialect)
	klwire.InlineTypes(d, r.Inputs)
	wire.UnnamedInputs(d, r.Inputs)
	first, scene, style := -1, -1, -1
	for i, in := range r.Inputs {
		if !isImage(in) {
			continue
		}
		switch c.field(in) {
		case "scene_image":
			scene = i
		case "style_image":
			style = i
		default:
			if first < 0 {
				first = i
			}
		}
	}
	var elements *wire.Action
	for i := range r.Inputs {
		in := &r.Inputs[i]
		at := func() string { return wire.InputPath(i) }
		switch {
		case isElement(*in):
			if c.name == MultiImage2Image {
				if elements == nil {
					elements = &wire.Action{Key: "remove", Impact: wire.ImpactRemovesInput}
				}
				elements.Edits = append(elements.Edits, wire.Edit{Path: at(), Op: wire.OpRemove})
				continue
			}
			wire.UnsentMedia(d, at, "a Kling element", &in.Media, "file_id")
			continue
		case !isImage(*in):
			d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "%s takes no %s %s input", c.path(), in.Kind, in.Role))
			continue
		case c.name == Generations && i != first:
			d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "v1/images/generations takes one reference image"))
			continue
		case c.field(*in) != "" && i != scene && i != style:
			d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "%s takes one image; a later one is sent there", c.field(*in)))
			continue
		case c.field(*in) != "":
			if x := mediawire.Wire(in.Extra, c.name); len(x) > 0 {
				for _, k := range wire.SortedKeys(x) {
					d.Add(wire.Unrep("input_field_unrepresentable", at()+".extra["+c.name+"]["+k+"]", wire.ImpactRemovesSetting,
						"%s is the image only; it has no %s", c.field(*in), k))
				}
			}
		}
		wire.UnsentMedia(d, at, "a Kling image", &in.Media, "data", "url", "mime_type")
	}
	if elements != nil {
		d.Add(wire.Issue{Code: "input_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "v1/images/multi-image2image takes no elements", Actions: []wire.Action{*elements}})
	}
	if r.Resolution != "" && c.name == MultiImage2Image {
		d.Add(wire.Unrep("field_unrepresentable", "resolution", wire.ImpactRemovesSetting, "v1/images/multi-image2image does not take it"))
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
		wire.CheckImage(c.name, r, opt, d)
	}
}

func (c codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	if r.Model != "" {
		b.Set("model_name", r.Model)
	}
	if r.Prompt != "" || c.name != MultiImage2Image {
		b.Set("prompt", r.Prompt)
	}
	var images, elements []json.RawMessage
	for _, in := range r.Inputs {
		if isElement(in) {
			if c.name == MultiImage2Image {
				continue
			}
			var eb wirejson.Builder
			if mediawire.Mark(in.Extra, c.name, "element_id") == "string" {
				eb.Set("element_id", in.Media.FileID)
			} else {
				eb.Set("element_id", json.RawMessage(in.Media.FileID))
			}
			eb.Merge(mediawire.Wire(in.Extra, c.name))
			elements = append(elements, eb.Bytes())
			continue
		}
		if !isImage(in) {
			continue
		}
		v := klwire.MediaString(in.Media)
		switch field := c.field(in); {
		case c.name == Generations:
			if b.Has("image") {
				continue
			}
			b.Set("image", v)
			b.Merge(mediawire.Wire(in.Extra, c.name))
		case field != "":
			b.Set(field, v)
		default:
			key := "image"
			if c.name == MultiImage2Image {
				key = "subject_image"
			}
			var ib wirejson.Builder
			ib.Set(key, v)
			ib.Merge(mediawire.Wire(in.Extra, c.name))
			images = append(images, ib.Bytes())
		}
	}
	switch c.name {
	case OmniImage:
		if images != nil {
			b.Set("image_list", images)
		}
	case MultiImage2Image:
		if images != nil {
			b.Set("subject_image_list", images)
		}
	}
	if elements != nil {
		b.Set("element_list", elements)
	}
	if r.Resolution != "" && c.name != MultiImage2Image {
		b.Set("resolution", r.Resolution)
	}
	if r.N != nil {
		b.Set("n", *r.N)
	}
	if r.AspectRatio != "" {
		b.Set("aspect_ratio", r.AspectRatio)
	}
	b.Merge(mediawire.Wire(r.Extra, c.name))
	return klwire.JSONRequest(http.MethodPost, c.path(), b.Bytes()), nil
}

func (c codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	if p, _, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?"); p != c.path() {
		return nil, fmt.Errorf("%s: not an image request path: %s", c.name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", c.name, err)
	}
	r := &neutral.ImageRequest{Model: o.String("model_name"), Deferred: true, Resolution: o.String("resolution"),
		AspectRatio: o.String("aspect_ratio")}
	if raw, ok := o.TakeRaw("prompt"); ok {
		_ = json.Unmarshal(raw, &r.Prompt)
		if r.Prompt == "" && c.name == MultiImage2Image {
			o["prompt"] = raw
		}
	}
	ref := func(v string, x *neutral.Extra) neutral.MediaInput {
		in := neutral.MediaInput{Role: neutral.RoleReference, Kind: "image", Media: klwire.ParseMedia(v)}
		if x != nil {
			in.Extra = *x
		}
		return in
	}
	switch c.name {
	case Generations:
		if v := o.String("image"); v != "" {
			var x neutral.Extra
			for _, k := range []string{"image_reference", "image_fidelity", "human_fidelity"} {
				if raw, ok := o.TakeRaw(k); ok {
					x.Set(c.name, k, raw)
				}
			}
			r.Inputs = append(r.Inputs, ref(v, &x))
		}
	case OmniImage, MultiImage2Image:
		list, key := "image_list", "image"
		if c.name == MultiImage2Image {
			list, key = "subject_image_list", "subject_image"
		}
		var items []wirejson.Object
		if _, err := o.Take(list, &items); err != nil {
			return nil, fmt.Errorf("%s %s: %w", c.name, list, err)
		}
		for _, it := range items {
			v := it.String(key)
			var x neutral.Extra
			mediawire.Keep(&x, c.name, it.Rest())
			r.Inputs = append(r.Inputs, ref(v, &x))
		}
		if c.name == MultiImage2Image {
			for _, f := range []string{"scene_image", "style_image"} {
				if v := o.String(f); v != "" {
					var x neutral.Extra
					mediawire.SetMark(&x, c.name, "field", f)
					r.Inputs = append(r.Inputs, ref(v, &x))
				}
			}
		}
	}
	var elements []wirejson.Object
	if _, err := o.Take("element_list", &elements); err != nil {
		return nil, fmt.Errorf("%s element_list: %w", c.name, err)
	}
	for _, e := range elements {
		raw, _ := e.TakeRaw("element_id")
		var id json.Number
		if err := json.Unmarshal(raw, &id); err != nil {
			return nil, fmt.Errorf("%s element_id: %w", c.name, err)
		}
		in := neutral.MediaInput{Role: neutral.RoleUnspecified, Kind: "image", Media: neutral.Media{FileID: id.String()}}
		if raw[0] == '"' {
			mediawire.SetMark(&in.Extra, c.name, "element_id", "string")
		}
		mediawire.Keep(&in.Extra, c.name, e.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	var n int
	if ok, err := o.Take("n", &n); err != nil {
		return nil, fmt.Errorf("%s n: %w", c.name, err)
	} else if ok {
		r.N = &n
	}
	mediawire.Keep(&r.Extra, c.name, o.Rest())
	return r, nil
}

func (c codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var x struct {
		Model string `json:"model_name"`
	}
	err := json.Unmarshal(w.Body, &x)
	return wire.Peek{Model: x.Model}, err
}

func (c codec) EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: c.path() + "/" + url.PathEscape(id)}
}

func (c codec) DecodePoll(w *wire.Inbound) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimPrefix(w.Path, "/"), c.path()+"/")
	if !ok || w.Method != http.MethodGet || id == "" || strings.ContainsAny(id, "/?") {
		return "", false
	}
	id, err := url.PathUnescape(id)
	return id, err == nil
}

// EncodeList reads a page by number (pageNum from 1, pageSize).
func (c codec) EncodeList(q *neutral.JobQuery) *wire.Outbound {
	v := url.Values{}
	if p := q.Page; p != nil {
		if p.Number != nil {
			v.Set("pageNum", strconv.Itoa(*p.Number))
		}
		if p.Limit != nil {
			v.Set("pageSize", strconv.Itoa(*p.Limit))
		}
	}
	for k, raw := range mediawire.Wire(q.Extra, c.name) {
		v.Set(k, mediawire.FormValue(raw))
	}
	path := c.path()
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	return &wire.Outbound{Method: http.MethodGet, Path: path}
}

func (c codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) {
	p, raw, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	if p != c.path() || w.Method != http.MethodGet {
		return nil, false
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	q := &neutral.JobQuery{}
	for k := range v {
		switch k {
		case "pageNum", "pageSize":
			n, err := strconv.Atoi(v.Get(k))
			if err != nil {
				return nil, false
			}
			if q.Page == nil {
				q.Page = &neutral.Page{}
			}
			if k == "pageNum" {
				q.Page.Number = &n
			} else {
				q.Page.Limit = &n
			}
		default:
			q.Extra.Set(c.name, k, mediawire.JSON(v.Get(k)))
		}
	}
	return q, true
}

var times = []string{"created_at", "updated_at"}

// readTask reads a task object: task_id, task_status, task_status_msg (why it failed), and the images of
// task_result.
func (c codec) readTask(raw json.RawMessage) (*neutral.Job, []neutral.Image, wirejson.Object, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s task: %w", c.name, err)
	}
	j := &neutral.Job{ID: o.String("task_id")}
	if st := o.String("task_status"); st != "" {
		j.Status, j.Detail = klwire.Statuses[st], st
	}
	if raw, ok := o["task_status_msg"]; ok && j.Status == neutral.JobFailed {
		delete(o, "task_status_msg")
		var msg string
		_ = json.Unmarshal(raw, &msg)
		j.Error = &neutral.Error{Kind: neutral.ErrOther, Message: msg, Origin: c.name}
	}
	var images []neutral.Image
	if raw, ok := o["task_result"]; ok {
		tr, err := wirejson.Parse(raw)
		if err == nil {
			var list []wirejson.Object
			if _, err := tr.Take("images", &list); err != nil {
				return nil, nil, nil, fmt.Errorf("%s task_result.images: %w", c.name, err)
			}
			for _, it := range list {
				img := neutral.Image{Media: klwire.ParseMedia(it.String("url"))}
				mediawire.Keep(&img.Extra, c.name, it.Rest())
				images = append(images, img)
			}
			if list != nil && len(list) == 0 {
				images = []neutral.Image{}
			}
			if len(tr) == 0 {
				delete(o, "task_result")
			} else {
				o["task_result"] = mediawire.JSON(tr)
			}
		}
	}
	return j, images, o, nil
}

func (c codec) writeTask(j *neutral.Job, own bool, images []neutral.Image, rest map[string]json.RawMessage, result bool) json.RawMessage {
	var b wirejson.Builder
	b.Set("task_id", j.ID)
	b.Set("task_status", klwire.WireStatus(j, own, "succeed"))
	if j.Error != nil {
		b.Set("task_status_msg", j.Error.Message)
	}
	for _, k := range mediawire.SortedKeys(rest) {
		if k != "task_result" {
			b.Set(k, rest[k])
		}
	}
	if images != nil || result {
		var tr wirejson.Builder
		if raw, ok := rest["task_result"]; ok {
			if o, err := wirejson.Parse(raw); err == nil {
				for _, k := range mediawire.SortedKeys(o) {
					tr.Set(k, o[k])
				}
			}
		}
		list := []json.RawMessage{}
		for _, img := range images {
			var ib wirejson.Builder
			ib.Set("url", klwire.MediaString(img.Media))
			ib.Merge(mediawire.Wire(img.Extra, c.name))
			list = append(list, ib.Bytes())
		}
		tr.Set("images", list)
		b.Set("task_result", json.RawMessage(tr.Bytes()))
	} else if raw, ok := rest["task_result"]; ok {
		b.Set("task_result", raw)
	}
	return b.Bytes()
}

// DecodeResponse reads a task's creation or a poll's answer.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	env, err := klwire.Open(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", c.name, err)
	}
	j, images, rest, err := c.readTask(env.Data)
	if err != nil {
		return nil, err
	}
	r := &neutral.ImageResponse{Job: j, Images: images, Origin: c.name}
	if images != nil && len(images) == 0 {
		mediawire.SetMark(&r.Extra, c.name, "images", "empty")
	}
	env.Keep(&r.Extra, c.name)
	mediawire.Keep(&r.Extra, c.name, rest.Rest())
	return r, nil
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.ImageResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	job := r.Job
	if job == nil {
		job = &neutral.Job{Status: neutral.JobCompleted}
	}
	task := c.writeTask(job, r.Origin == c.name, r.Images, mediawire.Wire(r.Extra, c.name),
		mediawire.Mark(r.Extra, c.name, "images") == "empty")
	w := wire.JSONResponse(klwire.Seal(task, r.Extra, c.name))
	wire.Unread(c.name, r, w, c.DecodeResponse, opt)
	return w, nil
}

// DecodeJobs reads a list's answer ({"data": [task]}); a listed task's images stay in its Extra.
func (c codec) DecodeJobs(w *wire.Response) (*neutral.JobPage, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	env, err := klwire.Open(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s list: %w", c.name, err)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(env.Data, &items); err != nil {
		return nil, fmt.Errorf("%s list: %w", c.name, err)
	}
	p := &neutral.JobPage{Origin: c.name, Jobs: []neutral.ListedJob{}}
	for _, it := range items {
		o, err := wirejson.Parse(it)
		if err != nil {
			return nil, err
		}
		var j neutral.ListedJob
		j.ID = o.String("task_id")
		if st := o.String("task_status"); st != "" {
			j.Status, j.Detail = klwire.Statuses[st], st
		}
		for i, dst := range []*int64{&j.Created, &j.Updated} {
			if _, err := o.Take(times[i], dst); err != nil {
				return nil, err
			}
		}
		mediawire.Keep(&j.Extra, c.name, o.Rest())
		p.Jobs = append(p.Jobs, j)
	}
	env.Keep(&p.Extra, c.name)
	return p, nil
}

func (c codec) EncodeJobs(p *neutral.JobPage) (*wire.Response, error) {
	items := []json.RawMessage{}
	for _, j := range p.Jobs {
		rest := mediawire.Wire(j.Extra, c.name)
		if rest == nil {
			rest = map[string]json.RawMessage{}
		}
		for i, t := range []int64{j.Created, j.Updated} {
			if t != 0 {
				rest[times[i]] = mediawire.JSON(t)
			}
		}
		items = append(items, c.writeTask(&j.Job, klwire.Statuses[j.Detail] == j.Status, nil, rest, false))
	}
	return wire.JSONResponse(klwire.Seal(items, p.Extra, c.name)), nil
}

func (c codec) DecodeError(w *wire.Response) *neutral.Error {
	return klwire.Decode(c.name, w.Status, w.Body)
}

func (c codec) EncodeError(e *neutral.Error) *wire.Response { return klwire.Encode(c.name, e) }
