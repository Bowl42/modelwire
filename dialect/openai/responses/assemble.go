package responses

import (
	"bytes"
	"errors"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	wpatch "github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
)

// Assembling a stream into the response a call that does not stream answers with (wire.Assemblers): the
// stream's terminal event, response.completed or response.incomplete, carries the whole response object
// (https://platform.openai.com/docs/api-reference/responses-streaming, checked 2026-11-20), and the body
// is that object as written; the events before it add nothing to it. A stream that ends without it has
// no body (dialect.API.AssembleRaw: an error wrapping ErrTruncated); one that ends with response.failed
// or an error event is its error.

// NewAssembler starts assembling a stream into a response (wire.Assemblers).
func (codec) NewAssembler() wire.Assembler { return &assembler{} }

type assembler struct{ body []byte }

func (a *assembler) Add(ev wire.RawEvent) error {
	if ev.Comment {
		return nil
	}
	switch string(wpatch.Word(ev.Data, "type")) {
	case "response.completed", "response.incomplete":
		r, ok := jsonscan.Find(ev.Data, "response")
		if r = bytes.TrimSpace(r); !ok || len(r) == 0 || r[0] != '{' {
			return errors.New("a terminal event without its response")
		}
		a.body = append(a.body[:0], r...)
	}
	return nil
}

func (a *assembler) Body() ([]byte, error) {
	if a.body == nil {
		return nil, errors.New("the stream has no response.completed or response.incomplete")
	}
	b := a.body
	a.body = nil
	return b, nil
}
