package wire

import (
	"io"

	"github.com/Bowl42/modelwire/neutral"
)

// ImageBodies is implemented by image codecs that read a whole (not streamed) response body as it
// arrives: each image's bytes are decoded from the body's base64 while they are read, so a response of
// many megabytes never sits in memory whole, neither as the body nor as the decoded image. Read the
// body of a successful response this way; an error response still decodes with DecodeError.
type ImageBodies interface {
	NewImageBodyReader(r io.Reader) ImageBodyReader
}

// ImageBodyReader reads one response body.
type ImageBodyReader interface {
	// Next returns the bytes of the next image the body carries inline, and its index among the
	// response's images; io.EOF after the last. data is valid until the next call (what is left unread
	// is skipped then). Images given by URL only have no bytes and are not returned; Response has them.
	Next() (index int, data io.Reader, err error)
	// Response is the rest of the response, read once Next returned io.EOF (it reads to the end
	// itself when called before): every image with its fields but without its bytes (Media.Data nil),
	// and the response's own fields, as DecodeResponse gives them.
	Response() (*neutral.ImageResponse, error)
}
