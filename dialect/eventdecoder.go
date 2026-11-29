package dialect

import (
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/wire"
)

// EventDecoder decodes a stream whose events the caller hands over one at a time, framing them itself
// (an agent's log holding one stream event to a line): the events ReadStream yields for the same wire
// events, the stream's state kept across them (NewEventDecoder). An SSE comment is no event to hand over.
// It is not safe for concurrent use.
type EventDecoder[E any] struct {
	f    wire.EventFeed[E]
	name string
	max  int
	err  error
}

// NewEventDecoder starts decoding a stream whose events the caller hands over one at a time. Options:
// WithMaxEvent, which bounds each event's data (in a stream ReadStream reads, the bound is of the whole
// SSE frame, its field names with the data). It
// fails with an error wrapping errors.ErrUnsupported where the dialect does not decode its events so
// (Anthropic Messages and OpenAI Responses do). One decoder decodes one stream: a new stream (a new
// message_start) needs a new decoder.
func (a *API[Req, Resp, E]) NewEventDecoder(opts ...ReadOption) (*EventDecoder[E], error) {
	f, ok := a.streams.(wire.EventFeeder[E])
	if !ok {
		return nil, unsupported(a.info.name, "decoding stream events handed over one at a time")
	}
	return &EventDecoder[E]{f: f.NewEventFeed(), name: a.info.name, max: wire.MaxEventOf(readOptions(opts).maxEvent)}, nil
}

// Feed decodes one event: name is its SSE event field, where it had one (it may be empty: the data
// names its type), and data its data, as JSON. It returns the events it makes, and with them the error
// that ends the stream, as ReadStream's Stream returns them: the events decoded before it, then the
// error (an error event's own *neutral.Error, the event among those returned; data over the bound wraps
// ErrEventTooLarge). Once the stream has ended, by its terminal event, an
// error event or an error, Feed makes nothing and returns an error (one wrapping io.EOF after the end).
// The events may alias data, which must not change while they are used.
func (d *EventDecoder[E]) Feed(name string, data []byte) ([]E, error) {
	switch {
	case d.err != nil:
		return nil, d.err
	case d.f.Done():
		return nil, fmt.Errorf("%s: an event after the end of the stream: %w", d.name, io.EOF)
	case len(data) > d.max:
		d.err = fmt.Errorf("%s: an event is over %d bytes: %w", d.name, d.max, wire.ErrEventTooLarge)
		return nil, d.err
	}
	out, err := d.f.Feed(name, data)
	for i := range out {
		if ne := eventError(&out[i]); ne != nil { // an error event ends the stream with its error, as in Next:
			withRaw(ne, wire.RawEvent{Name: name, Data: data}) // what the event made after it is not yielded
			out, err = out[:i+1], ne
			break
		}
	}
	if err != nil {
		d.err = err
	}
	return out, err
}

// End ends the stream: nil where its terminal event came; the error that ended it (an error event's
// too); else the error ReadStream gives a stream cut short at the same place between two events, wrapping
// ErrTruncated and io.ErrUnexpectedEOF (an event itself cut short is an error of its own JSON).
func (d *EventDecoder[E]) End() error {
	switch {
	case d.err != nil:
		return d.err
	case d.f.Done():
		return nil
	}
	d.err = wire.Truncated(d.name, d.f.Terminal())
	return d.err
}
