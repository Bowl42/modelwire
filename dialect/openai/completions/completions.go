// Package completions is the codec of the legacy OpenAI Completions API (openai.completions, POST
// /v1/completions): a prompt in, text out, with a suffix for fill-in-the-middle. DeepSeek serves it for
// FIM completion under its beta base URL.
//
// Wire format read from the publishers' references (checked 2026-11-18):
//   - https://developers.openai.com/api/reference/resources/completions/methods/create
//   - https://api-docs.deepseek.com/api/create-completion (finish reasons insufficient_system_resource
//     and aborted; prompt_cache_hit_tokens and prompt_cache_miss_tokens; usage on the last content chunk)
//   - https://api-docs.deepseek.com/guides/fim_completion (base URL https://api.deepseek.com/beta)
//
// A request is one prompt: the neutral form holds it as the one user message, its text. The fields the
// neutral form does not model stay in Extra under this dialect's name: suffix (set it with Suffix),
// echo, logprobs, best_of, n, logit_bias, the penalties and stream_options; a prompt that is not one
// string (a list of prompts, or token ids) stays there whole too. Usage has the Chat Completions shape
// and is read and written by the openai.chat_completions codec. Keys of Extra that start with "@" are
// this codec's bookkeeping and never go on the wire:
//
//   - "@stop" on the request: stop was one string, not a list.
//   - "@choice" and "@choices" on a response: the first choice's fields the neutral form does not
//     model (logprobs), and the other choices, whole.
package completions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// chatUsage decodes a Chat Completions usage object.
var chatUsage = wire.UsageCounts(wire.MustCodec[wire.UsageDecoder](chat.Name))

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder): a Chat
// Completions usage object, its members kept under this dialect.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

const (
	// Name of the dialect.
	Name = "openai.completions"
	// Path of the endpoint, relative to the API base URL.
	Path = "completions"
)

type codec struct{}

// Completions is the OpenAI Completions API (openai.completions).
var Completions = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

var _ wire.Codec = codec{}

func (codec) RequestIDHeader() string { return "x-request-id" }

func (codec) Name() string { return Name }

// Suffix sets the text after the insertion point of a fill-in-the-middle completion: the model writes
// what goes between the request's prompt and it.
func Suffix(r *neutral.Request, suffix string) {
	r.Extra.Set(Name, "suffix", mediawire.JSON(suffix))
}

// Prompt is a one-prompt request in the neutral form: the prompt as the one user message.
func Prompt(model, prompt string) *neutral.Request {
	return &neutral.Request{Model: model, Messages: []neutral.Message{{Role: neutral.RoleUser,
		Parts: []neutral.Part{{Type: neutral.PartText, Text: prompt}}}}}
}

// ---------------------------------------------------------------- requests

// unsent are the request fields the Completions API has no field for, with what removing each does.
var unsent = []struct {
	path   string
	impact wire.Impact
	set    func(r *neutral.Request) bool
}{
	{"tools", wire.ImpactRemovesTool, func(r *neutral.Request) bool { return len(r.Tools) > 0 }},
	{"tool_choice", wire.ImpactChangesGenerationControl, func(r *neutral.Request) bool { return r.ToolChoice != nil }},
	{"parallel_tool_calls", wire.ImpactRemovesSetting, func(r *neutral.Request) bool { return r.ParallelToolCalls != nil }},
	{"top_k", wire.ImpactRemovesSetting, func(r *neutral.Request) bool { return r.TopK != nil }},
	{"output", wire.ImpactChangesGenerationControl, func(r *neutral.Request) bool { return r.Output != nil }},
	{"service_mode", wire.ImpactRemovesSetting, func(r *neutral.Request) bool { return r.ServiceMode != "" }},
	{"metadata", wire.ImpactRemovesMetadata, func(r *neutral.Request) bool { return len(r.Metadata) > 0 }},
	{"store", wire.ImpactRemovesSetting, func(r *neutral.Request) bool { return r.Store != nil }},
	{"previous_response_id", wire.ImpactRemovesHistory, func(r *neutral.Request) bool { return r.PreviousResponseID != "" }},
	{"inference_geo", wire.ImpactRemovesSetting, func(r *neutral.Request) bool { return r.InferenceGeo != "" }},
	{"output_modalities", wire.ImpactChangesOutputFormat, func(r *neutral.Request) bool { return len(r.OutputModalities) > 0 }},
	{"speech", wire.ImpactChangesOutputFormat, func(r *neutral.Request) bool { return r.Speech != nil }},
}

// CheckRequest reports what keeps a request from being sent as it is on the Completions API (its
// reference, checked 2026-11-18): the settings it has no field for, and a request that is not one prompt
// (one user message of text, or a prompt kept in Extra, which leaves no place for messages); and,
// checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.Foreign(r, d, Name, opt.Dialect)
	if len(r.Features) > 0 || d.Checking() {
		wire.FeatureHeaders(Name, r, opt, d)
	}
	if _, kept := r.Extra.Of(Name)["prompt"]; kept {
		if len(r.Messages) > 0 || len(r.System) > 0 {
			var edits []wire.Edit
			for _, f := range []struct {
				path string
				set  bool
			}{{"messages", len(r.Messages) > 0}, {"system", len(r.System) > 0}} {
				if f.set {
					edits = append(edits, wire.Edit{Path: f.path, Op: wire.OpRemove})
				}
			}
			d.Add(wire.Issue{Code: "messages_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "messages",
				Message: "the request's prompt is kept in Extra; the API has no place for messages besides it",
				Actions: []wire.Action{{Key: "remove", Impact: wire.ImpactRemovesInput, Edits: edits}}})
		}
	} else if len(r.System) > 0 || len(r.Messages) != 1 || r.Messages[0].Role != neutral.RoleUser {
		d.Add(wire.Issue{Code: "prompt_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "messages",
			Message: Name + " takes one prompt: a request with one user message and no system instructions"})
	} else {
		for j, p := range r.Messages[0].Parts {
			if p.Type != neutral.PartText {
				path := fmt.Sprintf("messages[0].parts[%d]", j)
				d.Add(wire.Issue{Code: "prompt_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: path,
					Message: fmt.Sprintf("a prompt is text only, not %s", p.Type), Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, path)}})
			}
		}
	}
	for _, f := range unsent {
		if f.set(r) {
			d.Add(wire.Unrep("field_unrepresentable", f.path, f.impact, "the Completions API does not take it"))
		}
	}
	if _, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	if d.Checking() {
		wire.CheckChat(Name, r, opt, d)
	}
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	extra := mediawire.Wire(r.Extra, Name)
	var b wirejson.Builder
	b.Set("model", r.Model)
	if raw, ok := extra["prompt"]; ok {
		// a list of prompts or token ids, kept whole
		b.Set("prompt", raw)
		delete(extra, "prompt")
	} else {
		prompt, err := promptOf(r)
		if err != nil {
			return nil, err
		}
		b.Set("prompt", prompt)
	}
	if r.MaxOutputTokens != nil {
		b.Set("max_tokens", *r.MaxOutputTokens)
	}
	if r.Temperature != nil {
		b.Set("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		b.Set("top_p", *r.TopP)
	}
	if len(r.Stop) > 0 {
		if len(r.Stop) == 1 && mediawire.Mark(r.Extra, Name, "stop") == "string" {
			b.Set("stop", r.Stop[0])
		} else {
			b.Set("stop", r.Stop)
		}
	}
	if r.Seed != nil {
		b.Set("seed", *r.Seed)
	}
	if r.Stream {
		b.Set("stream", true)
	}
	if r.User != "" {
		b.Set("user", r.User)
	}
	b.Merge(extra)
	thinking, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	for _, f := range thinking {
		b.SetPath(f.Path, f.Value)
	}
	return wire.WithHeaders(&wire.Outbound{Method: "POST", Path: Path,
		Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, wire.FeatureHeaders(Name, r, opt, nil)), nil
}

// promptOf is the request's prompt: the text of its one user message. A conversation has no prompt
// the Completions API defines, so anything else fails.
func promptOf(r *neutral.Request) (string, error) {
	if len(r.System) > 0 || len(r.Messages) != 1 || r.Messages[0].Role != neutral.RoleUser {
		return "", fmt.Errorf("%s takes one prompt: a request with one user message and no system instructions", Name)
	}
	var sb strings.Builder
	for i, p := range r.Messages[0].Parts {
		if p.Type != neutral.PartText {
			return "", fmt.Errorf("%s: messages[0].parts[%d]: a prompt is text only, not %s", Name, i, p.Type)
		}
		sb.WriteString(p.Text)
	}
	return sb.String(), nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", Name, err)
	}
	r := &neutral.Request{Model: o.String("model"), Messages: []neutral.Message{}}
	if raw, ok := o["prompt"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			delete(o, "prompt")
			r.Messages = []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: s}}}}
		}
	}
	if _, err := o.Take("max_tokens", &r.MaxOutputTokens); err != nil {
		return nil, err
	}
	if _, err := o.Take("temperature", &r.Temperature); err != nil {
		return nil, err
	}
	if _, err := o.Take("top_p", &r.TopP); err != nil {
		return nil, err
	}
	if _, err := o.Take("seed", &r.Seed); err != nil {
		return nil, err
	}
	if raw, ok := o["stop"]; ok && string(raw) != "null" {
		var one string
		if json.Unmarshal(raw, &one) == nil {
			r.Stop = []string{one}
			mediawire.SetMark(&r.Extra, Name, "stop", "string")
		} else if err := json.Unmarshal(raw, &r.Stop); err != nil {
			return nil, fmt.Errorf("stop: %w", err)
		}
		delete(o, "stop")
	}
	if raw, ok := o["stream"]; ok && string(raw) == "true" {
		r.Stream = true
		delete(o, "stream")
	}
	if raw, ok := o["user"]; ok {
		if json.Unmarshal(raw, &r.User) == nil {
			delete(o, "user")
		}
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var p struct {
		Model  string `json:"model"`
		Stream *bool  `json:"stream"`
	}
	if err := json.Unmarshal(w.Body, &p); err != nil {
		return wire.Peek{}, fmt.Errorf("%s request: %w", Name, err)
	}
	return wire.Peek{Model: p.Model, Stream: p.Stream != nil && *p.Stream}, nil
}

// ---------------------------------------------------------------- responses

var stopReasons = map[string]neutral.StopReason{
	"stop": neutral.StopEnd, "length": neutral.StopMaxTokens, "content_filter": neutral.StopContentFilter,
}

func stopReason(s string) neutral.StopReason {
	if r, ok := stopReasons[s]; ok {
		return r
	}
	if s == "" {
		return ""
	}
	return neutral.StopOther // DeepSeek: insufficient_system_resource, aborted
}

// wireStop is the finish_reason of a neutral stop reason: the dialect's own when it maps back to it.
func wireStop(r neutral.StopReason, detail string) string {
	if detail != "" && stopReason(detail) == r {
		return detail
	}
	switch r {
	case neutral.StopMaxTokens, neutral.StopContextFull:
		return "length"
	case neutral.StopContentFilter:
		return "content_filter"
	}
	return "stop"
}

func (c codec) DecodeResponse(wr *wire.Response) (*neutral.Response, error) {
	if wr.Status >= 400 {
		return nil, c.DecodeError(wr)
	}
	o, err := wirejson.Parse(wr.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	if _, ok := o["error"]; ok && o["choices"] == nil {
		return nil, c.DecodeError(&wire.Response{Status: wr.Status, Headers: wr.Headers, Body: wr.Body})
	}
	r := &neutral.Response{ID: o.String("id"), Model: o.String("model"), Parts: []neutral.Part{}, Origin: Name}
	if raw, ok := o["object"]; ok && string(raw) == `"text_completion"` {
		delete(o, "object")
	}
	var choices []json.RawMessage
	if _, err := o.Take("choices", &choices); err != nil {
		return nil, fmt.Errorf("choices: %w", err)
	}
	if len(choices) > 0 {
		ch, err := wirejson.Parse(choices[0])
		if err != nil {
			return nil, fmt.Errorf("choices[0]: %w", err)
		}
		if idx, ok := ch["index"]; ok && string(idx) == "0" {
			delete(ch, "index")
		}
		fr := ch.String("finish_reason")
		r.StopReason, r.StopDetail = stopReason(fr), fr
		r.Parts = append(r.Parts, neutral.Part{Type: neutral.PartText, Text: ch.String("text")})
		switch lp, ok := ch["logprobs"]; {
		case !ok:
			ch["@no_logprobs"] = json.RawMessage("true")
		case string(lp) == "null":
			delete(ch, "logprobs")
		}
		if rest := ch.Rest(); rest != nil {
			r.Extra.Set(Name, "@choice", mediawire.JSON(rest))
		}
		if len(choices) > 1 {
			r.Extra.Set(Name, "@choices", mediawire.JSON(choices[1:]))
		}
	}
	if raw, ok := o.TakeRaw("usage"); ok && string(raw) != "null" {
		if r.Usage, err = decodeUsage(raw); err != nil {
			return nil, fmt.Errorf("usage: %w", err)
		}
		r.Usage.Raw = raw
	}
	mediawire.Keep(&r.Extra, Name, o.Rest())
	return r, nil
}

func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	x := resp.Extra.Of(Name)
	if resp.Origin != Name {
		x = nil
	}
	var b wirejson.Builder
	b.Set("id", resp.ID)
	b.Set("object", "text_completion")
	if c, ok := x["created"]; ok {
		b.Set("created", c)
	} else if opt.Created != 0 {
		b.Set("created", opt.Created) // the caller's clock (WithCreated); the encoder reads none
	}
	b.Set("model", resp.Model)
	choices := []json.RawMessage{encodeChoice(resp, x["@choice"])}
	if more, ok := x["@choices"]; ok {
		var rest []json.RawMessage
		if json.Unmarshal(more, &rest) == nil {
			choices = append(choices, rest...)
		}
	}
	b.Set("choices", choices)
	if resp.Usage != nil {
		u, err := encodeUsage(resp.Usage, opt)
		if err != nil {
			return nil, err
		}
		b.Set("usage", u)
	}
	for _, k := range wire.SortedKeys(x) {
		if k != "created" && !wirejson.Private(k) {
			b.Set(k, x[k])
		}
	}
	reportUnwritten(resp, opt)
	return wire.JSONResponse(b.Bytes()), nil
}

// reportUnwritten reports what a completion has no place for: parts other than text (and the citations
// of text), more than one text (they are joined), a stop reason finish_reason does not tell apart, and
// the response fields it has no field for. Usage is the Chat Completions codec's to report.
func reportUnwritten(resp *neutral.Response, opt wire.ResponseOptions) {
	wire.UnwrittenText(resp, opt, "a completion")
	finish := ""
	if resp.StopReason != "" {
		finish = wireStop(resp.StopReason, resp.StopDetail) // else null, which reads back as no stop reason
	}
	writes := append([]string{"id", "model"}, wire.StopDetailWrites(resp, finish)...)
	if stopReason(finish) == resp.StopReason {
		writes = append(writes, "stop_reason")
	} else {
		opt.Lost("stop_reason", "stop_reason", "a completion has no finish_reason for stop reason %s", resp.StopReason)
	}
	r := *resp
	r.Usage = nil // reported by the Chat Completions codec, which writes it
	wire.Unwritten([]string{Name}, &r, opt, writes...)
}

// text is the response's text: its text parts, joined.
func text(resp *neutral.Response) string {
	var sb strings.Builder
	for _, p := range resp.Parts {
		if p.Type == neutral.PartText {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

func encodeChoice(resp *neutral.Response, kept json.RawMessage) json.RawMessage {
	var b wirejson.Builder
	b.Set("text", text(resp))
	b.Set("index", 0)
	var rest map[string]json.RawMessage
	_ = json.Unmarshal(kept, &rest)
	if _, ok := rest["logprobs"]; !ok && rest["@no_logprobs"] == nil {
		b.Set("logprobs", nil)
	}
	if resp.StopReason == "" {
		b.Set("finish_reason", nil)
	} else {
		b.Set("finish_reason", wireStop(resp.StopReason, resp.StopDetail))
	}
	b.Merge(rest)
	return b.Bytes()
}

// ---------------------------------------------------------------- usage

// Usage has the Chat Completions shape (prompt_tokens, completion_tokens, the details objects,
// DeepSeek's cache counts): the chat codec reads and writes it, and its bookkeeping moves to this
// dialect's name in Extra.

func chatCodec() wire.Codec {
	c, err := wire.CodecOf[wire.Codec](chat.Name)
	if err != nil {
		panic(err) // the chat package is imported
	}
	return c
}

func decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	if jsonscan.IsNull(bytes.TrimSpace(raw)) {
		return &neutral.Usage{}, nil
	}
	u, err := chatUsage(raw)
	if err != nil {
		return nil, err
	}
	u.Extra = rekey(u.Extra, chat.Name, Name)
	return u, nil
}

// encodeUsage writes usage as the Chat Completions codec does, which reports to opt what it does not write
// (and the fields other dialects keep in the usage's Extra).
func encodeUsage(u *neutral.Usage, opt wire.ResponseOptions) (json.RawMessage, error) {
	cu := *u
	cu.Extra = rekey(u.Extra, Name, chat.Name)
	for d, fs := range u.Extra {
		if d == Name {
			continue
		}
		for _, k := range wire.SortedKeys(fs) {
			if !wirejson.Private(k) {
				opt.Lost("foreign_field", "usage.extra["+d+"]["+k+"]", "%s is a field of %s", k, d)
			}
		}
	}
	usageOnly := wire.ResponseOptions{Model: opt.Model}
	if opt.Diag != nil {
		usageOnly.Diag = &wire.Diagnosis{}
	}
	w, err := chatCodec().EncodeResponse(&neutral.Response{Parts: []neutral.Part{}, Usage: &cu, Origin: chat.Name}, usageOnly)
	if err != nil {
		return nil, err
	}
	if usageOnly.Diag != nil {
		for _, is := range usageOnly.Diag.Issues {
			if strings.HasPrefix(is.Path, "usage.") {
				opt.Diag.Add(is)
			}
		}
	}
	var o struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(w.Body, &o); err != nil {
		return nil, err
	}
	return o.Usage, nil
}

// rekey moves the fields kept for one dialect to another; other dialects' fields are dropped.
func rekey(x neutral.Extra, from, to string) neutral.Extra {
	if f := x.Of(from); len(f) > 0 {
		return neutral.Extra{to: f}
	}
	return nil
}

// ---------------------------------------------------------------- errors

// DecodeError reads {"error": {message, type, param, code}}, the body OpenAI and DeepSeek share.
func (codec) DecodeError(wr *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, wr)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}

// ---------------------------------------------------------------- streams

func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return newDecoder(r, sc.Buffers())
}

func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	e := newEncoder(w)
	e.clock = opt.Created
	return wire.ReportLost(lossKey, e, opt, codec{}.EncodeResponse)
}

// ReadMeta reads the rate-limit headers OpenAI documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenAI(h)
	return m
}

// lossKey is the key of what this dialect's stream encoder loses (wire.ReportLost): it reads no option to decide.
var lossKey = wire.LossKey(Name)
