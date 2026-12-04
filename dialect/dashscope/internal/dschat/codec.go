// Package dschat is the codec of DashScope's native generation APIs, shared by dashscope.text_generation
// (POST api/v1/services/aigc/text-generation/generation) and dashscope.multimodal_generation (POST
// api/v1/services/aigc/multimodal-generation/generation). Both take {model, input, parameters} and answer
// {request_id, output, usage}; they differ in message content: the text API takes a string (or a list of
// {"type": "text"} blocks, for cache breakpoints), the multimodal API a list of items keyed by modality
// ({"text"}, {"image"}, {"video"}, {"audio"}).
//
// Wire format read from Alibaba Cloud Model Studio's pages (checked 2026-11-18):
//   - https://help.aliyun.com/zh/model-studio/qwen-api-via-dashscope (request parameters, response object,
//     X-DashScope-SSE, incremental_output, result_format, thinking fields)
//   - https://help.aliyun.com/zh/model-studio/text-generation (text and multimodal endpoints, samples)
//   - https://help.aliyun.com/zh/model-studio/deep-thinking (enable_thinking, reasoning_content, a stream)
//   - https://www.alibabacloud.com/help/en/model-studio/qwen-function-calling (tools, tool calls streamed
//     without an index)
//   - https://help.aliyun.com/zh/model-studio/web-search (enable_search, search_options, search_info,
//     usage.plugins.search.count)
//   - https://help.aliyun.com/zh/model-studio/context-cache (cache_control breakpoints, cached_tokens,
//     cache_creation)
//   - https://help.aliyun.com/zh/model-studio/vision (image, video and frame-list items; usage by modality)
//   - https://help.aliyun.com/zh/model-studio/text-to-image (qwen-image on the multimodal endpoint: image
//     items in the answer, output_image_count)
//   - https://help.aliyun.com/zh/model-studio/long-context-qwen-long (fileid:// system messages)
//   - https://help.aliyun.com/zh/model-studio/error-code (the error body)
//
// What the neutral form does not model stays in Extra under the dialect's name: top-level fields as they
// are, the rest of input and parameters as the objects "input" and "parameters". Keys that start with "@"
// are this codec's bookkeeping and never go on the wire:
//
//   - on a request: "@prompt" (input.prompt, not messages), "@no_result_format" and "@no_incremental" (the
//     request did not set them, so the encoder does not add them), "@stop_string" (stop was a string),
//     "@max_completion_tokens" (the limit came in that field), "@headers" (X-DashScope-* headers other
//     than the SSE switch);
//   - on a message: "@string" and "@array" (the content's wire form), "@content" (an assistant's empty
//     content as it came), "@cache" (a breakpoint's cache_control object);
//   - on parts: "@frames" (an image of a video given as a list of frames, the parts of one Group);
//   - on a response: "@text_format" (result_format text: output.text), "@choices" (choices after the
//     first), "@choice" and "@message" (their fields the neutral form does not model), "@output" (the
//     rest of output);
//   - on usage: "@present" (the optional counters the API sent, so zeros come back); a usage without
//     total_tokens is marked in its Marks (UsageNoTotalTokens).
package dschat

import (
	"encoding/json"
	"fmt"
	"github.com/Bowl42/modelwire/internal/patch"
	"io"
	"strings"

	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Codec is a DashScope generation codec.
type Codec struct {
	name, path string
	multimodal bool
	spec       *patch.Spec // built with the codec
}

// New returns the codec of a dialect at a path; multimodal selects the item form of message content.
func New(name, path string, multimodal bool) *Codec {
	c := &Codec{name: name, path: path, multimodal: multimodal}
	c.spec = c.buildSpec()
	return c
}

var (
	_ wire.Codec = (*Codec)(nil)
)

func (*Codec) RequestIDHeader() string { return "" }

func (c *Codec) Name() string { return c.name }

func (c *Codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return newStreamDecoder(c, r, sc.Buffers())
}

func (*Codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (c *Codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	return wire.ReportLost(wire.LossKey(c.name), newStreamEncoder(c, w), opt, c.EncodeResponse, c.streamLost)
}

func (c *Codec) mark(x neutral.Extra, key string) string { return mediawire.Mark(x, c.name, key) }

// UsageNoTotalTokens is the mark (neutral.Usage.Marks, of the codec's dialect) of a usage that came
// without total_tokens: not written again.
const UsageNoTotalTokens uint32 = 1

func (c *Codec) setMark(x *neutral.Extra, key, v string) { mediawire.SetMark(x, c.name, key, v) }

// object returns an Extra field that holds an object (input, parameters) as its fields.
func (c *Codec) object(x neutral.Extra, key string) map[string]json.RawMessage {
	raw, ok := x.Of(c.name)[key]
	if !ok {
		return nil
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil
	}
	return o
}

// streamLost reports what the stream carries less of than a whole answer: it streams one text (the texts
// joined), reasoning, tool calls and, on the multimodal API, images.
func (c *Codec) streamLost(r *neutral.Response, opt wire.ResponseOptions) {
	first, joined := "", false
	for i, p := range r.Parts {
		path := fmt.Sprintf("parts[%d]", i)
		switch {
		case p.Type == neutral.PartText:
			if first == "" {
				first = path
				continue
			}
			if !joined {
				joined = true
				opt.Lost("text_joined", first+".text", "the stream's content is one text; the texts after it read back as part of it")
			}
			opt.Lost("text_joined", path, "the stream's content is one text; the part reads back as part of %s", first)
		case p.Type == neutral.PartReasoning, p.Type == neutral.PartToolCall, p.Type == neutral.PartImage && c.multimodal:
		default:
			opt.Lost("part_"+string(p.Type), path, "the stream carries text, reasoning, tool calls and images only; it has no %s part", p.Type)
		}
	}
}

// ---------------------------------------------------------------- requests

type encoder struct {
	c *Codec
	m *catalog.Model
	// freeform holds the ids of the freeform calls, which the API has no place for, nor for their results
	freeform map[string]bool
}

// EncodeRequest renders {model, input, parameters} as the request is (CheckRequest says what it must
// hold). A stream is asked for with the X-DashScope-SSE header and parameters.incremental_output true
// (the encoder's stream decoder reads both forms).
func (c *Codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	e := &encoder{c: c, m: opt.Model, freeform: freeformCalls(r.Messages)}
	top := mediawire.Wire(r.Extra, c.name)
	delete(top, "input")
	delete(top, "parameters")

	var input wirejson.Builder
	if c.mark(r.Extra, "prompt") != "" && promptOnly(r) {
		input.Set("prompt", r.Messages[0].Parts[0].Text)
	} else {
		msgs, err := e.messages(r)
		if err != nil {
			return nil, err
		}
		input.Set("messages", msgs)
	}
	input.Merge(c.object(r.Extra, "input"))

	rest := c.object(r.Extra, "parameters")
	var p wirejson.Builder
	if !c.multimodal && rest["result_format"] == nil && c.mark(r.Extra, "no_result_format") == "" {
		p.Set("result_format", "message") // tools and multi-turn conversations need the message form
	}
	if r.Stream && rest["incremental_output"] == nil && c.mark(r.Extra, "no_incremental") == "" {
		p.Set("incremental_output", true)
	}
	e.tools(&p, r)
	if rf := responseFormat(r.Output); rf != nil {
		p.Set("response_format", rf)
	}
	thinking, err := wire.EncodeThinking(opt.For(c.name), "parameters", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	if r.MaxOutputTokens != nil {
		field := "max_tokens"
		if c.mark(r.Extra, "max_completion_tokens") != "" {
			field = "max_completion_tokens"
		} else if e.m != nil {
			if takes, known := e.m.Field("max_completion_tokens"); known && takes {
				field = "max_completion_tokens"
			}
		}
		p.Set(field, *r.MaxOutputTokens)
	}
	if r.Temperature != nil {
		p.Set("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		p.Set("top_p", *r.TopP)
	}
	if r.TopK != nil {
		p.Set("top_k", *r.TopK)
	}
	if r.Seed != nil {
		p.Set("seed", *r.Seed)
	}
	if len(r.Stop) == 1 && c.mark(r.Extra, "stop_string") != "" {
		p.Set("stop", r.Stop[0])
	} else if len(r.Stop) > 0 {
		p.Set("stop", r.Stop)
	}
	p.Merge(rest)
	for _, f := range thinking {
		p.SetPath(f.Path, f.Value)
	}

	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("input", json.RawMessage(input.Bytes()))
	if pb := p.Bytes(); string(pb) != "{}" {
		b.Set("parameters", json.RawMessage(pb))
	}
	b.Merge(top)
	w := &wire.Outbound{Method: "POST", Path: c.path, Headers: wire.JSONHeader(),
		Body: body.Bytes(b.Bytes())}
	if r.Stream {
		w.Headers.Set(dsapi.SSEHeader, dsapi.Enable)
	}
	var hs map[string]string
	if raw := r.Extra.Of(c.name)["@headers"]; raw != nil && json.Unmarshal(raw, &hs) == nil {
		for k, v := range hs {
			w.Headers.Set(k, v)
		}
	}
	return wire.WithHeaders(w, wire.FeatureHeaders(c.name, r, opt, nil)), nil
}

// promptOnly reports whether a request is one user text, as input.prompt carries it.
func promptOnly(r *neutral.Request) bool {
	return len(r.System) == 0 && len(r.Messages) == 1 && r.Messages[0].Role == neutral.RoleUser &&
		len(r.Messages[0].Parts) == 1 && r.Messages[0].Parts[0].Type == neutral.PartText
}

func (e *encoder) tools(p *wirejson.Builder, r *neutral.Request) {
	var fns []json.RawMessage
	for _, t := range r.Tools {
		switch {
		case t.Raw != nil:
			if raw, ok := t.Raw[e.c.name]; ok {
				fns = append(fns, raw)
			}
		case t.Builtin == "web_search":
			p.Set("enable_search", true)
			if cfg := t.Config[e.c.name]; cfg != nil {
				p.Set("search_options", cfg)
			}
		case t.Builtin == "code_interpreter":
			p.Set("enable_code_interpreter", true)
		case t.Builtin != "", t.Freeform:
			// CheckRequest reports it
		default:
			var fb wirejson.Builder
			fb.Set("name", t.Name)
			if t.Description != "" {
				fb.Set("description", t.Description)
			}
			if t.Parameters != nil {
				fb.Set("parameters", t.Parameters)
			}
			fb.Merge(t.Extra.Of(e.c.name))
			var tb wirejson.Builder
			tb.Set("type", "function")
			tb.Set("function", json.RawMessage(fb.Bytes()))
			fns = append(fns, tb.Bytes())
		}
	}
	if fns != nil {
		p.Set("tools", fns)
	}
	if tc := r.ToolChoice; tc != nil {
		switch tc.Mode {
		case neutral.ToolNamed:
			p.Set("tool_choice", map[string]any{"type": "function", "function": map[string]string{"name": tc.Name}})
		default:
			p.Set("tool_choice", string(tc.Mode))
		}
	}
	if r.ParallelToolCalls != nil {
		p.Set("parallel_tool_calls", *r.ParallelToolCalls)
	}
}

func responseFormat(o *neutral.OutputFormat) any {
	if o == nil {
		return nil
	}
	switch o.Type {
	case "json":
		return map[string]string{"type": "json_object"}
	case "json_schema":
		js := map[string]any{"name": o.Name, "schema": o.Schema}
		if o.Strict != nil {
			js["strict"] = *o.Strict
		}
		return map[string]any{"type": "json_schema", "json_schema": js}
	}
	return map[string]string{"type": o.Type}
}

// DecodeRequest reads a request; the stream flag comes from the X-DashScope-SSE header.
func (c *Codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s request: %w", c.name, err)
	}
	r := &neutral.Request{Model: o.String("model"), Messages: []neutral.Message{}}
	r.Stream = strings.EqualFold(w.Headers.Get(dsapi.SSEHeader), dsapi.Enable)
	hs := map[string]string{}
	for k, v := range w.Headers {
		if strings.HasPrefix(strings.ToLower(k), "x-dashscope-") && !strings.EqualFold(k, dsapi.SSEHeader) {
			hs[k] = strings.Join(v, ", ")
		}
	}
	if len(hs) > 0 {
		r.Extra.Set(c.name, "@headers", mediawire.JSON(hs))
	}
	inRaw, _ := o.TakeRaw("input")
	in, err := wirejson.Parse(inRaw)
	if err != nil {
		return nil, fmt.Errorf("%s request input: %w", c.name, err)
	}
	if raw, ok := in.TakeRaw("messages"); ok {
		var raws []json.RawMessage
		if err := json.Unmarshal(raw, &raws); err != nil {
			return nil, fmt.Errorf("%s messages: %w", c.name, err)
		}
		if r.System, r.Messages, err = c.decodeMessages(raws); err != nil {
			return nil, err
		}
	} else if raw, ok := in.TakeRaw("prompt"); ok {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("%s prompt: %w", c.name, err)
		}
		r.Messages = []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: s}}}}
		c.setMark(&r.Extra, "prompt", "1")
	} else {
		return nil, fmt.Errorf("%s request: input has neither messages nor prompt", c.name)
	}
	if rest := in.Rest(); rest != nil {
		r.Extra.Set(c.name, "input", mediawire.JSON(rest))
	}

	pRaw, _ := o.TakeRaw("parameters")
	p := wirejson.Object{}
	if len(pRaw) > 0 && string(pRaw) != "null" {
		if p, err = wirejson.Parse(pRaw); err != nil {
			return nil, fmt.Errorf("%s parameters: %w", c.name, err)
		}
	}
	if !c.multimodal && p["result_format"] == nil {
		c.setMark(&r.Extra, "no_result_format", "1")
	} else if !c.multimodal && string(p["result_format"]) == `"message"` {
		delete(p, "result_format")
	}
	if r.Stream {
		if p["incremental_output"] == nil {
			c.setMark(&r.Extra, "no_incremental", "1")
		} else if string(p["incremental_output"]) == "true" {
			delete(p, "incremental_output")
		}
	}
	if err := c.decodeParameters(r, p); err != nil {
		return nil, err
	}
	if rest := p.Rest(); rest != nil {
		r.Extra.Set(c.name, "parameters", mediawire.JSON(rest))
	}
	mediawire.Keep(&r.Extra, c.name, o.Rest())
	return r, nil
}

func (c *Codec) decodeParameters(r *neutral.Request, p wirejson.Object) error {
	take := func(name string, v any) (bool, error) {
		ok, err := p.Take(name, v)
		if err != nil {
			return false, fmt.Errorf("%s parameters.%s: %w", c.name, name, err)
		}
		return ok, nil
	}
	if raw, ok := p.TakeRaw("tools"); ok && string(raw) != "null" {
		var tools []json.RawMessage
		if err := json.Unmarshal(raw, &tools); err != nil {
			return fmt.Errorf("%s tools: %w", c.name, err)
		}
		for _, t := range tools {
			r.Tools = append(r.Tools, c.decodeTool(t))
		}
	}
	if raw, ok := p["enable_search"]; ok && string(raw) == "true" {
		delete(p, "enable_search")
		t := neutral.Tool{Builtin: "web_search"}
		if so, ok := p.TakeRaw("search_options"); ok {
			t.Config = map[string]json.RawMessage{c.name: so}
		}
		r.Tools = append(r.Tools, t)
	}
	if raw, ok := p["enable_code_interpreter"]; ok && string(raw) == "true" {
		delete(p, "enable_code_interpreter")
		r.Tools = append(r.Tools, neutral.Tool{Builtin: "code_interpreter"})
	}
	if raw, ok := p["tool_choice"]; ok {
		if tc := decodeToolChoice(raw); tc != nil {
			delete(p, "tool_choice")
			r.ToolChoice = tc
		}
	}
	var b bool
	if ok, err := take("parallel_tool_calls", &b); err != nil {
		return err
	} else if ok {
		r.ParallelToolCalls = &b
	}
	if raw, ok := p["response_format"]; ok {
		if f := decodeResponseFormat(raw); f != nil {
			delete(p, "response_format")
			r.Output = f
		}
	}
	r.Thinking = wire.DecodeThinking(c.name, "parameters", p)
	for _, f := range []string{"max_tokens", "max_completion_tokens"} {
		var n int
		if raw, ok := p[f]; ok && r.MaxOutputTokens == nil && json.Unmarshal(raw, &n) == nil {
			delete(p, f)
			r.MaxOutputTokens = &n
			if f == "max_completion_tokens" {
				c.setMark(&r.Extra, "max_completion_tokens", "1")
			}
		}
	}
	var f float64
	if ok, err := take("temperature", &f); err != nil {
		return err
	} else if ok {
		v := f
		r.Temperature = &v
	}
	if ok, err := take("top_p", &f); err != nil {
		return err
	} else if ok {
		v := f
		r.TopP = &v
	}
	var k int
	if ok, err := take("top_k", &k); err != nil {
		return err
	} else if ok {
		r.TopK = &k
	}
	var seed int64
	if ok, err := take("seed", &seed); err != nil {
		return err
	} else if ok {
		r.Seed = &seed
	}
	if raw, ok := p["stop"]; ok {
		var s string
		var l []string
		switch {
		case json.Unmarshal(raw, &s) == nil:
			r.Stop = []string{s}
			c.setMark(&r.Extra, "stop_string", "1")
			delete(p, "stop")
		case json.Unmarshal(raw, &l) == nil:
			r.Stop = l
			delete(p, "stop")
		} // token ids stay as they are
	}
	return nil
}

func (c *Codec) decodeTool(raw json.RawMessage) neutral.Tool {
	o, err := wirejson.Parse(raw)
	if err != nil || string(o["type"]) != `"function"` {
		return neutral.Tool{Raw: map[string]json.RawMessage{c.name: raw}}
	}
	fo, err := wirejson.Parse(o["function"])
	if err != nil || len(o) != 2 {
		return neutral.Tool{Raw: map[string]json.RawMessage{c.name: raw}}
	}
	t := neutral.Tool{Name: fo.String("name"), Description: fo.String("description")}
	if p, ok := fo.TakeRaw("parameters"); ok {
		t.Parameters = p
	}
	mediawire.Keep(&t.Extra, c.name, fo.Rest())
	return t
}

func decodeToolChoice(raw json.RawMessage) *neutral.ToolChoice {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "auto", "none", "required":
			return &neutral.ToolChoice{Mode: neutral.ToolChoiceMode(s)}
		}
		return nil
	}
	var x struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &x) != nil || x.Type != "function" || x.Function.Name == "" {
		return nil
	}
	if !wire.JSONEqual(raw, mediawire.JSON(map[string]any{"type": "function", "function": map[string]string{"name": x.Function.Name}})) {
		return nil
	}
	return &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: x.Function.Name}
}

func decodeResponseFormat(raw json.RawMessage) *neutral.OutputFormat {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil
	}
	switch o.String("type") {
	case "text":
		if o.Rest() == nil {
			return &neutral.OutputFormat{Type: "text"}
		}
	case "json_object":
		if o.Rest() == nil {
			return &neutral.OutputFormat{Type: "json"}
		}
	case "json_schema":
		jr, _ := o.TakeRaw("json_schema")
		js, err := wirejson.Parse(jr)
		if err != nil || o.Rest() != nil {
			return nil
		}
		f := &neutral.OutputFormat{Type: "json_schema", Name: js.String("name")}
		if s, ok := js.TakeRaw("schema"); ok && string(s) != "null" {
			f.Schema = s
		}
		var strict bool
		if ok, _ := js.Take("strict", &strict); ok {
			f.Strict = &strict
		}
		if js.Rest() == nil {
			return f
		}
	}
	return nil
}

// Peek reads the model from the body and the stream flag from the X-DashScope-SSE header.
func (c *Codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	p, err := peek.Body(w.Body, false)
	p.Stream = strings.EqualFold(w.Headers.Get(dsapi.SSEHeader), dsapi.Enable)
	return p, err
}

// ---------------------------------------------------------------- errors

// DecodeError reads {"request_id", "code", "message"}.
func (c *Codec) DecodeError(w *wire.Response) *neutral.Error {
	return dsapi.DecodeError(c.name, w)
}

func (c *Codec) EncodeError(e *neutral.Error) *wire.Response {
	return dsapi.EncodeError(c.name, e)
}
