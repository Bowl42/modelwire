package dialect

import (
	"fmt"
	"io"
	"net/http"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// ImageBody is an image response read as it arrives: each inline image's bytes are decoded from the
// body's base64 while they are read, so a response of tens of megabytes is never held whole, neither as
// the body nor as an image. Read it like a bufio.Scanner:
//
//	b, err := images.Generations.ReadImages(resp)
//	if err != nil { ... }
//	defer b.Close()
//	for b.Next() {
//		save(b.Index(), b.Image())
//	}
//	if err := b.Err(); err != nil { ... }
//	rest, err := b.Response() // every image's other fields, and the response's own
type ImageBody struct {
	r     wire.ImageBodyReader
	body  io.Closer
	index int
	data  io.Reader
	err   error
	done  bool
}

// ReadImages starts reading a whole image response (not a stream) as it arrives. An error status (not
// 2xx) is read whole (WithMaxBody bounds it) and returned as a *neutral.Error; a dialect that cannot read
// its images so returns an error wrapping errors.ErrUnsupported.
func (a *API[Req, Resp, E]) ReadImages(resp *http.Response, opts ...ReadOption) (*ImageBody, error) {
	if !ok2xx(resp.StatusCode) {
		return nil, a.ReadError(resp, opts...)
	}
	if a.images == nil {
		resp.Body.Close()
		return nil, unsupported(a.info.name, "reading image bodies as they arrive")
	}
	return &ImageBody{r: a.images.NewImageBodyReader(resp.Body), body: resp.Body, index: -1}, nil
}

// Next moves to the next image the body carries inline; false after the last, or on an error (Err).
// Images given by URL only have no bytes here; Response has them.
func (b *ImageBody) Next() bool {
	if b.done {
		return false
	}
	i, data, err := b.r.Next()
	switch {
	case err == io.EOF:
		b.done = true
		return false
	case err != nil:
		b.done, b.err = true, fmt.Errorf("reading the images: %w", err)
		return false
	}
	b.index, b.data = i, data
	return true
}

// Index is the current image's index among the response's images.
func (b *ImageBody) Index() int { return b.index }

// Image reads the current image's bytes; valid until the next call to Next (what is left unread is
// skipped then).
func (b *ImageBody) Image() io.Reader { return b.data }

// Err is the error reading the body, nil when every image was read.
func (b *ImageBody) Err() error { return b.err }

// Response is the rest of the response, read to its end: every image with its fields but without its
// bytes (Media.Data nil), and the response's own fields.
func (b *ImageBody) Response() (*neutral.ImageResponse, error) { return b.r.Response() }

// Keys reads the body to its end, as Response does, and tells of its member names: whether one has an
// escape, and whether an object names a member twice. The images' base64 is not looked at.
func (b *ImageBody) Keys() (BodyKeys, error) { return b.r.Keys() }

// BodyKeys tells of the member names of a body as it came (ImageBody.Keys).
type BodyKeys = wire.BodyKeys

// Close closes the body.
func (b *ImageBody) Close() error { return b.body.Close() }
