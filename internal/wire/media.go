package wire

import (
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/neutral"
)

// ContentType returns the response's media type without parameters, lower case.
func (w *Response) ContentType() string { return MediaType(w.Headers) }

// MediaType returns the media type of the Content-Type header, without parameters, lower case.
func MediaType(h http.Header) string {
	t, _, _ := strings.Cut(h.Get(HeaderContentType), ";")
	return strings.ToLower(strings.TrimSpace(t))
}

// The kinds of media endpoints (images, video jobs): Endpoint instantiated per kind of request.
type (
	ImageCodec = Endpoint[neutral.ImageRequest, neutral.ImageResponse]
	VideoCodec = Endpoint[neutral.VideoRequest, neutral.VideoJob]
)

// ImageStreams is implemented by image codecs whose API streams partial images.
type ImageStreams = Streams[neutral.ImageEvent]
