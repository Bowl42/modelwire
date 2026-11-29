package dialect

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Streams depend on more than their bytes. Reading, ReadStream takes the request the stream answers
// (ForRequest) beside the response's headers: the framing it asked for and the format it fixed, which a
// speech stream's start event states where the stream does not. Writing, the headers and the encoder are
// fixed by one StreamDescriptor, resolved before the first header by DescribeStream from the caller's
// request and, where that leaves the format open, the upstream stream's start event (Stream.Start):
//
//	up := speech.ReadStream(resp, dialect.ForRequest(upstreamReq))
//	defer up.Close()
//	start, err := up.Start()                    // reads ahead to the start event; Next still yields it
//	d, err := caller.DescribeStream(inboundReq, &start)
//	caller.ResponseHeader(w.Header(), d)
//	sw := caller.NewStreamWriter(w, d)
//	for up.Next() { sw.Write(up.Event()) }
//
// Chat and image streams depend on the request alone: DescribeStream(req, nil).

// StreamDescriptor is a resolved output stream: the framing the caller asked for and the one written, the
// Content-Type, and the format of the audio written with where it came from. The same value goes to
// ResponseHeader and NewStreamWriter, so the headers describe the bytes.
type StreamDescriptor = wire.StreamDescriptor

// FormatBasis says where a descriptor's format came from: requested, observed, or both agreeing.
type FormatBasis = wire.FormatBasis

// The bases of a descriptor's format.
const (
	FormatNone      = wire.FormatNone
	FormatRequested = wire.FormatRequested
	FormatObserved  = wire.FormatObserved
	FormatAgreed    = wire.FormatAgreed
)

// ForRequest gives ReadStream and ReadRaw the request the upstream's stream answers: the framing it asked
// for (a speech request's Stream, a chat request's stream flag) and what it fixed (the asked audio format),
// which decoders read where the stream itself does not state them. Without it a decoder has the response
// headers only.
func ForRequest[Req any](req *Req) ReadOption {
	return forRequest{req: req, framing: requestedFraming(req)}
}

type forRequest struct {
	req     any
	framing neutral.StreamFraming
}

func (o forRequest) applyRead(c readConfig) readConfig {
	c.request, c.framing = o.req, o.framing
	return c
}

// requestedFraming is the framing a neutral request asks for: its Stream field, or events for a request
// whose stream flag is set.
func requestedFraming(req any) neutral.StreamFraming {
	switch r := req.(type) {
	case *neutral.SpeechRequest:
		return r.Stream
	case *neutral.TranscriptionRequest:
		return r.Stream
	case *neutral.Request:
		if r.Stream {
			return neutral.FramingEvents
		}
	case *neutral.ImageRequest:
		if r.Stream {
			return neutral.FramingEvents
		}
	}
	return neutral.FramingNone
}

// streamContext is the context a stream's decoder and raw reader get: the request's framing, the
// headers, the request and the model. Where the request does not say the framing, a codec with several
// reads it from the headers itself (wire.FramingOf): codecs of one framing pay nothing for it.
func (c readConfig) streamContext(h http.Header) wire.StreamContext {
	return wire.StreamContext{Framing: c.framing, Header: h, Request: c.request, Model: c.model, MaxEvent: c.maxEvent}
}

// ReadStream starts reading an upstream's stream as events, in the context of its headers and of the
// request it answers (ForRequest). An error status is read whole (WithMaxBody bounds it) and comes back
// from Err as a *neutral.Error before any event. WithMaxEvent bounds one event of the stream: a larger one
// ends it with an error wrapping ErrEventTooLarge.
func (a *API[Req, Resp, E]) ReadStream(resp *http.Response, opts ...ReadOption) *Stream[E] {
	s := &Stream[E]{body: resp.Body}
	switch {
	case !ok2xx(resp.StatusCode):
		s.err = a.ReadError(resp, opts...)
	case a.streams == nil:
		s.err = unsupported(a.info.name, "streaming")
	default:
		c := readOptions(opts)
		s.dec = a.streams.NewEventDecoder(resp.Body, c.streamContext(resp.Header))
	}
	return s
}

// Stream is an upstream's stream read as events. Read it like a bufio.Scanner, and flush whenever Ready
// says the next event is not at hand:
//
//	s := chat.Completions.ReadStream(resp)
//	defer s.Close()
//	for s.Next() {
//		w.Write(s.Event())
//		if !s.Ready() {
//			flush()
//		}
//	}
//	flush() // Ready is true at the end of the stream: the last events are flushed here
//	if err := s.Err(); err != nil { ... }
type Stream[E any] struct {
	body io.Closer
	dec  wire.EventDecoder[E]
	ev   E
	raw  wire.RawEvent
	err  error
	done bool
	// usage is the raw usage of the last event that carried usage
	usage []byte

	// what Start read ahead: events Next yields before reading on, and how the read ended (io.EOF, an
	// error) where it ended while reading ahead
	pending  []pendingEvent[E]
	held     int // bytes of pending raw events copied
	tail     error
	started  bool
	start    E
	startErr error
	// nexted: Next has been called; Start is refused from then on, before it reads anything
	nexted bool
}

type pendingEvent[E any] struct {
	ev  E
	raw wire.RawEvent
}

// Start limits: the events (heartbeats) a stream may send before its start event, and the bytes of their
// wire frames kept for Next.
const (
	maxPrestartEvents = 64
	maxPrestartBytes  = 64 << 10
)

// ErrNoStartEvent is wrapped by Start's error for a stream that sends something other than heartbeats
// before its start event, or more heartbeats than Start keeps (64 events, 64 KB of their frames).
var ErrNoStartEvent = errors.New("stream: no start event")

// Start returns the stream's start event: the first event of a speech or transcription stream (its
// format and model), or of a chat stream. It reads ahead as far as the start event and consumes nothing:
// Next yields every event in order, those before the start event (heartbeats), then the start event
// itself, then the rest. Called again, it returns the same event and error.
//
// Before the start event a stream may send only heartbeats, at most 64 of them (their frames at most 64
// KB, which Start copies to keep them for Next). An error event before it ends the search: Start returns
// the event's *neutral.Error, and Next yields the error event as it would have. Anything else before it,
// or more heartbeats, is an error wrapping ErrNoStartEvent; input that ends before it, an error wrapping
// ErrTruncated; a failed read, that error. In each case Next then yields what was read and Err reports
// the error. Start reads at most one upstream event beyond what precedes the start event (a decoder that
// splits one chunk into the start event and audio keeps the audio for Next). Start after any call to Next
// is an error, and reads nothing. Kinds whose streams have no
// start event (images) return an error wrapping errors.ErrUnsupported.
func (s *Stream[E]) Start() (E, error) {
	var zero E
	if s.started || s.startErr != nil {
		return s.start, s.startErr
	}
	if s.err != nil {
		s.startErr = s.err
		return zero, s.err
	}
	if !hasStart[E]() {
		s.startErr = fmt.Errorf("stream: %T: %w", zero, errors.ErrUnsupported)
		return zero, s.startErr
	}
	if s.nexted {
		s.startErr = errors.New("stream: Start after Next")
		return zero, s.startErr
	}
	for {
		e, err := s.dec.Next()
		if err != nil {
			if err == io.EOF {
				s.tail = io.EOF
				err = wire.Truncated("the stream", "its start event")
			} else {
				s.tail = err
			}
			s.startErr = err
			return zero, err
		}
		if isStart(&e) {
			s.pending = append(s.pending, pendingEvent[E]{ev: e, raw: s.dec.Raw()})
			s.started, s.start = true, e
			return e, nil
		}
		raw := s.dec.Raw()
		n := len(raw.Data) + len(raw.Frame) + len(raw.ID) + len(raw.Name)
		if len(s.pending) == maxPrestartEvents || s.held+n > maxPrestartBytes {
			s.tail = fmt.Errorf("%w within %d events", ErrNoStartEvent, len(s.pending))
			s.startErr = s.tail
			return zero, s.tail
		}
		s.held += n
		ne := eventError(&e) // before e is kept: the error it makes for an event that carries none is kept with it
		s.pending = append(s.pending, pendingEvent[E]{ev: e, raw: copyRaw(raw)})
		if ne != nil {
			withRaw(ne, raw)
			s.startErr = ne
			return zero, ne
		}
		if !isHeartbeat(&e) {
			s.tail = fmt.Errorf("%w: an event of another type came first", ErrNoStartEvent)
			s.startErr = s.tail
			return zero, s.tail
		}
	}
}

// copyRaw copies a raw event's bytes, keeping Data a subslice of Frame where it was one.
func copyRaw(r wire.RawEvent) wire.RawEvent {
	out := wire.RawEvent{Name: r.Name, Comment: r.Comment}
	if r.ID != nil {
		out.ID = slices.Clone(r.ID)
	}
	if r.Frame != nil {
		out.Frame = slices.Clone(r.Frame)
		if sp := wire.SubSpan(r.Frame, r.Data); sp.End > sp.Start {
			out.Data = out.Frame[sp.Start:sp.End:sp.End]
			return out
		}
	}
	if r.Data != nil {
		out.Data = slices.Clone(r.Data)
	}
	return out
}

// Next decodes the next event; false at the end of the stream or after an error (Err).
func (s *Stream[E]) Next() bool {
	s.nexted = true
	if s.done || s.err != nil {
		return false
	}
	var e E
	if len(s.pending) > 0 {
		p := s.pending[0]
		s.pending[0] = pendingEvent[E]{}
		s.pending = s.pending[1:]
		e, s.raw = p.ev, p.raw
	} else {
		if s.tail != nil {
			if s.tail == io.EOF {
				s.err = wire.Truncated("the stream", "its start event")
				if s.started {
					s.done, s.err = true, nil
				}
			} else {
				s.err = s.tail
			}
			return false
		}
		var err error
		e, err = s.dec.Next()
		if err == io.EOF {
			s.done = true
			s.release()
			return false
		}
		if err != nil {
			s.err = err
			s.release()
			return false
		}
		s.raw = s.dec.Raw()
	}
	s.ev = e
	if ne := eventError(&s.ev); ne != nil {
		withRaw(ne, s.raw)
		s.err = ne
	}
	if u := eventUsage(&s.ev); u != nil && u.Raw != nil {
		s.usage = u.Raw
	}
	return true
}

// hasStart reports whether streams of events E open with a start event.
func hasStart[E any]() bool {
	var e E
	switch any(&e).(type) {
	case *neutral.Event, *neutral.SpeechEvent, *neutral.TranscriptionEvent:
		return true
	}
	return false
}

// isStart reports whether an event is its stream's start event.
func isStart[E any](e *E) bool {
	switch x := any(e).(type) {
	case *neutral.Event:
		return x.Type == neutral.EventStart
	case *neutral.SpeechEvent:
		return x.Type == neutral.SpeechStart
	case *neutral.TranscriptionEvent:
		return x.Type == neutral.TranscriptStart
	}
	return false
}

// isHeartbeat reports whether an event only keeps the connection alive.
func isHeartbeat[E any](e *E) bool {
	switch x := any(e).(type) {
	case *neutral.Event:
		return x.Type == neutral.EventHeartbeat
	case *neutral.SpeechEvent:
		return x.Type == neutral.SpeechHeartbeat
	case *neutral.TranscriptionEvent:
		return x.Type == neutral.TranscriptHeartbeat
	}
	return false
}

// eventUsage is the usage an event carries.
func eventUsage[E any](e *E) *neutral.Usage {
	switch x := any(e).(type) {
	case *neutral.Event:
		switch {
		case x.Usage != nil:
			return x.Usage
		case x.Type == neutral.EventEnd && x.Response != nil:
			return x.Response.Usage
		}
	case *neutral.ImageEvent:
		return x.Usage
	case *neutral.SpeechEvent:
		switch {
		case x.Usage != nil:
			return x.Usage
		case x.Type == neutral.SpeechEnd && x.Response != nil:
			return x.Response.Usage
		}
	case *neutral.TranscriptionEvent:
		switch {
		case x.Usage != nil:
			return x.Usage
		case x.Type == neutral.TranscriptEnd && x.Response != nil:
			return x.Response.Usage
		}
	}
	return nil
}

// eventError is the error an error event carries, made where the event carries none (the event then
// carries it).
func eventError[E any](e *E) *neutral.Error {
	switch x := any(e).(type) {
	case *neutral.Event:
		if x.Type == neutral.EventError {
			return orUnknown(&x.Error)
		}
	case *neutral.ImageEvent:
		if x.Type == neutral.ImageError {
			return orUnknown(&x.Error)
		}
	case *neutral.SpeechEvent:
		if x.Type == neutral.SpeechError {
			return orUnknown(&x.Error)
		}
	case *neutral.TranscriptionEvent:
		if x.Type == neutral.TranscriptError {
			return orUnknown(&x.Error)
		}
	}
	return nil
}

func orUnknown(e **neutral.Error) *neutral.Error {
	if *e == nil {
		*e = &neutral.Error{Kind: neutral.ErrOther, Message: "the stream reported an error"}
	}
	return *e
}

// withRaw gives an error event's error the event's data as it came (a copy: the reader reuses its
// buffers), unless it has its Raw already (one Start gave it, yielded again by Next).
func withRaw(e *neutral.Error, ev wire.RawEvent) {
	if e.Raw == nil && len(ev.Data) > 0 {
		e.Raw = slices.Clone(ev.Data)
	}
}

// Event is the current event; valid until the next call to Next.
func (s *Stream[E]) Event() E { return s.ev }

// RawUsage is the usage object of the last event that carried usage, as the upstream sent it
// (neutral.Usage.Raw): once the stream has ended, the final usage's; nil before any, or where the
// dialect's usage is not one JSON object. Where the dialect reports usage over several events it is the
// last event's own object, which may leave out counts an earlier one gave (Anthropic's message_delta
// usage, after message_start's): the decoded Usage holds them all. The bytes are the event's, which the
// decoder does not reuse: they stay valid after Next and Close, and are not to be written to.
func (s *Stream[E]) RawUsage() []byte { return s.usage }

// Raw is the wire event that produced the current event; zero for events the decoder made up.
func (s *Stream[E]) Raw() RawEvent { return RawEvent(s.raw) }

// Err is nil once the stream reached its dialect's terminal event; an error wrapping ErrTruncated when
// the input ended before; the *neutral.Error of an error event (the event itself is yielded first) or
// of an error status; else the error reading.
func (s *Stream[E]) Err() error { return s.err }

// Buffered is the number of bytes read from the body and not yet consumed, and events decoded and not
// yet yielded count as some.
func (s *Stream[E]) Buffered() int { return buffered(s.dec) + len(s.pending) }

// Ready reports whether the next call to Next returns without reading the body: an event is decoded and
// waiting, a complete wire event is buffered (decoded now, so that one that yields no event is not
// taken for one that does), or the stream has ended. When it is false, the next Next may wait for the
// network, so a writer flushes first. It never reads the body; where the dialect's reader cannot tell
// (a Gemini stream as one JSON array, an image stream) it says false.
func (s *Stream[E]) Ready() bool {
	if s.done || s.err != nil || s.dec == nil || len(s.pending) > 0 || s.tail != nil {
		return true
	}
	return ready(s.dec)
}

// Close closes the body and gives up the decoder's buffers.
func (s *Stream[E]) Close() error {
	s.release()
	return s.body.Close()
}

// release gives up the decoder's buffers where it can (a decoder with a Close method), once the stream
// has ended or is closed: the high-water buffer is kept no longer than the stream.
func (s *Stream[E]) release() {
	if r, ok := s.dec.(releaser); ok {
		r.Close()
	}
}

// ---------------------------------------------------------------- describing the answer

// DescribeOption steers DescribeStream.
type DescribeOption interface{ applyDescribe(*describeConfig) }

type describeConfig struct {
	framing     neutral.StreamFraming
	contentType string
}

// WithFraming is the framing the caller asked for where its request's neutral form cannot say it: a
// Gemini stream asked for without alt=sse, as one JSON array (Inbound.Framing), or a request DescribeStream
// is not given (a passthrough).
func WithFraming(f neutral.StreamFraming) DescribeOption { return framingOption(f) }

type framingOption neutral.StreamFraming

func (o framingOption) applyDescribe(c *describeConfig) { c.framing = neutral.StreamFraming(o) }

// WithContentType is the Content-Type of raw audio the caller takes responsibility for, where the format
// is not known well enough to name it (DescribeStream refuses such a raw stream otherwise, with
// output_format_unknown).
func WithContentType(ct string) DescribeOption { return contentTypeOption(ct) }

type contentTypeOption string

func (o contentTypeOption) applyDescribe(c *describeConfig) { c.contentType = string(o) }

// DescribeStream resolves the stream written to a caller, before any header: the framing its request
// (req, the inbound request; nil where the caller has none, with WithFraming) asks for, and for speech
// the format of the audio. It reads no event: start is the upstream stream's start event (Stream.Start),
// nil where none is at hand (chat and image streams, whose form depends on the request alone).
//
// What the bytes are comes from the observed format (start's, which prefers what the stream states, then
// the response headers, then what the upstream request fixed through its codec's documented table); what
// the caller asked is checked against it. A field the caller fixed that the observed format contradicts
// is refused with an *IssueError of code output_format_mismatch; a raw stream whose format names no
// media type (no container and codec known, or one no registered type describes) is refused with
// output_format_unknown, unless WithContentType names it; a framing the dialect does not write, with
// stream_unsupported. The library never writes bytes under a Content-Type that does not describe them.
// A request that asks for no stream is an error: a whole answer's headers come with EncodeResponse.
func (a *API[Req, Resp, E]) DescribeStream(req *Req, start *E, opts ...DescribeOption) (StreamDescriptor, error) {
	var c describeConfig
	for _, o := range opts {
		o.applyDescribe(&c)
	}
	if a.streams == nil {
		return StreamDescriptor{}, unsupported(a.info.name, "streaming")
	}
	requested := c.framing
	if requested == neutral.FramingNone && req != nil {
		requested = requestedFraming(req)
	}
	if requested == neutral.FramingNone {
		return StreamDescriptor{}, fmt.Errorf("%s: the request asks for no stream", a.info.name)
	}
	d := StreamDescriptor{Requested: requested, Resolved: requested}
	refuse := func(code, format string, args ...any) (StreamDescriptor, error) {
		return StreamDescriptor{}, &IssueError{API: a.info.name, Issues: []Issue{{Code: code, Kind: wire.Unsupported,
			Scope: wire.ScopeDialect, Path: "stream", Message: fmt.Sprintf(format, args...)}}}
	}
	if !slices.Contains(a.framings(), d.Resolved) {
		return refuse("stream_unsupported", "%s does not write a stream framed %q", a.info.name, d.Resolved)
	}
	asked, observed := askedFormat(req), startFormat(start)
	switch {
	case observed != nil && asked != nil && !asked.IsZero():
		if f := observed.Conflict(*asked); f != "" {
			return refuse("output_format_mismatch", "the caller asked for audio of another %s than the upstream sends", f)
		}
		d.Format, d.Basis = observed, wire.FormatAgreed
	case observed != nil:
		d.Format, d.Basis = observed, wire.FormatObserved
	case asked != nil && !asked.IsZero():
		d.Format, d.Basis = asked, wire.FormatRequested
	}
	if d.Format != nil {
		f := *d.Format
		d.Format = &f
	}
	d.ContentType = c.contentType
	if d.ContentType == "" {
		d.ContentType = a.streams.StreamContentType(d)
	}
	if d.ContentType == "" {
		return refuse("output_format_unknown", "the format of the audio is not known well enough to name its media type")
	}
	return d, nil
}

// framings are the framings the dialect writes streams in.
func (a *API[Req, Resp, E]) framings() []neutral.StreamFraming {
	if f, ok := a.streams.(wire.Framings); ok {
		return f.Framings()
	}
	return eventsOnly
}

// eventsOnly is the framing of a dialect that writes its events only (shared, never written to).
var eventsOnly = []neutral.StreamFraming{neutral.FramingEvents}

// askedFormat is the audio format a request fixes, nil for a request of a kind without one.
func askedFormat(req any) *neutral.AudioFormat {
	if r, ok := req.(*neutral.SpeechRequest); ok && r != nil {
		return &r.Output
	}
	return nil
}

// startFormat is the format a start event states, nil where it states none.
func startFormat(start any) *neutral.AudioFormat {
	if e, ok := start.(*neutral.SpeechEvent); ok && e != nil && e.Format != nil && !e.Format.IsZero() {
		return e.Format
	}
	return nil
}
