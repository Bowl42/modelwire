package runtime

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// chatUsage decodes a Chat Completions usage object, as the bodies carry it.
var chatUsage = wire.MustCodec[wire.UsageDecoder](chat.Name)

// chatStopWrites are the fields of a response its finish_reason carries.
var chatStopWrites = wire.MustCodec[interface {
	StopWrites(resp *neutral.Response) []string
}](chat.Name).StopWrites

// CompletionBodies is a dialect whose InvokeModel body is a Chat Completions request without model and
// stream (the path names the model), answered by a chat completion object: the openai.chat_completions
// codec does the work, its fields this package does not model kept in that dialect's Extra as it keeps
// them. Fix and Unfix adapt a body that differs from a Chat Completions one: Unfix turns a wire body
// into one the chat codec reads, returning what it changed (kept in the request's Extra under Dialect);
// Fix turns the chat codec's body back, given that. Answer, when set, turns the chat codec's response
// body into the dialect's, for a dialect whose response has fewer members than a chat completion object:
// AnswerWrites are then the response fields it still writes (JSON names, usage fields as usage.<name>)
// and AnswerParts the part types its message keeps, for the losses reported to ResponseOptions.Diag.
type CompletionBodies struct {
	Dialect      string
	Unfix        func(body []byte) ([]byte, json.RawMessage, error)
	Fix          func(body []byte, changed json.RawMessage) ([]byte, error)
	Answer       func(resp *neutral.Response, body []byte) ([]byte, error)
	AnswerWrites []string
	AnswerParts  []neutral.PartType
	// ResponseMembers and ChoiceMembers are the members the dialect's response and its choices have
	// beyond a chat completion's, for PatchBody.
	ResponseMembers, ChoiceMembers []string
}

// spec is the dialect's patch spec, built once.
func (c CompletionBodies) spec() *patch.Spec {
	return patch.Cached(c.Dialect, func() *patch.Spec {
		return patch.ChatLike(c.ResponseMembers, c.ChoiceMembers, nil, wire.UsageCounts(chatUsage)).WithStop(patch.BodyStopAt(chat.StopReason, "choices", "[0]", "finish_reason"))
	})
}

// DecodeUsage reads a usage object as the Chat Completions codec does (wire.UsageDecoder).
func (CompletionBodies) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	return chatUsage.DecodeUsage(raw)
}

// PatchBody patches a body as a chat completion with the dialect's own members (wire.BodyPatcher).
func (c CompletionBodies) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return c.spec().PatchBody(dst, body, p, add)
}

func (c CompletionBodies) ScanBody(body []byte) (wire.BodyScan, error) {
	return c.spec().ScanBody(body)
}

func (c CompletionBodies) ReportsModel() bool { return c.spec().ReportsModel() }

func (c CompletionBodies) BodyReasoning(body []byte) (bool, error) {
	return c.spec().BodyReasoning(body)
}

func (CompletionBodies) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (c CompletionBodies) Name() string { return c.Dialect }

// fixMark keeps what Unfix changed.
const fixMark = "@unfixed"

func completions() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](chat.Name)
	if err != nil {
		panic(err)
	}
	return c
}

// CheckRequest reports what the Chat Completions check reports of the body (openai.chat_completions with
// the dialect's options), and what InvokeModel adds (CheckInvokeChat).
func (c CompletionBodies) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	completions().CheckRequest(r, opt.As(c.Dialect), d)
	CheckInvokeChat(d, c.Dialect, r)
}

// EncodeRequest renders the body; a request that asks for a stream fails, as the dialect has none.
func (c CompletionBodies) EncodeRequest(req *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if req == nil || req.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", c.Dialect)
	}
	if req.Stream {
		return nil, fmt.Errorf("%s: AWS documents no stream format for these bodies; send the request without stream", c.Dialect)
	}
	w, err := completions().EncodeRequest(req, opt.As(c.Dialect))
	if err != nil {
		return nil, err
	}
	fs, err := Fields(w.Body.Flat())
	if err != nil {
		return nil, err
	}
	var keep []Field
	for _, f := range fs {
		switch f.Name {
		case "model", "stream", "stream_options": // stream_options: CheckRequest reports it
		default:
			keep = append(keep, f)
		}
	}
	body := Object(keep)
	if c.Fix != nil {
		if body, err = c.Fix(body, req.Extra.Of(c.Dialect)[fixMark]); err != nil {
			return nil, err
		}
	}
	out := InvokeRequest(req.Model, false, body)
	for k, v := range w.Headers {
		if k != wire.HeaderContentType {
			out.Headers[k] = v
		}
	}
	return out, nil
}

// DecodeRequest reads the model from the path; a body that names a model or a stream is not one
// InvokeModel takes.
func (c CompletionBodies) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	model, stream, err := ParseInvoke(w.Path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.Dialect, err)
	}
	if stream {
		return nil, fmt.Errorf("%s: AWS documents no stream format for these bodies", c.Dialect)
	}
	body := w.Body
	var changed json.RawMessage
	if c.Unfix != nil {
		if body, changed, err = c.Unfix(body); err != nil {
			return nil, fmt.Errorf("%s: %w", c.Dialect, err)
		}
	}
	fs, err := Fields(body)
	if err != nil {
		return nil, err
	}
	for _, f := range fs {
		if f.Name == "model" || f.Name == "stream" {
			return nil, fmt.Errorf("%s: an InvokeModel body takes no %s", c.Dialect, f.Name)
		}
	}
	r, err := completions().DecodeRequest(&wire.Inbound{Method: w.Method, Path: chat.Path, Headers: w.Headers, Body: body})
	if err != nil {
		return nil, err
	}
	r.Model = model
	if changed != nil {
		r.Extra.Set(c.Dialect, fixMark, changed)
	}
	return r, nil
}

func (c CompletionBodies) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, stream, err := ParseInvoke(w.Path)
	return wire.Peek{Model: model, Stream: stream}, err
}

// DecodeResponse reads the chat completion object.
func (c CompletionBodies) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	r, err := completions().DecodeResponse(w)
	if err != nil {
		return nil, err
	}
	r.Origin = c.Dialect
	return r, nil
}

func (c CompletionBodies) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	out := *resp
	if out.Origin == c.Dialect {
		out.Origin = chat.Name
	}
	if c.Answer == nil {
		return completions().EncodeResponse(&out, opt)
	}
	// the chat codec reports what it loses of the parts; the answer's own fields are reported here
	partsOnly := wire.ResponseOptions{Model: opt.Model, AllowLoss: opt.AllowLoss}
	if opt.Diag != nil {
		partsOnly.Diag = &wire.Diagnosis{}
	}
	w, err := completions().EncodeResponse(&out, partsOnly)
	if partsOnly.Diag != nil {
		for _, is := range partsOnly.Diag.Issues {
			if strings.HasPrefix(is.Path, "parts[") {
				opt.Diag.Add(is)
			}
		}
	}
	if err != nil {
		return w, err
	}
	for i, p := range resp.Parts {
		switch p.Type {
		case neutral.PartText, neutral.PartToolCall, neutral.PartRefusal, neutral.PartReasoning, neutral.PartAudio:
			// parts the chat codec writes: reported here where the answer's message does not keep them
		default:
			continue
		}
		kept := false
		for _, t := range c.AnswerParts {
			kept = kept || p.Type == t
		}
		if !kept {
			opt.Lost("part_"+string(p.Type), fmt.Sprintf("parts[%d]", i), "%s's message has no %s", c.Dialect, p.Type)
		}
	}
	if u := resp.Usage; u != nil {
		// the answer's usage has the members AnswerWrites names only
		for _, k := range wire.SortedKeys(u.Extra.Of(chat.Name)) {
			if !wirejson.Private(k) {
				opt.Lost("usage_field", "usage.extra["+chat.Name+"]["+k+"]", "%s's usage has no %s", c.Dialect, k)
			}
		}
	}
	if !contains(c.AnswerWrites, "parts.citations") {
		for i, p := range resp.Parts {
			if p.Type == neutral.PartText && len(p.Citations) > 0 {
				opt.Lost("citations", fmt.Sprintf("parts[%d].citations", i), "%s's message has no annotations", c.Dialect)
			}
		}
	}
	writes := append(append([]string(nil), c.AnswerWrites...), chatStopWrites(resp)...)
	wire.Unwritten([]string{chat.Name, c.Dialect}, resp, opt, writes...)
	if w.Body, err = c.Answer(resp, w.Body); err != nil {
		return nil, err
	}
	return w, nil
}

func (c CompletionBodies) DecodeError(w *wire.Response) *neutral.Error {
	return DecodeError(c.Dialect, w)
}
func (c CompletionBodies) EncodeError(e *neutral.Error) *wire.Response {
	return EncodeError(c.Dialect, e)
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
