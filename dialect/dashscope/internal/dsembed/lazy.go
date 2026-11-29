package dsembed

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/body"
)

// placeholder marks, inside a JSON string a builder wrote, where a media's base64 goes: a raw NUL byte,
// which no JSON text holds (JSON escapes it), so it cannot come from a caller's text.
const placeholder = 0

// Lazy puts media into a JSON body as base64 that is encoded only when the body is read: Media gives the
// value to set in a builder, Body splits the builder's bytes there into segments aliasing the media.
type Lazy struct {
	media [][]byte
}

// Media is the JSON string of prefix (a data: URL's head) followed by the base64 of data.
func (l *Lazy) Media(prefix string, data []byte) json.RawMessage {
	q, _ := json.Marshal(prefix)
	l.media = append(l.media, data)
	out := make([]byte, 0, len(q)+1)
	out = append(out, q[:len(q)-1]...)
	return append(append(out, placeholder), '"')
}

// Body is js with each placeholder replaced by the base64 of its media, in order.
func (l *Lazy) Body(js []byte) (body.Body, error) {
	if len(l.media) == 0 {
		return body.Bytes(js), nil
	}
	segs := make([]body.Segment, 0, 2*len(l.media)+1)
	rest := js
	for _, m := range l.media {
		i := bytes.IndexByte(rest, placeholder)
		if i < 0 {
			return body.Body{}, fmt.Errorf("dsembed: a media value was not written")
		}
		segs = append(segs, body.Raw(rest[:i]), body.Base64(m))
		rest = rest[i+1:]
	}
	if bytes.IndexByte(rest, placeholder) >= 0 {
		return body.Body{}, fmt.Errorf("dsembed: a NUL byte outside a media value")
	}
	return body.New(append(segs, body.Raw(rest))...), nil
}
