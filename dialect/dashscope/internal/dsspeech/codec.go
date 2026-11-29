package dsspeech

import (
	"bytes"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
	pub "github.com/Bowl42/modelwire/patch"
)

// Common is the response half of a speech codec: whole answers, streams, errors, passthrough and audio
// bodies. A dialect's codec embeds it and adds its requests.
type Common struct{ Dialect }

// DecodeUsage reads a usage object as the response and stream decoders do (Usage; wire.UsageDecoder).
func (c Common) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := DecodeUsage(c.Dialect.Name, raw)
	return u, "", err
}

func (c Common) Name() string { return c.Dialect.Name }

// RequestIDHeader: the pages name no response header carrying the request id (it is in the body).
func (Common) RequestIDHeader() string { return "" }

func (c Common) DecodeResponse(w *wire.Response) (*neutral.SpeechResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return DecodeResponse(c.Dialect.Name, w.Body)
}

// EncodeResponse writes a whole answer; what of it the dialect does not carry back is reported to opt.Diag.
func (c Common) EncodeResponse(r *neutral.SpeechResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	w := wire.JSONResponse(EncodeResponse(c.Dialect.Name, r))
	wire.Unread(c.Dialect.Name, r, w, c.DecodeResponse, opt)
	return w, nil
}

func (c Common) DecodeError(w *wire.Response) *neutral.Error {
	return dsapi.DecodeError(c.Dialect.Name, w)
}

func (c Common) EncodeError(e *neutral.Error) *wire.Response {
	return dsapi.EncodeError(c.Dialect.Name, e)
}

// StreamContentType: server-sent events.
func (Common) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (c Common) NewEventDecoder(r io.Reader, ctx wire.StreamContext) wire.EventDecoder[neutral.SpeechEvent] {
	return c.Dialect.NewDecoder(r, ctx)
}

func (c Common) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.SpeechEvent] {
	return c.Dialect.NewEncoder(w, opt, d)
}

// ---------------------------------------------------------------- passthrough

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"characters": patch.Leaf, "input_tokens": patch.Leaf, "output_tokens": patch.Leaf, "total_tokens": patch.Leaf,
}}

var responseShape = patch.Obj(patch.KindResponse, []string{"request_id", "status_code", "code", "message"}, map[string]*patch.Shape{
	"output": patch.Obj("", []string{"finish_reason", "type", "original_text", "sentence", "audio", "text", "choices"}, nil),
	"usage":  usageShape,
})

func (c Common) spec() *patch.Spec { return patch.Cached(c.Dialect.Name, c.buildSpec) }

func (c Common) buildSpec() *patch.Spec {
	name := c.Dialect.Name
	return &patch.Spec{
		Body:    responseShape,
		Event:   func(wire.RawEvent) *patch.Shape { return responseShape },
		UsageAt: "usage",
		// output, which every DashScope answer carries ({request_id, output, usage}); an error body has none
		Identity: []patch.Ident{patch.Is("output")},
		DecodeUsage: func(raw []byte) (*neutral.Usage, error) {
			o, err := wirejson.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("%s usage: %w", name, err)
			}
			u := Usage(name, o, raw)
			u.Extra = nil
			return u, nil
		},
	}
}

func (c Common) PatchBody(dst, body []byte, p *pub.Patch, add []pub.Member) ([]byte, error) {
	return c.spec().PatchBody(dst, body, p, add)
}

func (c Common) ScanBody(body []byte) (wire.BodyScan, error) { return c.spec().ScanBody(body) }

// ReportsModel: the answers name no model.
func (Common) ReportsModel() bool { return false }

// BodyReasoning: speech carries no reasoning.
func (Common) BodyReasoning([]byte) (bool, error) { return false, nil }

func (c Common) PatchEvent(dst []byte, ev wire.RawEvent, p *pub.Patch, add []pub.Member, spans []wire.Span) (wire.Patched, error) {
	if ev.Name == dsapi.ErrorEvent || ev.Comment {
		return wire.Patched{}, nil
	}
	return c.spec().PatchEvent(dst, ev, p, add, spans)
}

func (c Common) ScanEvent(ev wire.RawEvent, _ *neutral.Usage, sc *wire.Scan) error {
	return ScanEvent(c.Dialect.Name, ev, sc)
}

func (Common) NewRawReader(r io.Reader, buf wire.Buffers, _ wire.StreamContext) wire.RawReader {
	return dsaudio.NewRawReader(r, buf)
}

func (Common) NewRawWriter(w io.Writer) wire.Writer { return dsaudio.NewRawWriter(w) }

// ---------------------------------------------------------------- audio bodies

// NewAudioBodyReader reads a whole answer. Both pages state that a whole answer carries the audio by URL
// (output.audio.data is empty), so the body is small: it is read whole (limits.Rest bounds it), and Read
// yields the audio only where an answer carries it inline after all. Format is the stream context's
// format (the asked format through the dialect's table): the answer states none.
func (c Common) NewAudioBodyReader(r io.Reader, ctx wire.StreamContext, limits wire.BodyLimits) wire.AudioBodyReader {
	return &audioBody{c: c, r: r, ctx: ctx, limit: limits.Rest}
}

type audioBody struct {
	c     Common
	r     io.Reader
	ctx   wire.StreamContext
	limit int64
	resp  *neutral.SpeechResponse
	err   error
	audio *bytes.Reader
}

func (b *audioBody) load() error {
	if b.resp != nil || b.err != nil {
		return b.err
	}
	src := b.r
	if b.limit > 0 {
		src = io.LimitReader(b.r, b.limit+1)
	}
	body, err := io.ReadAll(src)
	switch {
	case err != nil:
		b.err = err
	case b.limit > 0 && int64(len(body)) > b.limit:
		b.err = fmt.Errorf("%s: %w", b.c.Dialect.Name, wire.ErrBodyTooLarge)
	case b.c.Dialect.Decode != nil:
		b.resp, b.err = b.c.Dialect.Decode(body)
	default:
		b.resp, b.err = DecodeResponse(b.c.Dialect.Name, body)
	}
	if b.err == nil {
		b.audio = bytes.NewReader(b.resp.Audio.Data)
		b.resp.Audio.Data = nil
		b.resp.Format = b.resp.Format.Fill(b.c.Dialect.Start(b.ctx))
	}
	return b.err
}

func (b *audioBody) Read(p []byte) (int, error) {
	if err := b.load(); err != nil {
		return 0, err
	}
	return b.audio.Read(p)
}

func (b *audioBody) Format() (neutral.AudioFormat, error) {
	return b.c.Dialect.Start(b.ctx), nil
}

func (b *audioBody) Response() (*neutral.SpeechResponse, error) {
	if err := b.load(); err != nil {
		return nil, err
	}
	return b.resp, nil
}
