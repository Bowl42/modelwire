package images

import (
	"io"

	"github.com/Bowl42/modelwire/internal/imagebody"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

var _ wire.ImageBodies = codec{}

// NewImageBodyReader reads a response body as it arrives (internal/imagebody): the b64_json of each
// image is decoded while it is read, so neither the body nor an image is ever held whole; Response
// decodes the rest as DecodeResponse does.
func (c codec) NewImageBodyReader(r io.Reader) wire.ImageBodyReader {
	return imagebody.New(r, c.Name(), func(body []byte, inline []bool) (*neutral.ImageResponse, error) {
		resp, err := c.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			return nil, err
		}
		for i := range resp.Images {
			if i < len(inline) && inline[i] {
				resp.Images[i].Media.MIMEType = mimeOf(resp.Format)
			}
		}
		return resp, nil
	})
}
