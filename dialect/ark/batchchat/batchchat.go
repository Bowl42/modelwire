// Package batchchat is the codec of Volcano Engine Ark's batch chat, ark.batch_chat: POST
// /api/v3/batch/chat/completions takes a Chat Completions request on a batch inference endpoint
// (ep-bi-...) and answers it, without streaming, when the batch capacity serves it. Ark marks the API
// for retirement in favour of Chat Completions with service_tier=flex; models after doubao-seed-2.1 do
// not take it.
//
// Read from https://docs.volcengine.com/docs/zh/ark/batch-chat-api.md and
// https://docs.volcengine.com/docs/zh/ark/batch-inference.md (checked 2026-11-18). The body is the
// Chat Completions format with Ark's fields (thinking.type, max_completion_tokens, logprobs,
// top_logprobs, logit_bias; service_tier, reasoning_content and choices[].moderation_hit_type in the
// response), so the codec is the openai.chat_completions codec at this path: the neutral form it
// decodes carries that dialect's name in Origin and Extra, as the same wire format anywhere does.
// Errors are Ark's ({"error": {"code", "message", "param", "type"}}).
package batchchat

import (
	"fmt"
	"io"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/ark/internal/arkerr"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/neutral"
)

// Paths are relative to the base URL Ark documents for its SDKs, https://ark.cn-beijing.volces.com/api/v3
// (BytePlus: https://ark.ap-southeast.bytepluses.com/api/v3).
const (
	Name = "ark.batch_chat"
	Path = "batch/chat/completions"
)

// BatchChat is the Ark batch chat API (ark.batch_chat).
var BatchChat = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

// codec is the ark.batch_chat codec.
type codec struct{}

var _ wire.Codec = codec{}

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

func completions() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](chat.Name)
	if err != nil {
		panic(err) // the chat package registers it in init, before this package's
	}
	return c
}

// CheckRequest checks the body as the Chat Completions codec does, for this dialect; batch chat does
// not stream.
func (codec) CheckRequest(req *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	if req.Stream {
		d.Add(wire.Unrep("field_unrepresentable", "stream", wire.ImpactRemovesSetting, "Ark batch chat does not stream"))
	}
	completions().CheckRequest(req, opt.As(Name), d)
}

// EncodeRequest renders the request as Chat Completions at the batch path.
func (codec) EncodeRequest(req *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	w, err := completions().EncodeRequest(req, opt.As(Name))
	if err != nil {
		return nil, err
	}
	w.Path = Path
	return w, nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	if p := strings.TrimPrefix(w.Path, "/"); p != "" && p != Path {
		return nil, fmt.Errorf("%s: not a batch chat path: %s", Name, w.Path)
	}
	return completions().DecodeRequest(w)
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) { return completions().Peek(w) }

func (c codec) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	return completions().DecodeResponse(w)
}

func (codec) EncodeResponse(r *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	return completions().EncodeResponse(r, opt)
}

// NewEventDecoder and NewEventEncoder are those of Chat Completions; the reference documents no batch
// stream, so they serve only a relay of one.
func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return completions().NewEventDecoder(r, sc)
}

func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	return completions().NewEventEncoder(w, opt, d)
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return arkerr.Decode(Name, w) }

func (codec) EncodeError(e *neutral.Error) *wire.Response { return arkerr.Encode(Name, e) }
