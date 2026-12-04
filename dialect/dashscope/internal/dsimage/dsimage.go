// Package dsimage holds what the DashScope image codecs share: the parameters every image task takes
// (n, size, seed), and the task's answer, whose images come in one of four forms by endpoint and model:
//
//   - "results": output.results, [{url, orig_prompt, actual_prompt}] with {code, message} for an image
//     that failed (text-to-image V2, wanx2.1-imageedit, wan2.5-i2i-preview);
//   - "choices": output.choices[].message.content, [{image, type}] and, for interleaved output, text
//     items (wan2.6-image, wan2.6-t2i, wan2.7-image);
//   - "output_image_url" (image-erase-completion) and "image_url" (qwen-mt-image): one image.
//
// The form a response came in is the marker "@form" on the ImageResponse; text items of a choices answer
// (and each choice's own fields) are the marker "@choices", so the answer encodes back as it came. A
// task's start and polls (task_id, task_status, code, message) are the response's Job. Usage: image_count
// counts as images_out; size is the response's Size; the token counts (stated as not billed) are the
// usage's tokens.
package dsimage

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Response forms.
const (
	FormResults        = "results"
	FormChoices        = "choices"
	FormOutputImageURL = "output_image_url"
	FormImageURL       = "image_url"
)

// ---------------------------------------------------------------- requests

// Headers are the headers of a task request: the endpoints answer HTTP calls only asynchronously.
func Headers() http.Header {
	return http.Header{wire.HeaderContentType: {"application/json"}, dsapi.AsyncHeader: {dsapi.Enable}}
}

var pixels = regexp.MustCompile(`^[0-9]+\*[0-9]+$`)

// EncodeParameters writes n, size (WIDTH*HEIGHT, or a resolution tier such as 2K) and seed.
func EncodeParameters(r *neutral.ImageRequest, p *wirejson.Builder) {
	if r.N != nil {
		p.Set("n", *r.N)
	}
	switch {
	case r.Size != "" && r.Size != "auto":
		p.Set("size", strings.Replace(r.Size, "x", "*", 1))
	case r.Resolution != "":
		p.Set("size", r.Resolution)
	}
	if r.Seed != nil {
		p.Set("seed", *r.Seed)
	}
}

// Check reports, for a DashScope image task, the fields of the request no task takes, and, checking, what
// the catalog says of the model (wire.CheckImage). It returns the inputs the catalog's first actions
// remove (dsapi.Gone), for the codec's rules of its inputs.
func Check(name string, r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) (gone map[int]bool) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, name, opt.Dialect)
	sizeGone := false
	if d.Checking() {
		n := len(d.Issues)
		wire.CheckImage(name, r, opt, d)
		gone = dsapi.Gone(d, n)
		for _, is := range d.Issues[n:] {
			if len(is.Actions) > 0 {
				for _, e := range is.Actions[0].Edits {
					sizeGone = sizeGone || e.Op == wire.OpRemove && e.Path == "size"
				}
			}
		}
	}
	if r.Size == "auto" {
		d.Add(wire.Unrep("field_unrepresentable", "size", wire.ImpactRemovesSetting, "DashScope image tasks take no auto size"))
	} else if r.Size != "" && r.Resolution != "" && !sizeGone {
		// where the catalog's check removes the size, the resolution goes as the size
		d.Add(wire.Unrep("size_and_resolution", "resolution", wire.ImpactRemovesSetting, "the size field takes a size or a resolution, not both"))
	}
	for _, f := range [...]struct {
		path string
		set  bool
	}{{"aspect_ratio", r.AspectRatio != ""}, {"background", r.Background != ""}, {"compression", r.Compression != nil},
		{"format", r.Format != ""}, {"moderation", r.Moderation != ""}, {"partial_images", r.PartialImages != nil},
		{"quality", r.Quality != ""}, {"stream", r.Stream}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "DashScope image tasks do not take it (they answer with URLs, asynchronously)"))
		}
	}
	if r.User != "" {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "DashScope image tasks take no end-user id"))
	}
	switch r.Deliver {
	case neutral.DeliverData:
		d.Add(wire.Unrep("field_unrepresentable", "deliver", wire.ImpactRemovesSetting, "DashScope image tasks answer with URLs"))
	case neutral.DeliverURL:
		wire.AsAsked(d, "deliver", "DashScope image tasks answer with URLs")
	}
	return gone
}

// DecodeParameters reads n, size and seed into the request.
func DecodeParameters(name string, e *dsapi.Envelope, r *neutral.ImageRequest) error {
	var n int
	if ok, err := e.Parameters.Take("n", &n); err != nil {
		return fmt.Errorf("%s: n: %w", name, err)
	} else if ok {
		r.N = &n
	}
	if s := e.Parameters.String("size"); pixels.MatchString(s) {
		r.Size = strings.Replace(s, "*", "x", 1)
	} else if s != "" {
		r.Resolution = s
	}
	var seed int64
	if ok, err := e.Parameters.Take("seed", &seed); err != nil {
		return fmt.Errorf("%s: seed: %w", name, err)
	} else if ok {
		r.Seed = &seed
	}
	r.Deferred = true
	return nil
}

// CheckPath fails when a request's path is not the endpoint's.
func CheckPath(name, path string, w *wire.Inbound) error {
	if p := strings.TrimPrefix(w.Path, "/"); p != path && p != "" {
		return fmt.Errorf("%s: not its path: %s", name, w.Path)
	}
	return nil
}

// Peek reads the model.
func Peek(w *wire.Inbound) (wire.Peek, error) {
	var x struct {
		Model string `json:"model"`
	}
	err := json.Unmarshal(w.Body, &x)
	return wire.Peek{Model: x.Model}, err
}

// ---------------------------------------------------------------- responses

// choiceMark is what a choices answer keeps of each choice besides its images: the choice's and its
// message's other fields, and its text items with their place in the content.
type choiceMark struct {
	Choice  map[string]json.RawMessage `json:"choice,omitempty"`
	Message map[string]json.RawMessage `json:"message,omitempty"`
	Texts   []textItem                 `json:"texts,omitempty"`
	Images  int                        `json:"images"`
}

type textItem struct {
	At   int             `json:"at"`
	Item json.RawMessage `json:"item"`
}

// DecodeResponse reads a task's start, a poll's answer or a synchronous answer.
func DecodeResponse(name string, w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, dsapi.DecodeError(name, w)
	}
	resp, err := dsapi.ParseResponse(name, w.Body)
	if err != nil {
		return nil, err
	}
	if resp.Output == nil {
		if code := resp.Top.String("code"); code != "" {
			return nil, dsapi.Classify(&neutral.Error{Code: code, Message: resp.Top.String("message"), Type: resp.RequestID, Origin: name})
		}
		return nil, fmt.Errorf("%s response: no output", name)
	}
	r := &neutral.ImageResponse{Origin: name}
	out := resp.Output
	id, st := out.String("task_id"), out.String("task_status")
	if id != "" || st != "" {
		r.Job = &neutral.Job{ID: id, Status: dsapi.Statuses[st], Detail: st}
		if st == "SUSPENDED" {
			r.Job.Status = neutral.JobPending
		}
	}
	code := out.String("code")
	msg, hasMsg := out.TakeRaw("message")
	if code != "" || st == "FAILED" {
		var m string
		_ = json.Unmarshal(msg, &m)
		e := dsapi.JobError(name, code, m)
		if r.Job == nil {
			r.Job = &neutral.Job{}
		}
		r.Job.Error = e
	} else if hasMsg {
		out["message"] = msg // a note on a finished task ("No text detected for translation")
	}
	if err := decodeImages(name, out, r); err != nil {
		return nil, err
	}
	if resp.Usage != nil {
		var size string
		r.Usage, size = decodeUsage(name, resp.Usage)
		if size != "" {
			r.Size = size
		}
		r.Usage.Raw = resp.UsageRaw
		resp.Usage = nil
	}
	resp.Keep(&r.Extra, name)
	return r, nil
}

func decodeImages(name string, out wirejson.Object, r *neutral.ImageResponse) error {
	if raw, ok := out.TakeRaw("results"); ok {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return fmt.Errorf("%s: results: %w", name, err)
		}
		for _, it := range items {
			o, err := wirejson.Parse(it)
			if err != nil {
				return fmt.Errorf("%s: results: %w", name, err)
			}
			var img neutral.Image
			if u := o.String("url"); u != "" {
				img.Media = dataurl.Parse(u)
			}
			img.RevisedPrompt = o.String("actual_prompt")
			mediawire.Keep(&img.Extra, name, o.Rest())
			r.Images = append(r.Images, img)
		}
		mediawire.SetMark(&r.Extra, name, "form", FormResults)
		return nil
	}
	if raw, ok := out.TakeRaw("choices"); ok {
		var choices []json.RawMessage
		if err := json.Unmarshal(raw, &choices); err != nil {
			return fmt.Errorf("%s: choices: %w", name, err)
		}
		var marks []choiceMark
		for _, c := range choices {
			co, err := wirejson.Parse(c)
			if err != nil {
				return fmt.Errorf("%s: choices: %w", name, err)
			}
			var mark choiceMark
			if mraw, ok := co.TakeRaw("message"); ok {
				mo, err := wirejson.Parse(mraw)
				if err != nil {
					return fmt.Errorf("%s: message: %w", name, err)
				}
				var content []json.RawMessage
				if _, err := mo.Take("content", &content); err != nil {
					return fmt.Errorf("%s: content: %w", name, err)
				}
				for at, it := range content {
					io, err := wirejson.Parse(it)
					if err != nil {
						return fmt.Errorf("%s: content: %w", name, err)
					}
					if _, isImage := io["image"]; !isImage {
						mark.Texts = append(mark.Texts, textItem{At: at, Item: it})
						continue
					}
					img := neutral.Image{Media: dataurl.Parse(io.String("image"))}
					mediawire.Keep(&img.Extra, name, io.Rest())
					r.Images = append(r.Images, img)
					mark.Images++
				}
				mark.Message = mo.Rest()
			}
			mark.Choice = co.Rest()
			marks = append(marks, mark)
		}
		mediawire.SetMark(&r.Extra, name, "form", FormChoices)
		r.Extra.Set(name, "@choices", mediawire.JSON(marks))
		return nil
	}
	for _, form := range []string{FormOutputImageURL, FormImageURL} {
		if u := out.String(form); u != "" {
			r.Images = []neutral.Image{{Media: dataurl.Parse(u)}}
			mediawire.SetMark(&r.Extra, name, "form", form)
			return nil
		}
	}
	return nil
}

// UsageTokens is the mark (neutral.Usage.Marks, of the dialect) of a usage that came with token counts
// (input_tokens or output_tokens), written again so.
const UsageTokens uint32 = 1

// DecodeUsage reads a usage object on its own as DecodeResponse reads an answer's: its counts (the size
// it names is the answer's, ImageResponse.Size).
func DecodeUsage(name string, raw []byte) (*neutral.Usage, error) {
	o, err := dsapi.ParseUsage(name, raw)
	if err != nil {
		return nil, err
	}
	u, _ := decodeUsage(name, o)
	return u, nil
}

// decodeUsage reads a usage object: image_count (images_out) and the token counts the image models report;
// size, the size of the images made ("1024*1024"), is the answer's. A count that is not one (a string, a
// negative number) is left out and named in Unread, kept as it came, the others read; the other members
// stay in Extra whatever their values. image_count is an integer
// (https://www.alibabacloud.com/help/en/model-studio/text-to-image-v2-api-reference): a fraction is unread.
func decodeUsage(name string, o wirejson.Object) (u *neutral.Usage, size string) {
	u = &neutral.Usage{}
	var images int
	if dsapi.ReadCount(u, o, "image_count", &images, neutral.CountIn(neutral.UsageUnits, "images_out")) {
		u.Units = map[string]neutral.Decimal{"images_out": neutral.Decimal(strconv.Itoa(images))}
	}
	if s := o.String("size"); s != "" {
		size = strings.Replace(s, "*", "x", 1)
	}
	_, in := o["input_tokens"]
	_, outTok := o["output_tokens"]
	if in || outTok {
		// Reported: each count whose member is present and not null
		dsapi.ReadCount(u, o, "input_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
		dsapi.ReadCount(u, o, "output_tokens", &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
		u.Marks.Set(name, UsageTokens)
	}
	mediawire.Keep(&u.Extra, name, o.Rest())
	return u, size
}

// EncodeResponse writes an answer in the form it came in, else in form.
func EncodeResponse(name, form string, r *neutral.ImageResponse) (*wire.Response, error) {
	own := r.Origin == name
	if f := mediawire.Mark(r.Extra, name, "form"); own && f != "" {
		form = f
	}
	var b dsapi.ResponseBuilder
	if j := r.Job; j != nil {
		if j.ID != "" {
			b.Output.Set("task_id", j.ID)
		}
		st := j.Detail
		if st == "" || !own {
			st = dsapi.WireStatuses[j.Status]
		}
		if st != "" {
			b.Output.Set("task_status", st)
		}
	} else if !own {
		b.Output.Set("task_status", "SUCCEEDED")
	}
	if err := encodeImages(name, form, r, &b.Output); err != nil {
		return nil, err
	}
	if r.Job != nil && r.Job.Error != nil {
		code := r.Job.Error.Code
		if code == "" || r.Job.Error.Origin != name {
			code = dsapi.CodeOf(r.Job.Error.Kind)
		}
		b.Output.Set("code", code)
		b.Output.Set("message", r.Job.Error.Message)
	}
	if r.Usage != nil || r.Size != "" {
		encodeUsage(name, r, &b.Usage)
	}
	return wire.JSONResponse(b.Bytes(r.Extra, name)), nil
}

func imageURL(img neutral.Image) string { return dataurl.Of(img.Media) }

func encodeImages(name, form string, r *neutral.ImageResponse, out *wirejson.Builder) error {
	if len(r.Images) == 0 {
		return nil
	}
	switch form {
	case FormResults:
		var items []json.RawMessage
		for _, img := range r.Images {
			var ib wirejson.Builder
			if u := imageURL(img); u != "" {
				ib.Set("url", u)
			}
			if img.RevisedPrompt != "" {
				ib.Set("actual_prompt", img.RevisedPrompt)
			}
			ib.Merge(img.Extra.Of(name))
			items = append(items, ib.Bytes())
		}
		out.Set("results", items)
	case FormChoices:
		var marks []choiceMark
		if raw, ok := r.Extra.Of(name)["@choices"]; ok && r.Origin == name {
			if err := json.Unmarshal(raw, &marks); err != nil {
				return fmt.Errorf("%s: @choices: %w", name, err)
			}
		} else {
			for range r.Images {
				marks = append(marks, choiceMark{Images: 1,
					Choice:  map[string]json.RawMessage{"finish_reason": mediawire.JSON("stop")},
					Message: map[string]json.RawMessage{"role": mediawire.JSON("assistant")}})
			}
		}
		next := 0
		var choices []json.RawMessage
		for _, m := range marks {
			n := m.Images + len(m.Texts)
			content := make([]json.RawMessage, n)
			for _, t := range m.Texts {
				if t.At < n {
					content[t.At] = t.Item
				}
			}
			for i := range content {
				if content[i] != nil {
					continue
				}
				if next >= len(r.Images) {
					return fmt.Errorf("%s: fewer images than the choices hold", name)
				}
				img := r.Images[next]
				next++
				var ib wirejson.Builder
				ib.Set("image", imageURL(img))
				ib.Merge(img.Extra.Of(name))
				if !ib.Has("type") {
					ib.Set("type", "image")
				}
				content[i] = ib.Bytes()
			}
			var mb wirejson.Builder
			mb.Set("content", content)
			mb.Merge(m.Message)
			var cb wirejson.Builder
			cb.Merge(m.Choice)
			cb.Set("message", json.RawMessage(mb.Bytes()))
			choices = append(choices, cb.Bytes())
		}
		out.Set("choices", choices)
	case FormOutputImageURL, FormImageURL:
		out.Set(form, imageURL(r.Images[0]))
		if len(r.Images) > 1 {
			return fmt.Errorf("%s: the %s answer holds one image, not %d", name, form, len(r.Images))
		}
	default:
		return fmt.Errorf("%s: unknown answer form %q", name, form)
	}
	return nil
}

func encodeUsage(name string, r *neutral.ImageResponse, b *wirejson.Builder) {
	// the API reference marks no usage member required (its response tables label none required or
	// optional; checked 2026-11-22, https://www.alibabacloud.com/help/en/model-studio/text-to-image-v2-api-reference): a
	// member the usage does not state is left out, no loss raised
	u := r.Usage
	if u == nil {
		u = &neutral.Usage{}
	}
	if v, ok := u.Units["images_out"]; ok {
		b.Set("image_count", v)
	}
	if r.Size != "" {
		b.Set("size", strings.Replace(r.Size, "x", "*", 1))
	}
	if u.Marks.Has(name, UsageTokens) {
		// a count the usage does not state is never written (as 0): one that came (null, or no count) is
		// written back as it came (Extra)
		for _, c := range [...]struct {
			name string
			n    int
			f    neutral.UsageFields
		}{{"input_tokens", u.InputTokens, neutral.UsageInputTokens}, {"output_tokens", u.OutputTokens, neutral.UsageOutputTokens}} {
			if u.States(neutral.CountOf(c.f)) {
				b.Set(c.name, c.n)
			}
		}
	}
	b.Merge(mediawire.Wire(u.Extra, name))
}
