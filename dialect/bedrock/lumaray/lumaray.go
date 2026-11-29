// Package lumaray is the codec of Luma Ray video bodies on Bedrock StartAsyncInvoke, bedrock.luma_ray,
// read from https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-luma.html (checked
// 2026-11-18): the model input is {"prompt", "aspect_ratio", "loop", "duration" ("5s", "9s"),
// "resolution", "keyframes": {"frame0", "frame1"}}, each keyframe {"type": "image", "source": {"type":
// "base64", "media_type", "data"}}. The job writes the MP4 under the request's S3 output location (the
// page names no file); GetAsyncInvoke reads its state.
package lumaray

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const Name = "bedrock.luma_ray"

// Ray is Luma Ray on Bedrock (bedrock.luma_ray).
var Ray = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the bedrock.luma_ray codec. frame0 is the first frame, frame1 the last; loop travels in
// Extra.
type codec struct{}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
)

func (codec) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (codec) Name() string { return Name }

var frames = []struct {
	key  string
	role neutral.MediaRole
}{{"frame0", neutral.RoleFirstFrame}, {"frame1", neutral.RoleLastFrame}}

// key is the keyframe an input goes in ("": none).
func key(in neutral.MediaInput) string {
	if in.Kind != "image" {
		return ""
	}
	for _, f := range frames {
		if f.role == in.Role {
			return f.key
		}
	}
	return ""
}

// CheckRequest reports what keeps a request from being a Luma Ray job: a model id, an operation other
// than generation, inputs other than the first and last frame (inline, the last of each), the fields the
// body has no place for, the S3 output location the invocation needs; and, checking, what the catalog
// says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	runtime.ModelRequired(d, r.Model)
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("Luma Ray generates videos only, not %s", r.Operation)})
	}
	for i := range r.Inputs {
		in := &r.Inputs[i]
		at := func() string { return wire.InputPath(i) }
		k := key(*in)
		if k == "" {
			d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "Luma Ray takes no %s %s input", in.Kind, in.Role))
			continue
		}
		later := false
		for _, x := range r.Inputs[i+1:] {
			later = later || key(x) == k
		}
		if later {
			d.Add(wire.Unrep("input_unrepresentable", at(), wire.ImpactRemovesInput, "Luma Ray takes one %s; a later input is sent there", in.Role))
			continue
		}
		if in.Media.Data == nil {
			d.Add(wire.Issue{Code: "media_source_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "keyframes go inline (base64)"})
			continue
		}
		wire.UnsentMedia(d, at, "a Luma Ray keyframe", &in.Media, "data", "mime_type")
		if in.At != nil {
			d.Add(wire.Unrep("input_field_unrepresentable", at()+".at", wire.ImpactRemovesSetting, "a keyframe is the first or the last frame"))
		}
		if in.Voice != nil {
			d.Add(wire.Unrep("input_field_unrepresentable", at()+".voice", wire.ImpactRemovesSetting, "a keyframe names no voice"))
		}
	}
	wire.UnsentFields(d, Name, r, []string{"model", "operation", "prompt", "inputs", "seconds", "aspect_ratio", "resolution", "output"}, "extra")
	runtime.CheckOutput(d, r.Output)
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id", Name)
	}
	if r.Operation != "" && r.Operation != neutral.VideoGenerate {
		return nil, fmt.Errorf("%s: Luma Ray generates videos only, not %s", Name, r.Operation)
	}
	var b wirejson.Builder
	b.Set("prompt", r.Prompt)
	var kf wirejson.Builder
	for i, in := range r.Inputs {
		k := key(in)
		if k == "" {
			continue // CheckRequest reports it
		}
		if in.Media.Data == nil {
			return nil, fmt.Errorf("%s: %s: keyframes go inline (base64)", Name, wire.InputPath(i))
		}
		var src wirejson.Builder
		src.Set("type", "base64")
		src.Set("media_type", in.Media.MIMEType)
		src.Set("data", base64.StdEncoding.EncodeToString(in.Media.Data))
		var f wirejson.Builder
		f.Set("type", "image")
		f.Set("source", &src)
		f.Merge(mediawire.Wire(in.Extra, Name))
		kf.Set(k, &f)
	}
	if kf.Bytes() != nil && string(kf.Bytes()) != "{}" {
		b.Set("keyframes", &kf)
	}
	if r.AspectRatio != "" {
		b.Set("aspect_ratio", r.AspectRatio)
	}
	if r.Seconds != nil {
		b.Set("duration", strconv.FormatFloat(*r.Seconds, 'f', -1, 64)+"s")
	}
	if r.Resolution != "" {
		b.Set("resolution", r.Resolution)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return runtime.StartRequest(Name, r.Model, b.Bytes(), r.Output, r.Extra)
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	if !runtime.IsAsyncStart(w) {
		return nil, fmt.Errorf("%s: not a StartAsyncInvoke request: %s %s", Name, w.Method, w.Path)
	}
	r := &neutral.VideoRequest{}
	model, input, out, err := runtime.ReadStart(Name, w, &r.Extra)
	if err != nil {
		return nil, err
	}
	r.Model, r.Output = model, out
	o, err := wirejson.Parse(input)
	if err != nil {
		return nil, fmt.Errorf("%s modelInput: %w", Name, err)
	}
	r.Prompt = o.String("prompt")
	if raw, ok := o.TakeRaw("keyframes"); ok {
		k, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("keyframes: %w", err)
		}
		for _, f := range frames {
			raw, ok := k.TakeRaw(f.key)
			if !ok {
				continue
			}
			in, err := keyframe(raw, f.role)
			if err != nil {
				return nil, fmt.Errorf("keyframes.%s: %w", f.key, err)
			}
			r.Inputs = append(r.Inputs, in)
		}
		if rest := k.Rest(); rest != nil {
			return nil, fmt.Errorf("keyframes: %v are not frame0 or frame1", mediawire.Keys(mediawire.JSON(rest)))
		}
	}
	r.AspectRatio, r.Resolution = o.String("aspect_ratio"), o.String("resolution")
	if d := o.String("duration"); d != "" {
		s, err := strconv.ParseFloat(strings.TrimSuffix(d, "s"), 64)
		if err != nil || !strings.HasSuffix(d, "s") {
			return nil, fmt.Errorf("duration %q is not seconds", d)
		}
		r.Seconds = &s
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func keyframe(raw json.RawMessage, role neutral.MediaRole) (neutral.MediaInput, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.MediaInput{}, err
	}
	if t := o.String("type"); t != "image" {
		return neutral.MediaInput{}, fmt.Errorf("a keyframe of type %q", t)
	}
	var src struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	}
	if _, err := o.Take("source", &src); err != nil {
		return neutral.MediaInput{}, err
	}
	if src.Type != "base64" {
		return neutral.MediaInput{}, fmt.Errorf("a source of type %q", src.Type)
	}
	data, err := base64.StdEncoding.DecodeString(src.Data)
	if err != nil {
		return neutral.MediaInput{}, err
	}
	in := neutral.MediaInput{Role: role, Kind: "image", Media: neutral.Media{MIMEType: src.MediaType, Data: data}}
	mediawire.Keep(&in.Extra, Name, o.Rest())
	return in, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, _, err := runtime.ModelOf(w)
	return wire.Peek{Model: model}, err
}

func (codec) EncodePoll(id string) *wire.Outbound { return runtime.AsyncPoll(id) }

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return runtime.DecodeAsyncPoll(w) }

// DecodeResponse reads StartAsyncInvoke's {"invocationArn"} or GetAsyncInvoke's answer. The video is
// written under Job.Output; the page names no file, so the job lists no video.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	j, err := runtime.DecodeAsyncJob(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	v := &neutral.VideoJob{Origin: Name}
	v.Job = runtime.JobOf(Name, j, &v.Extra)
	return v, nil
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
	if j.ID == "" {
		return nil, fmt.Errorf("%s: an asynchronous invocation is named by its ARN; the job has no id", Name)
	}
	return wire.JSONResponse(runtime.EncodeAsyncJob(runtime.AsyncOf(Name, j.Job, j.Extra, j.Origin))), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return runtime.DecodeError(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return runtime.EncodeError(Name, e) }
