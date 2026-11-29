package bedrock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/anthropic"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// AnthropicMessagesName is the name of the dialect of Anthropic Messages bodies on InvokeModel and
// InvokeModelWithResponseStream.
const AnthropicMessagesName = "bedrock.anthropic_messages"

// AnthropicVersion is the anthropic_version the body names by default, the value the Bedrock user
// guide requires (Anthropic Claude Messages API, Request and Response).
const AnthropicVersion = "bedrock-2023-05-31"

// The body is the Messages API's, with these differences: the model is in the path, not the body;
// the stream flag is the operation (invoke-with-response-stream), not a body field; anthropic_version
// is a body field; beta flags are the body's anthropic_beta list instead of the anthropic-beta header.
// Everything else is the anthropic.messages codec's work; decoded parts keep that dialect as Origin,
// since their blocks are the same and go back unchanged.
type invoke struct{}

func (invoke) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (invoke) Name() string { return AnthropicMessagesName }

// options are the options the anthropic.messages codec renders the body with: anthropic-version names
// the Messages API's versions, and Bedrock's goes in the body.
func options(opt wire.EncodeOptions) wire.EncodeOptions {
	inner := opt.As(AnthropicMessagesName)
	inner.APIVersion = ""
	return inner
}

// CheckRequest reports what the Messages API's check reports of the body (anthropic.messages with this
// dialect's options), and what Bedrock adds: inference_geo, which the model id stands for here, the
// fields of this dialect's Extra the body has no place for, and, checking, the beta flags of the kept
// anthropic_beta list the model's API rejects.
func (invoke) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	messages.CheckRequest(r, options(opt), d)
	if r.InferenceGeo != "" {
		d.Add(inferenceGeo("inference_geo"))
	}
	if _, ok := r.Extra.Of(anthropic.Name)["inference_geo"]; ok {
		d.Add(inferenceGeo(runtime.ExtraPath(anthropic.Name, "inference_geo")))
	}
	runtime.UnsentExtra(d, AnthropicMessagesName, r.Extra, "anthropic_version", "anthropic_beta")
	if d.Checking() {
		if raw := r.Extra.Of(AnthropicMessagesName)["anthropic_beta"]; raw != nil {
			rejectedBetas(d, runtime.ExtraPath(AnthropicMessagesName, "anthropic_beta"), raw, false, opt.Model)
		}
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (invoke) EncodeRequest(req *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	w, err := messages.EncodeRequest(req, options(opt))
	if err != nil {
		return nil, err
	}
	kept := req.Extra.Of(AnthropicMessagesName)
	version := opt.APIVersion
	if version == "" && kept["anthropic_version"] != nil {
		_ = json.Unmarshal(kept["anthropic_version"], &version)
	}
	if version == "" {
		version = AnthropicVersion
	}
	fields, err := orderedFields(w.Body.Flat())
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.WriteString(`{"anthropic_version":`)
	buf.Write(runtime.MustJSON(version))
	if betas := betaList(kept["anthropic_beta"], w.Headers.Values(anthropic.BetaHeader)); betas != nil {
		buf.WriteString(`,"anthropic_beta":`)
		buf.Write(betas)
	}
	for _, f := range fields {
		switch f.name {
		case "model", "stream", "anthropic_version", "anthropic_beta", "inference_geo": // inference_geo: CheckRequest reports it
			continue
		}
		buf.WriteByte(',')
		buf.Write(runtime.MustJSON(f.name))
		buf.WriteByte(':')
		buf.Write(f.value)
	}
	buf.WriteByte('}')
	headers := http.Header{}
	for k, v := range w.Headers {
		if k != anthropic.VersionHeader && k != anthropic.BetaHeader {
			headers[k] = v
		}
	}
	return &wire.Outbound{Method: "POST", Path: runtime.InvokePath(req.Model, req.Stream), Headers: headers, Body: body.Bytes(buf.Bytes())}, nil
}

// betaList is the anthropic_beta list: the kept list, with the header's flags it lacks added.
func betaList(kept json.RawMessage, header []string) json.RawMessage {
	var list []string
	if kept != nil && json.Unmarshal(kept, &list) != nil {
		return kept // not a list of strings: sent as it was
	}
	changed := false
	for _, line := range header {
		for _, x := range strings.Split(line, ",") {
			if x = strings.TrimSpace(x); x != "" && !contains(list, x) {
				list, changed = append(list, x), true
			}
		}
	}
	if !changed {
		return kept
	}
	return runtime.MustJSON(list)
}

type field struct {
	name  string
	value json.RawMessage
}

// orderedFields lists a JSON object's fields in order.
func orderedFields(b []byte) ([]field, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("the body is not a JSON object")
	}
	var out []field
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, field{name: t.(string), value: v})
	}
	return out, nil
}

func (invoke) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	if err != nil {
		return nil, err
	}
	fields, err := orderedFields(w.Body)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.WriteString(`{"model":`)
	buf.Write(runtime.MustJSON(model))
	if stream {
		buf.WriteString(`,"stream":true`)
	}
	var version, betas json.RawMessage
	for _, f := range fields {
		switch f.name {
		case "anthropic_version":
			version = f.value
			continue
		case "anthropic_beta":
			betas = f.value
			continue
		case "model", "stream":
			return nil, fmt.Errorf("%s: an InvokeModel body takes no %s", AnthropicMessagesName, f.name)
		}
		buf.WriteByte(',')
		buf.Write(runtime.MustJSON(f.name))
		buf.WriteByte(':')
		buf.Write(f.value)
	}
	buf.WriteByte('}')
	r, err := messages.DecodeRequest(&wire.Inbound{Method: "POST", Path: "v1/messages", Body: buf.Bytes()})
	if err != nil {
		return nil, err
	}
	if version != nil && string(version) != `"`+AnthropicVersion+`"` {
		r.Extra.Set(AnthropicMessagesName, "anthropic_version", version)
	}
	if betas != nil {
		r.Extra.Set(AnthropicMessagesName, "anthropic_beta", betas)
	}
	return r, nil
}

func (invoke) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	return wire.Peek{Model: model, Stream: stream}, err
}

func (invoke) DecodeResponse(wr *wire.Response) (*neutral.Response, error) {
	r, err := messages.DecodeResponse(wr)
	if err != nil {
		return nil, err
	}
	r.Origin = AnthropicMessagesName
	return r, nil
}

// EncodeResponse writes the Messages API's body: a response this dialect decoded is the Messages API's
// own (its stop reason, its fields), but for the invocation metrics of a stream, which a whole answer has
// no place for.
func (invoke) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	out, metrics := runtime.SplitMetrics(AnthropicMessagesName, resp)
	runtime.LoseMetrics(AnthropicMessagesName, metrics, opt)
	return messages.EncodeResponse(asMessages(out), opt)
}

// asMessages is a response of this dialect as the Messages API's: its origin that dialect.
func asMessages(r *neutral.Response) *neutral.Response {
	if r.Origin != AnthropicMessagesName {
		return r
	}
	out := *r
	out.Origin = anthropic.Name
	return &out
}

func (invoke) DecodeError(wr *wire.Response) *neutral.Error {
	return runtime.DecodeError(AnthropicMessagesName, wr)
}

func (invoke) EncodeError(e *neutral.Error) *wire.Response {
	return runtime.EncodeError(AnthropicMessagesName, e)
}

func (invoke) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return newInvokeDecoder(r, sc.Buffers())
}
func (invoke) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeEventStream }

func (invoke) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	return newInvokeEncoder(w, opt)
}

// ---------------------------------------------------------------- streams

// InvokeModelWithResponseStream sends event-stream messages of type chunk whose JSON payload holds
// bytes: the base64 of one Messages API stream event. The decoder hands those events, as server-sent
// events, to the anthropic.messages stream decoder; the stream is whole once message_stop came.
// Bedrock adds its invocation metrics to message_stop; they are kept in the end event's Extra under
// this dialect's name, as metricsField.

// metricsField is the field of message_stop that holds Bedrock's invocation metrics.
const metricsField = "amazon-bedrock-invocationMetrics"

type invokeDecoder struct {
	src   *sseAdapter
	inner wire.EventDecoder[neutral.Event]
	done  bool
}

func newInvokeDecoder(r io.Reader, b wire.Buffers) *invokeDecoder {
	src := &sseAdapter{chunks: runtime.NewChunkReader(AnthropicMessagesName, r, b)}
	return &invokeDecoder{src: src, inner: messages.NewEventDecoder(src, wire.StreamContext{}.Unbounded())} // src's chunks are bounded
}

// Raw is the chunk that produced the last event: Name chunk, Data the Messages API event it carried.
func (d *invokeDecoder) Raw() wire.RawEvent { return d.src.cur }

func (d *invokeDecoder) Next() (neutral.Event, error) {
	if d.done {
		return neutral.Event{}, io.EOF
	}
	e, err := d.inner.Next()
	if err == nil {
		if e.Response != nil && e.Type == neutral.EventStart {
			e.Response.Origin = AnthropicMessagesName
		}
		if e.Response != nil && e.Type == neutral.EventEnd && d.src.metrics != nil {
			e.Response.Extra.Set(AnthropicMessagesName, metricsField, d.src.metrics)
		}
		return e, nil
	}
	d.done = true
	src := d.src
	switch {
	case src.exception != nil:
		src.cur = src.excRaw
		return neutral.Event{Type: neutral.EventError, Error: src.exception}, nil
	case src.err != nil && !errors.Is(src.err, io.ErrUnexpectedEOF):
		return neutral.Event{}, src.err
	case src.terminal:
		return neutral.Event{}, io.EOF
	case err == io.EOF || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, wire.ErrTruncated):
		return neutral.Event{}, wire.Truncated(AnthropicMessagesName, "message_stop")
	}
	return neutral.Event{}, err
}

// sseAdapter gives the chunks' Messages API events as server-sent events, one per Read, to the
// anthropic.messages decoder. At an exception or the end of input it reports io.EOF to the reader and
// keeps what happened.
type sseAdapter struct {
	chunks    *runtime.ChunkReader
	buf       []byte
	cur       wire.RawEvent
	terminal  bool // message_stop or an error event came
	metrics   json.RawMessage
	exception *neutral.Error
	excRaw    wire.RawEvent
	err       error
}

func (c *sseAdapter) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		if c.exception != nil || c.err != nil {
			return 0, io.EOF
		}
		data, exc, err := c.chunks.Next()
		if err != nil {
			if err != io.EOF {
				c.err = err
			}
			return 0, io.EOF
		}
		if exc != nil {
			c.exception, c.excRaw = exc, c.chunks.Raw()
			return 0, io.EOF
		}
		var head struct {
			Type    string          `json:"type"`
			Metrics json.RawMessage `json:"amazon-bedrock-invocationMetrics"`
		}
		_ = json.Unmarshal(data, &head)
		if head.Metrics != nil {
			c.metrics = head.Metrics
		}
		if head.Type == "message_stop" || head.Type == "error" {
			c.terminal = true
		}
		c.cur = c.chunks.Raw()
		var b strings.Builder
		b.WriteString("event: " + head.Type + "\n")
		for _, l := range strings.Split(string(data), "\n") {
			b.WriteString("data: " + strings.TrimSuffix(l, "\r") + "\n")
		}
		b.WriteString("\n")
		c.buf = []byte(b.String())
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

type invokeEncoder struct {
	inner wire.EventEncoder[neutral.Event]
	sink  *chunkWriter
}

func newInvokeEncoder(w io.Writer, opt wire.ResponseOptions) *invokeEncoder {
	sink := &chunkWriter{w: w}
	return &invokeEncoder{inner: messages.NewEventEncoder(sink, opt, wire.Events), sink: sink}
}

func (s *invokeEncoder) Write(e neutral.Event) error {
	if e.Type == neutral.EventError {
		return runtime.WriteException(s.sink.w, AnthropicMessagesName, e.Error)
	}
	if (e.Type == neutral.EventEnd || e.Type == neutral.EventStart) && e.Response != nil {
		// the metrics go on message_stop, written here; the rest is the Messages API's
		r, metrics := runtime.SplitMetrics(AnthropicMessagesName, e.Response)
		if e.Type == neutral.EventEnd {
			s.sink.metrics = metrics
		}
		e.Response = asMessages(r)
	}
	if err := s.inner.Write(e); err != nil {
		return err
	}
	return s.sink.err
}

func (s *invokeEncoder) Close() error {
	if err := s.inner.Close(); err != nil {
		return err
	}
	return s.sink.err
}

// chunkWriter takes the server-sent events the anthropic.messages encoder writes and sends each event's
// data as a chunk message.
type chunkWriter struct {
	w       io.Writer
	buf     []byte
	err     error
	metrics json.RawMessage // added to message_stop
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	c.buf = append(c.buf, p...)
	for {
		i := bytes.Index(c.buf, []byte("\n\n"))
		if i < 0 {
			return len(p), c.err
		}
		ev := c.buf[:i]
		c.buf = c.buf[i+2:]
		var data []string
		for _, l := range strings.Split(string(ev), "\n") {
			if v, ok := strings.CutPrefix(l, "data:"); ok {
				data = append(data, strings.TrimPrefix(v, " "))
			}
		}
		if len(data) == 0 {
			continue
		}
		event := []byte(strings.Join(data, "\n"))
		if c.metrics != nil {
			var head struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(event, &head) == nil && head.Type == "message_stop" {
				var o wirejson.Builder
				o.Set("type", "message_stop")
				o.Set(metricsField, c.metrics)
				event = o.Bytes()
			}
		}
		if err := runtime.WriteChunk(c.w, event); err != nil {
			c.err = err
			return len(p), err
		}
	}
}

// SessionPlaces: a Messages body on Bedrock carries metadata as the Messages API's does.
func (invoke) SessionPlaces() wire.SessionPlaces { return wire.SessionPlaces{Metadata: true} }

// Buffered counts the bytes read and not yet consumed, and the events decoded and not yet returned.
func (d *invokeDecoder) Buffered() int {
	if b, ok := d.inner.(wire.Buffered); ok {
		return b.Buffered()
	}
	return 0
}

// Ready reports whether Next returns without reading: as the inner decoder says (it reads the chunks'
// events through what it has buffered; a chunk not turned into its text yet counts as unread).
func (d *invokeDecoder) Ready() bool {
	if d.done {
		return true
	}
	b, ok := d.inner.(wire.Buffered)
	return ok && b.Ready()
}
