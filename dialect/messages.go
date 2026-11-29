package dialect

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Messages is a conversation read from its messages or items given one by one (DecodeMessages): the
// system parts and messages a request's decoder makes of its list of them, each part with the index of
// the raw it came from.
type Messages = wire.Messages

// MessagesOption steers reading messages outside a request (DecodeMessages).
type MessagesOption interface{ applyMessages(*messagesConfig) }

type messagesConfig struct{ items, messages int }

// WithItemOffset reads the raw given as a list's items from a position on, for a conversation read in
// pieces as it grows (a log appended to as it is read): items is how many of its items came before, and
// messages how many messages those made (the sum of the earlier calls' len(Messages)). A Responses item
// without an id is grouped by its position in the whole list (input_<items+i>), so that groups of
// separate calls do not meet; and leading system items are System only while no message came before
// (messages 0), as in the whole list. The indexes of Messages.From and SystemFrom stay those of the raw
// given.
func WithItemOffset(items, messages int) MessagesOption {
	return itemOffset{max(items, 0), max(messages, 0)}
}

type itemOffset struct{ items, messages int }

func (o itemOffset) applyMessages(c *messagesConfig) { c.items, c.messages = o.items, o.messages }

// DecodeMessages reads a conversation's messages (Anthropic Messages: each a MessageParam, role and
// content; Claude on Bedrock's are the same) or items (OpenAI Responses: each an input or output item)
// given one by one, outside a request body: what DecodeRequest makes of a request whose list holds them,
// in that order, the same parts and messages (a user message holding tool results splits into a tool
// message and user messages; adjacent assistant items join one message; leading system or developer
// items of text are System), with the index of the raw each part came from. Ids and groups are the
// request's too: a Responses item without an id groups its parts by its position in the list (input_<i>;
// WithItemOffset for a list read in pieces). Messages of separate calls are not joined: adjacent
// assistant items, or tool outputs, given apart are two messages, and an item of no known type right after
// a tool output given apart is the assistant's (in one list, the tool message's). Each raw must be one JSON value (white space around it,
// a line's newline, is dropped), and together they are bounded as a request body is (DefaultMaxBody).
// What it returns aliases the raw given, which must not change while it is used. It fails with an error
// wrapping errors.ErrUnsupported where the dialect does not read its messages apart.
func (a *API[Req, Resp, E]) DecodeMessages(raw [][]byte, opts ...MessagesOption) (*Messages, error) {
	d, ok := a.codec.(wire.MessagesDecoder)
	if !ok {
		return nil, unsupported(a.info.name, "decoding messages outside a request")
	}
	var c messagesConfig
	for _, o := range opts {
		o.applyMessages(&c)
	}
	var n int64
	list := make([]json.RawMessage, len(raw))
	for i, b := range raw {
		n += int64(len(b))
		if n > DefaultMaxBody {
			return nil, fmt.Errorf("%s: the messages are over %d bytes", a.info.name, int64(DefaultMaxBody))
		}
		b = bytes.TrimSpace(b)
		if !json.Valid(b) { // as a request body's decoder checks its list
			return nil, fmt.Errorf("%s: decoding messages: [%d]: not one JSON value", a.info.name, i)
		}
		list[i] = b
	}
	m, err := d.DecodeMessages(list, c.items, c.messages)
	if err != nil {
		return nil, fmt.Errorf("%s: decoding messages: %w", a.info.name, err)
	}
	return m, nil
}

// EncodeMessages renders messages outside a request body (Anthropic Messages: as MessageParams, what a
// request's messages list holds; a tool message joins the user message next to it, as there), after the
// checks NewRequest makes of a request's messages: an issue of the dialect's scope about them refuses
// them with an *IssueError, as NewRequest refuses a request; the request's other checks (its own fields)
// are not made, nor, as in NewRequest, the model's (a system message mid-conversation, which some models
// take: Check a request holding them for that). The notes are the translation notes about them. Each call
// sees only the messages given: a tool result answers a call it cannot see. It fails with an error wrapping errors.ErrUnsupported where the dialect does not render
// its messages apart.
func (a *API[Req, Resp, E]) EncodeMessages(ms []neutral.Message, opts ...CheckOption) ([][]byte, []Note, error) {
	e, ok := a.codec.(wire.MessagesEncoder)
	if !ok {
		return nil, nil, unsupported(a.info.name, "encoding messages outside a request")
	}
	var c encodeConfig
	for _, o := range opts {
		o.applyCheck(&c)
	}
	if err := a.view(&c); err != nil {
		return nil, nil, err
	}
	var d wire.Diagnosis
	raw, err := e.EncodeMessages(ms, c.enc, &d)
	namespaceIssues(a.codec, &neutral.Request{Messages: ms}, &d)
	var refused []Issue
	for _, is := range d.Issues {
		if is.Scope == wire.ScopeDialect {
			refused = append(refused, is)
		}
	}
	if len(refused) > 0 {
		return nil, d.Notes, &IssueError{API: a.info.name, Issues: refused}
	}
	if err != nil {
		return nil, d.Notes, fmt.Errorf("%s: encoding messages: %w", a.info.name, err)
	}
	out := make([][]byte, len(raw))
	for i := range raw {
		out[i] = raw[i]
	}
	return out, d.Notes, nil
}
