package dialect

import (
	"fmt"
	"io"
	"net/http"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// EmbeddingBody is an embedding response read as it arrives, one vector record at a time: a response of
// thousands of vectors (2048 inputs of 3072 dimensions are 32 MB of base64) is never held whole, neither
// as the body nor as the vectors. Read it like a bufio.Scanner:
//
//	b, err := embeddings.ReadEmbeddings(resp)
//	if err != nil { ... }
//	defer b.Close()
//	for b.Next() {
//		v := b.Vector() // borrowed: valid until the next call to Next
//		store(v.Input, v.Type, v.Float)
//	}
//	if err := b.Err(); err != nil { ... }
//	rest, err := b.Response() // model, usage, packing, failures; Vectors nil
//
// One input gives zero or more records (neutral.Vector): one per vector type asked for, per modality or
// segment where the API embeds those apart. They come in the body's order: Cohere's by-type form gives
// every input's float record, then every input's int8 record, and so on; Vector.Input says which input
// a record embeds.
type EmbeddingBody struct {
	r    wire.EmbeddingBodyReader
	body io.Closer
	v    *neutral.Vector
	err  error
	done bool
}

// ReadEmbeddings starts reading a whole embedding response (not a stream) as it arrives. An error status
// (not 2xx) is read whole (WithMaxBody bounds it) and returned as a *neutral.Error, as ReadError reads it;
// a dialect that cannot read its embeddings so returns an error wrapping errors.ErrUnsupported.
//
// WithMaxEvent bounds the wire bytes of one record (DefaultMaxEvent when not given): a record is to an
// embedding body what an event is to a stream, the unit read whole, and a larger one ends the body
// with an error wrapping ErrEventTooLarge. WithMaxBody bounds what is kept besides the records for
// Response (the model, the usage, members the codec does not know, an echo of the inputs), an error
// wrapping ErrBodyTooLarge past it. What the reader holds at once is one record and a 64 KB buffer.
func (a *API[Req, Resp, E]) ReadEmbeddings(resp *http.Response, opts ...ReadOption) (*EmbeddingBody, error) {
	if !ok2xx(resp.StatusCode) {
		return nil, a.ReadError(resp, opts...)
	}
	if a.vectors == nil {
		resp.Body.Close()
		return nil, unsupported(a.info.name, "reading embedding bodies as they arrive")
	}
	c := readOptions(opts)
	r := a.vectors.NewEmbeddingBodyReader(resp.Body, wire.BodyLimits{Record: c.maxEvent, Rest: c.maxBody})
	return &EmbeddingBody{r: r, body: resp.Body}, nil
}

// Next moves to the next vector record; false after the last, or on an error (Err).
func (b *EmbeddingBody) Next() bool {
	if b.done {
		return false
	}
	v, err := b.r.Next()
	switch {
	case err == io.EOF:
		b.v, b.done = nil, true
		return false
	case err != nil:
		b.v, b.done, b.err = nil, true, fmt.Errorf("reading the embeddings: %w", err)
		return false
	}
	b.v = v
	return true
}

// Vector is the current record: its input, type, dimensions, payload, modality and span. The record and
// its payload slices are borrowed: valid until the next call to Next, after which the reader may reuse
// any of its buffers (which ones is not promised). Vector.Clone is an owned copy. Nil before the first
// Next and after the last.
func (b *EmbeddingBody) Vector() *neutral.Vector { return b.v }

// Err is the error reading the body, nil when every record was read. A body cut short wraps
// ErrTruncated (and io.ErrUnexpectedEOF); a record over WithMaxEvent, ErrEventTooLarge.
func (b *EmbeddingBody) Err() error { return b.err }

// Response is the rest of the response, read to its end (records not yet read are passed over unread):
// the model, the usage (with Raw), the packing, the failures and the members the codec does not know,
// as ReadResponse gives them, with Vectors nil. It reads the usage, which most dialects write after the
// records, so call it after them.
func (b *EmbeddingBody) Response() (*neutral.EmbeddingResponse, error) {
	if b.err != nil {
		return nil, b.err
	}
	r, err := b.r.Response()
	if err != nil {
		b.done, b.err = true, fmt.Errorf("reading the embeddings: %w", err)
		return nil, b.err
	}
	b.v, b.done = nil, true
	return r, nil
}

// Close closes the body.
func (b *EmbeddingBody) Close() error { return b.body.Close() }
