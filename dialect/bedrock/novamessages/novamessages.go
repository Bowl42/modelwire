// Package novamessages is the codec of Amazon Nova messages-v1 bodies on Amazon Bedrock InvokeModel and
// InvokeModelWithResponseStream (bedrock.nova_messages), read from the Amazon Nova user guides
// (https://docs.aws.amazon.com/nova/latest/userguide/complete-request-schema.html, invoke.html,
// using-invoke-api.html; https://docs.aws.amazon.com/nova/latest/nova2-userguide/using-invoke-api.html,
// streaming-responses.html; checked 2026-11-18). The body is the Converse request's (messages of content
// blocks, system, toolConfig, inferenceConfig), bytes in base64, with two differences: inferenceConfig
// also takes topK and reasoningConfig {type, maxReasoningEffort} itself (Converse takes them in
// additionalModelRequestFields), and document blocks are Converse's only. The response is Converse's
// {output: {message}, stopReason, usage}. A stream chunk carries one Converse stream event under its
// name ({"contentBlockDelta": {...}}): messageStart, contentBlockStart, contentBlockDelta,
// contentBlockStop, messageStop and metadata. The bedrock.converse codec does the work on the shared
// shapes; fields it keeps go in its Extra, and parts keep it as their Origin, since the blocks are the
// same.
package novamessages

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/eventstream"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "bedrock.nova_messages"

// Messages is Amazon Nova message bodies on Bedrock (bedrock.nova_messages).
var Messages = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

// codec is the bedrock.nova_messages codec.
type codec struct{}

var _ wire.Codec = codec{}

func (codec) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (codec) Name() string { return Name }

func converse() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](bedrock.ConverseName)
	if err != nil {
		panic(err)
	}
	return c
}

// inner are the options the bedrock.converse codec renders the shared shapes with: without the model,
// whose facts this codec checks the request against (as the Nova body takes it), and whose thinking
// controls it renders itself.
func inner(opt wire.EncodeOptions) wire.EncodeOptions {
	opt.Model = nil
	return opt
}

// shared is the request the bedrock.converse codec renders: without topK and thinking (inferenceConfig
// fields here) and without documents (Converse's only); req itself where it has none of them.
func shared(req *neutral.Request, documents bool) *neutral.Request {
	if req.TopK == nil && req.Thinking == nil && !(documents && hasDocuments(req.Messages)) {
		return req
	}
	r := *req
	r.TopK, r.Thinking = nil, nil
	if documents && hasDocuments(req.Messages) {
		r.Messages = make([]neutral.Message, len(req.Messages))
		for i, m := range req.Messages {
			var keep []neutral.Part
			for _, p := range m.Parts {
				if p.Type != neutral.PartDocument {
					keep = append(keep, p)
				}
			}
			m.Parts = keep
			r.Messages[i] = m
		}
	}
	return &r
}

func hasDocuments(ms []neutral.Message) bool {
	for _, m := range ms {
		for _, p := range m.Parts {
			if p.Type == neutral.PartDocument {
				return true
			}
		}
	}
	return false
}

// CheckRequest reports what the Converse check reports of the shared shapes (bedrock.converse, without
// the model), and what the Nova body adds: a model id for the path, documents (a Converse input only),
// the thinking controls (inferenceConfig fields here); and, checking, what the catalog says of the model
// as this dialect serves it.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	runtime.ModelRequired(d, r.Model)
	converse().CheckRequest(shared(r, false), inner(opt), d)
	for i := range r.Messages {
		for j := range r.Messages[i].Parts {
			if r.Messages[i].Parts[j].Type == neutral.PartDocument {
				d.Add(wire.Unrep("part_document", fmt.Sprintf("messages[%d].parts[%d]", i, j), wire.ImpactRemovesInput, "documents are a Converse input only"))
			}
		}
	}
	if _, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	if d.Checking() {
		wire.CheckChat(bedrock.ConverseName, r, opt.As(Name), d)
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(req *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if req == nil || req.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", Name)
	}
	w, err := converse().EncodeRequest(shared(req, true), inner(opt))
	if err != nil {
		return nil, err
	}
	fs, err := runtime.Fields(w.Body.Flat())
	if err != nil {
		return nil, err
	}
	var extra []runtime.Field
	if req.TopK != nil {
		extra = append(extra, runtime.Field{Name: "topK", Value: runtime.MustJSON(*req.TopK)})
	}
	if extra != nil {
		done := false
		for i, f := range fs {
			if f.Name == "inferenceConfig" {
				ic, err := runtime.Fields(f.Value)
				if err != nil {
					return nil, err
				}
				fs[i].Value = runtime.Object(append(ic, extra...))
				done = true
			}
		}
		if !done {
			fs = append(fs, runtime.Field{Name: "inferenceConfig", Value: runtime.Object(extra)})
		}
	}
	body := runtime.Object(fs)
	// reasoningConfig goes in inferenceConfig here (Converse takes it in additionalModelRequestFields)
	fields, err := wire.EncodeThinking(opt.For(Name), "", req.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	if len(fields) > 0 {
		var b wirejson.Builder
		for _, f := range fs {
			b.Set(f.Name, f.Value)
		}
		for _, f := range fields {
			b.SetPath(f.Path, f.Value)
		}
		body = b.Bytes()
	}
	return runtime.InvokeRequest(req.Model, req.Stream, body), nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	if err != nil {
		return nil, err
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	thinking := wire.DecodeThinking(Name, "", o)
	body := w.Body
	if thinking != nil {
		body, _ = json.Marshal(o)
	}
	fs, err := runtime.Fields(body)
	if err != nil {
		return nil, err
	}
	var topK *int
	for i, f := range fs {
		if f.Name != "inferenceConfig" {
			continue
		}
		ic, err := runtime.Fields(f.Value)
		if err != nil {
			return nil, fmt.Errorf("inferenceConfig: %w", err)
		}
		var keep []runtime.Field
		for _, x := range ic {
			switch x.Name {
			case "topK":
				var k int
				if err := json.Unmarshal(x.Value, &k); err != nil {
					return nil, fmt.Errorf("inferenceConfig.topK: %w", err)
				}
				topK = &k
			default:
				keep = append(keep, x)
			}
		}
		fs[i].Value = runtime.Object(keep)
	}
	op := "converse"
	if stream {
		op = "converse-stream"
	}
	r, err := converse().DecodeRequest(&wire.Inbound{Method: "POST", Path: runtime.ModelPath(model, op), Body: runtime.Object(fs)})
	if err != nil {
		return nil, err
	}
	r.TopK, r.Thinking = topK, thinking
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	return wire.Peek{Model: model, Stream: stream}, err
}

func (codec) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	r, err := converse().DecodeResponse(w)
	if err != nil {
		return nil, err
	}
	r.Origin = Name
	return r, nil
}

// EncodeResponse writes Converse's body: a response this dialect decoded is Converse's own, but for the
// invocation metrics of a stream, which a whole answer has no place for.
func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	out, metrics := runtime.SplitMetrics(Name, resp)
	runtime.LoseMetrics(Name, metrics, opt)
	return converse().EncodeResponse(asConverse(out), opt)
}

// asConverse is a response of this dialect as Converse's: its origin that dialect.
func asConverse(r *neutral.Response) *neutral.Response {
	if r.Origin != Name {
		return r
	}
	out := *r
	out.Origin = bedrock.ConverseName
	return &out
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return runtime.DecodeError(Name, w) }
func (codec) EncodeError(e *neutral.Error) *wire.Response { return runtime.EncodeError(Name, e) }

// ---------------------------------------------------------------- streams

// The decoder turns each chunk's events into Converse stream messages for the bedrock.converse decoder;
// Bedrock's invocation metrics, on the last chunk, go in the end event's Extra under this dialect.

func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	a := &frames{chunks: runtime.NewChunkReader(Name, r, sc.Buffers())}
	return &decoder{a: a, inner: converse().NewEventDecoder(a, wire.StreamContext{}.Unbounded())} // a's chunks are bounded
}

type decoder struct {
	a     *frames
	inner wire.EventDecoder[neutral.Event]
	err   error // the error Next returned, returned again
}

func (d *decoder) Raw() wire.RawEvent { return d.a.chunks.Raw() }

func (d *decoder) Next() (neutral.Event, error) {
	if d.err != nil {
		return neutral.Event{}, d.err
	}
	e, err := d.next()
	if err != nil {
		d.err = err
	}
	return e, err
}

func (d *decoder) next() (neutral.Event, error) {
	e, err := d.inner.Next()
	switch {
	case err == nil:
		if e.Response != nil && e.Type == neutral.EventStart {
			e.Response.Origin = Name
		}
		if e.Response != nil && e.Type == neutral.EventEnd && d.a.metrics != nil {
			e.Response.Extra.Set(Name, runtime.MetricsField, d.a.metrics)
		}
		return e, nil
	case d.a.err != nil && !errors.Is(d.a.err, io.ErrUnexpectedEOF):
		return neutral.Event{}, d.a.err
	case errors.Is(err, wire.ErrTruncated) || errors.Is(err, io.ErrUnexpectedEOF):
		return neutral.Event{}, wire.Truncated(Name, "messageStop and metadata")
	}
	return neutral.Event{}, err
}

// frames reads chunks and gives their events as Converse event-stream messages, one chunk per Read.
type frames struct {
	chunks  *runtime.ChunkReader
	buf     []byte
	metrics json.RawMessage
	err     error
}

func (f *frames) Read(p []byte) (int, error) {
	for len(f.buf) == 0 {
		if f.err != nil {
			return 0, io.EOF
		}
		data, exc, err := f.chunks.Next()
		if err != nil {
			if err != io.EOF {
				f.err = err
				return 0, io.ErrUnexpectedEOF
			}
			return 0, io.EOF
		}
		var buf bytes.Buffer
		if exc != nil {
			if err := eventstream.Write(&buf, runtime.ExceptionFrame(bedrock.ConverseName, exc)); err != nil {
				return 0, err
			}
			f.buf = buf.Bytes()
			continue
		}
		fs, err := runtime.Fields(data)
		if err != nil {
			f.err = fmt.Errorf("%s: chunk: %w", Name, err)
			return 0, io.EOF
		}
		for _, x := range fs {
			if x.Name == runtime.MetricsField {
				f.metrics = x.Value
				continue
			}
			if err := eventstream.Write(&buf, runtime.EventFrame(x.Name, x.Value)); err != nil {
				return 0, err
			}
		}
		f.buf = buf.Bytes()
	}
	n := copy(p, f.buf)
	f.buf = f.buf[n:]
	return n, nil
}

// The encoder has the bedrock.converse encoder write Converse stream messages and sends each event as a
// chunk; the metrics an end event keeps go on the metadata chunk.

func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeEventStream }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	s := &sink{w: w}
	return &encoder{s: s, inner: converse().NewEventEncoder(s, opt, d)}
}

type encoder struct {
	s     *sink
	inner wire.EventEncoder[neutral.Event]
}

func (e *encoder) Write(ev neutral.Event) error {
	if (ev.Type == neutral.EventEnd || ev.Type == neutral.EventStart) && ev.Response != nil {
		// the metrics go on the metadata chunk, written here; the rest is Converse's
		r, metrics := runtime.SplitMetrics(Name, ev.Response)
		if ev.Type == neutral.EventEnd {
			e.s.metrics = metrics
		}
		ev.Response = asConverse(r)
	}
	if ev.Type == neutral.EventError {
		return runtime.WriteException(e.s.w, Name, ev.Error)
	}
	if err := e.inner.Write(ev); err != nil {
		return err
	}
	return e.s.err
}

func (e *encoder) Close() error {
	if err := e.inner.Close(); err != nil {
		return err
	}
	return e.s.err
}

// sink takes Converse event-stream messages and sends each as a chunk.
type sink struct {
	w       io.Writer
	buf     []byte
	metrics json.RawMessage
	err     error
}

func (s *sink) Write(p []byte) (int, error) {
	s.buf = append(s.buf, p...)
	for {
		m, n, err := next(s.buf)
		if err != nil || n == 0 {
			return len(p), err
		}
		s.buf = s.buf[n:]
		if e, ok := runtime.FrameError(Name, m); ok {
			if err := runtime.WriteException(s.w, Name, e); err != nil {
				s.err = err
				return len(p), err
			}
			continue
		}
		typ := m.Header(":event-type")
		fs := []runtime.Field{{Name: typ, Value: m.Payload}}
		if typ == "metadata" && s.metrics != nil {
			fs = append(fs, runtime.Field{Name: runtime.MetricsField, Value: s.metrics})
		}
		if err := runtime.WriteChunk(s.w, runtime.Object(fs)); err != nil {
			s.err = err
			return len(p), err
		}
	}
}

// next decodes the first whole message of b; n is 0 while b holds less than one.
func next(b []byte) (eventstream.Message, int, error) {
	if len(b) < 4 {
		return eventstream.Message{}, 0, nil
	}
	total := int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	if len(b) < total {
		return eventstream.Message{}, 0, nil
	}
	m, err := eventstream.Decode(b[:total])
	return m, total, err
}

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *decoder) Buffered() int {
	if b, ok := d.inner.(wire.Buffered); ok {
		return b.Buffered()
	}
	return 0
}

// Ready reports whether Next returns without reading: as the inner decoder says (it reads the chunks'
// events through what it has buffered; a chunk not turned into its text yet counts as unread).
func (d *decoder) Ready() bool {
	if d.err != nil {
		return true
	}
	b, ok := d.inner.(wire.Buffered)
	return ok && b.Ready()
}
