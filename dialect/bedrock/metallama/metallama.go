// Package metallama is the codec of Meta Llama prompt bodies on Amazon Bedrock InvokeModel and
// InvokeModelWithResponseStream (bedrock.meta_llama), read from
// https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-meta.html (checked 2026-11-18):
// a body {prompt, temperature, top_p, max_gen_len, images}, a response {generation, prompt_token_count,
// generation_token_count, stop_reason}. The prompt is a text in the model's own chat template, which the
// caller renders: a request is one user message, its text the prompt verbatim, its images (base64 in
// images) the Llama 3.2 and later image inputs. Stream chunks carry the response's fields, generation a
// piece of the text, as AWS's own SDK examples read them; the last one has a stop_reason.
package metallama

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "bedrock.meta_llama"

// Llama is Meta Llama bodies on Bedrock (bedrock.meta_llama).
var Llama = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

// codec is the bedrock.meta_llama codec.
type codec struct{}

var _ wire.Codec = codec{}

func (codec) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (codec) Name() string { return Name }

// CheckRequest reports what keeps a request from being a Meta Llama body: a model id for the path, one
// user message whose first text is the prompt (a second is not one prompt) and whose images go inline,
// the fields the body has no place for; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	runtime.ModelRequired(d, r.Model)
	runtime.CheckFields(d, Name, r, opt, "max_output_tokens", "temperature", "top_p", "stream")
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
			case p.Type == neutral.PartText:
				d.Add(wire.Issue{Code: "prompt_not_one_text", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(),
					Message: "the prompt is one text, in the model's own chat template"})
			case p.Type == neutral.PartImage && p.Media != nil && p.Media.Data != nil:
				wire.UnsentMedia(d, at, "a Meta Llama image", p.Media, "data", "mime_type")
			case p.Type == neutral.PartImage:
				d.Add(wire.Unrep("media_source_unrepresentable", at(), wire.ImpactRemovesInput, "images go in the body as base64 bytes, not by URL or file id"))
				continue
			default:
				d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesInput, "the body takes a prompt and images; it has no %s part", p.Type))
				continue
			}
			runtime.Cache(d, at, p)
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
	var images []string
	for i, p := range m.Parts {
		switch {
		case p.Type == neutral.PartText && !have:
			prompt, have = p.Text, true
		case p.Type == neutral.PartText:
			return nil, fmt.Errorf("%s: messages[0].parts[%d]: the prompt is one text", Name, i)
		case p.Type == neutral.PartImage && p.Media != nil && p.Media.Data != nil:
			images = append(images, base64.StdEncoding.EncodeToString(p.Media.Data))
		}
	}
	if !have {
		return nil, fmt.Errorf("%s: the request has no prompt text", Name)
	}
	var b wirejson.Builder
	b.Set("prompt", prompt)
	if images != nil {
		b.Set("images", images)
	}
	if r.Temperature != nil {
		b.Set("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		b.Set("top_p", *r.TopP)
	}
	if r.MaxOutputTokens != nil {
		b.Set("max_gen_len", *r.MaxOutputTokens)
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
	r := &neutral.Request{Model: model, Stream: stream}
	msg := neutral.Message{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: o.String("prompt")}}}
	var images []string
	if _, err := o.Take("images", &images); err != nil {
		return nil, fmt.Errorf("images: %w", err)
	}
	for i, s := range images {
		data, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf("images[%d]: %w", i, err)
		}
		msg.Parts = append(msg.Parts, neutral.Part{Type: neutral.PartImage,
			Media: &neutral.Media{MIMEType: http.DetectContentType(data), Data: data}})
	}
	r.Messages = []neutral.Message{msg}
	var f float64
	if ok, _ := o.Take("temperature", &f); ok {
		v := f
		r.Temperature = &v
	}
	if ok, _ := o.Take("top_p", &f); ok {
		v := f
		r.TopP = &v
	}
	var n int
	if ok, _ := o.Take("max_gen_len", &n); ok {
		r.MaxOutputTokens = &n
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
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

func wireStop(r neutral.StopReason, detail string) string {
	if detail != "" && stopReason(detail) == r {
		return detail
	}
	if r == neutral.StopMaxTokens || r == neutral.StopContextFull {
		return "length"
	}
	return "stop"
}

func (codec) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	if _, ok := o["generation"]; !ok {
		return nil, fmt.Errorf("%s: the body is not a Llama response: %s", Name, w.Body)
	}
	r := &neutral.Response{Origin: Name, Parts: []neutral.Part{{Type: neutral.PartText, Text: o.String("generation")}}}
	r.Usage = counts(o)
	sr := o.String("stop_reason")
	r.StopReason, r.StopDetail = stopReason(sr), sr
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
	var b wirejson.Builder
	b.Set("generation", text)
	if u := resp.Usage; u != nil {
		// a count the usage states, or one that came here as no count as it came; never one no one stated
		if v, ok := runtime.CountValue(u, "prompt_token_count", u.InputTokens, countIn); ok {
			b.Set("prompt_token_count", v)
		}
		if v, ok := runtime.CountValue(u, "generation_token_count", u.OutputTokens, countOut); ok {
			b.Set("generation_token_count", v)
		}
	}
	stop := wireStop(resp.StopReason, resp.StopDetail)
	b.Set("stop_reason", stop)
	b.Merge(resp.Extra.Of(Name))
	wire.UnwrittenText(resp, opt, "a generation")
	writes := append([]string{"usage.input_tokens", "usage.output_tokens"}, wire.StopDetailWrites(resp, stop)...)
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

// counts takes the token counts of a body or a chunk, which are its own top-level members: nil where it
// states none. A count that is no count (a string, a fraction, a negative number) is left out and named
// in Unread, never a count of 0, the other read.
func counts(o wirejson.Object) *neutral.Usage {
	var u neutral.Usage
	in, hasIn := o["prompt_token_count"]
	out, hasOut := o["generation_token_count"]
	if hasIn {
		wire.ReadCount(&u, "prompt_token_count", in, &u.InputTokens, countIn)
	}
	if hasOut {
		wire.ReadCount(&u, "generation_token_count", out, &u.OutputTokens, countOut)
	}
	delete(o, "prompt_token_count") // a null one states none; one unread is kept in Unread as it came
	delete(o, "generation_token_count")
	if u.Reported == 0 && len(u.Unread) == 0 {
		return nil
	}
	return &u
}

// The counts of a body or a chunk.
var (
	countIn  = neutral.CountOf(neutral.UsageInputTokens)
	countOut = neutral.CountOf(neutral.UsageOutputTokens)
)

// ---------------------------------------------------------------- streams

var family = runtime.TextFamily{
	Name: Name, Terminal: "a chunk with a stop_reason",
	Parse: func(data []byte) (runtime.TextChunk, error) {
		o, err := wirejson.Parse(data)
		if err != nil {
			return runtime.TextChunk{}, err
		}
		delete(o, runtime.MetricsField)
		c := runtime.TextChunk{Text: o.String("generation"), Stop: o.String("stop_reason")}
		c.Usage = counts(o) // the chunk's text and stop are whole all the same
		if c.Stop != "" {
			c.Kept = o.Rest()
		}
		return c, nil
	},
	Render: func(c runtime.TextChunk) []byte {
		var b wirejson.Builder
		b.Set("generation", c.Text)
		var in, out, stop any
		if u := c.Usage; u != nil {
			// a count the usage does not state is null, as the chunks state none
			if v, ok := runtime.CountValue(u, "prompt_token_count", u.InputTokens, countIn); ok {
				in = v
			}
			if v, ok := runtime.CountValue(u, "generation_token_count", u.OutputTokens, countOut); ok {
				out = v
			}
		}
		if c.Stop != "" {
			stop = c.Stop
		}
		b.Set("prompt_token_count", in)
		b.Set("generation_token_count", out)
		b.Set("stop_reason", stop)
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
