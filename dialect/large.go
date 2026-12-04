package dialect

import (
	"bytes"
	"io"

	"github.com/Bowl42/modelwire/internal/wire"
)

// Large events. A stream can carry an event of megabytes (an image's base64, a long thinking signature,
// a Responses stream's final event holding the whole response): WithLargeEvents has a RawStream read
// such an event as a skeleton instead of holding it whole, its long strings kept in a store the caller
// gives. Its facts (usage, the end, the model, an error) are read from the skeleton as from any event, a
// patch (WithPatch, AddUsage) applies to the skeleton, and the event is written with its strings put
// back in their places (RawStream.Large, LargeEvent.WriteTo).

// ErrBadPlaceholder is wrapped by LargeEvent.Expand's error for bytes naming a piece the event does not
// have.
var ErrBadPlaceholder = wire.ErrBadPlaceholder

// SpillStore keeps the long strings of large events (WithLargeEvents): Spill opens a piece, its bytes
// written to w until w is closed, and names it by ref; Open reads a piece back as it was written. Both are
// called from the goroutine reading the stream; a piece is read back once or more while the event it is
// of is current, never after. One store per stream (a temporary file unlinked once created serves: each
// piece a section of it).
type SpillStore = wire.SpillStore

// ErrStore is wrapped, with the store's own error, by the error of a SpillStore failing (a piece opened,
// written, closed or read back): the caller's store, not the answer, failed.
var ErrStore = wire.ErrStore

// Defaults of WithLargeEvents.
const (
	DefaultLargeEvent  = wire.DefaultLargeEvent  // an event over 1 MB is read as a skeleton
	DefaultLargeString = wire.DefaultLargeString // a string over 64 KB of one is spilled
)

// WithLargeEvents has ReadRaw and NewRawStream read an event of a server-sent event stream that grows
// past event bytes (<= 0: DefaultLargeEvent; at most WithMaxEvent's bound) as a skeleton: its
// bytes as they came, each JSON string of its data lines longer than str bytes (<= 0: DefaultLargeString)
// written to store in its place (the string's text as written, between its quotes) and a placeholder
// left there, a short string of its own. What the stream holds of such an event is the skeleton and a
// buffer of the threshold's size, whatever its strings' length; WithMaxEvent bounds the skeleton, and the
// skeleton is given up with the stream's buffers (at its end, an error or Close). The event's Facts are
// the skeleton's, read as any event's: its usage, end and model are never in a long string; a text span
// over a spilled string spans its placeholder, and is visible where the string is not empty; an error
// event's message over str bytes is its placeholder (in Facts().Error and Err), as is a long string of
// a dropped event's SkippedEvent.Event. RawStream.Large tells such an event, and its LargeEvent writes it
// (patched, AddUsage applied) with the strings put back. Events under the threshold are read as without
// this option, at no cost.
//
// The server-sent event streams of the dialects that read them as such (Messages, Chat Completions,
// Completions, Responses, transcriptions, Gemini's generateContent and speech in their SSE framing,
// Interactions, MiniMax's, DashScope's): other streams (Volcano Engine's speech, AWS event streams, JSON
// arrays and lines, raw audio) read every event whole, up to WithMaxEvent. AssembleRaw takes no stream
// read with it.
//
// ReadRawResponse reads a whole answer's JSON body over event bytes the same way: as it arrives, the body
// never held whole, its strings over str bytes in the store and placeholders in their place, the skeleton
// bounded by WithMaxBody (ErrBodyTooLarge past it) rather than the body: a body over the bound, its
// Content-Length too, is read until its skeleton is over it (the threshold is at most the bound). A body
// that is not the dialect's is a BodyError whose Large writes it back. Its facts (usage, model, stop,
// an error object) and WithPatch are the skeleton's, as for an event; RawResponse.Large tells such a body,
// and its WriteTo writes it with the strings put back: its Body is the skeleton, never to be written as
// it is. A body at most event bytes is read as without the option, at no cost; one ending short of its
// Content-Length is io.ErrUnexpectedEOF either way. ScanResponse (a body the caller holds) is not read so.
// The store's failures wrap ErrStore; how much it keeps in all is the store's to bound.
func WithLargeEvents(store SpillStore, event, str int) ReadOption {
	return &largeEvents{wire.LargeEvents{Store: store, Event: event, String: str}}
}

// largeEvents is WithLargeEvents's option: the readers take its configuration, which never changes, as
// it is.
type largeEvents struct{ l wire.LargeEvents }

// LargeEventsOption is room for WithLargeEvents's option in a value of the caller's (Option), for a
// caller that makes one per request (its own store each time), which then allocates nothing.
type LargeEventsOption struct{ o largeEvents }

// Option is WithLargeEvents(store, event, str) made in o: the option returned is o's, valid until Option
// is called again, which is not to be done while anything is read with it (the readers keep its
// configuration).
func (o *LargeEventsOption) Option(store SpillStore, event, str int) ReadOption {
	o.o = largeEvents{wire.LargeEvents{Store: store, Event: event, String: str}}
	return &o.o
}

func (o *largeEvents) applyRead(c readConfig) readConfig {
	if o.l.Store == nil {
		c.large = nil
		return c
	}
	c.large = &o.l
	return c
}

// LargeEvent is the current event of a RawStream read as a skeleton (WithLargeEvents), valid until the
// next Next.
type LargeEvent struct {
	s   *RawStream
	l   *wire.Large
	buf []byte
}

// Large is the current event's LargeEvent where it was read as a skeleton (WithLargeEvents), else nil.
// Its Event() is the skeleton, patched: written as it is, it would carry placeholders, so such an event is
// written by LargeEvent.WriteTo.
func (s *RawStream) Large() *LargeEvent {
	if s.large == nil {
		return nil
	}
	s.lev.s, s.lev.l = s, s.large
	return &s.lev
}

// Pieces is the number of the event's strings in the store.
func (e *LargeEvent) Pieces() int { return len(e.l.Pieces) }

// Size is the length of the event's strings in the store, as written.
func (e *LargeEvent) Size() int64 {
	var n int64
	for _, p := range e.l.Pieces {
		n += p.Len
	}
	return n
}

// WriteTo writes the current event as it is to be written (its frame, patched, with what AddUsage added)
// with each placeholder replaced by its string, read back from the store: the event's bytes as they came
// where nothing patched them. It holds no more than the skeleton and a copy buffer.
func (e *LargeEvent) WriteTo(w io.Writer) (int64, error) {
	ev := e.s.Event()
	frame := ev.Frame
	if frame == nil {
		var b bytes.Buffer
		if err := e.s.sc.p.NewRawWriter(&b).Write(wire.RawEvent(*ev)); err != nil {
			return 0, err
		}
		frame = b.Bytes()
	}
	return e.Expand(w, frame)
}

// Expand writes b to w with each placeholder of the event replaced by its string, read back from the
// store: any bytes holding the current event's placeholders (its frame or data, a part of either, a copy
// the caller changed; a part cut inside a placeholder is not one), until the next Next. A placeholder of
// the stream malformed or naming a piece the event does not have is an error wrapping
// ErrBadPlaceholder; another stream's are not this one's, and are written as they are, as are bytes
// holding none. It holds no more than a copy buffer.
func (e *LargeEvent) Expand(w io.Writer, b []byte) (int64, error) {
	if e.buf == nil {
		e.buf = make([]byte, 32<<10)
	}
	return e.l.Expand(w, b, e.buf)
}

// WriteEvent writes the stream's current event: by its LargeEvent where it is one (WriteTo), else as
// RawWriter writes it.
func (w *RawWriter) WriteEvent(s *RawStream) error {
	if l := s.Large(); l != nil {
		_, err := l.WriteTo(w.w)
		return err
	}
	return w.Write(s.Event())
}

// noteLarge takes the reader's word on whether the event read last is a skeleton.
//
//go:noinline
func (s *RawStream) noteLarge() {
	s.large = s.lr.Large()
}
