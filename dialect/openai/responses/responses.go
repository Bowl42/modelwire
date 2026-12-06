// Package responses is the codec of the OpenAI Responses API (openai.responses, POST v1/responses).
//
// Wire format from the publisher's own reference and guides:
//   - https://developers.openai.com/api/reference/resources/responses/methods/create (request body,
//     input items, tools, tool_choice, reasoning, text, service_tier, the Response object and usage)
//   - https://developers.openai.com/api/reference/resources/responses/streaming-events (stream events)
//   - https://developers.openai.com/api/docs/guides/reasoning (reasoning.mode, summaries, encrypted_content)
//   - https://developers.openai.com/api/docs/guides/file-inputs (input_file, file_data as a data URL)
//   - https://developers.openai.com/api/docs/guides/fast-mode (service_tier fast and priority)
//   - https://developers.openai.com/api/docs/guides/error-codes (error bodies, types and codes)
//   - https://developers.openai.com/api/docs/guides/streaming-responses
//   - https://openrouter.ai/docs/api_reference/errors-and-debugging (checked 2026-11-20): OpenRouter's
//     Responses skin adds a top-level error_type to a failed response, its typed error code; a
//     response.failed event's error takes its reason from it (internal/apierror.RouterReason)
//
// Mapping conventions:
//   - The input is a flat list of items. A user, system or developer message item becomes one neutral
//     user message (system and developer keep their role in the message's Extra). Consecutive output
//     items (assistant messages, function calls, reasoning, built-in tool calls) form one assistant
//     message, and consecutive tool outputs one tool message. Each content part of an assistant message
//     item is a part carrying the item's id; the item's other fields ride on its first part's Extra under
//     "@item". Items this package does not model are opaque parts.
//   - Extra keys with dots ("reasoning.context", "text.verbosity") are fields of a sub-object whose
//     modeled fields live in the neutral form.
//   - computer_call and custom_tool_call are tool calls, their outputs tool results; Extra "type" names
//     the item. Hosted tool calls (web_search_call, ...) are server tool calls: Input holds the item's
//     fields other than id and type.
package responses

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "openai.responses"

type codec struct{}

// Responses is the OpenAI Responses API (openai.responses).
var Responses = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

func (codec) RequestIDHeader() string { return "x-request-id" }

func (codec) Name() string { return Name }

// requestTiers are the service_tier values a request takes, by catalog mode name.
var requestTiers = map[string]string{"flex": "flex", "fast": "fast", "ultrafast": "ultrafast", "scale": "scale"}

// ---------------------------------------------------------------- requests

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	e := &encoder{}
	headers := wire.FeatureHeaders(Name, r, opt, nil)
	m := opt.Model
	x := r.Extra.Of(Name)
	var b wirejson.Builder
	b.Set("model", r.Model)
	var lead []neutral.Part // system parts that came as input messages
	if len(r.System) > 0 {
		var texts []string
		for i, p := range r.System {
			if p.Extra.Of(Name)[roleKey] != nil {
				lead = r.System[i:]
				break
			}
			if p.Type == neutral.PartText { // instructions take text only (CheckRequest)
				texts = append(texts, p.Text)
			}
		}
		if texts != nil {
			b.Set("instructions", strings.Join(texts, "\n\n"))
		}
	}
	items, err := e.input(r.Messages)
	if err != nil {
		return nil, err
	}
	if len(lead) > 0 {
		li, err := e.systemItems(lead)
		if err != nil {
			return nil, err
		}
		items = append(li, items...)
	}
	if s, ok := shortInput(items); ok {
		b.Set("input", s)
	} else {
		b.Set("input", items)
	}
	if len(r.Tools) > 0 {
		tools := []json.RawMessage{}
		for i, t := range r.Tools {
			tb, err := tool(fmt.Sprintf("tools[%d]", i), t, m)
			if err != nil {
				return nil, err
			}
			if tb != nil {
				tools = append(tools, tb)
			}
		}
		b.Set("tools", tools)
	}
	if c := r.ToolChoice; c != nil {
		switch c.Mode {
		case neutral.ToolAuto, neutral.ToolNone, neutral.ToolRequired:
			b.Set("tool_choice", string(c.Mode))
		case neutral.ToolNamed:
			typ := "function"
			for _, t := range r.Tools {
				if t.Freeform && t.Name == c.Name {
					typ = "custom"
				}
			}
			b.Set("tool_choice", map[string]string{"type": typ, "name": c.Name})
		}
	}
	if r.ParallelToolCalls != nil {
		b.Set("parallel_tool_calls", *r.ParallelToolCalls)
	}
	if r.MaxOutputTokens != nil {
		b.Set("max_output_tokens", *r.MaxOutputTokens)
	}
	if r.Temperature != nil {
		b.Set("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		b.Set("top_p", *r.TopP)
	}
	thinking, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	if rx := sub(x, "reasoning"); len(rx) > 0 {
		var rb wirejson.Builder
		rb.Merge(rx)
		b.Set("reasoning", &rb)
	}
	if tb := text(r.Output, sub(x, "text"), sub(x, "text.format")); tb != nil {
		b.Set("text", tb)
	}
	if r.ServiceMode != "" {
		tier, ok := requestTiers[r.ServiceMode]
		if raw, has := x["service_tier"]; has && ok && requestMode(rawString(raw)) == r.ServiceMode {
			tier = rawString(raw) // the wire word it came as (priority)
		}
		if ok {
			b.Set("service_tier", tier)
		} else if sel, ok := wire.ModeSelect(opt.Model, r.ServiceMode); ok && sel.PerRequest() {
			for _, k := range wire.FieldOrder(sel.Fields) {
				b.SetPath(k, sel.Fields[k])
			}
			if sel.Header != nil {
				headers = append(headers, *sel.Header)
			}
		}
	}
	if r.Stream {
		b.Set("stream", true)
	}
	if r.User != "" {
		b.Set("safety_identifier", r.User)
	}
	if len(r.Metadata) > 0 {
		b.Set("metadata", r.Metadata)
	}
	if r.Store != nil {
		b.Set("store", *r.Store)
	}
	if r.PreviousResponseID != "" {
		b.Set("previous_response_id", r.PreviousResponseID)
	}
	b.Merge(top(x))
	for _, f := range thinking {
		b.SetPath(f.Path, f.Value)
	}
	return wire.WithHeaders(&wire.Outbound{Method: "POST", Path: "responses",
		Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, headers), nil
}

// shortInput is the string form of an input that is one plain user text message.
func shortInput(items []json.RawMessage) (string, bool) {
	if len(items) != 1 {
		return "", false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(items[0], &m) != nil || len(m) != 3 || rawString(m["type"]) != "message" || rawString(m["role"]) != "user" {
		return "", false
	}
	var s string
	if json.Unmarshal(m["content"], &s) != nil {
		return "", false
	}
	return s, true
}

// text renders the output format as text.format.
func text(o *neutral.OutputFormat, x, fx map[string]json.RawMessage) *wirejson.Builder {
	var b wirejson.Builder
	if o != nil {
		var f wirejson.Builder
		switch o.Type {
		case "text":
			f.Set("type", "text")
		case "json":
			f.Set("type", "json_object")
		case "json_schema":
			f.Set("type", "json_schema")
			if o.Name != "" { // the API requires a name (CheckRequest)
				f.Set("name", o.Name)
			}
			f.Set("schema", o.Schema)
			if o.Strict != nil {
				f.Set("strict", *o.Strict)
			}
		}
		if f.Has("type") {
			f.Merge(fx)
			b.Set("format", &f)
		}
	}
	b.Merge(x)
	if string(b.Bytes()) == "{}" {
		return nil
	}
	return &b
}

func tool(path string, t neutral.Tool, m *catalog.Model) (json.RawMessage, error) {
	if raw, ok := t.Raw[Name]; ok {
		return raw, nil
	} else if t.Raw != nil {
		return nil, nil // CheckRequest reports it
	}
	var b wirejson.Builder
	if t.Tools != nil {
		// a namespace: its function and custom tools inside it
		b.Set("type", "namespace")
		b.Set("name", t.Name)
		b.Set("description", t.Description)
		inner := []json.RawMessage{}
		for i, c := range t.Tools {
			cb, err := tool(fmt.Sprintf("%s.tools[%d]", path, i), c, m)
			if err != nil {
				return nil, err
			}
			if cb != nil {
				inner = append(inner, cb)
			}
		}
		b.Set("tools", inner)
		b.Merge(t.Extra.Of(Name))
		return b.Bytes(), nil
	}
	if t.Freeform {
		b.Set("type", "custom")
		b.Set("name", t.Name)
		if t.Description != "" {
			b.Set("description", t.Description)
		}
		if g, ok := t.Grammar[Name]; ok {
			b.Set("format", g)
		}
		b.Merge(t.Extra.Of(Name))
		return b.Bytes(), nil
	}
	if t.Builtin != "" {
		var cfg map[string]json.RawMessage
		if raw := t.Config[Name]; raw != nil {
			if err := json.Unmarshal(raw, &cfg); err != nil {
				return nil, fmt.Errorf("%s: config: %w", path, err)
			}
		}
		if _, ok := cfg["type"]; !ok {
			var bt catalog.BuiltinTool
			ok := false
			if m != nil {
				bt, ok = m.Tools.BuiltinFor(t.Builtin, t.Client)
			}
			if !ok || len(bt.Types) == 0 {
				return nil, nil // CheckRequest reports it
			}
			b.Set("type", bt.Types[len(bt.Types)-1])
		}
		for _, k := range sortedKeys(cfg) {
			b.Set(k, cfg[k])
		}
	} else {
		b.Set("type", "function")
		b.Set("name", t.Name)
		if t.Description != "" {
			b.Set("description", t.Description)
		}
		if len(t.Parameters) > 0 {
			b.Set("parameters", t.Parameters)
		}
		if t.Strict != nil {
			b.Set("strict", *t.Strict)
		}
	}
	b.Merge(t.Extra.Of(Name))
	return b.Bytes(), nil
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	if err := additionalTools(o); err != nil {
		return nil, err
	}
	r := &neutral.Request{Model: str(o, "model"), Thinking: wire.DecodeThinking(Name, "", o)}
	x := map[string]json.RawMessage{}
	var s string
	if take(o, "instructions", &s) {
		r.System = []neutral.Part{{Type: neutral.PartText, Text: s}}
	}
	if raw, ok := o["input"]; ok && string(raw) != "null" {
		delete(o, "input")
		sys, msgs, err := decodeInput(raw)
		if err != nil {
			return nil, fmt.Errorf("input: %w", err)
		}
		r.System, r.Messages = append(r.System, sys...), msgs
	}
	var tools []json.RawMessage
	if take(o, "tools", &tools) {
		for i, raw := range tools {
			t, err := decodeTool(raw)
			if err != nil {
				return nil, fmt.Errorf("tools[%d]: %w", i, err)
			}
			r.Tools = append(r.Tools, t)
		}
	}
	if raw, ok := o["tool_choice"]; ok {
		if tc := decodeToolChoice(raw); tc != nil {
			r.ToolChoice = tc
			delete(o, "tool_choice")
		}
	}
	var bl bool
	if take(o, "parallel_tool_calls", &bl) {
		v := bl
		r.ParallelToolCalls = &v
	}
	var n int
	if take(o, "max_output_tokens", &n) {
		r.MaxOutputTokens = &n
	}
	var f float64
	if take(o, "temperature", &f) {
		v := f
		r.Temperature = &v
	}
	if take(o, "top_p", &f) {
		v := f
		r.TopP = &v
	}
	if ro, ok := subObject(o, "reasoning"); ok {
		keepRest(ro, "reasoning", x, true)
	}
	if to, ok := subObject(o, "text"); ok {
		if fo, ok := subObject(to, "format"); ok {
			r.Output = decodeFormat(fo)
			if r.Output == nil {
				to["format"] = mustJSON(map[string]json.RawMessage(fo))
			} else {
				keepRest(fo, "text.format", x, false)
			}
		}
		keepRest(to, "text", x, r.Output == nil)
	}
	if raw, ok := o["service_tier"]; ok {
		t := rawString(raw)
		if mode := requestMode(t); mode != "" {
			r.ServiceMode = mode
			if requestTiers[mode] != t {
				x["service_tier"] = raw
			}
			delete(o, "service_tier")
		}
	}
	var stream bool
	if take(o, "stream", &stream) {
		r.Stream = stream
		if !stream {
			x["stream"] = json.RawMessage("false")
		}
	}
	r.User = str(o, "safety_identifier")
	var md map[string]string
	if raw, ok := o["metadata"]; ok && json.Unmarshal(raw, &md) == nil && len(md) > 0 {
		r.Metadata = md
		delete(o, "metadata")
	}
	if take(o, "store", &bl) {
		v := bl
		r.Store = &v
	}
	r.PreviousResponseID = str(o, "previous_response_id")
	for k, v := range o {
		x[k] = v
	}
	if len(x) > 0 {
		r.Extra = neutral.Extra{Name: x}
	}
	return r, nil
}

// requestMode is the catalog mode a service_tier value selects; "" for the standard service or an
// unknown value.
func requestMode(tier string) string {
	switch tier {
	case "flex", "fast", "ultrafast", "scale":
		return tier
	case "priority":
		return "fast" // Fast mode was Priority processing; the API takes both words
	}
	return ""
}

func decodeFormat(fo wirejson.Object) *neutral.OutputFormat {
	raw, ok := fo["type"]
	if !ok {
		return nil
	}
	switch rawString(raw) {
	case "text":
		delete(fo, "type")
		return &neutral.OutputFormat{Type: "text"}
	case "json_object":
		delete(fo, "type")
		return &neutral.OutputFormat{Type: "json"}
	case "json_schema":
		delete(fo, "type")
		out := &neutral.OutputFormat{Type: "json_schema", Name: str(fo, "name")}
		if raw, ok := fo["schema"]; ok && string(raw) != "null" {
			out.Schema = raw
			delete(fo, "schema")
		}
		var s bool
		if take(fo, "strict", &s) {
			out.Strict = &s
		}
		return out
	}
	return nil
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
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil || len(o) != 2 || rawString(o["type"]) != "function" && rawString(o["type"]) != "custom" {
		return nil // allowed_tools, hosted tools, mcp: kept whole
	}
	name := rawString(o["name"])
	if name == "" {
		return nil
	}
	return &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: name}
}

func decodeTool(raw json.RawMessage) (neutral.Tool, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Tool{}, err
	}
	typ := rawString(o["type"])
	if typ == "function" {
		delete(o, "type")
		t := neutral.Tool{Name: str(o, "name"), Description: str(o, "description")}
		if p, ok := o["parameters"]; ok && string(p) != "null" {
			t.Parameters = p
			delete(o, "parameters")
		}
		var s bool
		if take(o, "strict", &s) {
			t.Strict = &s
		}
		if rest := o.Rest(); rest != nil {
			t.Extra = neutral.Extra{Name: rest}
		}
		return t, nil
	}
	if typ == "namespace" {
		delete(o, "type")
		t := neutral.Tool{Name: str(o, "name"), Description: str(o, "description"), Tools: []neutral.Tool{}}
		var inner []json.RawMessage
		if _, err := o.Take("tools", &inner); err != nil {
			return neutral.Tool{}, fmt.Errorf("namespace tools: %w", err)
		}
		for i, raw := range inner {
			c, err := decodeTool(raw)
			if err != nil {
				return neutral.Tool{}, fmt.Errorf("namespace tools[%d]: %w", i, err)
			}
			t.Tools = append(t.Tools, c)
		}
		if rest := o.Rest(); rest != nil {
			t.Extra = neutral.Extra{Name: rest}
		}
		return t, nil
	}
	if typ == "custom" {
		delete(o, "type")
		t := neutral.Tool{Freeform: true, Name: str(o, "name"), Description: str(o, "description")}
		if f, ok := o["format"]; ok {
			t.Grammar = map[string]json.RawMessage{Name: f}
			delete(o, "format")
		}
		if rest := o.Rest(); rest != nil {
			t.Extra = neutral.Extra{Name: rest}
		}
		return t, nil
	}
	if name, ok := builtinByType(typ); ok {
		return neutral.Tool{Builtin: name, Config: map[string]json.RawMessage{Name: append(json.RawMessage(nil), raw...)}}, nil
	}
	return neutral.Tool{Raw: map[string]json.RawMessage{Name: append(json.RawMessage(nil), raw...)}}, nil
}

// builtinByType finds the neutral name of a tool type in the registry's Responses API tool types.
func builtinByType(typ string) (string, bool) {
	t, ok := catalog.Vocabulary().ToolType(Name, typ)
	return t.Tool, ok
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	return peek.Body(w.Body, true)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, true)
}

// ---------------------------------------------------------------- responses

// incompleteReasons are incomplete_details.reason values, by the neutral reason they mean.
var incompleteReasons = map[string]neutral.StopReason{
	"max_output_tokens": neutral.StopMaxTokens, "content_filter": neutral.StopContentFilter,
	"max_messages": neutral.StopOther, "steered": neutral.StopOther,
}

// stopOf maps a response's status and incomplete reason to a neutral stop reason; StopDetail is the
// incomplete reason, or else the status.
func stopOf(status, reason string, parts []neutral.Part) (neutral.StopReason, string) {
	call, refusal := false, false
	for _, p := range parts {
		call = call || p.Type == neutral.PartToolCall
		refusal = refusal || p.Type == neutral.PartRefusal
	}
	return stopOfItems(status, reason, call, refusal)
}

// stopOfItems is stopOf of a response whose items have a tool call for the caller to run (call) or a
// refusal.
func stopOfItems(status, reason string, call, refusal bool) (neutral.StopReason, string) {
	switch status {
	case "":
		return "", ""
	case "completed":
		switch {
		case call:
			return neutral.StopToolCall, status
		case refusal:
			return neutral.StopRefusal, status
		}
		return neutral.StopEnd, status
	case "incomplete":
		if reason == "" {
			return neutral.StopOther, status
		}
		if r, ok := incompleteReasons[reason]; ok {
			return r, reason
		}
		return neutral.StopOther, reason
	case "failed", "cancelled":
		return neutral.StopOther, status
	}
	return "", status // in_progress, queued
}

// wireStatus is the status and incomplete reason a neutral stop reason is sent as; the detail is kept
// when it means the same.
func wireStatus(r neutral.StopReason, detail string) (status, reason string) {
	switch detail {
	case "completed":
		if r == neutral.StopEnd || r == neutral.StopToolCall || r == neutral.StopRefusal {
			return "completed", ""
		}
	case "incomplete":
		if r == neutral.StopOther {
			return "incomplete", ""
		}
	case "failed", "cancelled":
		if r == neutral.StopOther {
			return detail, ""
		}
	case "in_progress", "queued":
		if r == "" {
			return detail, ""
		}
	case "":
	default:
		if want, ok := incompleteReasons[detail]; ok && want == r || !ok && r == neutral.StopOther {
			return "incomplete", detail
		}
	}
	switch r {
	case neutral.StopMaxTokens, neutral.StopContextFull:
		return "incomplete", "max_output_tokens"
	case neutral.StopContentFilter:
		return "incomplete", "content_filter"
	case neutral.StopOther:
		return "incomplete", ""
	}
	return "completed", ""
}

// responseMode is the catalog mode a response's service_tier reports; "" for the standard service.
func responseMode(tier string) string {
	switch tier {
	case "priority", "fast":
		return "fast"
	case "flex", "ultrafast", "scale":
		return tier
	}
	return ""
}

// responseTier is the service_tier a response reports for a mode: Fast mode shows as priority.
func responseTier(mode string) string {
	switch mode {
	case "":
		return "default"
	case "fast":
		return "priority"
	}
	return mode
}

func (codec) DecodeResponse(wr *wire.Response) (*neutral.Response, error) {
	body := wr.Body
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, err
	}
	if _, ok := o["error"]; ok && o["output"] == nil {
		return nil, fmt.Errorf("the body is an error: %s", body)
	}
	return decodeResponse(o)
}

func decodeResponse(o wirejson.Object) (*neutral.Response, error) {
	r := &neutral.Response{ID: str(o, "id"), Model: str(o, "model"), Origin: Name}
	x := map[string]json.RawMessage{}
	if rawString(o["object"]) == "response" {
		delete(o, "object")
	}
	var items []json.RawMessage
	if take(o, "output", &items) {
		r.Parts = []neutral.Part{}
		for i, raw := range items {
			ps, err := decodeOutputItem(raw)
			if err != nil {
				return nil, fmt.Errorf("output[%d]: %w", i, err)
			}
			r.Parts = append(r.Parts, ps...)
		}
	}
	status := str(o, "status")
	reason := ""
	if raw, ok := o["incomplete_details"]; ok {
		var d map[string]json.RawMessage
		if string(raw) == "null" {
			delete(o, "incomplete_details")
		} else if json.Unmarshal(raw, &d) == nil && len(d) == 1 && d["reason"] != nil {
			reason = rawString(d["reason"])
			delete(o, "incomplete_details")
		}
	}
	r.StopReason, r.StopDetail = stopOf(status, reason, r.Parts)
	if raw, ok := o["usage"]; ok && string(raw) != "null" {
		delete(o, "usage")
		u, err := decodeUsage(raw)
		if err != nil {
			return nil, err
		}
		u.Raw = raw
		r.Usage = u
	}
	toolUsage, hasToolUsage := 0, false
	if to, ok := subObject(o, "tool_usage"); ok {
		if ws, ok := subObject(to, "web_search"); ok {
			if v, ok := ws["num_requests"]; ok {
				// a count that is not one is unread (the usage made for it where there is none), kept
				// as it came: the web searches are then not counted, from the items neither
				switch n, stated, ok := jsonscan.Count(v); {
				case !ok:
					if r.Usage == nil {
						r.Usage = &neutral.Usage{}
					}
					unreadSearches(r.Usage, v)
				case stated:
					toolUsage, hasToolUsage = n, true
					delete(ws, "num_requests")
				}
			}
			keepRest(ws, "tool_usage.web_search", x, false)
		}
		keepRest(to, "tool_usage", x, true)
	}
	var fromItems bool
	r.Usage, fromItems = withToolUses(r.Usage, toolUsage, hasToolUsage,
		countItems(r.Parts, "web_search_call"), countItems(r.Parts, "file_search_call"))
	if fromItems {
		x["@web_search_calls"] = json.RawMessage("true")
	}
	if raw, ok := o["service_tier"]; ok {
		t := rawString(raw)
		r.ServiceMode = responseMode(t)
		if r.ServiceMode != "" && responseTier(r.ServiceMode) == t {
			delete(o, "service_tier")
		}
	}
	for k, v := range o {
		x[k] = v
	}
	if len(x) > 0 {
		r.Extra = neutral.Extra{Name: x}
	}
	return r, nil
}

// withToolUses adds to a response's usage the tool calls it bills that its usage object does not count,
// as the decoder and the raw paths (ScanBody, the stream scanner) read them alike: a compatible API's
// top-level tool_usage.web_search.num_requests (toolUsage, where hasToolUsage), else the web_search_call
// items, which OpenAI's usage does not count while its pricing page bills web search per call; and the
// file_search_call items, billed per call. A usage is made where there is none and there are calls;
// fromItems reports web searches counted from the items. A num_requests that is unread (in u's Unread)
// leaves the web searches uncounted: never their items' count.
func withToolUses(u *neutral.Usage, toolUsage int, hasToolUsage bool, webCalls, fileCalls int) (_ *neutral.Usage, fromItems bool) {
	set := func(meter string, n int) {
		if u == nil {
			u = &neutral.Usage{}
		}
		if u.ToolUses == nil {
			u.ToolUses = map[string]int{}
		}
		u.ToolUses[meter] = n
	}
	if hasToolUsage {
		set("web_search", toolUsage)
	}
	if webCalls > 0 && (u == nil || u.ToolUses["web_search"] == 0 && !unread(u, numRequests)) {
		set("web_search", webCalls)
		fromItems = true
	}
	if fileCalls > 0 {
		set("file_search", fileCalls)
	}
	return u, fromItems
}

// numRequests is where a compatible API states the web searches it bills, from the answer's top;
// webSearches is the count it stands for.
const numRequests = "tool_usage.web_search.num_requests"

var webSearches = neutral.CountIn(neutral.UsageToolUses, "web_search")

// unread reports whether the usage names a count it could not read (neutral.Usage.Unread).
func unread(u *neutral.Usage, name string) bool {
	for _, c := range u.Unread {
		if c.Name == name {
			return true
		}
	}
	return false
}

// countItems counts the server tool call parts of an item type.
func countItems(ps []neutral.Part, typ string) int {
	n := 0
	for _, p := range ps {
		if p.Type == neutral.PartServerToolCall && p.Origin == Name && rawString(p.Extra.Of(Name)["type"]) == typ {
			n++
		}
	}
	return n
}

func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	e := &encoder{resp: true}
	items, err := e.output(resp.Parts)
	if err != nil {
		return nil, err
	}
	if opt.Diag != nil {
		lost := &wire.Diagnosis{}
		(&checker{d: lost}).parts(func() string { return "parts" }, resp.Parts, true)
		opt.LostAll(lost)
	}
	reportUnwritten(resp, opt)
	return wire.JSONResponse(e.responseObject(resp, resp.StopReason, resp.StopDetail, resp.Usage, items, opt).Bytes()), nil
}

// reportUnwritten reports what a Response object has no field for: a stop reason its status and
// incomplete reason do not tell apart, a service mode it does not report, the cache writes of a lifetime
// it does not count apart, and the usage it has no field for.
func reportUnwritten(resp *neutral.Response, opt wire.ResponseOptions) {
	writes := []string{"id", "model", "usage.input_tokens", "usage.output_tokens", "usage.cache_read_tokens",
		"usage.reasoning_tokens", "usage.cache_write_tokens", "usage.tool_uses[web_search]"}
	wire.SummedCacheWrites(resp.Usage, opt, "the Responses API", "30m", "12h")
	status, reason := wireStatus(resp.StopReason, resp.StopDetail)
	word := status // the detail is the incomplete reason where there is one, else the status
	if reason != "" {
		word = reason
	}
	writes = append(writes, wire.StopDetailWrites(resp, word)...)
	if stop, _ := stopOf(status, reason, resp.Parts); stop == resp.StopReason {
		writes = append(writes, "stop_reason")
	} else {
		opt.Lost("stop_reason", "stop_reason", "a Response object has no status for stop reason %s; it reads as %s", resp.StopReason, stop)
	}
	if responseMode(responseTier(resp.ServiceMode)) == resp.ServiceMode {
		writes = append(writes, "service_mode")
	}
	if u := resp.Usage; u != nil && u.Cost != nil && u.Cost.Currency == "credits" && number(json.RawMessage(u.Cost.Amount)) {
		writes = append(writes, "usage.cost")
	}
	if u := resp.Usage; u != nil && u.ToolUses["file_search"] == countItems(resp.Parts, "file_search_call") {
		// the count the decoder reads from the file_search_call items, which are written
		writes = append(writes, "usage.tool_uses[file_search]")
	}
	wire.Unwritten([]string{Name}, resp, opt, writes...)
}

// responseObject renders a Response object around its output items.
func (e *encoder) responseObject(r *neutral.Response, stop neutral.StopReason, detail string, u *neutral.Usage, items []json.RawMessage, opt wire.ResponseOptions) *wirejson.Builder {
	x := r.Extra.Of(Name)
	if r.Origin != Name {
		x = nil
	}
	var b wirejson.Builder
	b.Set("id", r.ID)
	b.Set("object", "response")
	status, reason := wireStatus(stop, detail)
	b.Set("status", status)
	if reason != "" {
		b.Set("incomplete_details", map[string]string{"reason": reason})
	} else {
		b.Set("incomplete_details", nil)
	}
	b.Set("model", r.Model)
	if items == nil {
		items = []json.RawMessage{}
	}
	b.Set("output", items)
	if _, ok := x["usage"]; !ok {
		if u != nil {
			b.Set("usage", encodeUsage(u, r.Origin == Name, opt))
		} else {
			b.Set("usage", nil)
		}
	}
	counted := x["@web_search_calls"] != nil && u != nil && u.ToolUses["web_search"] == countItems(r.Parts, "web_search_call")
	if tu := encodeToolUsage(u, sub(x, "tool_usage"), sub(x, "tool_usage.web_search"), counted); tu != nil {
		b.Set("tool_usage", tu)
	}
	if raw, ok := x["service_tier"]; !ok || responseMode(rawString(raw)) != r.ServiceMode {
		if r.ServiceMode != "" || ok {
			b.Set("service_tier", responseTier(r.ServiceMode))
		}
	}
	b.Merge(top(x))
	return &b
}

// DecodeUsage reads a usage object (response.usage) as the response and stream decoders do
// (wire.UsageDecoder). Responses states its service tier outside the usage object.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

// decodeUsage normalizes usage: input_tokens already counts cached tokens, and output_tokens reasoning.
// The counts are integers (https://platform.openai.com/docs/api-reference/responses/object, usage): a
// fraction, 5.0 too, is no count.
// Only the counts the neutral form holds are read as counts: other members, in the details objects or at
// the top, are kept as they came, whatever their values. A known count that is not one (a string, a
// fraction, a negative number) is left out and named in Unread, kept as it came, the others read; a
// details object that is not an object is unread itself. Only a usage that is not an object at all is an
// error.
func decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{}
	x := map[string]json.RawMessage{}
	// Reported: each count whose member is read (present, not null); a count that is not one is unread
	// (wire.ReadCount) and stays as it came, never a count of 0
	count := func(o wirejson.Object, member, name string, n *int, c neutral.UsageCount) bool {
		v, ok := o[member]
		if !ok || !wire.ReadCount(u, name, v, n, c) {
			return false
		}
		delete(o, member)
		return true
	}
	// details takes a details object; one that is not an object (nor null) is unread, kept as it came
	details := func(o wirejson.Object, member, name string) (wirejson.Object, bool) {
		d, ok := subObject(o, member)
		if v, has := o[member]; !ok && has && !jsonscan.IsNull(v) {
			u.AddUnread(name, v, neutral.UsageCount{}) // stands for no one count
		}
		return d, ok
	}
	count(o, "input_tokens", "input_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	count(o, "output_tokens", "output_tokens", &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	if d, ok := details(o, "input_tokens_details", "input_tokens_details"); ok {
		count(d, "cached_tokens", "input_tokens_details.cached_tokens", &u.CacheReadTokens, neutral.CountOf(neutral.UsageCacheReadTokens))
		if v, ok := d["cache_write_tokens"]; ok && !jsonscan.IsNull(v) {
			cacheWrites(u, d, v, x)
		}
		keepRest(d, "input_tokens_details", x, false)
	}
	if d, ok := details(o, "output_tokens_details", "output_tokens_details"); ok {
		count(d, "reasoning_tokens", "output_tokens_details.reasoning_tokens", &u.ReasoningTokens, neutral.CountOf(neutral.UsageReasoningTokens))
		keepRest(d, "output_tokens_details", x, false)
	}
	if raw, ok := o["cost"]; ok && string(raw) != "null" {
		if number(raw) {
			// OpenRouter adds the charge to usage, in credits
			u.Cost = &neutral.Cost{Amount: string(raw), Currency: "credits"}
			delete(o, "cost")
		} else {
			u.AddUnread("cost", raw, neutral.CountIn(neutral.UsageCost, "")) // a charge written otherwise is none; it stays as it came
		}
	}
	// total_tokens, the sum of input and output, is left to the encoder where it is that sum of counts
	// both read, and no count is unread (summed); otherwise it stays as it came
	var total int
	if raw, ok := o["total_tokens"]; ok && json.Unmarshal(raw, &total) == nil && summed(u) &&
		u.Reported.Has(neutral.UsageInputTokens|neutral.UsageOutputTokens) && total == u.InputTokens+u.OutputTokens {
		delete(o, "total_tokens")
	}
	for k, v := range o {
		x[k] = v
	}
	if len(x) > 0 {
		u.Extra = neutral.Extra{Name: x}
	}
	return u, nil
}

// cacheWrites reads input_tokens_details.cache_write_tokens (v, stated) and the writes by lifetime of
// cache_write_tokens_details (its ttl_*_tokens members; others stay as they came). The writes of no
// stated lifetime are the total less the lifetimes' (a count of 0 is a report). Where a count of them is
// unread, the writes read are those of the lifetimes read alone: the total, read or not, stays as it
// came, never split by a guess.
func cacheWrites(u *neutral.Usage, d wirejson.Object, v json.RawMessage, x map[string]json.RawMessage) {
	before := len(u.Unread)
	var cw int
	read := wire.ReadCount(u, "input_tokens_details.cache_write_tokens", v, &cw, neutral.CountIn(neutral.UsageCacheWrites, ""))
	var w map[string]int
	sum, byTTL := 0, false
	if dd, ok := subObject(d, "cache_write_tokens_details"); ok {
		byTTL = true
		for _, k := range sortedKeys(dd) {
			if !strings.HasPrefix(k, "ttl_") || !strings.HasSuffix(k, "_tokens") {
				continue
			}
			var n int
			if wire.ReadCountIn(u, "input_tokens_details.cache_write_tokens_details", k, dd[k], &n, neutral.CountIn(neutral.UsageCacheWrites, ttlName(k))) {
				if w == nil {
					w = map[string]int{}
				}
				w[ttlName(k)] += n
				sum += n
				delete(dd, k)
			}
		}
		keepRest(dd, "input_tokens_details.cache_write_tokens_details", x, false)
	} else if dv, has := d["cache_write_tokens_details"]; has && !jsonscan.IsNull(dv) {
		u.AddUnread("input_tokens_details.cache_write_tokens_details", dv, neutral.UsageCount{})
	}
	switch {
	case len(u.Unread) > before:
		// a count unread: the lifetimes read, the total kept as it came
		u.CacheWriteTokens = w
		return
	case read && cw < sum:
		// a total less than its lifetimes' writes leaves no count over: the lifetimes, the total as it came
		u.CacheWriteTokens = w
		return
	case w == nil:
		w = map[string]int{}
	}
	if cw != sum || !byTTL {
		// the writes of no stated lifetime (a count of 0 is a report)
		w[""] += cw - sum
	}
	u.CacheWriteTokens = w
	if read {
		delete(d, "cache_write_tokens")
	}
}

// ttlName is the catalog cache lifetime of a cache_write_tokens_details field.
func ttlName(field string) string {
	switch field {
	case "ttl_30m_tokens":
		return "30m"
	case "ttl_12h_tokens":
		return "12h"
	}
	return field
}

// encodeUsage writes the usage: each count it states (stated), none it does not. own: the usage is of an
// answer of this dialect, which has the members it has (it left the others out itself): no required
// member is reported unstated (requiredMembers), as for another dialect's. A count it could not
// read (Unread), and a details object that came as no object, are written as they came where they came
// in this dialect (kept in Extra), never as 0; total_tokens is the sum only of input and output both
// stated and read (summed), else as it came or left out.
func encodeUsage(u *neutral.Usage, own bool, opt wire.ResponseOptions) json.RawMessage {
	x := u.Extra.Of(Name)
	var b wirejson.Builder
	if u.States(neutral.CountOf(neutral.UsageInputTokens)) {
		b.Set("input_tokens", u.InputTokens)
	}
	xin := sub(x, "input_tokens_details")
	var in wirejson.Builder
	if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) {
		in.Set("cached_tokens", u.CacheReadTokens)
	}
	xdd := sub(x, "input_tokens_details.cache_write_tokens_details")
	if u.CacheWriteTokens != nil || len(xdd) > 0 {
		sum := 0
		var dd wirejson.Builder
		for _, k := range sortedIntKeys(u.CacheWriteTokens) {
			v := u.CacheWriteTokens[k]
			sum += v
			switch {
			case k == "30m":
				dd.Set("ttl_30m_tokens", v)
			case k == "12h":
				dd.Set("ttl_12h_tokens", v)
			case strings.HasPrefix(k, "ttl_"):
				dd.Set(k, v)
			}
		}
		// the total is the writes' sum unless it came kept as it was, or a write of it is not stated (the
		// lifetimes read are then not the total)
		if u.CacheWriteTokens != nil && xin["cache_write_tokens"] == nil && !unstatedWrites(u) {
			in.Set("cache_write_tokens", sum)
		}
		dd.Merge(xdd)
		if string(dd.Bytes()) != "{}" {
			in.Set("cache_write_tokens_details", &dd)
		}
	}
	in.Merge(xin)
	// written where it holds a member, or came without its count (as it came)
	if string(in.Bytes()) != "{}" {
		b.Set("input_tokens_details", &in)
	}
	if u.States(neutral.CountOf(neutral.UsageOutputTokens)) {
		b.Set("output_tokens", u.OutputTokens)
	}
	xout := sub(x, "output_tokens_details")
	var out wirejson.Builder
	if u.States(neutral.CountOf(neutral.UsageReasoningTokens)) {
		out.Set("reasoning_tokens", u.ReasoningTokens)
	}
	out.Merge(xout)
	if string(out.Bytes()) != "{}" {
		b.Set("output_tokens_details", &out)
	}
	if _, ok := x["total_tokens"]; !ok && summed(u) {
		b.Set("total_tokens", u.InputTokens+u.OutputTokens)
	}
	if c := u.Cost; c != nil && c.Currency == "credits" && number(json.RawMessage(c.Amount)) {
		b.Set("cost", json.RawMessage(c.Amount))
	}
	// the members kept: those not read, and the counts and details objects that could not be
	b.Merge(top(x))
	if !own {
		requiredMembers(&b, opt)
	}
	return b.Bytes()
}

// requiredUsage are the members of ResponseUsage the API's schema requires
// (https://github.com/openai/openai-openapi, components.schemas.ResponseUsage.required, checked
// 2026-11-22): input_tokens, input_tokens_details, output_tokens, output_tokens_details and total_tokens,
// integers but for the details objects, which require cached_tokens and reasoning_tokens (integers). The
// Response object does not require usage.
var requiredUsage = [...]string{"input_tokens", "input_tokens_details", "output_tokens", "output_tokens_details", "total_tokens"}

// requiredMembers reports each required member of another dialect's usage written in b (requiredUsage)
// that it does not have as unstated (wire.UsageUnstated); the details objects' required counts too where
// the object is written.
func requiredMembers(b *wirejson.Builder, opt wire.ResponseOptions) {
	for _, m := range requiredUsage {
		raw, ok := b.Get(m)
		if !ok {
			_ = wire.UsageUnstated(opt, "usage."+m) // a whole answer is refused from the Diag
			continue
		}
		count := ""
		switch m {
		case "input_tokens_details":
			count = "cached_tokens"
		case "output_tokens_details":
			count = "reasoning_tokens"
		}
		if count == "" || len(raw) == 0 || raw[0] != '{' {
			continue // a details object that came as no object is written as it came
		}
		if _, ok := jsonscan.Find(raw, count); !ok {
			_ = wire.UsageUnstated(opt, "usage."+m+"."+count)
		}
	}
}

// unstatedWrites reports whether a cache write count of the usage is unstated (neutral.Usage.Unstated):
// the total of cache writes is then not known.
func unstatedWrites(u *neutral.Usage) bool {
	for _, c := range u.Unread {
		if c.Count.Map == neutral.UsageCacheWrites && u.Unstated(c.Count) {
			return true
		}
	}
	return false
}

// summed reports whether total_tokens, input plus output, can be written: both are stated, and the usage
// has no count that could not be read (no total is made where any is).
func summed(u *neutral.Usage) bool {
	return len(u.Unread) == 0 && u.States(neutral.CountOf(neutral.UsageInputTokens)) && u.States(neutral.CountOf(neutral.UsageOutputTokens))
}

// unreadSearches records num_requests, v, unread (the web searches not counted). The usage's total, which
// the decoder leaves to the encoder where it is the sum of the counts (summed), is kept as it came
// (u.Raw's): with a count unread, the encoder makes none.
func unreadSearches(u *neutral.Usage, v []byte) {
	u.AddUnread(numRequests, v, webSearches)
	x := u.Extra.Of(Name)
	if t, ok := jsonscan.Find(u.Raw, "total_tokens"); ok && x["total_tokens"] == nil {
		x = maps.Clone(x)
		if x == nil {
			x = map[string]json.RawMessage{}
		}
		x["total_tokens"] = t
		e := maps.Clone(u.Extra)
		if e == nil {
			e = neutral.Extra{}
		}
		e[Name] = x
		u.Extra = e
	}
}

// number reports whether a JSON value is a number.
func number(raw json.RawMessage) bool {
	var n json.Number
	return len(raw) > 0 && raw[0] != '"' && json.Unmarshal(raw, &n) == nil && n != ""
}

// encodeToolUsage renders the response's tool_usage: billed web searches (unless counted holds: the
// count is the response's web_search_call items, which say it already), and what else came.
func encodeToolUsage(u *neutral.Usage, x, wx map[string]json.RawMessage, counted bool) *wirejson.Builder {
	n, ok := 0, false
	if u != nil && !counted {
		n, ok = u.ToolUses["web_search"]
	}
	if !ok && len(x) == 0 && len(wx) == 0 {
		return nil
	}
	var b wirejson.Builder
	if ok || len(wx) > 0 {
		var ws wirejson.Builder
		if ok {
			ws.Set("num_requests", n)
		}
		ws.Merge(wx)
		b.Set("web_search", &ws)
	}
	b.Merge(x)
	return &b
}

// ---------------------------------------------------------------- errors

// errorKinds are the documented error types, where the HTTP status does not say more.
var errorKinds = map[string]neutral.ErrorKind{
	"invalid_request_error": neutral.ErrInvalidRequest, "rate_limit_error": neutral.ErrRateLimit,
	"insufficient_quota": neutral.ErrRateLimit, "service_unavailable_error": neutral.ErrOverloaded,
	"server_error": neutral.ErrServer, "rate_limit_exceeded": neutral.ErrRateLimit,
	"server_is_overloaded": neutral.ErrOverloaded,
}

// DecodeError reads {"error": {message, type, param, code}} (internal/apierror: the codes and metadata
// OpenAI and OpenRouter document classify it; the headers give the retry delay). The status is the finer
// classification: OpenAI types are coarse (a 404 is an invalid_request_error).
func (codec) DecodeError(wr *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, wr)
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}

// ---------------------------------------------------------------- helpers

// take decodes a field into v and removes it. A null field, or one that does not decode into v, stays
// in the object (for Extra) and take reports false.
func take(o wirejson.Object, name string, v any) bool {
	raw, ok := o[name]
	if !ok || string(raw) == "null" {
		return false
	}
	if json.Unmarshal(raw, v) != nil {
		return false
	}
	delete(o, name)
	return true
}

// str takes a string field; "" when absent, null or not a string.
func str(o wirejson.Object, name string) string {
	var s string
	take(o, name, &s)
	return s
}

// subObject takes a field that is a JSON object; a null or non-object field stays.
func subObject(o wirejson.Object, name string) (wirejson.Object, bool) {
	raw, ok := o[name]
	if !ok || len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	so, err := wirejson.Parse(raw)
	if err != nil {
		return nil, false
	}
	delete(o, name)
	return so, true
}

// keepRest keeps a sub-object's fields left over as Extra keys "prefix.field"; with whole, an empty
// object is kept too (as "prefix"), so that it comes back.
func keepRest(o wirejson.Object, prefix string, x map[string]json.RawMessage, whole bool) {
	if len(o) == 0 {
		if whole {
			x[prefix] = json.RawMessage("{}")
		}
		return
	}
	for k, v := range o {
		x[prefix+"."+k] = v
	}
}

// top returns the Extra keys that are top-level fields.
func top(x map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range x {
		if !strings.ContainsAny(k, ".@") {
			out[k] = v
		}
	}
	return out
}

// sub returns the Extra keys that are fields of the sub-object prefix, by field name. A whole
// sub-object kept as prefix itself is not included (top or the caller merges it).
func sub(x map[string]json.RawMessage, prefix string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range x {
		if rest, ok := strings.CutPrefix(k, prefix+"."); ok && !strings.Contains(rest, ".") {
			out[rest] = v
		}
	}
	return out
}

func rawString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedIntKeys(m map[string]int) []string { return sortedKeys(m) }

func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return newStreamDecoder(r, sc.Buffers())
}
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	return wire.ReportLost(lossKey, newStreamEncoder(w), opt, codec{}.EncodeResponse)
}

// ReadMeta reads the rate-limit headers OpenAI documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenAI(h)
	return m
}

// SessionPlaces: a request may carry prompt_cache_key, which Codex sets to its conversation id.
func (codec) SessionPlaces() wire.SessionPlaces { return wire.SessionPlaces{CacheKey: true} }

// lossKey is the key of what this dialect's stream encoder loses (wire.ReportLost): it reads no option to decide.
var lossKey = wire.LossKey(Name)
