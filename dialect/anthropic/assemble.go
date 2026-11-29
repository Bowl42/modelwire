package anthropic

import (
	"errors"
	"fmt"

	"github.com/Bowl42/modelwire/internal/jsonasm"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
)

// Assembling a stream into the message a call that does not stream answers with (wire.Assemblers), as
// the streaming guide documents the events (https://docs.anthropic.com/en/docs/build-with-claude/streaming,
// checked 2026-11-20): message_start's message, as written, is the body; each content_block_start's
// block takes its place in content by its index, and its deltas add to it (text_delta's text,
// thinking_delta's thinking and the text of a block's input_json_delta pieces, the tool input's JSON,
// joined; signature_delta's signature set; citations_delta's citation appended to the block's
// citations); message_delta's delta members (stop_reason, stop_sequence, ...) and its other members are
// set on the message, and its usage members, cumulative counts, set on the message's usage (a null one
// leaves the start's). ping, content_block_stop, message_stop and deltas of a type not listed add
// nothing.

// NewAssembler starts assembling a stream into a message (wire.Assemblers).
func (codec) NewAssembler() wire.Assembler { return &assembler{t: jsonasm.New()} }

type assembler struct {
	t       *jsonasm.Tree
	content jsonasm.Node
	started bool
}

var (
	keyContent   = []byte("content")
	keyUsage     = []byte("usage")
	keyText      = []byte("text")
	keyThinking  = []byte("thinking")
	keySignature = []byte("signature")
	keyInput     = []byte("input")
	keyCitations = []byte("citations")
)

func (a *assembler) Add(ev wire.RawEvent) error {
	if ev.Comment {
		return nil
	}
	d := ev.Data
	var err error
	switch typ := string(patch.Word(d, "type")); typ {
	case "message_start":
		err = a.start(d)
	case "content_block_start":
		err = a.block(d)
	case "content_block_delta":
		err = a.delta(d)
	case "message_delta":
		err = a.end(d)
	}
	return err
}

func (a *assembler) start(d []byte) error {
	msg, ok := jsonscan.Find(d, "message")
	if !ok {
		return errors.New("message_start without a message")
	}
	if _, err := jsonscan.Each(msg, 0, func(m jsonscan.Member) bool {
		a.t.Set(jsonasm.Root, m.Key, msg[m.Start:m.End])
		return true
	}); err != nil {
		return fmt.Errorf("message_start: %w", err)
	}
	var err error
	a.content, err = a.t.Array(jsonasm.Root, keyContent)
	a.started = true
	return err
}

// head reads an event's index and the value of one member of it.
func head(d []byte, name string) (index int64, v []byte, err error) {
	index = -1
	_, err = jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		switch {
		case m.Is("index"):
			if n, ok := jsonscan.Int(d[m.Start:m.End]); ok {
				index = int64(n)
			}
		case m.Is(name):
			v = d[m.Start:m.End]
		}
		return true
	})
	if err == nil && (index < 0 || v == nil) {
		err = fmt.Errorf("an event without its index or %s", name)
	}
	return index, v, err
}

func (a *assembler) block(d []byte) error {
	if !a.started {
		return errors.New("content_block_start before message_start")
	}
	i, b, err := head(d, "content_block")
	if err != nil {
		return err
	}
	el, had := a.t.Elem(a.content, i)
	if had {
		return fmt.Errorf("content block %d started twice", i)
	}
	_, err = jsonscan.Each(b, 0, func(m jsonscan.Member) bool {
		a.t.Set(el, m.Key, b[m.Start:m.End])
		return true
	})
	return err
}

func (a *assembler) delta(d []byte) error {
	i, dl, err := head(d, "delta")
	if err != nil {
		return err
	}
	if !a.started {
		return errors.New("content_block_delta before message_start")
	}
	el, had := a.t.Elem(a.content, i)
	if !had {
		return fmt.Errorf("a delta of content block %d before its start", i)
	}
	var typ, text, thinking, partial, sig, citation []byte
	if _, err := jsonscan.Each(dl, 0, func(m jsonscan.Member) bool {
		v := dl[m.Start:m.End]
		switch {
		case m.Is("type"):
			typ = v
		case m.Is("text"):
			text = v
		case m.Is("thinking"):
			thinking = v
		case m.Is("partial_json"):
			partial = v
		case m.Is("signature"):
			sig = v
		case m.Is("citation"):
			citation = v
		}
		return true
	}); err != nil {
		return err
	}
	switch string(typ) {
	case `"text_delta"`:
		a.t.AppendText(el, keyText, text)
	case `"thinking_delta"`:
		a.t.AppendText(el, keyThinking, thinking)
	case `"input_json_delta"`:
		a.t.AppendJSON(el, keyInput, partial)
	case `"signature_delta"`:
		if sig != nil {
			a.t.Put(el, keySignature, sig)
		}
	case `"citations_delta"`:
		if citation == nil {
			break
		}
		cs, err := a.t.Array(el, keyCitations)
		if err != nil {
			return err
		}
		a.t.Append(cs, citation)
	}
	return nil
}

func (a *assembler) end(d []byte) error {
	if !a.started {
		return errors.New("message_delta before message_start")
	}
	var err error
	_, serr := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		v := d[m.Start:m.End]
		switch {
		case m.Is("type"):
		case m.Is("delta"):
			_, err = jsonscan.Each(v, 0, func(dm jsonscan.Member) bool {
				a.t.Set(jsonasm.Root, dm.Key, v[dm.Start:dm.End])
				return true
			})
		case m.Is("usage") && !jsonscan.IsNull(v):
			var u jsonasm.Node
			if u, err = a.t.Object(jsonasm.Root, keyUsage); err == nil {
				_, err = jsonscan.Each(v, 0, func(um jsonscan.Member) bool {
					a.t.Set(u, um.Key, v[um.Start:um.End])
					return true
				})
			}
		default:
			a.t.Set(jsonasm.Root, m.Key, v)
		}
		return err == nil
	})
	if serr != nil {
		return serr
	}
	return err
}

func (a *assembler) Body() ([]byte, error) {
	if !a.started {
		return nil, errors.New("the stream has no message_start")
	}
	return a.t.AppendTo(make([]byte, 0, a.t.Size()))
}
