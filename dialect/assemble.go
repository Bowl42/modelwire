package dialect

import (
	"errors"
	"fmt"

	"github.com/Bowl42/modelwire/internal/wire"
)

// Assembling a stream into a whole body: a gateway asked for a whole answer whose upstream streams it
// assembles the stream, event by event as it came, into the body the dialect answers a call that does not
// stream with, from the events' bytes, without decoding them into neutral values and encoding them again:
// text is joined as the escaped JSON text it came as, members the library does not know are kept, ids,
// the model and usage objects are the events' own. The body is then read as ScanResponse reads one: its
// usage and model from it as assembled, then the patch applied to it, so that the RawResponse is what
// ReadRawResponse makes of an upstream's whole answer (Usage, Model, Reasoning, AddUsage).
//
// Dialects that assemble: Anthropic Messages (and Claude on Bedrock's InvokeModel), Bedrock Converse,
// Chat Completions, Gemini generateContent and Responses; Assembles tells.

// Assembles reports whether the dialect assembles its streams into whole bodies (AssembleRaw,
// NewBodyAssembler).
func (a *API[Req, Resp, E]) Assembles() bool {
	_, ok := a.patcher.(wire.Assemblers)
	return ok
}

func (a *API[Req, Resp, E]) assemblers() (wire.Assemblers, error) {
	asm, ok := a.patcher.(wire.Assemblers)
	if !ok {
		return nil, unsupported(a.info.name, "assembling streams")
	}
	return asm, nil
}

// AssembleRaw reads a stream (ReadRaw, NewRawStream) to its end and assembles it into the dialect's
// whole response body; the stream's patch (WithPatch) is applied to the body, not to its events, which
// are not written. The stream must not have been read; AssembleRaw does not close it.
//
// It fails with the *neutral.Error of the stream's first error event (or of an error status), an error
// wrapping ErrTruncated where the stream ends before its terminal event, an error wrapping
// errors.ErrUnsupported where the dialect does not assemble streams (Assembles), and the error reading,
// scanning or assembling an event.
func (a *API[Req, Resp, E]) AssembleRaw(raw *RawStream) (*RawResponse, error) {
	asms, err := a.assemblers()
	if err != nil {
		return nil, err
	}
	switch {
	case raw.err == nil && raw.sc.name != a.info.name:
		return nil, fmt.Errorf("dialect: AssembleRaw: a stream of %s, not %s", raw.sc.name, a.info.name)
	case raw.sc.events > 0:
		return nil, errors.New("dialect: AssembleRaw: the stream has been read")
	case raw.largeSet:
		return nil, errors.New("dialect: AssembleRaw: a stream read with WithLargeEvents, whose large events are skeletons")
	}
	p := raw.sc.patch
	raw.sc.patch, raw.sc.empty = nil, true // the events as they came: the patch is the body's
	asm := asms.NewAssembler()
	for raw.Next() {
		if e := raw.Facts().Error; e != nil {
			return nil, e
		}
		if err := asm.Add(wire.RawEvent(*raw.Event())); err != nil {
			return nil, fmt.Errorf("%s: assembling the stream: %w", a.info.name, err)
		}
	}
	if err := raw.Err(); err != nil {
		return nil, err
	}
	body, err := asm.Body()
	if err != nil {
		return nil, fmt.Errorf("%s: assembling the stream: %w", a.info.name, err)
	}
	return a.ScanResponse(body, WithPatch(p))
}

// BodyAssembler assembles a stream whose events the caller frames itself (as EventScanner takes them)
// into the dialect's whole response body, as AssembleRaw assembles a RawStream: give it each wire event
// in order, as it came (before any patch), then ask for the Response.
type BodyAssembler struct {
	sc      EventScanner // with no patch: the events as they came
	asm     wire.Assembler
	respond func(body []byte) (*RawResponse, error)
	err     error
}

// NewBodyAssembler starts assembling a stream (see BodyAssembler). Options: WithPatch, applied to the
// body. It fails with an error wrapping errors.ErrUnsupported where the dialect does not assemble streams
// (Assembles), and with the patch's own error.
func (a *API[Req, Resp, E]) NewBodyAssembler(opts ...ReadOption) (*BodyAssembler, error) {
	asms, err := a.assemblers()
	if err != nil {
		return nil, err
	}
	c := readOptions(opts)
	if err := c.patch.Err(); err != nil {
		return nil, err
	}
	b := &BodyAssembler{asm: asms.NewAssembler()}
	sc := c
	sc.patch = nil
	if err := a.initScanner(&b.sc, sc); err != nil {
		return nil, err
	}
	p := c.patch
	b.respond = func(body []byte) (*RawResponse, error) { return a.ScanResponse(body, WithPatch(p)) }
	return b, nil
}

// Add takes the stream's next event, as it came (its Name and Data, and its Frame where it has its wire
// bytes); its bytes need not stay as they are after. It returns the *neutral.Error an error event
// reports (the stream has failed: it has no body), or the error scanning or assembling the event; after
// an error, every call returns it.
func (b *BodyAssembler) Add(ev RawEvent) error {
	if b.err != nil {
		return b.err
	}
	w := wire.RawEvent(ev)
	if err := b.sc.next(&w); err != nil {
		b.err = err
		return err
	}
	if e := b.sc.facts.Error; e != nil {
		b.err = e
		return e
	}
	if err := b.asm.Add(w); err != nil {
		b.err = fmt.Errorf("%s: assembling the stream: %w", b.sc.name, err)
	}
	return b.err
}

// Response is the body the events make, read as ScanResponse reads one and patched; once the stream has
// ended. It fails with the error Add returned, and with an error wrapping ErrTruncated where the events
// given end before the dialect's terminal event.
func (b *BodyAssembler) Response() (*RawResponse, error) {
	if b.err != nil {
		return nil, b.err
	}
	if !b.sc.Complete() {
		return nil, wire.Truncated(b.sc.name, "the stream's last event")
	}
	body, err := b.asm.Body()
	if err != nil {
		return nil, fmt.Errorf("%s: assembling the stream: %w", b.sc.name, err)
	}
	return b.respond(body)
}
