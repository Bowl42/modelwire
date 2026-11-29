// Package videos is the codec of the OpenAI Videos API shape, openai.videos, as OpenAI-compatible relays
// serve it under their /v1 base (https://<relay>/v1): POST videos starts a generation (JSON, or
// multipart/form-data with the input_reference image as a file), POST videos/edits and
// videos/extensions edit or extend a completed video, POST videos/{video_id}/remix remixes one, GET
// videos/{video_id} polls a job, GET videos lists jobs (after, limit, order), DELETE videos/{video_id}
// deletes a finished job, and GET videos/{video_id}/content downloads the MP4. Relays may answer the
// content download with a redirect (302) to a signed URL; the client's *http.Client follows it, and Go
// does not send the Authorization header on to another host.
//
// OpenAI shut its own Videos API down on 2026-09-24; no catalog model is served with this dialect. It
// is a relay dialect (README, Relays and local servers). Sources (checked 2026-11-19): OpenAI's API
// reference, retained for historical reference, https://developers.openai.com/api/reference/resources/videos
// and the guide https://developers.openai.com/api/docs/guides/video-generation ; new-api's OpenAI
// (Sora) format pages https://docs.newapi.ai/en/docs/api/ai-model/videos/sora/createvideo (getvideo,
// getvideocontent) and https://doc.newapi.pro/en/api/query-video/ .
//
// Mapping: input_reference (an image as the first frame: {image_url} or {file_id} in JSON, a file in a
// form) is a RoleFirstFrame input; the video an edit, extension or remix works on (video.id, or the
// remix path's id) is a RoleSource video input without media, its id in the input's Extra ("id"), as
// characters (reference assets by id) stay in the request's Extra. seconds (a string) is Seconds, size
// Size. A job's url, which relays add (new-api), is its video, with seconds as its Seconds; without a url
// the job's seconds and size stay in Extra and the video is read with Content. The status words map to
// job states (queued pending, in_progress running, completed, failed).
package videos

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "openai.videos"
	// Path is relative to the relay's /v1 base; EditPath, ExtensionPath likewise.
	Path          = "videos"
	EditPath      = "videos/edits"
	ExtensionPath = "videos/extensions"
	remixSuffix   = "/remix"
)

// Videos is the OpenAI Videos API (openai.videos).
var Videos = apis.New[neutral.VideoRequest, neutral.VideoJob, dialect.NoEvent](codec{})

// codec is the openai.videos codec.
type codec struct{}

var (
	_ wire.VideoCodec = codec{}
	_ wire.Jobs       = codec{}
	_ wire.Cancels    = codec{}
	_ wire.Lists      = codec{}
	_ wire.Contents   = codec{}
)

// RequestIDHeader: OpenAI's APIs name the request in x-request-id.
func (codec) RequestIDHeader() string { return "x-request-id" }

func (codec) Name() string { return Name }

// sourceID is the id of the completed video an input names (its Extra "id").
func sourceID(in neutral.MediaInput) string {
	var id string
	_ = json.Unmarshal(in.Extra.Of(Name)["id"], &id)
	return id
}

func secondsString(s float64) string { return strconv.FormatFloat(s, 'f', -1, 64) }

// operation is the request's operation, generate when unset.
func operation(r *neutral.VideoRequest) neutral.VideoOperation {
	if r.Operation == "" {
		return neutral.VideoGenerate
	}
	return r.Operation
}

// inputsOf picks the inputs a request sends: the first source video named by id (an edit, extension or
// remix), the first image first frame (a generation); -1 where there is none.
func inputsOf(r *neutral.VideoRequest, op neutral.VideoOperation) (source, frame int) {
	source, frame = -1, -1
	for i, in := range r.Inputs {
		switch {
		case in.Role == neutral.RoleSource && in.Kind == "video" && op != neutral.VideoGenerate && source < 0 && sourceID(in) != "":
			source = i
		case in.Role == neutral.RoleFirstFrame && in.Kind == "image" && op == neutral.VideoGenerate && frame < 0 && in.Voice == nil:
			frame = i
		}
	}
	return source, frame
}

// multipartForm reports whether a generation goes as a form: decoded from one, its first frame (if any) with
// bytes.
func multipartForm(r *neutral.VideoRequest, frame int) bool {
	return len(r.Extra) > 0 && mediawire.Mark(r.Extra, Name, "form") == "multipart" && (frame < 0 || r.Inputs[frame].Media.Data != nil)
}

// CheckRequest reports what keeps a request from being sent as it is on the Videos API: settings it has
// no field for, inputs it takes none of, an edit or extension without the completed video, an operation
// it has none of; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.VideoRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	if r.Output != nil {
		d.Add(wire.Unrep("field_unrepresentable", "output", wire.ImpactRemovesSetting, "%s keeps the outputs itself", Name))
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"aspect_ratio", r.AspectRatio != ""}, {"audio", r.Audio != nil}, {"resolution", r.Resolution != ""}, {"seed", r.Seed != nil}, {"user", r.User != ""}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "the Videos API does not take it"))
		}
	}
	op := operation(r)
	source, frame := inputsOf(r, op)
	for i, in := range r.Inputs {
		if i != source && i != frame {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "the Videos API takes no %s %s input here", in.Kind, in.Role))
		}
	}
	switch op {
	case neutral.VideoGenerate:
		if frame >= 0 {
			in := &r.Inputs[frame]
			if multipartForm(r, frame) {
				if x := mediawire.Wire(in.Extra, Name); len(x) > 0 {
					for _, k := range wire.SortedKeys(x) {
						d.Add(wire.Unrep("input_field_unrepresentable", wire.InputPath(frame)+".extra["+Name+"]["+k+"]", wire.ImpactRemovesSetting,
							"input_reference in a form is the file only; it has no %s", k))
					}
				}
				wire.UnsentMedia(d, func() string { return wire.InputPath(frame) }, "input_reference in a form", &in.Media, "data", "mime_type", "filename")
			} else {
				wire.UnsentMedia(d, func() string { return wire.InputPath(frame) }, "input_reference", &in.Media, "data", "url", "file_id", "mime_type")
			}
		}
	case neutral.VideoEdit, neutral.VideoExtend:
		if source < 0 {
			d.Add(wire.Issue{Code: "source_video_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "inputs",
				Message: fmt.Sprintf("an %s names the completed video (a source video input with its id)", op)})
		}
		remix := op == neutral.VideoEdit && len(r.Extra) > 0 && mediawire.Mark(r.Extra, Name, "remix") == "true"
		switch {
		case r.Seconds == nil:
		case remix:
			d.Add(wire.Unrep("field_unrepresentable", "seconds", wire.ImpactRemovesSetting, "a remix keeps the source's length"))
		case op == neutral.VideoEdit:
			d.Add(wire.Unrep("field_unrepresentable", "seconds", wire.ImpactRemovesSetting, "a video edit keeps the source's length"))
		}
		if r.Size != "" {
			d.Add(wire.Unrep("field_unrepresentable", "size", wire.ImpactRemovesSetting, "an edit, extension or remix keeps the source's size"))
		}
		if r.Model != "" {
			d.Add(wire.Unrep("field_unrepresentable", "model", wire.ImpactRemovesSetting, "an edit, extension or remix runs on the source's model"))
		}
	default:
		d.Add(wire.Issue{Code: "operation_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "operation",
			Message: fmt.Sprintf("the Videos API has no %s operation", op)})
	}
	if d.Checking() {
		wire.CheckVideo(Name, r, opt, d)
	}
}

func (codec) EncodeRequest(r *neutral.VideoRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	op := operation(r)
	si, fi := inputsOf(r, op)
	var b wirejson.Builder
	extra := mediawire.Wire(r.Extra, Name)
	path := Path
	switch op {
	case neutral.VideoGenerate:
		if r.Model != "" {
			b.Set("model", r.Model)
		}
		b.Set("prompt", r.Prompt)
		if r.Seconds != nil {
			b.Set("seconds", secondsString(*r.Seconds))
		}
		if r.Size != "" {
			b.Set("size", r.Size)
		}
		var frame *neutral.MediaInput
		if fi >= 0 {
			frame = &r.Inputs[fi]
		}
		if multipartForm(r, fi) {
			return encodeForm(r, frame, extra)
		}
		if frame != nil {
			var ib wirejson.Builder
			if frame.Media.FileID != "" {
				ib.Set("file_id", frame.Media.FileID)
			} else {
				ib.Set("image_url", dataurl.Of(frame.Media))
			}
			ib.Merge(frame.Extra.Of(Name))
			b.Set("input_reference", json.RawMessage(ib.Bytes()))
		}
	case neutral.VideoEdit, neutral.VideoExtend:
		if si < 0 {
			return nil, fmt.Errorf("%s: an %s names the completed video (a source video input with its id)", Name, op)
		}
		source := sourceID(r.Inputs[si])
		if op == neutral.VideoEdit && mediawire.Mark(r.Extra, Name, "remix") == "true" {
			path = Path + "/" + url.PathEscape(source) + remixSuffix
			b.Set("prompt", r.Prompt)
			break
		}
		path = EditPath
		if op == neutral.VideoExtend {
			path = ExtensionPath
		}
		b.Set("prompt", r.Prompt)
		if r.Seconds != nil && op == neutral.VideoExtend {
			b.Set("seconds", secondsString(*r.Seconds))
		}
		var vb wirejson.Builder
		vb.Set("id", source)
		vb.Merge(mediawire.Wire(r.Inputs[si].Extra, Name))
		b.Set("video", json.RawMessage(vb.Bytes()))
	default:
		return nil, fmt.Errorf("%s: the Videos API has no %s operation", Name, op)
	}
	b.Merge(extra)
	return &wire.Outbound{Method: http.MethodPost, Path: path, Headers: wire.JSONHeader(), Body: ibody.Bytes(b.Bytes())}, nil
}

// encodeForm writes a generation as multipart/form-data, the input_reference image as a file.
func encodeForm(r *neutral.VideoRequest, frame *neutral.MediaInput, extra map[string]json.RawMessage) (*wire.Outbound, error) {
	var f form.Form
	if r.Model != "" {
		f.Add("model", r.Model)
	}
	f.Add("prompt", r.Prompt)
	if r.Seconds != nil {
		f.Add("seconds", secondsString(*r.Seconds))
	}
	if r.Size != "" {
		f.Add("size", r.Size)
	}
	if frame != nil {
		f.AddFile("input_reference", mediawire.FileName(frame.Media, "input_reference"), frame.Media.MIMEType, frame.Media.Data)
	}
	for _, k := range mediawire.SortedKeys(extra) {
		f.Add(k, mediawire.FormValue(extra[k]))
	}
	body, ct, err := f.Encode()
	if err != nil {
		return nil, err
	}
	return &wire.Outbound{Method: http.MethodPost, Path: Path, Headers: http.Header{"Content-Type": {ct}}, Body: body}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.VideoRequest, error) {
	p := strings.Trim(strings.SplitN(w.Path, "?", 2)[0], "/")
	r := &neutral.VideoRequest{}
	switch {
	case p == Path:
		r.Operation = neutral.VideoGenerate
		if form.IsMultipart(w.Headers.Get("Content-Type")) {
			return decodeForm(w, r)
		}
	case p == EditPath:
		r.Operation = neutral.VideoEdit
	case p == ExtensionPath:
		r.Operation = neutral.VideoExtend
	case strings.HasPrefix(p, Path+"/") && strings.HasSuffix(p, remixSuffix):
		id, err := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(p, Path+"/"), remixSuffix))
		if err != nil || id == "" || strings.Contains(id, "/") {
			return nil, fmt.Errorf("%s: not a remix path: %s", Name, w.Path)
		}
		r.Operation = neutral.VideoEdit
		mediawire.SetMark(&r.Extra, Name, "remix", "true")
		r.Inputs = append(r.Inputs, source(id, nil))
	default:
		return nil, fmt.Errorf("%s: not a video request path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r.Model, r.Prompt, r.Size = o.String("model"), o.String("prompt"), o.String("size")
	if raw, ok := o.TakeRaw("seconds"); ok && string(raw) != "null" {
		if r.Seconds, err = readSeconds(raw, &r.Extra); err != nil {
			return nil, err
		}
	}
	if raw, ok := o.TakeRaw("video"); ok {
		v, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: video: %w", Name, err)
		}
		id := v.String("id")
		r.Inputs = append(r.Inputs, source(id, v.Rest()))
	}
	if raw, ok := o.TakeRaw("input_reference"); ok && string(raw) != "null" {
		ref, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: input_reference: %w", Name, err)
		}
		in := neutral.MediaInput{Role: neutral.RoleFirstFrame, Kind: "image"}
		if ref["file_id"] != nil {
			in.Media = neutral.Media{FileID: ref.String("file_id")}
		} else {
			in.Media = dataurl.Parse(ref.String("image_url"))
		}
		mediawire.Keep(&in.Extra, Name, ref.Rest())
		r.Inputs = append(r.Inputs, in)
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func source(id string, rest map[string]json.RawMessage) neutral.MediaInput {
	in := neutral.MediaInput{Role: neutral.RoleSource, Kind: "video"}
	in.Extra.Set(Name, "id", mediawire.JSON(id))
	mediawire.Keep(&in.Extra, Name, rest)
	return in
}

// readSeconds reads seconds as the API writes it, a string; a relay's number is kept as a number.
func readSeconds(raw json.RawMessage, x *neutral.Extra) (*float64, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	} else {
		mediawire.SetMark(x, Name, "seconds", "number")
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return nil, fmt.Errorf("%s: seconds: %w", Name, err)
	}
	return &v, nil
}

func decodeForm(w *wire.Inbound, r *neutral.VideoRequest) (*neutral.VideoRequest, error) {
	parts, err := form.Scan(nil, w.Headers.Get("Content-Type"), w.Body, form.Options{})
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	mediawire.SetMark(&r.Extra, Name, "form", "multipart")
	for i := range parts {
		x := &parts[i]
		switch {
		case x.Is("input_reference") && x.File():
			r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.RoleFirstFrame, Kind: "image",
				Media: neutral.Media{Data: x.Value, MIMEType: string(x.ContentType), Filename: x.BaseName()}})
			continue
		case x.File():
			return nil, fmt.Errorf("%s request: unexpected file field %q", Name, x.Name)
		}
		v, err := x.Text()
		if err != nil {
			return nil, fmt.Errorf("%s request: %w", Name, err)
		}
		switch name := string(x.Name); name {
		case "model":
			r.Model = v
		case "prompt":
			r.Prompt = v
		case "size":
			r.Size = v
		case "seconds":
			s, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return nil, fmt.Errorf("%s: seconds: %w", Name, err)
			}
			r.Seconds = &s
		default:
			r.Extra.Set(Name, name, mediawire.FormJSON(v))
		}
	}
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	if form.IsMultipart(w.Headers.Get("Content-Type")) {
		var buf [8]form.Part
		parts, err := form.Scan(buf[:0], w.Headers.Get("Content-Type"), w.Body, form.Options{})
		if err != nil {
			return wire.Peek{}, err
		}
		for i := range parts {
			if x := &parts[i]; x.Is("model") && !x.File() {
				m, err := x.Text()
				return wire.Peek{Model: m}, err
			}
		}
		return wire.Peek{}, nil
	}
	var x struct {
		Model string `json:"model"`
	}
	err := json.Unmarshal(w.Body, &x)
	return wire.Peek{Model: x.Model}, err
}

// jobID reads the id of GET or DELETE videos/{video_id}.
func jobID(w *wire.Inbound, method string) (string, bool) {
	p, _, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	id, ok := strings.CutPrefix(p, Path+"/")
	if !ok || w.Method != method || id == "" || strings.Contains(id, "/") {
		return "", false
	}
	id, err := url.PathUnescape(id)
	return id, err == nil
}

func (codec) EncodePoll(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: Path + "/" + url.PathEscape(id)}
}

func (codec) DecodePoll(w *wire.Inbound) (string, bool) { return jobID(w, http.MethodGet) }

// EncodeCancel deletes a completed or failed video and its stored assets (the API cancels nothing that
// is still running).
func (codec) EncodeCancel(id string) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodDelete, Path: Path + "/" + url.PathEscape(id)}
}

func (codec) DecodeCancel(w *wire.Inbound) (string, bool) { return jobID(w, http.MethodDelete) }

// DecodeCancelled reads {"id", "deleted", "object": "video.deleted"}.
func (c codec) DecodeCancelled(w *wire.Response) (*neutral.Cancellation, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s delete: %w", Name, err)
	}
	x := &neutral.Cancellation{ID: o.String("id"), Origin: Name}
	var deleted bool
	if ok, err := o.Take("deleted", &deleted); err != nil {
		return nil, err
	} else if ok && deleted {
		x.Done = neutral.CancelDeleted
	} else if ok {
		mediawire.SetMark(&x.Extra, Name, "deleted", "false")
	}
	mediawire.Keep(&x.Extra, Name, o.Rest())
	return x, nil
}

func (codec) EncodeCancelled(c *neutral.Cancellation) (*wire.Response, error) {
	var b wirejson.Builder
	b.Set("id", c.ID)
	b.Set("deleted", c.Done == neutral.CancelDeleted || (c.Done == "" && mediawire.Mark(c.Extra, Name, "deleted") != "false"))
	b.Set("object", "video.deleted")
	b.Merge(mediawire.Wire(c.Extra, Name))
	return wire.JSONResponse(b.Bytes()), nil
}

// EncodeList reads a page: after is Page.After, limit Page.Limit, order Page.Order. The API filters by
// nothing else; a query's status, ids and model are not sent.
func (codec) EncodeList(q *neutral.JobQuery) *wire.Outbound {
	v := url.Values{}
	if p := q.Page; p != nil {
		if p.After != "" {
			v.Set("after", p.After)
		}
		if p.Limit != nil {
			v.Set("limit", strconv.Itoa(*p.Limit))
		}
		if p.Order != "" {
			v.Set("order", p.Order)
		}
	}
	for k, raw := range mediawire.Wire(q.Extra, Name) {
		v.Set(k, mediawire.FormValue(raw))
	}
	path := Path
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	return &wire.Outbound{Method: http.MethodGet, Path: path}
}

func (codec) DecodeList(w *wire.Inbound) (*neutral.JobQuery, bool) {
	p, raw, _ := strings.Cut(strings.TrimPrefix(w.Path, "/"), "?")
	if p != Path || w.Method != http.MethodGet {
		return nil, false
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	q := &neutral.JobQuery{}
	page := &neutral.Page{After: v.Get("after"), Order: v.Get("order")}
	if n, err := strconv.Atoi(v.Get("limit")); err == nil {
		page.Limit = &n
	}
	if page.After != "" || page.Order != "" || page.Limit != nil {
		q.Page = page
	}
	for k := range v {
		switch k {
		case "after", "limit", "order":
		default:
			q.Extra.Set(Name, k, mediawire.JSON(v.Get(k)))
		}
	}
	return q, true
}

// DecodeJobs reads {"data", "object": "list", "first_id", "last_id", "has_more"}; Next is last_id when
// more follow.
func (c codec) DecodeJobs(w *wire.Response) (*neutral.JobPage, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s list: %w", Name, err)
	}
	p := &neutral.JobPage{Origin: Name, Jobs: []neutral.ListedJob{}}
	var data []json.RawMessage
	if _, err := o.Take("data", &data); err != nil {
		return nil, err
	}
	for _, raw := range data {
		j, err := decodeVideo(raw)
		if err != nil {
			return nil, err
		}
		lj := neutral.ListedJob{Job: j.Job, Model: j.Model, Extra: j.Extra}
		if len(j.Videos) > 0 {
			return nil, fmt.Errorf("%s list: a listed video with a url", Name)
		}
		if raw, ok := lj.Extra.Of(Name)["created_at"]; ok && json.Unmarshal(raw, &lj.Created) == nil {
			delete(lj.Extra[Name], "created_at")
		}
		p.Jobs = append(p.Jobs, lj)
	}
	if _, err := o.Take("has_more", &p.HasMore); err != nil {
		return nil, err
	}
	if p.HasMore {
		p.Next = o.String("last_id")
	}
	mediawire.Keep(&p.Extra, Name, o.Rest())
	return p, nil
}

func (codec) EncodeJobs(p *neutral.JobPage) (*wire.Response, error) {
	data := []json.RawMessage{}
	for _, lj := range p.Jobs {
		j := &neutral.VideoJob{Job: lj.Job, Model: lj.Model, Extra: lj.Extra, Origin: p.Origin}
		b := encodeVideo(j)
		if lj.Created != 0 {
			b.Set("created_at", lj.Created)
		}
		data = append(data, b.Bytes())
	}
	var b wirejson.Builder
	b.Set("data", data)
	b.Set("object", "list")
	x := mediawire.Wire(p.Extra, Name)
	if _, ok := x["first_id"]; !ok && len(p.Jobs) > 0 {
		b.Set("first_id", p.Jobs[0].ID)
	}
	if _, ok := x["last_id"]; !ok && len(p.Jobs) > 0 {
		b.Set("last_id", p.Jobs[len(p.Jobs)-1].ID)
	}
	if p.HasMore && p.Next != "" {
		b.Set("last_id", p.Next)
	}
	b.Set("has_more", p.HasMore)
	b.Merge(x)
	return wire.JSONResponse(b.Bytes()), nil
}

// EncodeContent downloads the MP4 of a job; the API serves one video per job, so index is 0.
func (codec) EncodeContent(id string, index int) *wire.Outbound {
	return &wire.Outbound{Method: http.MethodGet, Path: Path + "/" + url.PathEscape(id) + "/content"}
}

// DecodeContent reads a download of the video (no variant, or variant=video); a thumbnail or sprite
// sheet is not a job output, so it is not one.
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
	if q, err := url.ParseQuery(query); err != nil || (q.Get("variant") != "" && q.Get("variant") != "video") {
		return "", 0, false
	}
	id, err := url.PathUnescape(id)
	return id, 0, err == nil
}

// statuses: the API's words, and processing and succeeded, which new-api's pages show for the same shape.
var statuses = map[string]neutral.JobStatus{"queued": neutral.JobPending, "in_progress": neutral.JobRunning,
	"processing": neutral.JobRunning, "completed": neutral.JobCompleted, "succeeded": neutral.JobCompleted,
	"failed": neutral.JobFailed}

var wireStatuses = map[neutral.JobStatus]string{neutral.JobPending: "queued", neutral.JobRunning: "in_progress",
	neutral.JobCompleted: "completed", neutral.JobFailed: "failed", neutral.JobCancelled: "failed", neutral.JobExpired: "completed"}

// DecodeResponse reads a video object, the answer to a start and to a poll.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.VideoJob, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return decodeVideo(w.Body)
}

func decodeVideo(body []byte) (*neutral.VideoJob, error) {
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	j := &neutral.VideoJob{Origin: Name, Model: o.String("model")}
	j.ID = o.String("id")
	if st := o.String("status"); st != "" {
		j.Status, j.Detail = statuses[st], st
	}
	var progress int
	if ok, err := o.Take("progress", &progress); err != nil {
		return nil, err
	} else if ok {
		j.Progress = &progress
	}
	if raw, ok := o.TakeRaw("error"); ok {
		if string(raw) == "null" {
			mediawire.SetMark(&j.Extra, Name, "error", "null")
		} else {
			j.Error = apierror.Job(Name, raw)
			j.Extra.Set(Name, "@error", raw) // headers, misalignment, param, type: written back as they came
		}
	}
	if raw, ok := o.TakeRaw("expires_at"); ok {
		if string(raw) == "null" {
			mediawire.SetMark(&j.Extra, Name, "expires_at", "null")
		} else if err := json.Unmarshal(raw, &j.ExpiresAt); err != nil {
			return nil, fmt.Errorf("%s: expires_at: %w", Name, err)
		} else if j.ExpiresAt == 0 {
			mediawire.SetMark(&j.Extra, Name, "expires_at", "0")
		}
	}
	if u := o.String("url"); u != "" {
		o.TakeRaw("url")
		v := neutral.Video{Media: neutral.Media{URL: u}}
		if raw, ok := o.TakeRaw("seconds"); ok {
			if v.Seconds, err = readSeconds(raw, &j.Extra); err != nil {
				return nil, err
			}
		}
		j.Videos = []neutral.Video{v}
	}
	mediawire.Keep(&j.Extra, Name, o.Rest())
	return j, nil
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(j *neutral.VideoJob, opt wire.ResponseOptions) (*wire.Response, error) {
	w := wire.JSONResponse(encodeVideo(j).Bytes())
	wire.Unread(c.Name(), j, w, c.DecodeResponse, opt)
	return w, nil
}

func encodeVideo(j *neutral.VideoJob) *wirejson.Builder {
	var b wirejson.Builder
	b.Set("id", j.ID)
	x := mediawire.Wire(j.Extra, Name)
	if _, ok := x["object"]; !ok {
		b.Set("object", "video")
	}
	if j.Model != "" {
		b.Set("model", j.Model)
	}
	st := j.Detail
	if st == "" || j.Origin != Name {
		st = wireStatuses[j.Status]
	}
	if st != "" {
		b.Set("status", st)
	}
	if j.Progress != nil {
		b.Set("progress", *j.Progress)
	}
	switch {
	case j.Error != nil:
		if raw, ok := j.Extra.Of(Name)["@error"]; ok && j.Error.Origin == Name {
			b.Set("error", raw)
		} else {
			code := j.Error.Code
			if code == "" || j.Error.Origin != Name {
				code = "internal_error"
			}
			b.Set("error", map[string]string{"code": code, "message": j.Error.Message})
		}
	case mediawire.Mark(j.Extra, Name, "error") == "null":
		b.Set("error", nil)
	}
	switch {
	case j.ExpiresAt != 0:
		b.Set("expires_at", j.ExpiresAt)
	case mediawire.Mark(j.Extra, Name, "expires_at") == "null":
		b.Set("expires_at", nil)
	case mediawire.Mark(j.Extra, Name, "expires_at") == "0":
		b.Set("expires_at", 0)
	}
	if len(j.Videos) > 0 {
		v := j.Videos[0]
		b.Set("url", v.Media.URL)
		if v.Seconds != nil {
			if mediawire.Mark(j.Extra, Name, "seconds") == "number" {
				b.Set("seconds", json.RawMessage(secondsString(*v.Seconds)))
			} else {
				b.Set("seconds", secondsString(*v.Seconds))
			}
		}
	}
	b.Merge(x)
	return &b
}

// DecodeError reads {"error": {"message", "type", "param", "code"}}, and the flat form relays write.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}

// ReadMeta reads the rate-limit headers OpenAI documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenAI(h)
	return m
}
