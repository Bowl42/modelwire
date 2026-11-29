// Package videos is the codec of Kling's video generation API that names the model in the path,
// kling.videos, relative to the base URL https://api-singapore.klingai.com (https://api-beijing.klingai.com
// in China): POST text-to-video/{model}, image-to-video/{model}, omni-video/{model} or
// motion-control/{model} starts a task; GET tasks?task_ids={id} polls it; POST tasks lists tasks. Every
// answer comes in {"code", "message", "request_id", "data"}.
//
// A request's inputs are a contents list: first_frame, last_frame and middle_frame images (first frame,
// last frame, keyframes without a time), refer_image and feature_video references, a base_video to edit
// (the edit operation), voice ids (references by voice), and element ids (Kling's own element library:
// inputs of no stated role, which only this dialect writes back). Motion control takes an appearance
// image and a motion video (references) and settings.character_orientation (Extra). Each input's id, the
// name the prompt cites it by (@image_1), is the input's Name. Fields this package does not model stay in
// Extra under dotted names (settings.multi_shot, options.callback_url).
//
// Sources (checked 2026-11-18): https://kling.ai/document-api/api/video/4-0/text-to-video ,
// .../video/4-0/image-to-video , .../video/4-0/video-omni , .../video/4-0-flash/... ,
// .../video/3-0-turbo/... , .../video/3-0-omni/... , .../video/o1/video-omni , .../video/2-6/... ,
// .../video/2-5-turbo/... , .../video/motion-control and .../video/motion-control/2-6 (all under
// https://kling.ai/document-api/api/).
package videos

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/kling/internal/klwire"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const Name = "kling.videos"

// The operations, the first segment of a request's path.
const (
	TextToVideo   = "text-to-video"
	ImageToVideo  = "image-to-video"
	OmniVideo     = "omni-video"
	MotionControl = "motion-control"
)

// Videos is the Kling video API (kling.videos).
var Videos = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the kling.videos codec.
type codec struct{}

// DecodeUsage reads a usage object as the task decoder does (klwire.ReadUsage; wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := klwire.ReadUsage(raw, Name)
	return u, "", err
}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
	_ wire.Lists      = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// types are the contents types of each role, by operation where it differs.
func contentType(op string, in neutral.MediaInput) string {
	if len(in.Extra) > 0 {
		if t := mediawire.Mark(in.Extra, Name, "type"); t != "" {
			return t
		}
	}
	switch {
	case in.Role == neutral.RoleFirstFrame:
		return "first_frame"
	case in.Role == neutral.RoleLastFrame:
		return "last_frame"
	case in.Role == neutral.RoleKeyframe:
		return "middle_frame"
	case in.Role == neutral.RoleSource && in.Kind == "video":
		return "base_video"
	case in.Role == neutral.RoleReference && in.Kind == "audio" && in.Voice != nil:
		return "voice"
	case in.Role == neutral.RoleReference && in.Kind == "image":
		if op == MotionControl {
			return "image"
		}
		return "refer_image"
	case in.Role == neutral.RoleReference && in.Kind == "video":
		if op == MotionControl {
			return "video"
		}
		return "feature_video"
	case in.Role == neutral.RoleUnspecified && in.Media.FileID != "":
		return "element"
	}
	return ""
}

// roles are the role and kind of each contents type.
var roles = map[string]struct {
	role neutral.MediaRole
	kind string
}{
	"first_frame": {neutral.RoleFirstFrame, "image"}, "last_frame": {neutral.RoleLastFrame, "image"},
	"middle_frame": {neutral.RoleKeyframe, "image"}, "refer_image": {neutral.RoleReference, "image"},
	"image": {neutral.RoleReference, "image"}, "feature_video": {neutral.RoleReference, "video"},
	"video": {neutral.RoleReference, "video"}, "base_video": {neutral.RoleSource, "video"},
	"voice": {neutral.RoleReference, "audio"}, "element": {neutral.RoleUnspecified, "image"},
}

// canonical is the contents type an input of a role and kind gets in an operation, for an input read from
// type t: the type is kept in the input's Extra where it differs.
func canonical(op, t string, role neutral.MediaRole, kind string) string {
	proto := neutral.MediaInput{Role: role, Kind: kind}
	switch t {
	case "voice":
		proto.Voice = &neutral.VoiceRef{}
	case "element":
		proto.Media.FileID = "-"
	}
	return contentType(op, proto)
}

// operation picks the path for a request: the one it was decoded from, else by its inputs.
func operation(r *neutral.VideoRequest) (string, error) {
	if len(r.Extra) > 0 {
		if op := mediawire.Mark(r.Extra, Name, "operation"); op != "" {
			return op, nil
		}
	}
	switch r.Operation {
	case "", neutral.VideoGenerate, neutral.VideoEdit:
	default:
		return "", fmt.Errorf("%s: Kling has no %s operation", Name, r.Operation)
	}
	return byInputs(r, ""), nil
}

// byInputs picks the path by a request's inputs; with sent, by those the path sent takes only (the inputs
// a request keeps once those it has no member for are removed).
func byInputs(r *neutral.VideoRequest, sent string) string {
	frames, omni := false, r.Operation == neutral.VideoEdit
	for _, in := range r.Inputs {
		if sent != "" && (sent == TextToVideo || contentType(sent, in) == "") {
			continue
		}
		switch {
		case in.Role == neutral.RoleFirstFrame || in.Role == neutral.RoleLastFrame || in.Role == neutral.RoleKeyframe:
			frames = true
		case in.Kind == "video", in.Role == neutral.RoleReference && in.Kind == "image", in.Role == neutral.RoleUnspecified:
			omni = true
		case in.Voice != nil && !frames:
			omni = true
		}
	}
	switch {
	case omni:
		return OmniVideo
	case frames:
		return ImageToVideo
	}
	return TextToVideo
}

// hasSource reports whether a request has a source input.
func hasSource(in []neutral.MediaInput) bool {
	for _, x := range in {
		if x.Role == neutral.RoleSource {
			return true
		}
	}
	return false
}

// CheckRequest reports what keeps a request from being sent as it is to Kling's video API: no model (it
// is part of the path), an operation it has no path for, an edit without its video, inputs the path has
// no member for, keyframe times, a fraction of a second, settings it has no field for, with notes on types
// read from the bytes; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	klwire.InlineTypes(d, r.Inputs)
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "the model is part of the path; none given"})
	}
	op, err := operation(r)
	if err != nil {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("Kling has no %s operation", r.Operation)})
	}
	if r.Operation == neutral.VideoEdit && !hasSource(r.Inputs) {
		d.Add(wire.Issue{Code: "source_video_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs",
			Message: "an edit needs the source video"})
	}
	if err == nil {
		checkInputs(r, op, d)
	}
	if s := r.Seconds; s != nil && *s != float64(int(*s)) {
		d.Add(wire.Issue{Code: "value_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "seconds",
			Message: "Kling takes whole seconds",
			Actions: []wire.Action{wire.Set("round_down", wire.ImpactChangesGenerationControl, "seconds", float64(int(*s)))}})
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"output", r.Output != nil}, {"seed", r.Seed != nil}, {"size", r.Size != ""}, {"user", r.User != ""}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "Kling video does not take it"))
		}
	}
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

// checkInputs reports the inputs path op has no member for, and keyframe times. Where removing them would
// pick another path (the path follows the inputs), each removal also pins the path the request is sent
// on (the decoder's operation marker).
func checkInputs(r *neutral.VideoRequest, op string, d *wire.Diagnosis) {
	var pin []wire.Edit
	pinned := func() []wire.Edit {
		if pin == nil && mediawire.Mark(r.Extra, Name, "operation") == "" && byInputs(r, op) != op {
			x := map[string]json.RawMessage{"@operation": mediawire.JSON(op)}
			for k, v := range r.Extra.Of(Name) {
				x[k] = v
			}
			pin = wire.Set("", "", "extra["+Name+"]", x).Edits
		}
		return pin
	}
	for i := range r.Inputs {
		in := &r.Inputs[i]
		var why string
		switch {
		case op == TextToVideo:
			why = "Kling's text-to-video takes a prompt only"
		case contentType(op, *in) == "":
			why = fmt.Sprintf("Kling video takes no %s %s input", in.Kind, in.Role)
		default:
			if in.Role == neutral.RoleKeyframe && in.At != nil {
				d.Add(wire.Unrep("input_field_unrepresentable", wire.InputPath(i)+".at", wire.ImpactRemovesSetting, "Kling places middle frames itself"))
			}
			klwire.CheckMember(d, i, in, contentType(op, *in))
			continue
		}
		is := wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "%s", why)
		is.Actions[0].Edits = append(is.Actions[0].Edits, pinned()...)
		d.Add(is)
	}
}

func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the model is part of the path; none given", Name)
	}
	op, err := operation(r)
	if err != nil {
		return nil, err
	}
	if r.Operation == neutral.VideoEdit && !hasSource(r.Inputs) {
		return nil, fmt.Errorf("%s: an edit needs the source video", Name)
	}
	var b wirejson.Builder
	if op == TextToVideo {
		b.Set("prompt", r.Prompt)
	} else {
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
			if typ := contentType(op, in); typ != "" {
				contents = append(contents, klwire.Member(in, typ, Name))
			}
		}
		if at := mediawire.Mark(r.Extra, Name, "prompt_at"); at != "" && len(contents) > 1 && r.Prompt != "" {
			if n, err := strconv.Atoi(at); err == nil && n > 0 && n < len(contents) {
				p := contents[0]
				contents = append(contents[1:n+1:n+1], append([]json.RawMessage{p}, contents[n+1:]...)...)
			}
		}
		b.Set("contents", contents)
	}
	if r.Resolution != "" {
		b.SetPath("settings.resolution", r.Resolution)
	}
	if r.AspectRatio != "" {
		b.SetPath("settings.aspect_ratio", r.AspectRatio)
	}
	if r.Seconds != nil {
		b.SetPath("settings.duration", json.RawMessage(strconv.FormatFloat(*r.Seconds, 'f', -1, 64)))
	}
	if r.Audio != nil {
		v := "off"
		if *r.Audio {
			v = "native"
		}
		b.SetPath("settings.audio", v)
	}
	klwire.MergeExtra(&b, r.Extra, Name)
	return klwire.JSONRequest(http.MethodPost, op+"/"+r.Model, b.Bytes()), nil
}

func splitPath(p string) (op, model string, ok bool) {
	p, _, _ = strings.Cut(strings.TrimPrefix(p, "/"), "?")
	op, model, ok = strings.Cut(p, "/")
	switch op {
	case TextToVideo, ImageToVideo, OmniVideo, MotionControl:
	default:
		return "", "", false
	}
	return op, model, ok && model != "" && !strings.Contains(model, "/")
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	op, model, ok := splitPath(w.Path)
	if !ok {
		return nil, fmt.Errorf("%s: not a video request path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.VideoRequest{Model: model, Operation: neutral.VideoGenerate, Prompt: o.String("prompt")}
	mediawire.SetMark(&r.Extra, Name, "operation", op)
	if raw, ok := o.TakeRaw("contents"); ok {
		cs, err := klwire.ReadContents(raw)
		if err != nil {
			return nil, fmt.Errorf("%s contents: %w", Name, err)
		}
		for i, c := range cs {
			if c.Type == "prompt" {
				r.Prompt = c.Raw.String("text")
				if i > 0 {
					mediawire.SetMark(&r.Extra, Name, "prompt_at", strconv.Itoa(i))
				}
				for k, v := range c.Raw {
					r.Extra.Set(Name, "@prompt."+k, v)
				}
				continue
			}
			rk, ok := roles[c.Type]
			if !ok {
				rk.role, rk.kind = neutral.RoleUnspecified, "image"
			}
			in := klwire.Input(c, rk.role, rk.kind, Name, canonical(op, c.Type, rk.role, rk.kind))
			if rk.role == neutral.RoleSource {
				r.Operation = neutral.VideoEdit
			}
			r.Inputs = append(r.Inputs, in)
		}
	}
	if raw, ok := o.TakeRaw("settings"); ok {
		s, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s settings: %w", Name, err)
		}
		r.Resolution, r.AspectRatio = s.String("resolution"), s.String("aspect_ratio")
		var d float64
		if ok, err := s.Take("duration", &d); err != nil {
			return nil, fmt.Errorf("%s settings.duration: %w", Name, err)
		} else if ok {
			r.Seconds = &d
		}
		if a, ok := s["audio"]; ok {
			var v string
			_ = json.Unmarshal(a, &v)
			if v == "native" || v == "off" {
				on := v == "native"
				r.Audio = &on
				delete(s, "audio")
			}
		}
		for k, v := range s {
			r.Extra.Set(Name, "settings."+k, v)
		}
		if len(s) == 0 && r.Resolution == "" && r.AspectRatio == "" && r.Seconds == nil && r.Audio == nil {
			r.Extra.Set(Name, "settings", raw)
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
		return wire.Peek{}, fmt.Errorf("%s: not a video request path: %s", Name, w.Path)
	}
	return wire.Peek{Model: model}, nil
}

func (codec) EncodePoll(id string) *wire.Outbound { return klwire.EncodePoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return klwire.DecodePoll(w) }

func (codec) EncodeList(q *neutral.JobQuery) *wire.Outbound {
	return klwire.EncodeList(q, Name, "video")
}

func (codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) {
	return klwire.DecodeList(w, Name, "video")
}

// DecodeResponse reads a task's creation ({"data": task}) or a poll's answer ({"data": [task]}): the video
// outputs, and the usage of Kling 4.0 tasks (output_duration and input_duration, the video_out_seconds and
// video_in_seconds meters).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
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
	t, err := klwire.ReadTask(raw, Name, "video")
	if err != nil {
		return nil, err
	}
	j := &neutral.VideoJob{Job: t.Job, Usage: t.Usage, Origin: Name}
	env.Keep(&j.Extra, Name)
	if list {
		mediawire.SetMark(&j.Extra, Name, "list", "true")
	}
	for _, o := range t.Outputs {
		v := neutral.Video{Media: klwire.ParseMedia(o.String("url"))}
		if r, ok := o.TakeRaw("duration"); ok {
			s, str, err := klwire.Float(r)
			if err != nil {
				return nil, fmt.Errorf("%s duration: %w", Name, err)
			}
			v.Seconds = &s
			if !str {
				mediawire.SetMark(&v.Extra, Name, "duration", "number")
			}
		}
		mediawire.Keep(&v.Extra, Name, o.Rest())
		j.Videos = append(j.Videos, v)
	}
	if t.Others != nil {
		j.Extra.Set(Name, "@other_outputs", mediawire.JSON(t.Others))
	}
	mediawire.Keep(&j.Extra, Name, t.Rest)
	return j, nil
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(j *neutral.VideoJob, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(j)
	if err == nil {
		wire.Unread(c.Name(), j, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(j *neutral.VideoJob) (*wire.Response, error) {
	own := j.Origin == Name
	var outs []json.RawMessage
	for _, v := range j.Videos {
		var b wirejson.Builder
		b.Set("type", "video")
		b.Set("url", klwire.MediaString(v.Media))
		if v.Seconds != nil {
			if mediawire.Mark(v.Extra, Name, "duration") == "number" {
				b.Set("duration", json.RawMessage(strconv.FormatFloat(*v.Seconds, 'f', -1, 64)))
			} else {
				b.Set("duration", strconv.FormatFloat(*v.Seconds, 'f', -1, 64))
			}
		}
		b.Merge(mediawire.Wire(v.Extra, Name))
		outs = append(outs, b.Bytes())
	}
	var others []json.RawMessage
	if raw, ok := j.Extra.Of(Name)["@other_outputs"]; ok {
		_ = json.Unmarshal(raw, &others)
		if others == nil {
			others = []json.RawMessage{}
		}
	}
	var usage *neutral.Usage
	if klwire.HasUsage(j.Usage) {
		usage = j.Usage
	}
	task := klwire.WriteTask(&j.Job, own, outs, others, usage, Name, mediawire.Wire(j.Extra, Name))
	var data any = task
	if mediawire.Mark(j.Extra, Name, "list") == "true" || !own && (j.Status != neutral.JobPending || len(j.Videos) > 0) {
		data = []json.RawMessage{task}
	}
	return wire.JSONResponse(klwire.Seal(data, j.Extra, Name)), nil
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
