// Package mistraltext is the codec of Mistral AI text completion bodies on Amazon Bedrock InvokeModel and
// InvokeModelWithResponseStream (bedrock.mistral_text_completion), read from
// https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-mistral-text-completion.html
// (checked 2026-11-18): a body {prompt, max_tokens, stop, temperature, top_p, top_k}, a response
// {outputs: [{text, stop_reason}]}. The prompt is a text in the model's own template ([INST] ... [/INST]),
// which the caller renders: a request is one user message, its text the prompt verbatim. Stream chunks
// carry the response's shape, each output's text a piece, as AWS's own SDK examples read them; the last
// one has a stop_reason. Only the first output is modeled; others travel whole.
package mistraltext

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "bedrock.mistral_text_completion"

// moreOutputs keeps the outputs after the first, as they came.
const moreOutputs = "@outputs"

// TextCompletion is Mistral text completion bodies on Bedrock (bedrock.mistral_text_completion).
var TextCompletion = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

// codec is the bedrock.mistral_text_completion codec.
type codec struct{}

var _ wire.Codec = codec{}

func (codec) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (codec) Name() string { return Name }

// CheckRequest reports what keeps a request from being a Mistral text completion body: a model id for the
// path, one user message whose one text is the prompt, the fields the body has no place for; and,
// checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	runtime.ModelRequired(d, r.Model)
	runtime.CheckFields(d, Name, r, opt, "max_output_tokens", "stop", "temperature", "top_p", "top_k", "stream")
	if runtime.CheckOneTurn(d, r) {
		prompt := false
		for j := range r.Messages[0].Parts {
			p := &r.Messages[0].Parts[j]
			if wire.ForeignPart(*p, Name, opt.Dialect) {
				continue // the whole part goes (Foreign)
			}
			at := func() string { return fmt.Sprintf("messages[0].parts[%d]", j) }
			switch {
			case p.Type == neutral.PartText && !prompt:
				prompt = true
				runtime.Cache(d, at, p)
			case p.Type == neutral.PartText:
				d.Add(wire.Issue{Code: "prompt_not_one_text", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(),
					Message: "the prompt is one text, in the model's own chat template"})
			default:
				d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesInput, "the body takes a text prompt only; it has no %s part", p.Type))
			}
		}
		if !prompt {
			d.Add(wire.Issue{Code: "prompt_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "messages[0].parts",
				Message: "the body requires a prompt text"})
		}
	}
	if d.Checking() {
		wire.CheckChat(Name, r, opt, d)
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil || r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", Name)
	}
	m, err := runtime.OneTurn(Name, r)
	if err != nil {
		return nil, err
	}
	prompt, have := "", false
	for i, p := range m.Parts {
		switch {
		case p.Type == neutral.PartText && !have:
			prompt, have = p.Text, true
		case p.Type == neutral.PartText:
			return nil, fmt.Errorf("%s: messages[0].parts[%d]: the prompt is one text", Name, i)
		}
	}
	if !have {
		return nil, fmt.Errorf("%s: the request has no prompt text", Name)
	}
	var b wirejson.Builder
	b.Set("prompt", prompt)
	if r.MaxOutputTokens != nil {
		b.Set("max_tokens", *r.MaxOutputTokens)
	}
	if len(r.Stop) > 0 {
		b.Set("stop", r.Stop)
	}
	if r.Temperature != nil {
		b.Set("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		b.Set("top_p", *r.TopP)
	}
	if r.TopK != nil {
		b.Set("top_k", *r.TopK)
	}
	b.Merge(r.Extra.Of(Name))
	// the body's thinking fields, where the registry lists any for the dialect
	thinking, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	for _, f := range thinking {
		b.SetPath(f.Path, f.Value)
	}
	return wire.WithHeaders(runtime.InvokeRequest(r.Model, r.Stream, b.Bytes()), wire.FeatureHeaders(Name, r, opt, nil)), nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	if err != nil {
		return nil, err
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.Request{Model: model, Stream: stream, Messages: []neutral.Message{{Role: neutral.RoleUser,
		Parts: []neutral.Part{{Type: neutral.PartText, Text: o.String("prompt")}}}}}
	var n int
	if ok, _ := o.Take("max_tokens", &n); ok {
		r.MaxOutputTokens = &n
	}
	_, _ = o.Take("stop", &r.Stop)
	var f float64
	if ok, _ := o.Take("temperature", &f); ok {
		v := f
		r.Temperature = &v
	}
	if ok, _ := o.Take("top_p", &f); ok {
		v := f
		r.TopP = &v
	}
	var k int
	if ok, _ := o.Take("top_k", &k); ok {
		r.TopK = &k
	}
	for key, v := range o.Rest() {
		r.Extra.Set(Name, key, v)
	}
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	return wire.Peek{Model: model, Stream: stream}, err
}

// ---------------------------------------------------------------- responses

func stopReason(s string) neutral.StopReason {
	switch s {
	case "stop":
		return neutral.StopEnd
	case "length":
		return neutral.StopMaxTokens
	case "":
		return ""
	}
	return neutral.StopOther
}

// wireStop is the stop_reason of a neutral one: "stop" covers a stop sequence too, as the page says.
func wireStop(r neutral.StopReason, detail string) string {
	if detail != "" && stopReason(detail) == r {
		return detail
	}
	if r == neutral.StopMaxTokens || r == neutral.StopContextFull {
		return "length"
	}
	return "stop"
}

type output struct {
	Text       string  `json:"text"`
	StopReason *string `json:"stop_reason"`
}

func (codec) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	var outs []json.RawMessage
	if ok, err := o.Take("outputs", &outs); !ok || err != nil || len(outs) == 0 {
		return nil, fmt.Errorf("%s: the body is not a text completion: %s", Name, w.Body)
	}
	var first output
	if err := json.Unmarshal(outs[0], &first); err != nil {
		return nil, fmt.Errorf("outputs[0]: %w", err)
	}
	r := &neutral.Response{Origin: Name, Parts: []neutral.Part{{Type: neutral.PartText, Text: first.Text}}}
	if first.StopReason != nil {
		r.StopReason, r.StopDetail = stopReason(*first.StopReason), *first.StopReason
	}
	if len(outs) > 1 {
		r.Extra.Set(Name, moreOutputs, runtime.MustJSON(outs[1:]))
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	resp, metrics := runtime.SplitMetrics(Name, resp)
	runtime.LoseMetrics(Name, metrics, opt)
	var text string
	for _, p := range resp.Parts {
		if p.Type == neutral.PartText {
			text += p.Text
		}
	}
	stop := wireStop(resp.StopReason, resp.StopDetail)
	outs := []json.RawMessage{runtime.MustJSON(output{Text: text, StopReason: &stop})}
	if raw := resp.Extra.Of(Name)[moreOutputs]; raw != nil {
		var more []json.RawMessage
		if err := json.Unmarshal(raw, &more); err != nil {
			return nil, fmt.Errorf("%s: %w", moreOutputs, err)
		}
		outs = append(outs, more...)
	}
	var b wirejson.Builder
	b.Set("outputs", outs)
	b.Merge(resp.Extra.Of(Name))
	wire.UnwrittenText(resp, opt, "an output")
	writes := wire.StopDetailWrites(resp, stop)
	if stopReason(stop) == resp.StopReason {
		writes = append(writes, "stop_reason")
	} else {
		opt.Lost("stop_reason", "stop_reason", "the body has no stop_reason for stop reason %s", resp.StopReason)
	}
	wire.Unwritten([]string{Name}, resp, opt, writes...)
	return wire.JSONResponse(b.Bytes()), nil
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return runtime.DecodeError(Name, w) }
func (codec) EncodeError(e *neutral.Error) *wire.Response { return runtime.EncodeError(Name, e) }

// ---------------------------------------------------------------- streams

var family = runtime.TextFamily{
	Name: Name, Terminal: "a chunk with a stop_reason",
	Parse: func(data []byte) (runtime.TextChunk, error) {
		o, err := wirejson.Parse(data)
		if err != nil {
			return runtime.TextChunk{}, err
		}
		delete(o, runtime.MetricsField)
		var outs []output
		if _, err := o.Take("outputs", &outs); err != nil {
			return runtime.TextChunk{}, err
		}
		var c runtime.TextChunk
		if len(outs) > 0 {
			c.Text = outs[0].Text
			if outs[0].StopReason != nil {
				c.Stop = *outs[0].StopReason
			}
		}
		if c.Stop != "" {
			c.Kept = o.Rest()
		}
		return c, nil
	},
	Render: func(c runtime.TextChunk) []byte {
		var stop *string
		if c.Stop != "" {
			stop = &c.Stop
		}
		var b wirejson.Builder
		b.Set("outputs", []output{{Text: c.Text, StopReason: stop}})
		b.Merge(c.Kept)
		return b.Bytes()
	},
	Stop: stopReason, WireStop: wireStop,
}

func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return family.NewDecoder(r, sc.Buffers())
}

func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeEventStream }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	return wire.ReportLost(lossKey, family.NewEncoder(w), opt, family.StreamLoss(codec{}.EncodeResponse))
}

// lossKey is the key of what this dialect's stream encoder loses (wire.ReportLost): it reads no option to decide.
var lossKey = wire.LossKey(Name)
