// Package images is the codec of OpenRouter's image generation API, openrouter.images (POST /images under
// https://openrouter.ai/api/v1), with its server-sent event stream. Source (checked 2026-12-02): the
// OpenAPI document https://openrouter.ai/docs/openapi/openapi.yaml (its images operation, the
// ImageGenerationRequest and ImageGenerationResponse schemas, and examples). A request's response_format
// (b64_json, the default, or url) is Deliver; an image comes back as b64_json, or as a signed url for a
// url request (Media.URL; expires_at, the earliest expiry, kept in Extra). OpenRouter falls back to
// b64_json where it cannot issue a URL (streams, zero data retention, storage unavailable).
package images

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/openrouter/internal/orusage"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/imagebody"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const (
	Name = "openrouter.images"
	// Path is relative to https://openrouter.ai/api/v1.
	Path = "images"
)

// Images is the OpenRouter Images API (openrouter.images).
var Images = apis.New[neutral.ImageRequest, neutral.ImageResponse, neutral.ImageEvent](codec{})

// codec is the openrouter.images codec. Input images are input_references (the source images and
// references alike) and an optional markup overlay; images come back inline or by URL.
type codec struct{}

// DecodeUsage reads a usage object as the response and stream decoders do (orusage.Read;
// wire.UsageDecoder). The images an answer holds (images_out) are a count of the answer, not of the object.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := orusage.Read(raw, Name)
	return u, "", err
}

var (
	_ wire.ImageCodec   = codec{}
	_ wire.ImageStreams = codec{}
)

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

func part(m neutral.Media) json.RawMessage {
	return mediawire.JSON(map[string]any{"type": "image_url", "image_url": map[string]string{"url": dataurl.Of(m)}})
}

// CheckRequest reports what keeps a request from being sent as it is to OpenRouter's image API: inputs it
// takes none of (by file id, of a role it has no field for, a markup after another), input names and
// fields it has no place for, settings it has no field for; and, checking, what the catalog says of the
// model.
func (codec) CheckRequest(r *neutral.ImageRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.ForeignMedia(d, r.Extra, r.Inputs, Name, opt.Dialect)
	wire.UnnamedInputs(d, r.Inputs)
	markup := lastMarkup(r.Inputs)
	for i := range r.Inputs {
		in := &r.Inputs[i]
		if in.Media.FileID != "" {
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "OpenRouter takes images by URL or inline, not by file id"))
			continue
		}
		switch in.Role {
		case neutral.RoleSource:
			wire.RoleAs(d, wire.InputPath(i), *in, neutral.RoleReference, "input_references")
		case neutral.RoleReference:
		case neutral.RoleMarkup:
			if i != markup {
				d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "OpenRouter takes one markup; a later one is sent"))
				continue
			}
		default:
			d.Add(wire.Unrep("input_unrepresentable", wire.InputPath(i), wire.ImpactRemovesInput, "OpenRouter image generation takes no %s", in.Role))
			continue
		}
		wire.UnsentMedia(d, func() string { return wire.InputPath(i) }, "an OpenRouter input image", &in.Media, "data", "url", "mime_type")
	}
	for _, f := range []struct {
		path string
		set  bool
	}{{"deferred", r.Deferred}, {"moderation", r.Moderation != ""}, {"partial_images", r.PartialImages != nil}} {
		if f.set {
			d.Add(wire.Unrep("field_unrepresentable", f.path, wire.ImpactRemovesSetting, "OpenRouter image generation does not take it"))
		}
	}
	if d.Checking() {
		wire.CheckImage(Name, r, opt, d)
	}
}

// lastMarkup is the index of the markup the body carries (the last one not by file id), -1 where none.
func lastMarkup(in []neutral.MediaInput) int {
	at := -1
	for i, x := range in {
		if x.Role == neutral.RoleMarkup && x.Media.FileID == "" {
			at = i
		}
	}
	return at
}

func (codec) EncodeRequest(r *neutral.ImageRequest, opt wire.EncodeOptions) (*wire.Outbound, error) {
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("prompt", r.Prompt)
	var refs []json.RawMessage
	for _, in := range r.Inputs {
		if in.Media.FileID != "" {
			continue
		}
		switch in.Role {
		case neutral.RoleSource, neutral.RoleReference:
			refs = append(refs, part(in.Media))
		case neutral.RoleMarkup:
			b.Set("markup", part(in.Media))
		}
	}
	if refs != nil {
		b.Set("input_references", refs)
	}
	for _, f := range []struct{ name, v string }{{"aspect_ratio", r.AspectRatio}, {"background", r.Background},
		{"output_format", r.Format}, {"quality", r.Quality}, {"resolution", r.Resolution}, {"size", r.Size}, {"user", r.User}} {
		if f.v != "" {
			b.Set(f.name, f.v)
		}
	}
	if r.N != nil {
		b.Set("n", *r.N)
	}
	if r.Compression != nil {
		b.Set("output_compression", *r.Compression)
	}
	if r.Seed != nil {
		b.Set("seed", *r.Seed)
	}
	switch r.Deliver {
	case neutral.DeliverData:
		b.Set("response_format", "b64_json")
	case neutral.DeliverURL:
		b.Set("response_format", "url")
	}
	if r.Stream {
		b.Set("stream", true)
	}
	b.Merge(mediawire.Wire(r.Extra, Name))
	return &wire.Outbound{Method: "POST", Path: Path, Headers: wire.JSONHeader(), Body: ibody.Bytes(b.Bytes())}, nil
}

func unpart(raw json.RawMessage) (neutral.Media, error) {
	var p struct {
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return neutral.Media{}, err
	}
	return dataurl.Parse(p.ImageURL.URL), nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.ImageRequest, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.ImageRequest{Model: o.String("model"), Prompt: o.String("prompt")}
	var refs []json.RawMessage
	if _, err := o.Take("input_references", &refs); err != nil {
		return nil, err
	}
	for _, raw := range refs {
		m, err := unpart(raw)
		if err != nil {
			return nil, err
		}
		r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.RoleReference, Kind: "image", Media: m})
	}
	if raw, ok := o.TakeRaw("markup"); ok {
		m, err := unpart(raw)
		if err != nil {
			return nil, err
		}
		r.Inputs = append(r.Inputs, neutral.MediaInput{Role: neutral.RoleMarkup, Kind: "image", Media: m})
	}
	r.AspectRatio, r.Background, r.Format = o.String("aspect_ratio"), o.String("background"), o.String("output_format")
	r.Quality, r.Resolution, r.Size, r.User = o.String("quality"), o.String("resolution"), o.String("size"), o.String("user")
	for name, p := range map[string]**int{"n": &r.N, "output_compression": &r.Compression} {
		var n int
		if ok, err := o.Take(name, &n); err != nil {
			return nil, err
		} else if ok {
			*p = &n
		}
	}
	var seed int64
	if ok, err := o.Take("seed", &seed); err != nil {
		return nil, err
	} else if ok {
		r.Seed = &seed
	}
	if _, err := o.Take("stream", &r.Stream); err != nil {
		return nil, err
	}
	if raw, ok := o["response_format"]; ok {
		switch f, _ := jsonscan.String(raw); f {
		case "b64_json":
			r.Deliver = neutral.DeliverData
			delete(o, "response_format")
		case "url":
			r.Deliver = neutral.DeliverURL
			delete(o, "response_format")
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (c codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	return peek.Body(w.Body, true)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, true)
}

// readImage reads an image: its bytes (b64_json), or the signed URL OpenRouter stored it at (url, for a
// response_format url request), and its media type.
func readImage(o wirejson.Object) (neutral.Image, error) {
	img := neutral.Image{Media: neutral.Media{MIMEType: o.String("media_type"), URL: o.String("url")}}
	if b64, ok := o.TakeRaw("b64_json"); ok && !jsonscan.IsNull(b64) {
		var s string
		if err := json.Unmarshal(b64, &s); err != nil {
			return img, fmt.Errorf("b64_json: %w", err)
		}
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return img, fmt.Errorf("b64_json: %w", err)
		}
		img.Media.Data = b
	}
	mediawire.Keep(&img.Extra, Name, o.Rest())
	return img, nil
}

func writeImage(b *wirejson.Builder, img neutral.Image) {
	if img.Media.Data != nil || img.Media.URL == "" {
		b.Set("b64_json", base64.StdEncoding.EncodeToString(img.Media.Data))
	}
	if img.Media.URL != "" {
		b.Set("url", img.Media.URL)
	}
	if img.Media.MIMEType != "" {
		b.Set("media_type", img.Media.MIMEType)
	}
	b.Merge(img.Extra.Of(Name))
}

func (c codec) DecodeResponse(w *wire.Response) (*neutral.ImageResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.ImageResponse{Origin: Name}
	if _, err := o.Take("created", &r.Created); err != nil {
		return nil, err
	}
	var data []map[string]json.RawMessage
	if _, err := o.Take("data", &data); err != nil {
		return nil, err
	}
	for _, d := range data {
		img, err := readImage(d)
		if err != nil {
			return nil, err
		}
		r.Images = append(r.Images, img)
	}
	if raw, ok := o.TakeRaw("usage"); ok {
		if r.Usage, err = orusage.Read(raw, Name); err != nil {
			return nil, err
		}
		r.Usage.Units = map[string]neutral.Decimal{"images_out": neutral.IntDecimal(len(r.Images))} // the answer's
		r.Usage.Raw = raw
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
	b.Set("created", r.Created)
	data := []json.RawMessage{}
	for _, img := range r.Images {
		var ib wirejson.Builder
		writeImage(&ib, img)
		data = append(data, ib.Bytes())
	}
	b.Set("data", data)
	if r.Usage != nil {
		u, _ := orusage.Write(r.Usage, Name, orusage.ImageRequired, opt) // a refusal is read from opt.Diag
		b.Set("usage", u)
	}
	b.Merge(r.Extra.Of(Name))
	return wire.JSONResponse(b.Bytes()), nil
}

// DecodeError reads {"error": {"code": <status>, "message"}}.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, w)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.EncodeNumeric(Name, e))
}

// ---------------------------------------------------------------- streams

// NewEventDecoder reads the stream: partial images, text chunks (SVG source), the completed image with
// usage, errors; data: [DONE] ends it.
func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.ImageEvent] {
	return &decoder{r: sse.NewReader(r, sc.Buffers())}
}

type decoder struct {
	r    *sse.Reader
	raw  wire.RawEvent
	done bool
}

// Close gives up the reader's buffer (the stream has ended or is closed).
func (d *decoder) Close() { d.r.Close() }

func (d *decoder) Raw() wire.RawEvent { return d.raw }

func (d *decoder) Next() (neutral.ImageEvent, error) {
	if d.done {
		return neutral.ImageEvent{}, io.EOF
	}
	ev, err := d.r.Next()
	for err == nil && ev.Comment {
		ev, err = d.r.Next()
	}
	if err == io.EOF {
		return neutral.ImageEvent{}, wire.Truncated(Name, "[DONE]")
	}
	if err != nil {
		return neutral.ImageEvent{}, err
	}
	d.raw = wire.RawEvent{Name: ev.Name, Data: ev.Data}
	if strings.TrimSpace(string(ev.Data)) == "[DONE]" {
		d.done = true
		return neutral.ImageEvent{}, io.EOF
	}
	o, err := wirejson.Parse(ev.Data)
	if err != nil {
		return neutral.ImageEvent{}, fmt.Errorf("%s event: %w", Name, err)
	}
	var e neutral.ImageEvent
	switch typ := o.String("type"); typ {
	case "image_generation.partial_image":
		e.Type = neutral.ImagePartial
		if _, err := o.Take("partial_image_index", &e.Index); err != nil {
			return e, err
		}
	case "image_generation.text_chunk":
		e.Type, e.Text = neutral.ImageText, o.String("text")
	case "image_generation.completed":
		e.Type = neutral.ImageCompleted
		if _, err := o.Take("created", &e.Created); err != nil {
			return e, err
		}
		if raw, ok := o.TakeRaw("usage"); ok {
			if e.Usage, err = orusage.Read(raw, Name); err != nil {
				return e, err
			}
			e.Usage.Raw = raw
		}
	case "error":
		e.Type, e.Error = neutral.ImageError, apierror.Event(Name, ev.Data)
		return e, nil
	default:
		return e, fmt.Errorf("%s: unknown event %q", Name, typ)
	}
	_, b64 := o["b64_json"]
	if _, url := o["url"]; b64 || url {
		img, err := readImage(o)
		if err != nil {
			return e, err
		}
		e.Image = &img
	} else {
		mediawire.Keep(&e.Extra, Name, o.Rest())
	}
	return e, nil
}

// NewEventEncoder writes image events as data-only server-sent events, ending with data: [DONE].
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.ImageEvent] {
	return &encoder{w: sse.NewWriter(w), opt: opt}
}

type encoder struct {
	w   *sse.Writer
	opt wire.ResponseOptions // for the losses the completed event's usage reports
}

func (e *encoder) Write(ev neutral.ImageEvent) error {
	var b wirejson.Builder
	switch ev.Type {
	case neutral.ImagePartial:
		b.Set("type", "image_generation.partial_image")
		if ev.Image != nil {
			writeImage(&b, *ev.Image)
		}
		b.Set("partial_image_index", ev.Index)
	case neutral.ImageText:
		b.Set("type", "image_generation.text_chunk")
		b.Set("text", ev.Text)
	case neutral.ImageCompleted:
		b.Set("type", "image_generation.completed")
		if ev.Image != nil {
			writeImage(&b, *ev.Image)
		}
		if ev.Created != 0 {
			b.Set("created", ev.Created)
		}
		if ev.Usage != nil {
			u, err := orusage.Write(ev.Usage, Name, orusage.ImageRequired, e.opt)
			if err != nil {
				return err // a required member the usage does not state, the loss not allowed
			}
			b.Set("usage", u)
		}
	case neutral.ImageError:
		_, body := apierror.Encode(Name, ev.Error)
		var o map[string]json.RawMessage
		_ = json.Unmarshal(body, &o)
		b.Set("type", "error")
		b.Set("error", o["error"])
	}
	b.Merge(ev.Extra.Of(Name))
	return e.w.Write("", b.Bytes())
}

func (e *encoder) Close() error { return e.w.Write("", []byte("[DONE]")) }

// ReadMeta reads the rate-limit headers OpenRouter documents for its own 429s (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenRouter(h)
	return m
}

// SessionPlaces: OpenRouter takes a session_id in the body, ahead of its x-session-id header
// (https://openrouter.ai/docs/guides/best-practices/prompt-caching, checked 2026-11-19).
func (codec) SessionPlaces() wire.SessionPlaces { return wire.SessionPlaces{SessionID: true} }

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *decoder) Buffered() int { return d.r.Buffered() }

// Ready reports whether Next returns without reading: only once the stream is done (an image event may
// follow comments and markers Next reads past, so a buffered event does not tell).
func (d *decoder) Ready() bool { return d.done }

var _ wire.ImageBodies = codec{}

// NewImageBodyReader reads a response body as it arrives (internal/imagebody): the b64_json of each
// image is decoded while it is read, so neither the body nor an image is ever held whole, and an image
// whose base64 is bad fails at that image, those before it given. Response decodes the rest as
// DecodeResponse does.
func (c codec) NewImageBodyReader(r io.Reader) wire.ImageBodyReader {
	return imagebody.New(r, Name, func(body []byte, _ []bool) (*neutral.ImageResponse, error) {
		return c.DecodeResponse(wire.JSONResponse(body))
	})
}
