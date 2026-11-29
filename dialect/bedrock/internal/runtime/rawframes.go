package runtime

import (
	"encoding/base64"
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/eventstream"
)

// Wire events of Bedrock streams, for wire.Patcher: an event message is a RawEvent named by its
// :event-type (chunk events: Name chunk and Data the model event the chunk carries, decoded), an exception
// is named by its exception type, with the message's payload.

// RawChunks reads InvokeModelWithResponseStream chunk events.
type RawChunks struct{ r *ChunkReader }

// NewRawChunks reads chunk events of at most b.MaxEvent bytes (0: the format's maximum), in buffers b
// gives; an event's Data is valid until the next call.
func NewRawChunks(origin string, r io.Reader, b wire.Buffers) *RawChunks {
	c := NewChunkReader(origin, r, b)
	c.reuse = true
	return &RawChunks{c}
}

func (c *RawChunks) Next() (wire.RawEvent, error) {
	if _, _, err := c.r.Next(); err != nil {
		return wire.RawEvent{}, err
	}
	return c.r.Raw(), nil
}

// Buffered is the number of bytes read from the input and not yet consumed.
func (c *RawChunks) Buffered() int { return c.r.Buffered() }

// LeaveWaits and Park leave the read that may wait to the caller (wire.Parker).
func (c *RawChunks) LeaveWaits() { c.r.LeaveWaits() }
func (c *RawChunks) Park()       { c.r.Park() }

// Ready reports whether Next returns without reading.
func (c *RawChunks) Ready() bool { return c.r.Ready() }

// Close gives up the reader's buffers.
func (c *RawChunks) Close() { c.r.Close() }

// RawEvents reads ConverseStream events.
type RawEvents struct{ r *eventstream.Decoder }

// NewRawEvents reads events of at most b.MaxEvent bytes (0: the format's maximum), in buffers b gives;
// an event's Data is valid until the next call.
func NewRawEvents(r io.Reader, b wire.Buffers) *RawEvents {
	d := eventstream.NewDecoder(r)
	d.Max, d.Buffers = b.MaxEvent, b
	return &RawEvents{d}
}

func (e *RawEvents) Next() (wire.RawEvent, error) {
	m, err := e.r.Next()
	if err != nil {
		return wire.RawEvent{}, err
	}
	if m.Header(":message-type") == "exception" {
		return wire.RawEvent{Name: exceptionName(m.Header(":exception-type")), Data: m.Payload, Frame: e.r.Last()}, nil
	}
	return wire.RawEvent{Name: m.Header(":event-type"), Data: m.Payload, Frame: e.r.Last()}, nil
}

// Buffered is the number of bytes read from the input and not yet consumed.
func (e *RawEvents) Buffered() int { return e.r.Buffered() }

// Ready reports whether Next returns without reading.
func (e *RawEvents) Ready() bool { return e.r.Ready() }

// Close gives up the reader's buffer.
func (e *RawEvents) Close() { e.r.Close() }

// LeaveWaits and Park leave the read that may wait to the caller (wire.Parker).
func (e *RawEvents) LeaveWaits() { e.r.LeaveWaits() }
func (e *RawEvents) Park()       { e.r.Park() }

// Reframe completes the message of an event whose payload changed (wire.Reframer): its length and
// checksums.
func (e *RawEvents) Reframe(frame []byte, ev wire.RawEvent) []byte {
	return eventstream.Reframe(frame)
}

// RawWriter writes wire events as event-stream messages: chunk events carrying their model event when
// Chunks is set, exceptions by their type. It reuses its buffers and never flushes. An event read with
// its frame is written by dialect.RawWriter as it came; this frames the events a patch changed.
type RawWriter struct {
	W       io.Writer
	Chunks  bool
	payload []byte
	frame   []byte
	headers [3]eventstream.Header
}

func (w *RawWriter) Write(ev wire.RawEvent) error {
	if ev.Frame != nil {
		_, err := w.W.Write(ev.Frame)
		return err
	}
	var m eventstream.Message
	switch {
	case ev.Comment:
		return nil // event streams have no comments
	case IsException(ev.Name):
		w.headers = [3]eventstream.Header{
			{Name: ":exception-type", Value: eventstream.StringValue(streamName(ev.Name))},
			{Name: ":content-type", Value: eventstream.StringValue("application/json")},
			{Name: ":message-type", Value: eventstream.StringValue("exception")},
		}
		m = eventstream.Message{Headers: w.headers[:], Payload: ev.Data}
	case w.Chunks:
		if w.payload == nil {
			w.payload = make([]byte, 0, max(2*base64.StdEncoding.EncodedLen(len(ev.Data)), 1024))
		}
		p := append(w.payload[:0], `{"bytes":"`...)
		p = base64.StdEncoding.AppendEncode(p, ev.Data)
		w.payload = append(p, `"}`...)
		m = w.event("chunk", w.payload)
	default:
		m = w.event(ev.Name, ev.Data)
	}
	if w.frame == nil {
		w.frame = make([]byte, 0, max(2*len(m.Payload), 1024))
	}
	f, err := eventstream.AppendEncode(w.frame[:0], m)
	if err != nil {
		return err
	}
	w.frame = f
	_, err = w.W.Write(f)
	return err
}

// event is an event message in the writer's own header array.
func (w *RawWriter) event(typ string, payload []byte) eventstream.Message {
	w.headers = [3]eventstream.Header{
		{Name: ":event-type", Value: eventstream.StringValue(typ)},
		{Name: ":content-type", Value: eventstream.StringValue("application/json")},
		{Name: ":message-type", Value: eventstream.StringValue("event")},
	}
	return eventstream.Message{Headers: w.headers[:], Payload: payload}
}

// IsException reports whether a wire event name is an exception type (every Bedrock exception type, in
// either form, ends so), without allocating.
func IsException(name string) bool {
	return len(name) > len("Exception") && name[len(name)-len("Exception"):] == "Exception"
}

func upper(c byte) byte {
	if 'a' <= c && c <= 'z' {
		return c - 'a' + 'A'
	}
	return c
}

// exceptionName is ExceptionName for the exception types Bedrock sends, without allocating for them.
func exceptionName(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	for typ := range ErrorStatus {
		if len(typ) == len(s) && typ[1:] == s[1:] && typ[0] == upper(s[0]) {
			return typ
		}
	}
	return ExceptionName(s)
}

// streamName is StreamName for the exception types Bedrock sends, without allocating for the ones read
// from a stream.
func streamName(s string) string {
	if s == "" || s[0] < 'A' || s[0] > 'Z' {
		return s
	}
	return StreamName(s)
}
