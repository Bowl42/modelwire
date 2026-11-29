package bedrock

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/neutral"
)

// chatUsage decodes a Chat Completions usage object, as the bodies carry it.
var chatUsage = wire.MustCodec[wire.UsageDecoder](chat.Name)

// DecodeUsage reads a usage object as the Chat Completions codec does (wire.UsageDecoder).
func (openAIChat) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	return chatUsage.DecodeUsage(raw)
}

// OpenAIChatName is the dialect of OpenAI Chat Completions bodies on InvokeModel (gpt-oss), read from
// https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-openai.html (checked
// 2026-11-18): the body is a Chat Completions request whose model field matches the path's model id or
// is left out, with stream false; the response is a chat completion object whose message content starts
// with the model's reasoning in <reasoning> tags. Amazon documents no chunk format for
// InvokeModelWithResponseStream with these bodies, so the dialect has no stream: its API does not stream (Streams is false).
const OpenAIChatName = "bedrock.openai_chat_completions"

// OpenAIChat is OpenAI Chat Completions bodies on Bedrock's InvokeModel (bedrock.openai_chat_completions).
var OpenAIChat = apis.New[neutral.Request, neutral.Response, neutral.Event](openAIChat{})

type openAIChat struct{}

var _ wire.Endpoint[neutral.Request, neutral.Response] = openAIChat{}

func (openAIChat) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (openAIChat) Name() string { return OpenAIChatName }

func chatCompletions() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](chat.Name)
	if err != nil {
		panic(err)
	}
	return c
}

// bodyModel marks a request whose body named the model, as the path does.
const bodyModel = "@body_model"

// CheckRequest reports what the Chat Completions check reports of the body (openai.chat_completions with
// this dialect's options), and what InvokeModel adds: a model id for the path, no stream (stream false
// only, and no stream_options), and the fields of this dialect's Extra the body has no place for.
func (openAIChat) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	chatCompletions().CheckRequest(r, opt.As(OpenAIChatName), d)
	runtime.CheckInvokeChat(d, OpenAIChatName, r)
}

// EncodeRequest renders the Chat Completions body without the model (the path names it) and without the
// stream fields; a request that asks for a stream fails, as InvokeModel takes stream false only.
func (openAIChat) EncodeRequest(req *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if req == nil {
		return nil, fmt.Errorf("%s: nil request", OpenAIChatName)
	}
	if req.Stream {
		return nil, fmt.Errorf("%s: InvokeModel takes Chat Completions bodies with stream false only; Amazon documents no stream for them", OpenAIChatName)
	}
	if req.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", OpenAIChatName)
	}
	w, err := chatCompletions().EncodeRequest(req, opt.As(OpenAIChatName))
	if err != nil {
		return nil, err
	}
	fields, err := orderedFields(w.Body.Flat())
	if err != nil {
		return nil, err
	}
	keep := req.Extra.Of(OpenAIChatName)[bodyModel] != nil
	var buf strings.Builder
	buf.WriteByte('{')
	n := 0
	for _, f := range fields {
		if (f.name == "model" && !keep) || f.name == "stream" || f.name == "stream_options" { // stream_options: CheckRequest reports it
			continue
		}
		if n > 0 {
			buf.WriteByte(',')
		}
		n++
		buf.Write(runtime.MustJSON(f.name))
		buf.WriteByte(':')
		buf.Write(f.value)
	}
	buf.WriteByte('}')
	headers := http.Header{wire.HeaderContentType: {"application/json"}, wire.HeaderAccept: {"application/json"}}
	for k, v := range w.Headers {
		if k != wire.HeaderContentType {
			headers[k] = v
		}
	}
	return &wire.Outbound{Method: "POST", Path: runtime.ModelPath(req.Model, "invoke"), Headers: headers, Body: ibody.Bytes([]byte(buf.String()))}, nil
}

// DecodeRequest reads the model id from the path; a body that names another model, or asks for a
// stream, is not one InvokeModel takes.
func (openAIChat) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	model, op, err := runtime.ParsePath(w.Path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", OpenAIChatName, err)
	}
	if op != "invoke" {
		return nil, fmt.Errorf("%s: operation %s: Chat Completions bodies go to invoke", OpenAIChatName, op)
	}
	r, err := chatCompletions().DecodeRequest(&wire.Inbound{Method: w.Method, Path: chat.Path, Headers: w.Headers, Body: w.Body})
	if err != nil {
		return nil, err
	}
	if r.Stream {
		return nil, fmt.Errorf("%s: stream must be false on InvokeModel", OpenAIChatName)
	}
	switch r.Model {
	case "":
	case model:
		r.Extra.Set(OpenAIChatName, bodyModel, json.RawMessage("true"))
	default:
		return nil, fmt.Errorf("%s: the body names model %q, the path %q", OpenAIChatName, r.Model, model)
	}
	r.Model = model
	return r, nil
}

func (openAIChat) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, _, err := runtime.ParsePath(w.Path)
	return wire.Peek{Model: model}, err
}

const (
	reasoningOpen  = "<reasoning>"
	reasoningClose = "</reasoning>"
)

// DecodeResponse reads the chat completion, and the reasoning at the start of its text as a reasoning
// part before the text.
func (c openAIChat) DecodeResponse(wr *wire.Response) (*neutral.Response, error) {
	if wr.Status >= 400 {
		return nil, c.DecodeError(wr)
	}
	r, err := chatCompletions().DecodeResponse(wr)
	if err != nil {
		return nil, err
	}
	r.Origin = OpenAIChatName
	for i, p := range r.Parts {
		if p.Type != neutral.PartText {
			continue
		}
		rest, ok := strings.CutPrefix(p.Text, reasoningOpen)
		if !ok {
			break
		}
		thought, text, ok := strings.Cut(rest, reasoningClose)
		if !ok {
			break
		}
		r.Parts[i].Text = text
		rp := neutral.Part{Type: neutral.PartReasoning, Origin: OpenAIChatName, Reasoning: &neutral.Reasoning{Text: thought}}
		r.Parts = append(r.Parts[:i], append([]neutral.Part{rp}, r.Parts[i:]...)...)
		break
	}
	return r, nil
}

// EncodeResponse writes the reasoning parts, in <reasoning> tags, at the start of the text.
func (openAIChat) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	out := *resp
	out.Parts = nil
	var orig []int // the index in resp.Parts of each part of out.Parts
	var thought strings.Builder
	first := -1 // the first reasoning part written
	text := -1
	for i, p := range resp.Parts {
		path := fmt.Sprintf("parts[%d]", i)
		switch {
		case p.Type == neutral.PartReasoning:
			switch {
			case p.Reasoning == nil || p.Reasoning.Text == "":
				if p.Reasoning != nil && p.Reasoning.Encrypted != "" || p.Signature != "" {
					opt.Lost("part_reasoning", path, "the <reasoning> text takes reasoning as text; it has no place for reasoning shown only encrypted or as a signature")
				}
			case p.Reasoning.Summary:
				opt.Lost("reasoning_summary", path, "the <reasoning> text is the model's own reasoning; it has no place for a summary of reasoning")
			default:
				if first >= 0 {
					opt.Lost("text_joined", path, "the <reasoning> text is one text; the part is joined to parts[%d]", first)
					opt.Lost("text_joined", fmt.Sprintf("parts[%d].reasoning.text", first), "the <reasoning> text is one text; %s is joined to it", path)
				} else {
					first = i
				}
				if p.Signature != "" && p.Origin != OpenAIChatName {
					opt.Lost("signature", path+".signature", "the signature %s gave the part is valid only there", p.Origin)
				}
				thought.WriteString(p.Reasoning.Text)
			}
		case p.Type == neutral.PartText && text < 0:
			text = len(out.Parts)
			out.Parts, orig = append(out.Parts, p), append(orig, i)
		default:
			out.Parts, orig = append(out.Parts, p), append(orig, i)
		}
	}
	if first >= 0 {
		tagged := reasoningOpen + thought.String() + reasoningClose
		if text < 0 {
			out.Parts = append([]neutral.Part{{Type: neutral.PartText, Text: tagged}}, out.Parts...)
			orig = append([]int{-1}, orig...)
		} else {
			out.Parts[text].Text = tagged + out.Parts[text].Text
		}
	}
	if out.Origin == OpenAIChatName {
		out.Origin = chat.Name // the body is the chat codec's
	}
	inner := wire.ResponseOptions{Model: opt.Model, AllowLoss: opt.AllowLoss}
	if opt.Diag != nil {
		inner.Diag = &wire.Diagnosis{}
	}
	w, err := chatCompletions().EncodeResponse(&out, inner)
	if inner.Diag != nil {
		// the chat codec names the parts it was given: named again by their place in resp.Parts
		for _, is := range inner.Diag.Issues {
			var k int
			if n, _ := fmt.Sscanf(is.Path, "parts[%d]", &k); n == 1 && k < len(orig) && orig[k] >= 0 {
				is.Path = fmt.Sprintf("parts[%d]", orig[k]) + strings.TrimPrefix(is.Path, fmt.Sprintf("parts[%d]", k))
			}
			opt.Diag.Add(is)
		}
	}
	return w, err
}

func (openAIChat) DecodeError(wr *wire.Response) *neutral.Error {
	return runtime.DecodeError(OpenAIChatName, wr)
}

func (openAIChat) EncodeError(e *neutral.Error) *wire.Response {
	return runtime.EncodeError(OpenAIChatName, e)
}

// PatchBody patches a chat completion body (wire.BodyPatcher).
func (openAIChat) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return openAISpec.PatchBody(dst, body, p, add)
}

func (openAIChat) ScanBody(body []byte) (wire.BodyScan, error) {
	return openAISpec.ScanBody(body)
}

func (openAIChat) ReportsModel() bool { return openAISpec.ReportsModel() }

func (openAIChat) BodyReasoning(body []byte) (bool, error) { return openAISpec.BodyReasoning(body) }

// openAISpec is the patch spec of Chat Completions bodies on InvokeModel.
var openAISpec = func() *patch.Spec {
	s := patch.ChatLike(nil, nil, nil, wire.UsageCounts(chatUsage)).WithStop(patch.BodyStopAt(chat.StopReason, "choices", "[0]", "finish_reason"))
	// the reasoning these models put at the start of the message's text, in <reasoning> tags
	s.Reasoning = append(s.Reasoning, patch.Mark{Path: []string{"choices", "[]", "message"}, Members: []string{"content"},
		Prefix: `"` + reasoningOpen})
	return s
}()
