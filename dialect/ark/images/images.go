// Package images is the codec of Volcano Engine Ark (and BytePlus ModelArk) image generation, ark.images:
// POST /api/v3/images/generations, the Seedream models. With stream: true the answer is server-sent
// events: image_generation.partial_succeeded for each finished image, image_generation.partial_failed for
// each failed one, then image_generation.completed with the usage (or error), then data: [DONE].
//
// Wire format read from Ark's own reference (checked 2026-11-18):
//   - https://docs.volcengine.com/docs/zh/ark/image-generation-api.md (request, response, usage; the
//     samples in testdata are its examples)
//   - https://docs.volcengine.com/docs/zh/ark/image-generation-streaming-responses.md (stream events)
//   - https://docs.volcengine.com/docs/zh/ark/error-codes.md (error types and codes; the reasons of a
//     failed image's or answer's error, internal/arkerr, checked 2026-11-20)
//   - https://docs.byteplus.com/en/docs/ModelArk/1541523 (BytePlus ModelArk, the same API)
//
// Mapping:
//   - image (a string, or a list) holds the reference images; with layer_decomposition: true its one image
//     is the source to split into layers. Both roles encode to image.
//   - size is a resolution tier (1K, 1.5K, 2K, 3K, 4K) or WIDTHxHEIGHT (or auto): the first is
//     Resolution, the others Size.
//   - output_format is Format, background Background, response_format Deliver, stream Stream,
//     safety_identifier User. sequential_image_generation (group images, "up to max_images"), watermark,
//     tools, optimize_prompt_options, layer_decomposition and their options stay in Extra: N asks for an
//     exact count, which this API has no field for.
//   - data[] entries are Images: url or b64_json; size, output_format, background, layers' z_index,
//     bounding_box, name, description and text_recognition stay in the image's Extra. A failed image of a
//     group (an entry with error) is an Image without media whose Extra holds the error.
//   - A 200 answer whose top-level error says no image was made decodes as that error.
//   - usage: output_tokens are OutputTokens; generated_images count as the images_out meter, input_images
//     as images_in; tool_usage.web_search as the web_search tool use.
//
// codec bookkeeping in Extra (never sent): "@images" "list" when one image came as a list; "@partial" on
// an error event that was image_generation.partial_failed. A usage whose total_tokens came as null is
// marked in its Marks (usageNoTotalTokens).
package images

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/ark/internal/arkerr"
	"github.com/Bowl42/modelwire/dialect/ark/internal/arkusage"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Paths are relative to the base URL Ark documents for its SDKs, https://ark.cn-beijing.volces.com/api/v3
// (BytePlus: https://ark.ap-southeast.bytepluses.com/api/v3).
const (
	Name = "ark.images"
	Path = "images/generations"
)

// Images is the Ark images API (ark.images).
var Images = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the ark.images codec.
type codec struct{}

var (
	_ wire.ImageCodec   = codec{}
	_ wire.ImageStreams = codec{}
)

// usageNoTotalTokens is the mark (neutral.Usage.Marks, of Name) of a usage whose total_tokens came as
// null: not written again as a sum.
const usageNoTotalTokens uint32 = 1

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// tiers are the resolution words size takes.
func tier(s string) bool {
	s = strings.ToUpper(s)
	return strings.HasSuffix(s, "K") && !strings.Contains(s, "X")
}

// inputTaken reports whether Ark image generation takes an input: an image (a reference, or the source
// to split into layers) by URL or data.
func inputTaken(in neutral.MediaInput) bool {
	return (in.Role == neutral.RoleSource || in.Role == neutral.RoleReference) && (in.Kind == "image" || in.Kind == "") && dataurl.Of(in.Media) != ""
}

// CheckRequest reports what keeps a request from being sent as it is to Ark image generation
// (https://docs.volcengine.com/docs/zh/ark/image-generation-api.md, checked 2026-11-18): inputs it takes
// no such way, what the image field reads back as, input names, settings it has no field for, a size
// with a resolution, what other dialects keep in Extra; and, checking, what the catalog says of the
// model.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	as := neutral.RoleReference
	if string(r.Extra.Of(Name)["layer_decomposition"]) == "true" {
		as = neutral.RoleSource
	}
	for i, in := range r.Inputs {
		if !inputTaken(in) {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "Ark image generation takes images by URL or data, no %s %s", in.Kind, in.Role))
			continue
		}
		at := func() string { return wire.InputPath(i) }
		if in.Media.URL != "" {
			wire.UnsentMedia(d, at, "an Ark image input", &r.Inputs[i].Media, "url")
		} else {
			wire.UnsentMedia(d, at, "an Ark image input", &r.Inputs[i].Media, "data", "mime_type")
		}
		if in.Role != as {
			wire.RoleAs(d, wire.InputPath(i), in, as, "image")
		}
	}
	if r.N != nil && *r.N == 1 {
		wire.AsAsked(d, "n", "Ark makes one image a request unless sequential generation is asked for")
	}
	for _, f := range [...]struct {
		path string
		set  bool
	}{{"aspect_ratio", r.AspectRatio != ""}, {"compression", r.Compression != nil}, {"deferred", r.Deferred}, {"moderation", r.Moderation != ""},
		{"n", r.N != nil && *r.N != 1}, {"partial_images", r.PartialImages != nil}, {"quality", r.Quality != ""}, {"seed", r.Seed != nil}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "Ark image generation has no such setting (group images are sequential_image_generation, in Extra)"))
		}
	}
	checked := -1
	if d.Checking() {
		checked = len(d.Issues)
		wire.CheckImage(Name, r, opt, d)
	}
	if r.Size != "" && r.Resolution != "" {
		is := wire.Unrep("size_and_resolution", "resolution", wire.ImpactRemovesSetting, "Ark takes a size or a resolution, not both")
		if checked >= 0 && removes(d.Issues[checked:], "size") {
			// the catalog's check removes the size: the resolution goes as the size
			is.Actions = []wire.Action{wire.Remove(wire.ImpactRemovesSetting, "size"), is.Actions[0]}
		}
		d.Add(is)
	}
}

// removes reports whether the first action of one of issues removes the value at path.
func removes(issues []wire.Issue, path string) bool {
	for _, is := range issues {
		if len(is.Actions) > 0 {
			for _, e := range is.Actions[0].Edits {
				if e.Op == wire.OpRemove && e.Path == path {
					return true
				}
			}
		}
	}
	return false
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	b.Set("model", r.Model)
	if r.Prompt != "" {
		b.Set("prompt", r.Prompt)
	}
	var images []string
	for _, in := range r.Inputs {
		if inputTaken(in) {
			images = append(images, dataurl.Of(in.Media))
		}
	}
	switch {
	case len(images) == 1 && mediawire.Mark(r.Extra, Name, "images") != "list":
		b.Set("image", images[0])
	case len(images) > 0:
		b.Set("image", images)
	}
	switch {
	case r.Size != "":
		b.Set("size", r.Size)
	case r.Resolution != "":
		b.Set("size", r.Resolution)
	}
	if r.Format != "" {
		b.Set("output_format", r.Format)
	}
	if r.Background != "" {
		b.Set("background", r.Background)
	}
	switch r.Deliver {
	case neutral.DeliverURL:
		b.Set("response_format", "url")
	case neutral.DeliverData:
		b.Set("response_format", "b64_json")
	}
	if r.Stream {
		b.Set("stream", true)
	}
	if r.User != "" {
		b.Set("safety_identifier", r.User)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(),
		Body: body.Bytes(b.Bytes())}, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != Path {
		return nil, fmt.Errorf("%s: not an image request path: %s", Name, w.Path)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.ImageRequest{Model: o.String("model"), Prompt: o.String("prompt")}
	role := neutral.RoleReference
	if string(o["layer_decomposition"]) == "true" {
		role = neutral.RoleSource
	}
	if raw, ok := o.TakeRaw("image"); ok && string(raw) != "null" {
		var list []string
		if json.Unmarshal(raw, &list) == nil {
			mediawire.SetMark(&r.Extra, Name, "images", "list")
		} else {
			var one string
			if err := json.Unmarshal(raw, &one); err != nil {
				return nil, fmt.Errorf("%s: image: %w", Name, err)
			}
			list = []string{one}
		}
		for _, u := range list {
			r.Inputs = append(r.Inputs, neutral.MediaInput{Role: role, Kind: "image", Media: dataurl.Parse(u)})
		}
	}
	if s := o.String("size"); tier(s) {
		r.Resolution = s
	} else {
		r.Size = s
	}
	r.Format, r.Background, r.User = o.String("output_format"), o.String("background"), o.String("safety_identifier")
	switch o.String("response_format") {
	case "url":
		r.Deliver = neutral.DeliverURL
	case "b64_json":
		r.Deliver = neutral.DeliverData
	case "":
	default:
		return nil, fmt.Errorf("%s: unknown response_format", Name)
	}
	if _, err := o.Take("stream", &r.Stream); err != nil {
		return nil, err
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	return peek.Body(w.Body, true)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, true)
}

// ---------------------------------------------------------------- responses

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := readUsage(raw)
	return u, "", err
}

// readUsage reads the counts of a usage object the neutral form holds (input_tokens, output_tokens, the
// images, tool_usage); the other members stay in Extra, as do counts that are not one (arkusage): those
// are named in Unread, the others read. Only a usage that is not an object is an error.
func readUsage(raw json.RawMessage) (*neutral.Usage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{}
	// Reported: each count whose member is present and not null
	arkusage.Count(u, o, "input_tokens", "input_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	arkusage.Count(u, o, "output_tokens", "output_tokens", &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	arkusage.Unit(u, o, "generated_images", "images_out")
	arkusage.Unit(u, o, "input_images", "images_in")
	if kept := arkusage.Tools(u, o, "tool_usage"); kept != nil {
		u.Extra.Set(Name, "@tool_usage", kept)
	}
	// total_tokens is no count of the neutral form: one that is not a count stays as it came
	switch t, stated, ok := jsonscan.Count(o["total_tokens"]); {
	case !ok:
	case !stated:
		delete(o, "total_tokens")
		u.Marks.Set(Name, usageNoTotalTokens)
	case t != u.InputTokens+u.OutputTokens || len(u.Unread) > 0 || !u.Reported.Has(neutral.UsageOutputTokens):
		// kept where writeUsage would not make it again
		delete(o, "total_tokens")
		u.Extra.Set(Name, "total_tokens", mediawire.JSON(t))
	default:
		delete(o, "total_tokens")
	}
	mediawire.Keep(&u.Extra, Name, o.Rest())
	return u, nil
}

// writeUsage writes the counts the usage states (arkusage.Stated), and the members kept as they came
// (counts unread among them); total_tokens is the one that came, else the sum where the usage has no
// unread count and states output_tokens (Ark counts no input tokens: the total is output_tokens).
func writeUsage(u *neutral.Usage) json.RawMessage {
	var b wirejson.Builder
	for _, m := range [...][2]string{{"input_images", "images_in"}, {"generated_images", "images_out"}} {
		if n, ok := arkusage.UnitCount(u, m[1]); ok {
			b.Set(m[0], n)
		}
	}
	in, hasIn := arkusage.Stated(u, u.InputTokens, neutral.UsageInputTokens)
	if hasIn {
		b.Set("input_tokens", in)
	}
	out, hasOut := arkusage.Stated(u, u.OutputTokens, neutral.UsageOutputTokens)
	if hasOut {
		b.Set("output_tokens", out)
	}
	if t, ok := u.Extra.Of(Name)["total_tokens"]; ok {
		b.Set("total_tokens", t)
	} else if !u.Marks.Has(Name, usageNoTotalTokens) && len(u.Unread) == 0 && hasOut && (hasIn || u.InputTokens == 0) {
		b.Set("total_tokens", in+out)
	}
	if t := arkusage.WriteTools(u.ToolUses, u.Extra.Of(Name)["@tool_usage"]); t != nil {
		b.Set("tool_usage", t)
	}
	b.Merge(mediawire.Wire(u.Extra, Name))
	return b.Bytes()
}

// mimeOf is the MIME type of an output format; "" when the format is not stated.
func mimeOf(format string) string {
	switch format {
	case "":
		return ""
	case "jpg", "jpeg":
		return "image/jpeg"
	}
	return "image/" + format
}

func formatOf(mime string) string {
	switch mime {
	case "image/jpeg":
		return "jpeg"
	case "image/png":
		return "png"
	}
	return ""
}

// readImage reads a data entry (or an image event): url or b64_json, the rest kept.
func readImage(o wirejson.Object) (neutral.Image, error) {
	var img neutral.Image
	if b64 := o.String("b64_json"); b64 != "" {
		b, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return img, fmt.Errorf("b64_json: %w", err)
		}
		img.Media = neutral.Media{Data: b, MIMEType: mimeOf(string(unquote(o["output_format"])))}
	}
	img.Media.URL = o.String("url")
	return img, nil
}

func unquote(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func writeImage(b *wirejson.Builder, img neutral.Image) {
	if img.Media.URL != "" {
		b.Set("url", img.Media.URL)
	} else if img.Media.Data != nil {
		b.Set("b64_json", base64.StdEncoding.EncodeToString(img.Media.Data))
	}
}

// DecodeResponse reads {"model", "created", "data", "usage", ...}; an answer with a top-level error and
// no image is that error.
func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.ImageResponse{Origin: Name, Model: o.String("model")}
	if _, err := o.Take("created", &r.Created); err != nil {
		return nil, err
	}
	var data []json.RawMessage
	if _, err := o.Take("data", &data); err != nil {
		return nil, err
	}
	if raw, ok := o["error"]; ok && string(raw) != "null" && len(data) == 0 {
		return nil, arkerr.Event(Name, w.Body)
	}
	for i, raw := range data {
		d, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("data[%d]: %w", i, err)
		}
		img, err := readImage(d)
		if err != nil {
			return nil, err
		}
		mediawire.Keep(&img.Extra, Name, d.Rest())
		r.Images = append(r.Images, img)
	}
	if raw, ok := o.TakeRaw("usage"); ok {
		if r.Usage, err = readUsage(raw); err != nil {
			return nil, err
		}
		if r.Usage != nil {
			r.Usage.Raw = raw
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

// EncodeResponse writes the answer; what of it the dialect does not carry is reported to opt.Diag.
func (c codec) EncodeResponse(r *neutral.ImageResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w, err := c.encodeResponse(r, opt)
	if err == nil {
		wire.Unread(c.Name(), r, w, c.DecodeResponse, opt)
	}
	return w, err
}

func (c codec) encodeResponse(r *neutral.ImageResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	var b wirejson.Builder
	if r.Model != "" {
		b.Set("model", r.Model)
	}
	b.Set("created", r.Created)
	data := []json.RawMessage{}
	for _, img := range r.Images {
		var d wirejson.Builder
		writeImage(&d, img)
		if _, ok := img.Extra.Of(Name)["output_format"]; !ok && img.Media.URL == "" && img.Media.Data != nil {
			if f := formatOf(img.Media.MIMEType); f != "" {
				d.Set("output_format", f)
			}
		}
		d.Merge(img.Extra.Of(Name))
		data = append(data, d.Bytes())
	}
	b.Set("data", data)
	if r.Usage != nil {
		b.Set("usage", writeUsage(r.Usage))
	}
	b.Merge(r.Extra.Of(Name))
	return wire.JSONResponse(b.Bytes()), nil
}

// ---------------------------------------------------------------- errors

// DecodeError reads {"error": {"code", "message", "param", "type"}}.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return arkerr.Decode(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return arkerr.Encode(Name, e)
}

// ---------------------------------------------------------------- streams

const (
	evSucceeded = "image_generation.partial_succeeded"
	evFailed    = "image_generation.partial_failed"
	evCompleted = "image_generation.completed"
)

// NewEventDecoder reads the stream: each partial_succeeded is an ImageCompleted event with its image at
// Index; partial_failed an ImageError at Index; completed an ImageCompleted event without an image,
// carrying the usage; an error event an ImageError. The stream ends with completed or error (and
// data: [DONE]).
func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.ImageEvent] {
	return &decoder{r: sse.NewReader(r, sc.Buffers())}
}

type decoder struct {
	r    *sse.Reader
	raw  wire.RawEvent
	end  bool
	done bool
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *decoder) Close() { d.r.Close() }

func (d *decoder) Raw() wire.RawEvent { return d.raw }

func (d *decoder) Next() (neutral.ImageEvent, error) {
	for {
		if d.done {
			return neutral.ImageEvent{}, io.EOF
		}
		ev, err := d.r.Next()
		if err == io.EOF {
			if d.end {
				return neutral.ImageEvent{}, io.EOF
			}
			return neutral.ImageEvent{}, wire.Truncated(Name, evCompleted)
		}
		if err != nil {
			return neutral.ImageEvent{}, err
		}
		if ev.Comment {
			continue
		}
		d.raw = wire.RawEvent{Name: ev.Name, Data: ev.Data}
		if string(ev.Data) == "[DONE]" {
			d.done = true
			continue
		}
		e, err := decodeEvent(ev.Data)
		if err != nil {
			return e, err
		}
		if e.Type == neutral.ImageError && mediawire.Mark(e.Extra, Name, "partial") == "" ||
			e.Type == neutral.ImageCompleted && e.Image == nil {
			d.end = true
		}
		return e, nil
	}
}

func decodeEvent(data []byte) (neutral.ImageEvent, error) {
	o, err := wirejson.Parse(data)
	if err != nil {
		return neutral.ImageEvent{}, fmt.Errorf("%s event: %w", Name, err)
	}
	typ := o.String("type")
	var e neutral.ImageEvent
	switch typ {
	case evSucceeded:
		e.Type = neutral.ImageCompleted
		img, err := readImage(o)
		if err != nil {
			return e, err
		}
		e.Image = &img
	case evFailed:
		e.Type = neutral.ImageError
		raw, _ := o.TakeRaw("error")
		e.Error = arkerr.Job(Name, raw)
		mediawire.SetMark(&e.Extra, Name, "partial", "true")
	case evCompleted:
		e.Type = neutral.ImageCompleted
	case "":
		if raw, ok := o.TakeRaw("error"); ok {
			e.Type, e.Error = neutral.ImageError, arkerr.Job(Name, raw)
			mediawire.Keep(&e.Extra, Name, o.Rest())
			return e, nil
		}
		fallthrough
	default:
		return e, fmt.Errorf("%s: unknown event %q", Name, typ)
	}
	if _, err := o.Take("image_index", &e.Index); err != nil {
		return e, err
	}
	if _, err := o.Take("created", &e.Created); err != nil {
		return e, err
	}
	e.Size, e.Format, e.Background = o.String("size"), o.String("output_format"), o.String("background")
	if raw, ok := o.TakeRaw("usage"); ok {
		if e.Usage, err = readUsage(raw); err != nil {
			return e, err
		}
		if e.Usage != nil {
			e.Usage.Raw = raw
		}
	}
	mediawire.Keep(&e.Extra, Name, o.Rest())
	return e, nil
}

// NewEventEncoder writes the events as the endpoint streams them; Close writes data: [DONE].
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.ImageEvent] {
	return &encoder{w: sse.NewWriter(w)}
}

type encoder struct {
	w *sse.Writer
}

func (e *encoder) Write(ev neutral.ImageEvent) error {
	var b wirejson.Builder
	var typ string
	switch {
	case ev.Type == neutral.ImageCompleted && ev.Image != nil:
		typ = evSucceeded
	case ev.Type == neutral.ImageCompleted:
		typ = evCompleted
	case ev.Type == neutral.ImageError && mediawire.Mark(ev.Extra, Name, "partial") != "":
		typ = evFailed
	case ev.Type == neutral.ImageError:
		b.Set("error", jobError(ev.Error))
		b.Merge(mediawire.Wire(ev.Extra, Name))
		return e.w.Write("error", b.Bytes())
	default:
		return nil // the endpoint streams no partial images or text
	}
	b.Set("type", typ)
	extra := mediawire.Wire(ev.Extra, Name)
	if m, ok := extra["model"]; ok {
		b.Set("model", m)
	}
	if ev.Created != 0 {
		b.Set("created", ev.Created)
	}
	if typ != evCompleted {
		b.Set("image_index", ev.Index)
	}
	if ev.Image != nil {
		writeImage(&b, *ev.Image)
	}
	for _, f := range []struct{ name, v string }{{"size", ev.Size}, {"output_format", ev.Format}, {"background", ev.Background}} {
		if f.v != "" {
			b.Set(f.name, f.v)
		}
	}
	if typ == evFailed {
		b.Set("error", jobError(ev.Error))
	}
	if ev.Usage != nil {
		b.Set("usage", writeUsage(ev.Usage))
	}
	b.Merge(extra)
	return e.w.Write(typ, b.Bytes())
}

// jobError writes {"code", "message"}: the error's own code when it came from this dialect.
func jobError(err *neutral.Error) map[string]string {
	if err == nil {
		err = &neutral.Error{Kind: neutral.ErrOther}
	}
	code := err.Code
	if code == "" || err.Origin != Name {
		code = "InternalServiceError"
	}
	return map[string]string{"code": code, "message": err.Message}
}

func (e *encoder) Close() error { return e.w.Write("", []byte("[DONE]")) }

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *decoder) Buffered() int { return d.r.Buffered() }

// Ready reports whether Next returns without reading: only once the stream is done (an image event may
// follow comments and markers Next reads past, so a buffered event does not tell).
func (d *decoder) Ready() bool { return d.done }
