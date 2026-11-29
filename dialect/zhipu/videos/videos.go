// Package videos is the codec of Zhipu's video generation, zhipu.videos: POST /videos/generations starts
// a task (CogVideoX, Vidu) and GET /async-result/{id} polls it; the result lists the videos in
// video_result, each with its cover image.
//
// image_url is the image a video is made from (a string: a RoleSource input), or a list whose meaning the
// model decides: frames (cogvideox-3, the start-end models: first, then last) or reference images (the
// reference models). The decoder reads a list's roles from the facts its catalog (WithCatalog) has on the
// request's model (video frame_images, max_input_references); without a catalog, or for a model it does not
// describe so, the inputs are RoleUnspecified, written back in their order. The encoder writes a first frame alone as the
// string as well.
// quality, fps, style, movement_amplitude and watermark_enabled stay in Extra.
//
// Sources (checked 2026-11-18): https://docs.bigmodel.cn/api-reference/模型-api/视频生成异步 ,
// https://docs.bigmodel.cn/api-reference/模型-api/查询异步结果 , https://docs.z.ai/api-reference/video/generate-video ,
// the model pages https://docs.bigmodel.cn/cn/guide/models/video-generation/cogvideox-3 , .../viduq1 ,
// .../vidu2 , and the OpenAPI documents behind them.
package videos

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/zhipu/internal/zpwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "zhipu.videos"
	// Path is relative to https://open.bigmodel.cn/api/paas/v4.
	Path = "videos/generations"
)

// Videos is the Zhipu video API (zhipu.videos).
var Videos = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the zhipu.videos codec. The wire does not say what an image_url list is; the decoder reads it
// from Catalog where set (the registered codec has none: build one with the catalog to decode with).
type codec struct {
	Catalog *catalog.Catalog
}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// placement is where image_url takes a request's inputs from: the first source, first frame and last
// frame (-1: none), and every reference and every unspecified input of a list.
type placement struct {
	source, first, last int
	refs, unspecified   int
}

// sendable reports whether image_url can carry an input at all: an image by URL or bytes.
func sendable(in neutral.MediaInput) bool {
	return in.Kind == "image" && in.Voice == nil && in.Media.FileID == ""
}

func place(r *neutral.VideoRequest) placement {
	p := placement{source: -1, first: -1, last: -1}
	for i, in := range r.Inputs {
		if !sendable(in) {
			continue
		}
		switch {
		case in.Role == neutral.RoleSource && p.source < 0:
			p.source = i
		case in.Role == neutral.RoleFirstFrame && p.first < 0:
			p.first = i
		case in.Role == neutral.RoleLastFrame && p.last < 0:
			p.last = i
		case in.Role == neutral.RoleReference:
			p.refs++
		case in.Role == neutral.RoleUnspecified && in.Extra.Of(Name) != nil:
			p.unspecified++
		}
	}
	return p
}

// takes reports whether image_url takes input i.
func (p placement) takes(r *neutral.VideoRequest, i int) bool {
	in := r.Inputs[i]
	if !sendable(in) {
		return false
	}
	switch in.Role {
	case neutral.RoleReference:
		return true
	case neutral.RoleUnspecified:
		return in.Extra.Of(Name) != nil
	}
	return i == p.source || i == p.first || i == p.last
}

// kinds counts what image_url is asked to be: one image, frames, references, a list as it came.
func (p placement) kinds() int {
	n := 0
	for _, set := range []bool{p.source >= 0, p.first >= 0 || p.last >= 0, p.refs > 0, p.unspecified > 0} {
		if set {
			n++
		}
	}
	return n
}

// list reports whether image_url is a list: anything but a source, or a first frame alone (unless it
// was decoded from a list).
func (p placement) list(r *neutral.VideoRequest) bool {
	return p.source < 0 && (p.first < 0 || p.last >= 0 || len(r.Extra) > 0 && mediawire.Mark(r.Extra, Name, "image") == "list")
}

// holds reports whether image_url holds input i: of a request that asks it to be one thing (kinds 1).
func (p placement) holds(r *neutral.VideoRequest, i int) bool {
	switch {
	case p.source >= 0:
		return i == p.source
	case p.first >= 0:
		return i == p.first || i == p.last
	case p.refs > 0:
		return p.takes(r, i) && r.Inputs[i].Role == neutral.RoleReference
	}
	return p.takes(r, i) && r.Inputs[i].Role == neutral.RoleUnspecified
}

// held counts the inputs image_url holds.
func (p placement) held(r *neutral.VideoRequest) int {
	n := 0
	for i := range r.Inputs {
		if p.holds(r, i) {
			n++
		}
	}
	return n
}

// at is the place in image_url of input i, which it holds: frames first then last, the rest in order.
func (p placement) at(r *neutral.VideoRequest, i int) int {
	if p.source < 0 && p.first >= 0 {
		if i == p.first {
			return 0
		}
		return 1
	}
	k := 0
	for j := 0; j < i; j++ {
		if p.holds(r, j) {
			k++
		}
	}
	return k
}

// CheckRequest reports what keeps a request from being sent as it is to Zhipu's video generation: inputs
// image_url cannot carry, image_url asked to be two things at once or a last frame without a first,
// inputs whose role image_url reads back as another, settings it has no field for; and, checking, what
// the catalog says of the model.
func (c codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	if r.Output != nil {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "%s keeps the outputs itself", Name))
	}
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("Zhipu's video generation only generates (not %s)", r.Operation)})
	}
	p := place(r)
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if !p.takes(r, i) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "Zhipu's video generation takes no %s %s input", in.Kind, in.Role))
			continue
		}
		wire.UnsentMedia(d, func() string { return wire.InputPath(i) }, "an image_url image", &in.Media, "data", "url", "mime_type")
	}
	switch {
	case p.kinds() > 1:
		d.Add(wire.Issue{Code: "inputs_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "image_url is one image, frames or references, not several of them"})
	case p.source < 0 && p.last >= 0 && p.first < 0:
		d.Add(wire.Issue{Code: "first_frame_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "a last frame needs a first frame"})
	case p.kinds() == 1:
		// image_url says no roles: one image reads back as the source, a list by the catalog's facts on the model
		var roles []neutral.MediaRole // nil: one image, the source
		if p.list(r) {
			roles = listRoles(c.Catalog, r.Model, p.held(r))
		}
		for i := range r.Inputs {
			if !p.holds(r, i) {
				continue
			}
			want := neutral.RoleSource
			if roles != nil {
				want = roles[p.at(r, i)]
			}
			switch in := r.Inputs[i]; {
			case in.Role == want:
			case want == neutral.RoleUnspecified:
				d.Add(unspecified(i, in))
			default:
				wire.RoleAs(d, wire.InputPath(i), in, want, "image_url")
			}
		}
	}
	if r.Resolution != "" {
		d.Add(wire.Unrep("field_unrepresentable", "resolution", wire.ImpactRemovesSetting, "Zhipu's video generation does not take it"))
	}
	if r.Seed != nil {
		d.Add(wire.Unrep("field_unrepresentable", "seed", wire.ImpactRemovesSetting, "Zhipu's video generation does not take it"))
	}
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

// unspecified is the issue of an input a list of image_url reads back without a role (no catalog says
// what the list is to the model): the action makes it such an input, as a list decodes.
func unspecified(i int, in neutral.MediaInput) wire.Issue {
	path := wire.InputPath(i)
	x := map[string]json.RawMessage{"@role": mediawire.JSON("list")}
	for k, v := range in.Extra.Of(Name) {
		x[k] = v
	}
	a := wire.Set("as_unspecified", wire.ImpactChangesRepresentation, path+".role", neutral.RoleUnspecified)
	a.Edits = append(a.Edits, wire.Set("", "", path+".extra["+Name+"]", x).Edits...)
	return wire.Issue{Code: "input_role_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path + ".role",
		Message: fmt.Sprintf("image_url holds a list whose roles the model decides; this is a %s input", in.Role), Actions: []wire.Action{a}}
}

func (c codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		return nil, fmt.Errorf("%s: Zhipu's video generation only generates (not %s)", Name, r.Operation)
	}
	p := place(r)
	if p.kinds() > 1 {
		return nil, fmt.Errorf("%s: image_url is one image, frames or references, not several of them", Name)
	}
	if p.source < 0 && p.last >= 0 && p.first < 0 {
		return nil, fmt.Errorf("%s: a last frame needs a first frame", Name)
	}
	var b wirejson.Builder
	b.Set("model", r.Model)
	if r.Prompt != "" {
		b.Set("prompt", r.Prompt)
	}
	if p.kinds() == 1 {
		bare := mediawire.Mark(r.Extra, Name, "image") == "base64"
		if p.list(r) {
			files := make([]string, p.held(r))
			for i, in := range r.Inputs {
				if p.holds(r, i) {
					files[p.at(r, i)] = zpwire.File(in.Media, bare)
				}
			}
			b.Set("image_url", files)
		} else {
			for i, in := range r.Inputs {
				if p.holds(r, i) {
					b.Set("image_url", zpwire.File(in.Media, bare))
				}
			}
		}
	}
	if r.Size != "" {
		b.Set("size", r.Size)
	}
	if r.AspectRatio != "" {
		b.Set("aspect_ratio", r.AspectRatio)
	}
	if r.Seconds != nil {
		b.Set("duration", json.RawMessage(strconv.FormatFloat(*r.Seconds, 'f', -1, 64)))
	}
	if r.Audio != nil {
		b.Set("with_audio", *r.Audio)
	}
	if r.User != "" {
		b.Set("user_id", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return zpwire.JSONRequest(Path, b.Bytes()), nil
}

func (c codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path && p != "" {
		return nil, fmt.Errorf("%s: not a video generation path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Model: o.String("model"), Operation: neutral.VideoGenerate, Prompt: o.String("prompt"),
		Size: o.String("size"), AspectRatio: o.String("aspect_ratio"), User: o.String("user_id")}
	image := func(s string, role neutral.MediaRole) {
		m, bare := zpwire.ParseFile(s)
		if bare {
			mediawire.SetMark(&r.Extra, Name, "image", "base64")
		}
		in := neutral.MediaInput{Role: role, Kind: "image", Media: m}
		if role == neutral.RoleUnspecified {
			mediawire.SetMark(&in.Extra, Name, "role", "list")
		}
		r.Inputs = append(r.Inputs, in)
	}
	if raw, ok := o.TakeRaw("image_url"); ok {
		var one string
		var many []string
		switch {
		case json.Unmarshal(raw, &one) == nil:
			image(one, neutral.RoleSource)
		case json.Unmarshal(raw, &many) == nil:
			roles := listRoles(c.Catalog, r.Model, len(many))
			for i, s := range many {
				image(s, roles[i])
			}
			mediawire.SetMark(&r.Extra, Name, "image", "list")
		default:
			return nil, fmt.Errorf("%s request: image_url is not a string or a list", Name)
		}
	}
	var d float64
	if ok, err := o.Take("duration", &d); err != nil {
		return nil, err
	} else if ok {
		r.Seconds = &d
	}
	var audio bool
	if ok, err := o.Take("with_audio", &audio); err != nil {
		return nil, err
	} else if ok {
		r.Audio = &audio
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// listRoles reads the roles of n images in a list from the catalog's facts on the model: its frames in
// order, or references; RoleUnspecified where there is no catalog or it does not say.
func listRoles(cat *catalog.Catalog, model string, n int) []neutral.MediaRole {
	roles := make([]neutral.MediaRole, n)
	for i := range roles {
		roles[i] = neutral.RoleUnspecified
	}
	if cat == nil {
		return roles
	}
	m, ok := cat.Model(model)
	if !ok {
		// a model Zhipu serves without a publisher's model file: its offer on the zhipu site
		if p, found := cat.Provider("zhipu"); found {
			if o, found := p.Offer(model); found {
				m, _ = o.Model()
			}
		}
	}
	if m == nil || m.Video == nil {
		return roles
	}
	frames, refs := m.Video.FrameImages, m.Video.MaxInputReferences["image"]
	switch {
	case len(frames) > 0 && refs == 0 && n <= len(frames):
		for i := range roles {
			roles[i] = neutral.MediaRole(frames[i])
		}
	case refs > 0 && len(frames) == 0:
		for i := range roles {
			roles[i] = neutral.RoleReference
		}
	}
	return roles
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	m, err := zpwire.Model(w.Body)
	return wire.Peek{Model: m}, err
}

func (codec) EncodePoll(id string) *wire.Outbound { return zpwire.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return zpwire.DecodePoll(w) }

// DecodeResponse reads the task a request started ({"model", "id", "request_id", "task_status"}) or a
// poll's answer (task_status, video_result).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	j := &neutral.VideoJob{Model: o.String("model"), Origin: Name}
	j.ID = o.String("id")
	if st := o.String("task_status"); st != "" {
		j.Status, j.Detail = zpwire.Statuses[st], st
	}
	var results []map[string]json.RawMessage
	if ok, err := o.Take("video_result", &results); err != nil {
		return nil, err
	} else if ok && len(results) == 0 {
		mediawire.SetMark(&j.Extra, Name, "video_result", "empty")
	}
	for _, x := range results {
		xo := wirejson.Object(x)
		v := neutral.Video{Media: neutral.Media{URL: xo.String("url")}}
		mediawire.Keep(&v.Extra, Name, xo.Rest())
		j.Videos = append(j.Videos, v)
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
	if j.Model != "" {
		b.Set("model", j.Model)
	}
	if j.ID != "" {
		b.Set("id", j.ID)
	}
	b.Set("task_status", zpwire.WireStatus(&j.Job))
	if len(j.Videos) > 0 || mediawire.Mark(j.Extra, Name, "video_result") == "empty" {
		results := []json.RawMessage{}
		for _, v := range j.Videos {
			var vb wirejson.Builder
			vb.Set("url", v.Media.URL)
			vb.Merge(mediawire.Wire(v.Extra, Name))
			results = append(results, vb.Bytes())
		}
		b.Set("video_result", results)
	}
	b.Merge(mediawire.Wire(j.Extra, Name))
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return zpwire.Decode(Name, w.Status, w.Body)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response { return zpwire.Encode(Name, e) }

// WithCatalog is the API of a codec that reads a list's roles from a catalog's facts;
// it is not registered.
func WithCatalog(c *catalog.Catalog) *dialect.Videos {
	return apis.Unregistered[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{Catalog: c})
}
