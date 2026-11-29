// Package anthropic is the codec of the Anthropic Messages API (anthropic.messages): POST v1/messages
// relative to the base URL https://api.anthropic.com, its server-sent event stream, and its errors.
// Sources (checked 2026-11-18): https://platform.claude.com/docs/en/api/messages ,
// https://platform.claude.com/docs/en/api/errors .
package anthropic

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "anthropic.messages"

// version is the anthropic-version header to send: the caller's, else Version.
func version(v string) string {
	if v != "" {
		return v
	}
	return Version
}

// Version is the anthropic-version header the encoder sends by default.
const Version = "2023-06-01"

type codec struct{}

// Messages is the Anthropic Messages API (anthropic.messages).
var Messages = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

func (codec) RequestIDHeader() string { return "request-id" }

func (codec) Name() string { return Name }

// ---------------------------------------------------------------- requests

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r.MaxOutputTokens == nil {
		return nil, fmt.Errorf("max_output_tokens: the Messages API requires max_tokens")
	}
	e := &encoder{freeform: freeformCalls(r.Messages)}
	headers := wire.FeatureHeaders(Name, r, opt, nil)
	m := opt.Model
	var b wirejson.Builder
	b.Set("model", r.Model)
	b.Set("max_tokens", *r.MaxOutputTokens)
	if len(r.System) > 0 {
		c, err := e.content(indexed("system"), r.System, true)
		if err != nil {
			return nil, err
		}
		b.Set("system", c)
	}
	msgs, err := e.messages(r.Messages)
	if err != nil {
		return nil, err
	}
	b.Set("messages", msgs)
	if len(r.Tools) > 0 {
		tools := []json.RawMessage{}
		for i, t := range r.Tools {
			tb, err := e.tool(fmt.Sprintf("tools[%d]", i), t, m)
			if err != nil {
				return nil, err
			}
			if tb != nil {
				tools = append(tools, tb)
			}
		}
		b.Set("tools", tools)
	}
	if tc := toolChoice(r); tc != nil {
		b.Set("tool_choice", tc)
	}
	thinking, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	var oc wirejson.Builder
	if r.Output != nil {
		switch r.Output.Type {
		case "json_schema":
			oc.Set("format", map[string]any{"type": "json_schema", "schema": r.Output.Schema})
		}
	}
	if oc.Bytes() != nil && string(oc.Bytes()) != "{}" {
		b.Set("output_config", &oc)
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
	if len(r.Stop) > 0 {
		b.Set("stop_sequences", r.Stop)
	}
	if r.User != "" {
		b.Set("metadata", map[string]string{"user_id": r.User})
	}
	switch r.ServiceMode {
	case "":
	case "fast":
		b.Set("speed", "fast")
	default:
		if sel, ok := wire.ModeSelect(opt.Model, r.ServiceMode); ok && sel.PerRequest() {
			for _, k := range wire.FieldOrder(sel.Fields) {
				b.SetPath(k, sel.Fields[k])
			}
			if sel.Header != nil {
				headers = append(headers, *sel.Header)
			}
		}
	}
	if r.InferenceGeo != "" {
		b.Set("inference_geo", r.InferenceGeo)
	}
	if r.Stream {
		b.Set("stream", true)
	}
	b.Merge(r.Extra.Of(Name))
	for _, f := range thinking {
		b.SetPath(f.Path, f.Value)
	}
	w := wire.WithHeaders(&wire.Outbound{Method: "POST", Path: "v1/messages",
		Headers: http.Header{VersionHeader: {version(opt.APIVersion)}, wire.HeaderContentType: {"application/json"}},
		Body:    body.Bytes(b.Bytes())}, headers)
	return w, nil
}

// messages renders the conversation: tool messages become user messages, merged with an adjacent user
// message as the API expects tool results.
func (e *encoder) messages(ms []neutral.Message) ([]json.RawMessage, error) {
	type turn struct {
		role  string
		parts []neutral.Part
		paths []string
		from  []int
		extra map[string]json.RawMessage
	}
	var turns []turn
	for i, m := range ms {
		role := string(m.Role)
		if m.Role == neutral.RoleTool {
			role = "user"
		}
		if n := len(turns); n > 0 && role == "user" && turns[n-1].role == "user" &&
			(m.Role == neutral.RoleTool || ms[turns[n-1].from[len(turns[n-1].from)-1]].Role == neutral.RoleTool) {
			turns[n-1].parts = append(turns[n-1].parts, m.Parts...)
			for j := range m.Parts {
				turns[n-1].paths = append(turns[n-1].paths, fmt.Sprintf("messages[%d].parts[%d]", i, j))
			}
			turns[n-1].from = append(turns[n-1].from, i)
			continue
		}
		t := turn{role: role, parts: m.Parts, from: []int{i}, extra: m.Extra.Of(Name)}
		for j := range m.Parts {
			t.paths = append(t.paths, fmt.Sprintf("messages[%d].parts[%d]", i, j))
		}
		turns = append(turns, t)
	}
	out := make([]json.RawMessage, 0, len(turns))
	for _, t := range turns {
		paths := t.paths
		c, err := e.content(func(j int) string { return paths[j] }, t.parts, true)
		if err != nil {
			return nil, err
		}
		var b wirejson.Builder
		b.Set("role", t.role)
		b.Set("content", c)
		b.Merge(t.extra)
		out = append(out, b.Bytes())
	}
	return out, nil
}

// builtinNames are the tool names the API expects for built-in tools, where not the tool type without its
// date (code_execution_20250825 is named code_execution, bash_20250124 bash).
var builtinNames = map[string]string{"text_editor": "str_replace_based_edit_tool"}

var dated = regexp.MustCompile(`_[0-9]{8}$`)

// builtinName is the name the Messages API (and Claude on Bedrock, in any body) expects for a built-in
// tool of a type.
func builtinName(builtin, typ string) string {
	if n, ok := builtinNames[builtin]; ok {
		return n
	}
	if typ != "" {
		return dated.ReplaceAllString(typ, "")
	}
	return builtin
}

func (e *encoder) tool(path string, t neutral.Tool, m *catalog.Model) (json.RawMessage, error) {
	if raw, ok := t.Raw[Name]; ok {
		return raw, nil
	} else if t.Raw != nil || t.Freeform {
		return nil, nil // CheckRequest reports it
	}
	var b wirejson.Builder
	if t.Builtin != "" {
		var cfg map[string]json.RawMessage
		if raw := t.Config[Name]; raw != nil {
			if err := json.Unmarshal(raw, &cfg); err != nil {
				return nil, fmt.Errorf("%s: config: %w", path, err)
			}
		}
		var typ string
		if raw, ok := cfg["type"]; ok {
			_ = json.Unmarshal(raw, &typ)
		} else {
			var bt catalog.BuiltinTool
			ok := false
			if m != nil {
				bt, ok = m.Tools.BuiltinFor(t.Builtin, t.Client)
			}
			if !ok || len(bt.Types) == 0 {
				return nil, nil // CheckRequest reports it
			}
			typ = bt.Types[len(bt.Types)-1]
			b.Set("type", typ)
		}
		if _, ok := cfg["name"]; !ok && !strings.HasPrefix(typ, "mcp_toolset") { // an MCP toolset names its server instead
			name := t.Name
			if name == "" {
				name = builtinName(t.Builtin, typ)
			}
			b.Set("name", name)
		}
		for _, k := range sortedKeys(cfg) {
			b.Set(k, cfg[k])
		}
	} else {
		b.Set("name", t.Name)
		if t.Description != "" {
			b.Set("description", t.Description)
		}
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object"}`)
		}
		b.Set("input_schema", params)
		if t.Strict != nil {
			b.Set("strict", *t.Strict)
		}
	}
	if c := encodeCache(t.Cache); c != nil {
		b.Set("cache_control", c)
	}
	b.Merge(t.Extra.Of(Name))
	return b.Bytes(), nil
}

func toolChoice(r *neutral.Request) map[string]any {
	var tc map[string]any
	if c := r.ToolChoice; c != nil {
		switch c.Mode {
		case neutral.ToolAuto:
			tc = map[string]any{"type": "auto"}
		case neutral.ToolNone:
			tc = map[string]any{"type": "none"}
		case neutral.ToolRequired:
			tc = map[string]any{"type": "any"}
		case neutral.ToolNamed:
			tc = map[string]any{"type": "tool", "name": c.Name}
		}
	}
	if r.ParallelToolCalls != nil && !*r.ParallelToolCalls {
		if tc == nil {
			tc = map[string]any{"type": "auto"}
		}
		tc["disable_parallel_tool_use"] = true
	}
	return tc
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.Request{Model: o.String("model"), Thinking: wire.DecodeThinking(Name, "", o)}
	var n int
	if ok, _ := o.Take("max_tokens", &n); ok {
		r.MaxOutputTokens = &n
	}
	if raw, ok := o.TakeRaw("system"); ok {
		if r.System, err = decodeContent(raw); err != nil {
			return nil, fmt.Errorf("system: %w", err)
		}
	}
	var msgs []json.RawMessage
	if _, err := o.Take("messages", &msgs); err != nil {
		return nil, err
	}
	for i, raw := range msgs {
		ms, err := decodeMessage(raw)
		if err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		r.Messages = append(r.Messages, ms...)
	}
	var tools []json.RawMessage
	if _, err := o.Take("tools", &tools); err != nil {
		return nil, err
	}
	for i, raw := range tools {
		t, err := decodeTool(raw)
		if err != nil {
			return nil, fmt.Errorf("tools[%d]: %w", i, err)
		}
		r.Tools = append(r.Tools, t)
	}
	if raw, ok := o.TakeRaw("tool_choice"); ok {
		tc, err := wirejson.Parse(raw)
		if err != nil {
			return nil, err
		}
		switch tc.String("type") {
		case "auto":
			r.ToolChoice = &neutral.ToolChoice{Mode: neutral.ToolAuto}
		case "none":
			r.ToolChoice = &neutral.ToolChoice{Mode: neutral.ToolNone}
		case "any":
			r.ToolChoice = &neutral.ToolChoice{Mode: neutral.ToolRequired}
		case "tool":
			r.ToolChoice = &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: tc.String("name")}
		}
		var dis bool
		if ok, _ := tc.Take("disable_parallel_tool_use", &dis); ok && dis {
			f := false
			r.ParallelToolCalls = &f
		}
		if tc.Rest() != nil || (r.ToolChoice == nil && r.ParallelToolCalls == nil) {
			// a shape this package does not model: keep it whole
			r.ToolChoice, r.ParallelToolCalls = nil, nil
			o["tool_choice"] = raw
		}
	}
	if raw, ok := o.TakeRaw("output_config"); ok {
		oc, err := wirejson.Parse(raw)
		if err != nil {
			return nil, err
		}
		var format *neutral.OutputFormat
		if fr, ok := oc.TakeRaw("format"); ok {
			fo, err := wirejson.Parse(fr)
			if err != nil {
				return nil, err
			}
			if fo.String("type") == "json_schema" {
				schema, _ := fo.TakeRaw("schema")
				if fo.Rest() == nil {
					format = &neutral.OutputFormat{Type: "json_schema", Schema: schema}
				}
			}
			if format == nil {
				oc["format"] = fr
			}
		}
		if oc.Rest() != nil {
			o["output_config"] = raw // a shape this package does not model: keep it whole
		} else {
			r.Output = format
		}
	}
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
	_, _ = o.Take("stop_sequences", &r.Stop)
	if raw, ok := o.TakeRaw("metadata"); ok {
		md, err := wirejson.Parse(raw)
		if err != nil {
			return nil, err
		}
		r.User = md.String("user_id")
		if md.Rest() != nil {
			o["metadata"] = raw
			r.User = ""
		}
	}
	if s := o.String("speed"); s == "fast" {
		r.ServiceMode = "fast"
	} else if s != "" {
		r.Extra.Set(Name, "speed", mustJSON(s))
	}
	r.InferenceGeo = o.String("inference_geo")
	_, _ = o.Take("stream", &r.Stream)
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

// DecodeMessages reads MessageParams given one by one as DecodeRequest reads its messages list
// (wire.MessagesDecoder).
func (codec) DecodeMessages(raw []json.RawMessage, _, _ int) (*wire.Messages, error) {
	out := &wire.Messages{}
	for i, r := range raw {
		ms, err := decodeMessage(r)
		if err != nil {
			return nil, fmt.Errorf("[%d]: %w", i, err)
		}
		for _, m := range ms {
			from := make([]int, len(m.Parts))
			for j := range from {
				from[j] = i
			}
			out.Messages = append(out.Messages, m)
			out.From = append(out.From, from)
		}
	}
	return out, nil
}

// EncodeMessages renders messages as the MessageParams of a request's messages list, after the checks
// CheckRequest makes of them (the issues and notes about messages; wire.MessagesEncoder).
func (c codec) EncodeMessages(ms []neutral.Message, opt wire.EncodeOptions, d *wire.Diagnosis) ([]json.RawMessage, error) {
	var all wire.Diagnosis
	n := 1 // a request's own fields are not the messages': max_tokens is not asked for
	c.CheckRequest(&neutral.Request{Messages: ms, MaxOutputTokens: &n}, opt, &all)
	for _, is := range all.Issues {
		if strings.HasPrefix(is.Path, "messages[") {
			d.Add(is)
		}
	}
	for _, nt := range all.Notes {
		if strings.HasPrefix(nt.Path, "messages[") {
			d.Notes = append(d.Notes, nt)
		}
	}
	e := &encoder{freeform: freeformCalls(ms)}
	return e.messages(ms)
}

// decodeMessage reads one message; a user message holding tool results splits into a tool message for
// the results and user messages for the rest, in order.
func decodeMessage(raw json.RawMessage) ([]neutral.Message, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	role := neutral.Role(o.String("role"))
	content, _ := o.TakeRaw("content")
	parts, err := decodeContent(content)
	if err != nil {
		return nil, err
	}
	extra := o.Rest()
	if role != neutral.RoleUser {
		m := neutral.Message{Role: role, Parts: parts}
		if extra != nil {
			m.Extra = neutral.Extra{Name: extra}
		}
		return []neutral.Message{m}, nil
	}
	var out []neutral.Message
	for _, p := range parts {
		want := neutral.RoleUser
		if p.Type == neutral.PartToolResult {
			want = neutral.RoleTool
		}
		if n := len(out); n > 0 && out[n-1].Role == want {
			out[n-1].Parts = append(out[n-1].Parts, p)
		} else {
			out = append(out, neutral.Message{Role: want, Parts: []neutral.Part{p}})
		}
	}
	if len(out) == 0 {
		out = []neutral.Message{{Role: role, Parts: []neutral.Part{}}}
	}
	if extra != nil {
		out[0].Extra = neutral.Extra{Name: extra}
	}
	return out, nil
}

func decodeTool(raw json.RawMessage) (neutral.Tool, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Tool{}, err
	}
	typ := ""
	if r, ok := o["type"]; ok {
		_ = json.Unmarshal(r, &typ)
	}
	if typ == "" || typ == "custom" {
		delete(o, "type")
		t := neutral.Tool{Name: o.String("name"), Description: o.String("description")}
		t.Parameters, _ = o.TakeRaw("input_schema")
		var s bool
		if ok, _ := o.Take("strict", &s); ok {
			t.Strict = &s
		}
		var cc *cacheControl
		if ok, _ := o.Take("cache_control", &cc); ok {
			t.Cache = cc.neutral()
		}
		if typ == "custom" {
			o["type"] = mustJSON("custom")
		}
		if rest := o.Rest(); rest != nil {
			t.Extra = neutral.Extra{Name: rest}
		}
		return t, nil
	}
	if name, client, ok := builtinByType(typ); ok {
		var cc *cacheControl
		t := neutral.Tool{Builtin: name, Client: client}
		if ok, _ := o.Take("cache_control", &cc); ok {
			t.Cache = cc.neutral()
		}
		cfg, _ := json.Marshal(map[string]json.RawMessage(o))
		t.Config = map[string]json.RawMessage{Name: cfg}
		return t, nil
	}
	return neutral.Tool{Raw: map[string]json.RawMessage{Name: append(json.RawMessage(nil), raw...)}}, nil
}

// builtinByType finds the neutral name of a tool type in the registry's Messages API tool types, and whether
// the client runs it.
func builtinByType(typ string) (string, bool, bool) {
	t, ok := catalog.Vocabulary().ToolType(Name, typ)
	return t.Tool, t.Runs == "client", ok
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	return peek.Body(w.Body, true)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, true)
}

// ---------------------------------------------------------------- responses

var stopReasons = map[string]neutral.StopReason{
	"end_turn": neutral.StopEnd, "max_tokens": neutral.StopMaxTokens, "stop_sequence": neutral.StopSequence,
	"tool_use": neutral.StopToolCall, "pause_turn": neutral.StopPause, "refusal": neutral.StopRefusal,
	"model_context_window_exceeded": neutral.StopContextFull,
}

func stopReason(s string) neutral.StopReason {
	if r, ok := stopReasons[s]; ok {
		return r
	}
	if s == "" {
		return ""
	}
	return neutral.StopOther
}

// wireStop is the stop_reason a stop is written as: the dialect's own word where the stop came from it
// (detail), else the word for the stop. A content filter is written "refusal", which the API returns when
// "Safety classifiers" decline a request ("Claude declined to generate a response",
// https://platform.claude.com/docs/en/build-with-claude/handling-stop-reasons, checked 2026-11-22): the
// nearest stop it has, though it reads back as a refusal (EncodeResponse reports it lost). Any other stop
// it has no word for is written "end_turn", reported alike.
func wireStop(r neutral.StopReason, detail string) string {
	if detail != "" && stopReason(detail) == r {
		return detail
	}
	for k, v := range stopReasons {
		if v == r {
			return k
		}
	}
	if r == neutral.StopContentFilter {
		return "refusal"
	}
	return "end_turn"
}

func (codec) DecodeResponse(wr *wire.Response) (*neutral.Response, error) {
	body := wr.Body
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, err
	}
	if t := o.String("type"); t == "error" {
		return nil, fmt.Errorf("the body is an error: %s", body)
	}
	_ = o.String("role")
	r := &neutral.Response{ID: o.String("id"), Model: o.String("model"), Origin: Name}
	content, _ := o.TakeRaw("content")
	if r.Parts, err = decodeContent(content); err != nil {
		return nil, err
	}
	sr := o.String("stop_reason")
	r.StopReason, r.StopDetail = stopReason(sr), sr
	r.StopSequence = o.String("stop_sequence")
	if raw, ok := o.TakeRaw("usage"); ok {
		u, mode, err := decodeUsage(raw)
		if err != nil {
			return nil, err
		}
		if u != nil {
			u.Raw = raw
		}
		r.Usage, r.ServiceMode = u, mode
	}
	if rest := o.Rest(); rest != nil {
		r.Extra = neutral.Extra{Name: rest}
	}
	return r, nil
}

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder); mode is
// what its service_tier and speed say.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) { return decodeUsage(raw) }

// decodeUsage normalizes usage: the API's input_tokens leaves out cache reads and writes. Only the
// counts the neutral form holds are read as counts (https://platform.claude.com/docs/en/api/messages/create,
// Usage): input_tokens, output_tokens, cache_creation_input_tokens, cache_read_input_tokens,
// cache_creation's ephemeral_5m_input_tokens and ephemeral_1h_input_tokens, output_tokens_details'
// thinking_tokens, server_tool_use's web_search_requests and web_fetch_requests. Other members, at the
// top or in those objects, are kept as they came, whatever their values. A known count that is not one
// (a string, a fraction, a negative number), or one of those objects that is not an object, is left out
// and named in Unread, kept as it came, the others read; only a usage that cannot be read at all (not an
// object, not JSON) is an error. The docs type every count an integer, so a fraction (5.0 too) is no count.
func decodeUsage(raw json.RawMessage) (*neutral.Usage, string, error) {
	// one pass over the object: the counts, the cache writes by lifetime, the server tools, the mode;
	// members not read are kept (service_tier and speed are read and kept)
	u := &neutral.Usage{InputSplit: true}
	var in, cw, cr int
	cwStated := false // cache_creation_input_tokens is stated (a count of 0 is a report)
	var byTTL, stu, cwRaw []byte
	var rest map[string]json.RawMessage
	mode := ""
	it := jsonscan.Open(raw)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		v := json.RawMessage(raw[m.Start:m.End:m.End])
		switch {
		case m.Is("input_tokens"):
			readCount(u, &rest, "input_tokens", v, &in, neutral.CountOf(neutral.UsageInputTokens))
		case m.Is("output_tokens"):
			readCount(u, &rest, "output_tokens", v, &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
		case m.Is("cache_creation_input_tokens"):
			// a stated count of 0 is a report: CacheWriteTokens then holds it; unread, it stands for the
			// writes of no lifetime stated apart (the "" key, which the total gives)
			cwStated = readCount(u, &rest, "cache_creation_input_tokens", v, &cw, neutral.CountIn(neutral.UsageCacheWrites, ""))
			cwRaw = v
		case m.Is("cache_read_input_tokens"):
			readCount(u, &rest, "cache_read_input_tokens", v, &cr, neutral.CountOf(neutral.UsageCacheReadTokens))
		case m.Is("output_tokens_details") && !jsonscan.IsNull(v):
			// thinking_tokens, "output tokens the model generated as internal reasoning", of output_tokens
			// (https://platform.claude.com/docs/en/api/messages/create, Usage.output_tokens_details); the
			// details' other members are kept
			var n [1]int
			var stated [1]bool
			others, isObj := countsOf(u, "output_tokens_details", v, thinkingKeys, thinkingCounts, n[:], stated[:])
			if stated[0] {
				u.ReasoningTokens = n[0]
				u.Reported |= neutral.UsageReasoningTokens
			}
			switch {
			case !isObj:
				keepRaw(&rest, m.Name(), v)
			case others != nil:
				keepRaw(&rest, m.Name(), mustJSON(others))
			}
		case m.Is("cache_creation") && !jsonscan.IsNull(v):
			byTTL = v
		case m.Is("server_tool_use") && !jsonscan.IsNull(v):
			stu = v
		case m.Is("cache_creation"), m.Is("server_tool_use"):
		default:
			if m.Is("service_tier") {
				if s, _ := jsonscan.String(v); s == "batch" || s == "priority" {
					mode = s
				}
			}
			if m.Is("speed") {
				if s, _ := jsonscan.String(v); s == "fast" {
					mode = "fast"
				}
			}
			keepRaw(&rest, m.Name(), v)
		}
	}
	if err := it.Err(); err != nil {
		var probe map[string]json.RawMessage
		if jerr := json.Unmarshal(raw, &probe); jerr != nil {
			return nil, "", jerr // the decoder's own words for the syntax error
		}
		return nil, "", err
	}
	// cache writes by lifetime: the lifetimes cache_creation states, and what cache_creation_input_tokens,
	// their total, leaves over them under no lifetime (""); a total that could not be read leaves nothing
	// over (the lifetimes stated are the cache writes known)
	if byTTL != nil {
		var n [2]int
		var stated [2]bool
		others, isObj := countsOf(u, "cache_creation", byTTL, ttlKeys, ttlCounts, n[:], stated[:])
		sum := 0
		for i, ttl := range [...]string{"5m", "1h"} {
			if stated[i] {
				if u.CacheWriteTokens == nil {
					u.CacheWriteTokens = map[string]int{}
				}
				u.CacheWriteTokens[ttl] = n[i]
				sum += n[i]
			}
		}
		switch {
		case cwStated && cw < sum:
			// a total below its lifetimes leaves nothing over: the lifetimes are read, the total kept as
			// it came (written again so)
			keepRaw(&rest, "cache_creation_input_tokens", cwRaw)
		case cwStated && (u.CacheWriteTokens == nil || sum != cw || unstatedWrites(u)):
			// what the total leaves over the lifetimes, 0 too where a lifetime is unread (the total is
			// stated all the same)
			if u.CacheWriteTokens == nil {
				u.CacheWriteTokens = map[string]int{}
			}
			u.CacheWriteTokens[""] += cw - sum
		}
		switch {
		case !isObj:
			keepRaw(&rest, "cache_creation", byTTL)
		case others != nil:
			keepRaw(&rest, "cache_creation", mustJSON(others))
		}
	} else if cwStated {
		u.CacheWriteTokens = map[string]int{"": cw}
	}
	// InputTokens is the sum of input_tokens and the cache counts; it is reported where input_tokens,
	// the base member, is (a cache count left out is none)
	u.CacheReadTokens = cr
	u.InputTokens = in + cr
	for _, v := range u.CacheWriteTokens {
		u.InputTokens += v
	}
	if stu != nil {
		var n [2]int
		var stated [2]bool
		others, isObj := countsOf(u, "server_tool_use", stu, toolKeys, toolCounts, n[:], stated[:])
		for i, meter := range [...]string{"web_search", "web_fetch"} {
			if stated[i] {
				if u.ToolUses == nil {
					u.ToolUses = map[string]int{}
				}
				u.ToolUses[meter] = n[i]
			}
		}
		switch {
		case !isObj:
			keepRaw(&rest, "server_tool_use", stu)
		case others != nil:
			keepRaw(&rest, "server_tool_use", mustJSON(others))
		}
	}
	if rest != nil {
		u.Extra = neutral.Extra{Name: rest}
	}
	return u, mode, nil
}

// requiredMember is a member a usage object's schema requires, and whether it may be null.
type requiredMember struct {
	name     string
	nullable bool
}

// The usage objects' members, as https://platform.claude.com/docs/en/api/messages/create gives them
// (checked 2026-11-22). Usage, a message's (the answer's, message_start's): every member is required;
// input_tokens and output_tokens are numbers; cache_creation, cache_creation_input_tokens,
// cache_read_input_tokens, inference_geo, output_tokens_details, server_tool_use, service_tier and speed
// may be null. MessageDeltaUsage, message_delta's: cache_creation_input_tokens, cache_read_input_tokens,
// input_tokens, output_tokens_details and server_tool_use, which may be null, and output_tokens, a
// number; it has no other member. The counts of cache_creation, output_tokens_details and
// server_tool_use are numbers.
var (
	messageUsage = [...]requiredMember{{"input_tokens", false}, {"output_tokens", false}, {"cache_creation_input_tokens", true},
		{"cache_read_input_tokens", true}, {"cache_creation", true}, {"output_tokens_details", true}, {"server_tool_use", true},
		{"inference_geo", true}, {"service_tier", true}, {"speed", true}}
	deltaUsage = [...]requiredMember{{"input_tokens", true}, {"output_tokens", false}, {"cache_creation_input_tokens", true},
		{"cache_read_input_tokens", true}, {"output_tokens_details", true}, {"server_tool_use", true}}
)

// deltaMember reports whether k is a member of MessageDeltaUsage (deltaUsage).
func deltaMember(k string) bool {
	for _, m := range deltaUsage {
		if m.name == k {
			return true
		}
	}
	return false
}

// The counts of the usage's objects the neutral form holds, in the order countsOf reads them, and the
// counts of the usage each stands for.
var (
	thinkingKeys   = []string{"thinking_tokens"}
	thinkingCounts = []neutral.UsageCount{neutral.CountOf(neutral.UsageReasoningTokens)}
	ttlKeys        = []string{"ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens"}
	ttlCounts      = []neutral.UsageCount{neutral.CountIn(neutral.UsageCacheWrites, "5m"), neutral.CountIn(neutral.UsageCacheWrites, "1h")}
	toolKeys       = []string{"web_search_requests", "web_fetch_requests"}
	toolCounts     = []neutral.UsageCount{neutral.CountIn(neutral.UsageToolUses, "web_search"), neutral.CountIn(neutral.UsageToolUses, "web_fetch")}
)

// readCount reads a count member of the usage (wire.ReadCount), name its key, and reports whether it was
// stated; one that is no count is unread and kept in rest as it came.
func readCount(u *neutral.Usage, rest *map[string]json.RawMessage, name string, v []byte, n *int, c neutral.UsageCount) bool {
	if wire.ReadCount(u, name, v, n, c) {
		return true
	}
	if !jsonscan.IsNull(v) {
		keepRaw(rest, name, v)
	}
	return false
}

// countsOf reads an object of the usage, v named obj, whose members keys are counts: the count of
// keys[i] into n[i], stated[i] where it is stated (null states none). A count that is no count is unread
// (obj.key, standing for counts[i]); it, and the members that are not keys, are returned as they came, nil where there are none.
// A v that is not an object holds no count that can be read: it is unread itself, and isObj is false.
func countsOf(u *neutral.Usage, obj string, v []byte, keys []string, counts []neutral.UsageCount, n []int, stated []bool) (others map[string]json.RawMessage, isObj bool) {
	if v[0] != '{' {
		u.AddUnread(obj, v, neutral.UsageCount{}) // no one count: the object's counts are none of them read
		return nil, false
	}
	it := jsonscan.Open(v)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		val := json.RawMessage(v[m.Start:m.End:m.End])
		i := 0
		for i < len(keys) && !m.Is(keys[i]) {
			i++
		}
		if i < len(keys) {
			if wire.ReadCountIn(u, obj, keys[i], val, &n[i], counts[i]) {
				stated[i] = true
				continue
			}
			if !jsonscan.IsNull(val) {
				stated[i] = false // unread, the last of a member named twice
			}
		}
		keepRaw(&others, m.Name(), val)
	}
	if it.Err() != nil {
		for i := range stated {
			stated[i] = false
		}
		u.AddUnread(obj, v, neutral.UsageCount{})
		return nil, false
	}
	return others, true
}

// keepRaw keeps a member in rest.
func keepRaw(rest *map[string]json.RawMessage, k string, v json.RawMessage) {
	if *rest == nil {
		*rest = map[string]json.RawMessage{}
	}
	(*rest)[k] = v
}

// unstatedWrites reports whether a cache write count of the usage is unstated (neutral.Usage.Unstated):
// the total of cache writes is then not known.
func unstatedWrites(u *neutral.Usage) bool {
	for _, x := range u.Unread {
		if x.Count.Map == neutral.UsageCacheWrites && u.Unstated(x.Count) {
			return true
		}
	}
	return false
}

// encodeUsage writes usage: the counts it states (neutral.Usage.States), never one it does not, nor a
// negative one. A count it could not read (Unstated) is written as it came where it came from this
// dialect (kept in Extra), else left out. own: the usage is of an answer of this dialect, which states
// the members it has and left the others out itself: they stay out. A usage of another dialect is
// written with every member the schema requires (messageUsage, deltaUsage): one it does not state is
// written as null where the schema lets it be null, else left out and reported (wire.UsageUnstated, whose
// error is returned: a stream encoder's). delta writes message_delta's usage, whose input_tokens may be
// null.
func encodeUsage(u *neutral.Usage, mode string, own, delta bool, opt wire.ResponseOptions) (json.RawMessage, error) {
	return appendUsage(nil, u, mode, own, delta, opt)
}

// usageWriter appends a usage object's members to b, the names written in set (the members the usage
// itself sets are few: no allocation for them).
type usageWriter struct {
	b      []byte
	set    [16]string
	n      int
	more   []string // set past the array (a kept object of many members)
	filter bool     // only MessageDeltaUsage's members (deltaMember) of kept ones
}

func (w *usageWriter) key(k string) {
	if len(w.b) > 1 {
		w.b = append(w.b, ',')
	}
	w.b = appendJSONKey(w.b, k)
	w.b = append(w.b, ':')
	if w.n < len(w.set) {
		w.set[w.n] = k
		w.n++
	} else {
		w.more = append(w.more, k)
	}
}

func (w *usageWriter) has(k string) bool {
	for _, x := range w.set[:w.n] {
		if x == k {
			return true
		}
	}
	return slices.Contains(w.more, k)
}

func (w *usageWriter) int(k string, n int) {
	w.key(k)
	w.b = strconv.AppendInt(w.b, int64(n), 10)
}

func (w *usageWriter) raw(k string, v []byte) {
	w.key(k)
	w.b = append(w.b, v...)
}

// appendUsage is encodeUsage appended to dst (the members in the order a wirejson.Builder sets them:
// the mode, the counts, the nulls, then the members kept, by name).
func appendUsage(dst []byte, u *neutral.Usage, mode string, own, delta bool, opt wire.ResponseOptions) ([]byte, error) {
	if u == nil {
		u = &neutral.Usage{}
	}
	w := usageWriter{b: append(dst, '{'), filter: delta}
	kept := u.Extra.Of(Name)
	if delta {
		// message_delta's usage has its own members (deltaUsage): the others (the message's, which
		// message_start wrote) are not written
		mode = ""
	}
	keptOf := func(k string) json.RawMessage {
		if delta && !deltaMember(k) {
			return nil
		}
		return kept[k]
	}
	switch {
	case mode == "fast" && keptOf("speed") == nil:
		w.raw("speed", []byte(`"fast"`))
	case (mode == "batch" || mode == "priority") && keptOf("service_tier") == nil:
		w.key("service_tier")
		w.b = append(append(append(w.b, '"'), mode...), '"')
	}
	cw := 0
	for _, v := range u.CacheWriteTokens {
		cw += v
	}
	// input_tokens is the uncached input: the input less the cache counts it holds, never below 0. An
	// input stated apart from the cache counts (InputSplit) is stated where its uncached part is
	// (Reported), whatever cache count could not be read (InputTokens holds the stated ones only); an
	// input stated as a total is stated where the total is and every cache count is (an unread one would
	// be counted in the uncached input). message_delta has no cache writes by lifetime: a lifetime unread
	// is not carried, and its uncached input would read back as stating the whole input; it is left out.
	writesUnstated := unstatedWrites(u)
	in := u.InputTokens - cw - u.CacheReadTokens
	switch {
	case in < 0:
	case u.InputSplit && u.Reported.Has(neutral.UsageInputTokens) && !(delta && writesUnstated),
		!u.InputSplit && u.States(neutral.CountOf(neutral.UsageInputTokens)) &&
			!u.Unstated(neutral.CountOf(neutral.UsageCacheReadTokens)) && !writesUnstated:
		w.int("input_tokens", in)
	}
	// each cache count where it is stated, a stated 0 included (a cache write of any lifetime is a key of
	// CacheWriteTokens); the total of cache writes where it is known: every lifetime stated, or the
	// writes of no lifetime ("", what the total leaves over) stated, so the total was (a total kept as it
	// came, below its lifetimes, is written so)
	_, rem := u.CacheWriteTokens[""]
	if u.CacheWriteTokens != nil && (rem || !writesUnstated) && keptOf("cache_creation_input_tokens") == nil {
		w.int("cache_creation_input_tokens", cw)
	}
	if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) {
		w.int("cache_read_input_tokens", u.CacheReadTokens)
	}
	var lost error
	if len(u.CacheWriteTokens) > 0 && !delta {
		// other lifetimes have no member: they are in the total (wire.SummedCacheWrites)
		n5, ok5 := u.CacheWriteTokens["5m"]
		n1, ok1 := u.CacheWriteTokens["1h"]
		w.object("cache_creation", keptOf("cache_creation"), countMember{"ephemeral_1h_input_tokens", n1, ok1},
			countMember{"ephemeral_5m_input_tokens", n5, ok5})
		if !own && (ok5 || ok1) {
			required(&lost, opt, "cache_creation", ttlKeys, ok5, ok1, keptOf("cache_creation"))
		}
	}
	if u.States(neutral.CountOf(neutral.UsageOutputTokens)) {
		w.int("output_tokens", u.OutputTokens)
	}
	if u.States(neutral.CountOf(neutral.UsageReasoningTokens)) {
		w.object("output_tokens_details", keptOf("output_tokens_details"), countMember{"thinking_tokens", u.ReasoningTokens, true})
	}
	if len(u.ToolUses) > 0 {
		// other tools have no member (EncodeResponse reports them lost)
		ns, oks := u.ToolUses["web_search"]
		nf, okf := u.ToolUses["web_fetch"]
		w.object("server_tool_use", keptOf("server_tool_use"), countMember{"web_fetch_requests", nf, okf},
			countMember{"web_search_requests", ns, oks})
		if !own && (oks || okf) {
			required(&lost, opt, "server_tool_use", toolKeys, oks, okf, keptOf("server_tool_use"))
		}
	}
	// the members the schema requires, of another dialect's usage: stated, kept as they came, else null
	// where they may be, or reported
	if !own {
		members := messageUsage[:]
		if delta {
			members = deltaUsage[:]
		}
		for _, m := range members {
			if w.has(m.name) || keptOf(m.name) != nil {
				continue
			}
			if m.nullable {
				w.raw(m.name, []byte("null"))
				continue
			}
			refuse(&lost, wire.UsageUnstated(opt, "usage."+m.name))
		}
	}
	// the members kept, by name, but those written
	var buf [16]string
	names := buf[:0]
	for k := range kept {
		if !wirejson.Private(k) && keptOf(k) != nil && !w.has(k) {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	for _, k := range names {
		w.raw(k, kept[k])
	}
	return append(w.b, '}'), lost
}

// countMember is a count member of an object of the usage, and whether the usage states it.
type countMember struct {
	name   string
	n      int
	stated bool
}

// object writes an object of the usage, name, with the counts it states (cs, in name order) and the
// members of it kept (k, as it came) that they are not, by name, as json.Marshal writes a map; where it
// states none, nothing is written (the object kept, if any, is written as it came with the members
// kept).
func (w *usageWriter) object(name string, k json.RawMessage, cs ...countMember) {
	any := false
	for _, c := range cs {
		any = any || c.stated
	}
	if !any {
		return
	}
	var others map[string]json.RawMessage
	if k != nil {
		_ = json.Unmarshal(k, &others) // the object's other members, as they came; none where it was no object
	}
	if len(others) == 0 {
		w.key(name)
		w.b = append(w.b, '{')
		first := true
		for _, c := range cs {
			if c.stated {
				if !first {
					w.b = append(w.b, ',')
				}
				first = false
				w.b = append(append(append(w.b, '"'), c.name...), `":`...)
				w.b = strconv.AppendInt(w.b, int64(c.n), 10)
			}
		}
		w.b = append(w.b, '}')
		return
	}
	for _, c := range cs {
		if c.stated {
			others[c.name] = mustJSON(c.n)
		}
	}
	w.raw(name, mustJSON(others))
}

// appendJSONKey appends k as a JSON string, as json.Marshal writes it.
func appendJSONKey(b []byte, k string) []byte {
	for i := 0; i < len(k); i++ {
		if c := k[i]; c < 0x20 || c >= 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return append(b, mustJSON(k)...)
		}
	}
	return append(append(append(b, '"'), k...), '"')
}

// refuse adds err, a refusal of wire.UsageUnstated (nil where the caller allows the loss), to lost: one
// *wire.Refused naming every member refused.
func refuse(lost *error, err error) {
	var r, prev *wire.Refused
	switch {
	case err == nil:
	case *lost == nil:
		*lost = err
	case errors.As(err, &r) && errors.As(*lost, &prev):
		*lost = &wire.Refused{Issues: append(slices.Clip(prev.Issues), r.Issues...)}
	}
}

// required reports the counts an object of the usage written (name) requires that it does not have:
// keys, stated where the usage states them (in keys' order), or kept as they came (k, the object kept).
func required(lost *error, opt wire.ResponseOptions, name string, keys []string, stated0, stated1 bool, k json.RawMessage) {
	for i, key := range keys {
		if i == 0 && stated0 || i == 1 && stated1 {
			continue
		}
		if k != nil {
			if _, ok := jsonscan.Find(k, key); ok {
				continue
			}
		}
		refuse(lost, wire.UsageUnstated(opt, "usage."+name+"."+key))
	}
}

func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	e := &encoder{}
	var b wirejson.Builder
	b.Set("id", resp.ID)
	b.Set("type", "message")
	b.Set("role", "assistant")
	b.Set("model", resp.Model)
	c, err := e.content(indexed("parts"), resp.Parts, false)
	if err != nil {
		return nil, err
	}
	b.Set("content", c)
	stop := ""
	if resp.StopReason != "" {
		stop = wireStop(resp.StopReason, resp.StopDetail)
		b.Set("stop_reason", stop)
	} else {
		b.Set("stop_reason", nil)
	}
	if resp.StopSequence != "" {
		b.Set("stop_sequence", resp.StopSequence)
	} else {
		b.Set("stop_sequence", nil)
	}
	u, _ := encodeUsage(resp.Usage, resp.ServiceMode, resp.Origin == Name, false, opt) // a loss refused is read from opt.Diag
	b.Set("usage", u)
	b.Merge(resp.Extra.Of(Name))
	lost := &wire.Diagnosis{}
	checkParts(lost, wire.PartsAt("parts"), resp.Parts, nil, false, Name)
	opt.LostAll(lost)
	writes := []string{"id", "model", "stop_sequence", "usage.input_tokens", "usage.output_tokens",
		"usage.cache_read_tokens", "usage.cache_write_tokens", "usage.tool_uses[web_search]", "usage.tool_uses[web_fetch]",
		"usage.reasoning_tokens"}
	wire.SummedCacheWrites(resp.Usage, opt, "the Messages API", "5m", "1h")
	if usageMode(resp.ServiceMode) {
		writes = append(writes, "service_mode")
	}
	writes = append(writes, wire.StopDetailWrites(resp, stop)...)
	writes = append(writes, "stop_reason") // written either way; a lossy word is its own loss below
	if resp.StopReason != "" && stopReason(stop) != resp.StopReason {
		// a stop the Messages API has no word for is written as the nearest one, which reads back as
		// another stop: a loss, never a silent change (a content filter is written "refusal", the stop
		// safety classifiers return)
		opt.Lost("stop_reason", "stop_reason", "the Messages API has no stop_reason for stop reason %s; it is written %s, which reads back as stop reason %s, not %s",
			resp.StopReason, stop, stopReason(stop), resp.StopReason)
	}
	wire.Unwritten([]string{Name}, resp, opt, writes...)
	return wire.JSONResponse(b.Bytes()), nil
}

// usageMode reports whether usage says a service mode: service_tier batch or priority, speed fast.
func usageMode(mode string) bool { return mode == "batch" || mode == "priority" || mode == "fast" }

// ---------------------------------------------------------------- errors

// Errors, as https://platform.claude.com/docs/en/api/errors documents them (checked 2026-11-22): the error
// types and their statuses; error.details.error_code enforced_spend_limit_reached for the spend-cap 429
// (https://platform.claude.com/docs/en/api/rate-limits); and the retry-after and
// anthropic-ratelimit-*-reset (RFC 3339) headers of the rate-limits page. OpenRouter's Anthropic skin adds
// error.error_type (internal/apierror.RouterReason).
//
// Two reasons are read from the message, the documented exceptions to reading structured members only:
// the docs give these cases no type, code or member of their own (both are a 400 invalid_request_error),
// only their message. An input over the context window is "prompt is too long"
// (https://platform.claude.com/docs/en/build-with-claude/context-windows, "Context window overflow
// behavior"), read as the message's prefix; a tool type the model does not take is "'<model>' does not
// support tool types: <type>." (the errors page, "Computer use tool version not supported": "the same
// message for any Anthropic-defined tool type that the requested model doesn't support"), which names
// the tool.

var errorKinds = map[string]neutral.ErrorKind{
	"invalid_request_error": neutral.ErrInvalidRequest, "authentication_error": neutral.ErrAuthentication,
	"billing_error": neutral.ErrPayment, "permission_error": neutral.ErrPermission,
	"not_found_error": neutral.ErrNotFound, "request_too_large": neutral.ErrTooLarge,
	"rate_limit_error": neutral.ErrRateLimit, "api_error": neutral.ErrServer,
	"overloaded_error": neutral.ErrOverloaded, "timeout_error": neutral.ErrTimeout,
}

// errorTypes is the type written for an error of another dialect, by kind.
var errorTypes = map[neutral.ErrorKind]string{
	neutral.ErrInvalidRequest: "invalid_request_error", neutral.ErrAuthentication: "authentication_error",
	neutral.ErrPayment: "billing_error", neutral.ErrPermission: "permission_error",
	neutral.ErrNotFound: "not_found_error", neutral.ErrTooLarge: "request_too_large",
	neutral.ErrRateLimit: "rate_limit_error", neutral.ErrServer: "api_error",
	neutral.ErrOverloaded: "overloaded_error", neutral.ErrTimeout: "timeout_error", neutral.ErrOther: "api_error",
}

var errorStatus = map[neutral.ErrorKind]int{
	neutral.ErrInvalidRequest: 400, neutral.ErrAuthentication: 401, neutral.ErrPayment: 402,
	neutral.ErrPermission: 403, neutral.ErrNotFound: 404, neutral.ErrTooLarge: 413, neutral.ErrRateLimit: 429,
	neutral.ErrServer: 500, neutral.ErrOverloaded: 529, neutral.ErrTimeout: 504, neutral.ErrOther: 500,
}

var unsupportedTool = regexp.MustCompile(`does not support tool types: ([A-Za-z0-9_-]+)`)

// errorObject reads an error object ({"type", "message", ...}) into e, keeping the members it does not
// model, and classifies it.
func errorObject(e *neutral.Error, raw json.RawMessage) {
	var o struct {
		Type      string `json:"type"`
		Message   string `json:"message"`
		ErrorType string `json:"error_type"`
		Details   struct {
			ErrorCode string `json:"error_code"`
		} `json:"details"`
	}
	if json.Unmarshal(raw, &o) != nil || o.Type == "" {
		e.Message = string(raw)
		return
	}
	e.Type, e.Message = o.Type, o.Message
	if k, ok := errorKinds[o.Type]; ok {
		e.Kind = k
	}
	wire.KeepMembers(e, raw, "", "type", "message")
	switch {
	case o.Details.ErrorCode == "enforced_spend_limit_reached":
		e.Reason = neutral.ReasonQuotaExhausted
	case strings.HasPrefix(o.Message, "prompt is too long"):
		e.Reason = neutral.ReasonContextLength
	}
	if m := unsupportedTool.FindStringSubmatch(o.Message); m != nil && o.Type == "invalid_request_error" {
		e.Reason, e.Tool = neutral.ReasonUnsupportedTool, m[1]
	}
	if r, ok := apierror.RouterReason(o.ErrorType); ok {
		e.Reason = r
	}
}

func (codec) DecodeError(wr *wire.Response) *neutral.Error {
	status, body := wr.Status, wr.Body
	var w struct {
		Error json.RawMessage `json:"error"`
	}
	e := &neutral.Error{Status: status, Origin: Name}
	if json.Unmarshal(body, &w) == nil && len(w.Error) > 0 && w.Error[0] == '{' {
		errorObject(e, w.Error)
		wire.KeepMembers(e, body, wire.BodyMember, "type", "error")
	} else {
		e.Message = string(body)
	}
	if e.Kind == "" {
		e.Kind = wire.KindOfStatus(status)
	}
	if d := wire.RetryAfter(wr.Headers); d > 0 {
		e.RetryAfter = d
	} else if e.Kind == neutral.ErrRateLimit && e.Reason != neutral.ReasonQuotaExhausted {
		e.RetryAfter = rateLimitReset(wr.Headers)
	}
	return e
}

// rateLimitReset reads the anthropic-ratelimit-*-reset (and anthropic-priority-*-reset) headers: the
// reset of a limit whose remaining count is 0, the latest when several ran out.
func rateLimitReset(h http.Header) time.Duration {
	var out time.Duration
	for _, l := range resetLimits {
		if strings.TrimSpace(h.Get(l[0])) != "0" {
			continue
		}
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(h.Get(l[1])))
		if err != nil {
			continue
		}
		if d := wire.Until(h, t); d > out {
			out = d
		}
	}
	return out
}

// resetLimits pairs, per limit, its remaining and reset headers, in canonical form.
var resetLimits = [][2]string{
	{"Anthropic-Ratelimit-Requests-Remaining", "Anthropic-Ratelimit-Requests-Reset"},
	{"Anthropic-Ratelimit-Tokens-Remaining", "Anthropic-Ratelimit-Tokens-Reset"},
	{"Anthropic-Ratelimit-Input-Tokens-Remaining", "Anthropic-Ratelimit-Input-Tokens-Reset"},
	{"Anthropic-Ratelimit-Output-Tokens-Remaining", "Anthropic-Ratelimit-Output-Tokens-Reset"},
	{"Anthropic-Priority-Input-Tokens-Remaining", "Anthropic-Priority-Input-Tokens-Reset"},
	{"Anthropic-Priority-Output-Tokens-Remaining", "Anthropic-Priority-Output-Tokens-Reset"},
}

// Headers of the Messages API, in canonical form.
const (
	VersionHeader = "Anthropic-Version"
	BetaHeader    = "Anthropic-Beta"
)

// errorBody is an error's error object, {"type", "message"} with the members kept from this dialect.
func errorBody(e *neutral.Error) map[string]any {
	typ := e.Type
	if e.Origin != Name || typ == "" {
		typ = errorTypes[e.Kind]
		if typ == "" {
			typ = "api_error"
		}
	}
	return wire.Merge(map[string]any{"type": typ, "message": e.Message}, wire.KeptMembers(e, Name, ""))
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	status := e.Status
	if status == 0 || e.Origin != Name {
		status = errorStatus[e.Kind]
		if status == 0 {
			status = 500
		}
	}
	body := wire.Merge(map[string]any{"type": "error", "error": errorBody(e)}, wire.KeptMembers(e, Name, wire.BodyMember))
	b, _ := json.Marshal(body)
	return wire.JSONError(status, b)
}

// ---------------------------------------------------------------- helpers

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func sortedKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return newStreamDecoder(r, sc.Buffers())
}
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	enc := newStreamEncoder(w, opt)
	return wire.ReportLost(lossKey, enc, opt, codec{}.EncodeResponse, enc.lost)
}

// ReadMeta reads the rate-limit headers Anthropic documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.Anthropic(h)
	return m
}

// BetaHeader is the list header the API turns on beta features with.
func (codec) BetaHeader() string { return BetaHeader }

// SessionPlaces: a Messages request carries metadata (Claude Code puts its session there).
func (codec) SessionPlaces() wire.SessionPlaces { return wire.SessionPlaces{Metadata: true} }

// BuiltinName is the name the Messages API (and Claude on Bedrock, in any body) expects for a built-in
// tool of a type.
func (codec) BuiltinName(builtin, typ string) string { return builtinName(builtin, typ) }

// lossKey is the key of what this dialect's stream encoder loses (wire.ReportLost): it reads no option to decide.
var lossKey = wire.LossKey(Name)
