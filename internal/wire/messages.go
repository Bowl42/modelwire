package wire

import (
	"encoding/json"

	"github.com/Bowl42/modelwire/neutral"
)

// MessagesDecoder is implemented by chat codecs that read a conversation's messages (or items) given
// one by one, outside a request body: as the request's decoder reads its list of them.
type MessagesDecoder interface {
	// DecodeMessages reads raw as the list's items from offset on, after items that made messages
	// messages (dialect.WithItemOffset).
	DecodeMessages(raw []json.RawMessage, offset, messages int) (*Messages, error)
}

// MessagesEncoder is implemented by chat codecs that render a conversation's messages outside a request
// body, as the request's encoder renders its list of them: after the checks the request's messages get,
// reported to d (the request's other checks are not made).
type MessagesEncoder interface {
	EncodeMessages(ms []neutral.Message, opt EncodeOptions, d *Diagnosis) ([]json.RawMessage, error)
}

// Messages is a conversation read from its messages or items given one by one (dialect.API.DecodeMessages).
type Messages struct {
	// System is the parts a request's decoder puts in Request.System from its list (leading system or
	// developer messages, in a dialect that lists them with the others); SystemFrom the index, among the
	// raw given, of what each came from.
	System     []neutral.Part
	SystemFrom []int
	// Messages are the messages as a request's decoder makes them of its list; From[i][j] the index, among
	// the raw given, of what Messages[i].Parts[j] came from (one raw may make several messages, and
	// several raws one message).
	Messages []neutral.Message
	From     [][]int
}

// EventFeeder is implemented by codecs whose stream events a caller may hand over one at a time, framing
// them itself (dialect.API.NewEventDecoder).
type EventFeeder[E any] interface {
	NewEventFeed() EventFeed[E]
}

// EventFeed decodes a stream's events handed over one at a time, as the codec's EventDecoder decodes them
// from its framing, keeping the stream's state across them.
type EventFeed[E any] interface {
	// Feed decodes one wire event, its name (an SSE event's event field; may be empty) and its data:
	// the events it makes, and the error that ends the stream after them. The events may alias data.
	Feed(name string, data []byte) ([]E, error)
	// Done reports whether the stream's terminal event (or an error event) came.
	Done() bool
	// Terminal names the event the stream ends with, for the error of a stream cut short (Truncated).
	Terminal() string
}
