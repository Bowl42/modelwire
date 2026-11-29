package wire

// Assembling a stream into a whole body: a gateway asked for a whole answer whose upstream streams it
// assembles the stream's events, as they came, into the body the dialect answers a call that does not
// stream with, from the events' bytes, without decoding them. A Patcher that can implements Assemblers;
// dialect.API.AssembleRaw and dialect.BodyAssembler drive it.

// Assemblers is implemented by Patchers whose streams can be assembled into the dialect's whole
// response body.
type Assemblers interface {
	// NewAssembler starts assembling one stream.
	NewAssembler() Assembler
}

// Assembler assembles the events of one stream into the dialect's whole response body.
type Assembler interface {
	// Add takes the stream's next event as it came, before any patch; an event that reports an error is
	// not given (the stream has failed: there is no body). The event's bytes are valid only during the
	// call: what the body needs of them is copied.
	Add(ev RawEvent) error
	// Body is the body the events given make, in a new buffer the caller owns. It is asked for once the
	// stream has ended whole (its terminal event, or where the dialect's terminal marker is optional, a
	// finish reason); it fails where the events do not make a body (a stream that never started its
	// answer).
	Body() ([]byte, error)
}
