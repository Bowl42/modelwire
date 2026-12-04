package bedrock

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ConverseName is the name of the Converse dialect.
const ConverseName = "bedrock.converse"

type converse struct{}

// Converse is the Bedrock Converse API (bedrock.converse).
var Converse = apis.New[neutral.Request, neutral.Response, neutral.Event](converse{})

// AnthropicMessages is Anthropic Messages bodies on Bedrock's InvokeModel (bedrock.anthropic_messages).
var AnthropicMessages = apis.New[neutral.Request, neutral.Response, neutral.Event](invoke{})

func (converse) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (converse) Name() string { return ConverseName }

// ---------------------------------------------------------------- requests

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (converse) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	e := &encoder{freeform: freeformCalls(r.Messages)}
	headers := wire.FeatureHeaders(ConverseName, r, opt, nil)
	extra := r.Extra.Of(ConverseName)
	var b wirejson.Builder

	msgs, err := e.messages(r.Messages)
	if err != nil {
		return nil, err
	}
	b.Set("messages", msgs)
	if len(r.System) > 0 {
		sys, err := e.blocks("system", r.System)
		if err != nil {
			return nil, err
		}
		b.Set("system", sys)
	}

	var ic wirejson.Builder
	if r.MaxOutputTokens != nil {
		ic.Set("maxTokens", *r.MaxOutputTokens)
	}
	if r.Temperature != nil {
		ic.Set("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		ic.Set("topP", *r.TopP)
	}
	if len(r.Stop) > 0 {
		ic.Set("stopSequences", r.Stop)
	}
	if string(json.RawMessage(ic.Bytes())) != "{}" {
		b.Set("inferenceConfig", json.RawMessage(ic.Bytes()))
	}

	if tc := e.toolConfig(r, opt.Model); tc != nil {
		b.Set("toolConfig", tc)
	}

	if r.Output != nil && r.Output.Type == "json_schema" {
		var js wirejson.Builder
		js.Set("schema", string(r.Output.Schema))
		if r.Output.Name != "" {
			js.Set("name", r.Output.Name)
		}
		b.Set("outputConfig", map[string]any{"textFormat": map[string]any{"type": "json_schema",
			"structure": map[string]json.RawMessage{"jsonSchema": json.RawMessage(js.Bytes())}}})
	}

	thinking, err := wire.EncodeThinking(opt.For(ConverseName), "additionalModelRequestFields", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	if amrf := e.additional(extra["additionalModelRequestFields"], thinking, headers); amrf != nil {
		b.Set("additionalModelRequestFields", amrf)
	}
	if len(r.Metadata) > 0 {
		b.Set("requestMetadata", r.Metadata)
	}
	if r.ServiceMode != "" {
		if sel, ok := wire.ModeSelect(opt.Model, r.ServiceMode); ok && sel.PerRequest() {
			for _, k := range wire.FieldOrder(sel.Fields) {
				b.SetPath(k, sel.Fields[k])
			}
		} else if r.ServiceMode == "priority" || r.ServiceMode == "flex" {
			b.Set("serviceTier", map[string]string{"type": r.ServiceMode})
		}
	}
	b.Merge(extra)

	op := "converse"
	if r.Stream {
		op = "converse-stream"
	}
	w := &wire.Outbound{Method: "POST", Path: runtime.ModelPath(r.Model, op),
		Headers: wire.JSONHeader(), Body: body.Bytes(json.RawMessage(b.Bytes()))}
	for _, h := range headers {
		if !strings.EqualFold(h.Name, "anthropic-beta") {
			wire.WithHeaders(w, []catalog.Header{h})
		}
	}
	return w, nil
}

// additional renders additionalModelRequestFields: the kept object, the thinking fields (paths in it) and
// the beta flags the catalog says a feature needs (anthropic_beta, as Claude models on Bedrock take them).
func (e *encoder) additional(kept json.RawMessage, thinking []wire.ThinkingField, hs []catalog.Header) json.RawMessage {
	var b wirejson.Builder
	var have []string
	if kept != nil {
		o, err := wirejson.Parse(kept)
		if err != nil {
			return kept // not an object: sent as it was
		}
		_ = json.Unmarshal(o["anthropic_beta"], &have)
		keys := make([]string, 0, len(o))
		for k := range o {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.Set(k, o[k])
		}
	}
	for _, f := range thinking {
		b.SetPath(f.Path, f.Value)
	}
	if len(e.builtins) > 0 {
		var tools []json.RawMessage
		if raw, ok := b.Get("tools"); ok {
			_ = json.Unmarshal(raw, &tools)
		}
		b.Set("tools", append(tools, e.builtins...))
	}
	betas := false
	for _, h := range hs {
		if strings.EqualFold(h.Name, "anthropic-beta") {
			betas = true
			if !contains(have, h.Value) {
				have = append(have, h.Value)
			}
		}
	}
	if betas {
		b.Set("anthropic_beta", have)
	}
	if string(json.RawMessage(b.Bytes())) == "{}" {
		return nil
	}
	return json.RawMessage(b.Bytes())
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// messages renders the conversation: tool messages become user messages, merged with an adjacent user
// message, as Converse carries tool results.
func (e *encoder) messages(ms []neutral.Message) ([]json.RawMessage, error) {
	type turn struct {
		role  string
		parts []neutral.Part
		from  []int
		extra map[string]json.RawMessage
	}
	var turns []turn
	for i, m := range ms {
		role := string(m.Role)
		switch m.Role {
		case neutral.RoleTool:
			role = "user"
		case neutral.RoleSystem:
			role = "user" // CheckRequest reports it
		}
		if n := len(turns); n > 0 && role == "user" && turns[n-1].role == "user" &&
			(m.Role == neutral.RoleTool || ms[turns[n-1].from[len(turns[n-1].from)-1]].Role == neutral.RoleTool) {
			turns[n-1].parts = append(turns[n-1].parts, m.Parts...)
			turns[n-1].from = append(turns[n-1].from, i)
			continue
		}
		turns = append(turns, turn{role: role, parts: m.Parts, from: []int{i}, extra: m.Extra.Of(ConverseName)})
	}
	out := make([]json.RawMessage, 0, len(turns))
	for _, t := range turns {
		c, err := e.blocks(fmt.Sprintf("messages[%d].parts", t.from[0]), t.parts)
		if err != nil {
			return nil, err
		}
		var b wirejson.Builder
		b.Set("role", t.role)
		b.Set("content", c)
		b.Merge(t.extra)
		out = append(out, json.RawMessage(b.Bytes()))
	}
	return out, nil
}

func (e *encoder) toolConfig(r *neutral.Request, m *catalog.Model) json.RawMessage {
	if len(r.Tools) == 0 && r.ToolChoice == nil {
		return nil
	}
	var tools []json.RawMessage
	for _, t := range r.Tools {
		if raw, ok := t.Raw[ConverseName]; ok {
			tools = append(tools, raw)
			continue
		}
		if t.Raw != nil || t.Freeform {
			continue // CheckRequest reports it
		}
		if t.Builtin != "" {
			// built-in tools go in additionalModelRequestFields.tools, in the model's own terms
			if raw, ok := builtinTool(t, m); ok {
				e.builtins = append(e.builtins, raw)
			}
			continue
		}
		var s wirejson.Builder
		s.Set("name", t.Name)
		if t.Description != "" {
			s.Set("description", t.Description)
		}
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object"}`)
		}
		s.Set("inputSchema", map[string]json.RawMessage{"json": params})
		if t.Strict != nil {
			s.Set("strict", *t.Strict)
		}
		s.Merge(t.Extra.Of(ConverseName))
		tools = append(tools, one("toolSpec", json.RawMessage(s.Bytes())))
		if t.Cache != nil {
			tools = append(tools, encodeCachePoint(t.Cache))
		}
	}
	var b wirejson.Builder
	if len(tools) > 0 {
		b.Set("tools", tools)
	}
	if c := r.ToolChoice; c != nil {
		switch c.Mode {
		case neutral.ToolAuto:
			b.Set("toolChoice", one("auto", struct{}{}))
		case neutral.ToolRequired:
			b.Set("toolChoice", one("any", struct{}{}))
		case neutral.ToolNamed:
			b.Set("toolChoice", one("tool", map[string]string{"name": c.Name}))
		}
	}
	if string(json.RawMessage(b.Bytes())) == "{}" {
		return nil
	}
	return json.RawMessage(b.Bytes())
}

// builtinTool is a built-in tool as additionalModelRequestFields.tools takes it: its Converse config as
// it came, else its type (builtinType) with the name the API expects.
func builtinTool(t neutral.Tool, m *catalog.Model) (json.RawMessage, bool) {
	if cfg, ok := t.Config[ConverseName]; ok {
		return cfg, true
	}
	typ, ok := builtinType(t, m)
	if !ok {
		return nil, false
	}
	name := t.Name
	if name == "" {
		name = messages.BuiltinName(t.Builtin, typ)
	}
	return runtime.MustJSON(map[string]string{"type": typ, "name": name}), true
}

// builtinType is the type of a built-in tool on Converse: the model's newest type of it, else the
// registry's one type.
func builtinType(t neutral.Tool, m *catalog.Model) (string, bool) {
	if m != nil {
		if bt, ok := m.Tools.BuiltinFor(t.Builtin, t.Client); ok && len(bt.Types) > 0 {
			return bt.Types[len(bt.Types)-1], true
		}
	}
	return catalog.Vocabulary().TypeOf(ConverseName, t.Builtin)
}

// takeBuiltins takes the tools of additionalModelRequestFields whose type the registry knows on Converse as
// built-in tools; the others stay.
func takeBuiltins(o wirejson.Object) []neutral.Tool {
	raw, ok := o.GetPath("additionalModelRequestFields.tools")
	if !ok {
		return nil
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	var out []neutral.Tool
	var rest []json.RawMessage
	for _, x := range list {
		var h struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(x, &h)
		if tt, ok := catalog.Vocabulary().ToolType(ConverseName, h.Type); ok {
			out = append(out, neutral.Tool{Builtin: tt.Tool, Client: tt.Runs == "client", Config: map[string]json.RawMessage{ConverseName: x}})
			continue
		}
		rest = append(rest, x)
	}
	if out == nil {
		return nil
	}
	o.TakePath("additionalModelRequestFields.tools")
	if rest != nil {
		a, _ := wirejson.Parse(o["additionalModelRequestFields"])
		if a == nil {
			a = wirejson.Object{}
		}
		a["tools"] = runtime.MustJSON(rest)
		o["additionalModelRequestFields"] = runtime.MustJSON(a)
	}
	return out
}

func (converse) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	model, op, err := runtime.ParsePath(w.Path)
	if err != nil {
		return nil, err
	}
	if op != "converse" && op != "converse-stream" {
		return nil, fmt.Errorf("operation %q is not converse or converse-stream", op)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.Request{Model: model, Stream: op == "converse-stream", Thinking: wire.DecodeThinking(ConverseName, "", o)}
	builtins := takeBuiltins(o)
	var msgs []json.RawMessage
	if _, err := o.Take("messages", &msgs); err != nil {
		return nil, fmt.Errorf("messages: %w", err)
	}
	for i, raw := range msgs {
		ms, err := decodeMessage(raw)
		if err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		r.Messages = append(r.Messages, ms...)
	}
	if raw, ok := o.TakeRaw("system"); ok {
		if r.System, err = decodeBlocks(raw); err != nil {
			return nil, fmt.Errorf("system%w", err)
		}
	}
	if raw, ok := o.TakeRaw("inferenceConfig"); ok {
		ic, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("inferenceConfig: %w", err)
		}
		var n int
		var t, p float64
		var stop []string
		hasN, _ := ic.Take("maxTokens", &n)
		hasT, _ := ic.Take("temperature", &t)
		hasP, _ := ic.Take("topP", &p)
		hasS, _ := ic.Take("stopSequences", &stop)
		if ic.Rest() != nil {
			o["inferenceConfig"] = raw // a shape this package does not model: keep it whole
		} else {
			if hasN {
				r.MaxOutputTokens = &n
			}
			if hasT {
				r.Temperature = &t
			}
			if hasP {
				r.TopP = &p
			}
			if hasS {
				r.Stop = stop
			}
		}
	}
	if raw, ok := o.TakeRaw("toolConfig"); ok {
		if !decodeToolConfig(r, raw) {
			o["toolConfig"] = raw
		}
	}
	r.Tools = append(r.Tools, builtins...)
	if raw, ok := o.TakeRaw("outputConfig"); ok {
		if !decodeOutputConfig(r, raw) {
			o["outputConfig"] = raw
		}
	}
	if raw, ok := o.TakeRaw("requestMetadata"); ok {
		if json.Unmarshal(raw, &r.Metadata) != nil {
			o["requestMetadata"] = raw
		}
	}
	if raw, ok := o.TakeRaw("serviceTier"); ok {
		if m := tierMode(raw); m != "" {
			r.ServiceMode = m
		} else {
			o["serviceTier"] = raw
		}
	}
	for k, v := range o.Rest() {
		r.Extra.Set(ConverseName, k, v)
	}
	return r, nil
}

// tierMode is the catalog mode a serviceTier selects (priority, flex); "" for the default tier and
// tiers the catalog has no mode for.
func tierMode(raw json.RawMessage) string {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return ""
	}
	t := o.String("type")
	if o.Rest() == nil && (t == "priority" || t == "flex") {
		return t
	}
	return ""
}

func decodeMessage(raw json.RawMessage) ([]neutral.Message, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	role := neutral.Role(o.String("role"))
	content, _ := o.TakeRaw("content")
	parts, err := decodeBlocks(content)
	if err != nil {
		return nil, fmt.Errorf("content%w", err)
	}
	extra := o.Rest()
	if role != neutral.RoleUser {
		m := neutral.Message{Role: role, Parts: parts}
		if extra != nil {
			m.Extra = neutral.Extra{ConverseName: extra}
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
		out[0].Extra = neutral.Extra{ConverseName: extra}
	}
	return out, nil
}

// decodeToolConfig reads toolConfig into the request; false when it has a shape this package does not
// model (the caller keeps it whole).
func decodeToolConfig(r *neutral.Request, raw json.RawMessage) bool {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return false
	}
	var tools []json.RawMessage
	if _, err := o.Take("tools", &tools); err != nil {
		return false
	}
	var out []neutral.Tool
	for _, t := range tools {
		if c, ok := cachePoint(t); ok && len(out) > 0 && out[len(out)-1].Cache == nil && out[len(out)-1].Raw == nil {
			out[len(out)-1].Cache = c
			continue
		}
		out = append(out, decodeTool(t))
	}
	var choice *neutral.ToolChoice
	if cr, ok := o.TakeRaw("toolChoice"); ok {
		var c map[string]json.RawMessage
		if json.Unmarshal(cr, &c) != nil || len(c) != 1 {
			return false
		}
		switch {
		case string(c["auto"]) == "{}":
			choice = &neutral.ToolChoice{Mode: neutral.ToolAuto}
		case string(c["any"]) == "{}":
			choice = &neutral.ToolChoice{Mode: neutral.ToolRequired}
		case c["tool"] != nil:
			t, err := wirejson.Parse(c["tool"])
			if err != nil {
				return false
			}
			choice = &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: t.String("name")}
			if t.Rest() != nil {
				return false
			}
		default:
			return false
		}
	}
	if o.Rest() != nil {
		return false
	}
	r.Tools, r.ToolChoice = out, choice
	return true
}

func decodeTool(raw json.RawMessage) neutral.Tool {
	keep := neutral.Tool{Raw: map[string]json.RawMessage{ConverseName: append(json.RawMessage(nil), raw...)}}
	var b map[string]json.RawMessage
	if json.Unmarshal(raw, &b) != nil || len(b) != 1 || b["toolSpec"] == nil {
		return keep
	}
	s, err := wirejson.Parse(b["toolSpec"])
	if err != nil {
		return keep
	}
	t := neutral.Tool{Name: s.String("name"), Description: s.String("description")}
	if is, ok := s.TakeRaw("inputSchema"); ok {
		var in map[string]json.RawMessage
		if json.Unmarshal(is, &in) != nil || len(in) != 1 || in["json"] == nil {
			return keep
		}
		t.Parameters = in["json"]
	}
	var strict bool
	if ok, _ := s.Take("strict", &strict); ok {
		t.Strict = &strict
	}
	if rest := s.Rest(); rest != nil {
		t.Extra = neutral.Extra{ConverseName: rest}
	}
	return t
}

// decodeOutputConfig reads a JSON schema text format; false for any other shape.
func decodeOutputConfig(r *neutral.Request, raw json.RawMessage) bool {
	var oc struct {
		TextFormat *struct {
			Type      string `json:"type"`
			Structure struct {
				JSONSchema *struct {
					Schema string `json:"schema"`
					Name   string `json:"name"`
				} `json:"jsonSchema"`
			} `json:"structure"`
		} `json:"textFormat"`
	}
	if json.Unmarshal(raw, &oc) != nil || oc.TextFormat == nil || oc.TextFormat.Type != "json_schema" ||
		oc.TextFormat.Structure.JSONSchema == nil || !json.Valid([]byte(oc.TextFormat.Structure.JSONSchema.Schema)) {
		return false
	}
	js := oc.TextFormat.Structure.JSONSchema
	f := &neutral.OutputFormat{Type: "json_schema", Name: js.Name, Schema: json.RawMessage(js.Schema)}
	// the shape must be exactly the one modeled, or a round trip would lose fields
	var b wirejson.Builder
	var jb wirejson.Builder
	jb.Set("schema", js.Schema)
	if js.Name != "" {
		jb.Set("name", js.Name)
	}
	b.Set("textFormat", map[string]any{"type": "json_schema", "structure": map[string]json.RawMessage{"jsonSchema": json.RawMessage(jb.Bytes())}})
	if !wirejson.Equal(json.RawMessage(b.Bytes()), raw) {
		return false
	}
	r.Output = f
	return true
}

func (converse) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, op, err := runtime.ParsePath(w.Path)
	return wire.Peek{Model: model, Stream: op == "converse-stream"}, err
}

// ---------------------------------------------------------------- responses

var stopReasons = map[string]neutral.StopReason{
	"end_turn": neutral.StopEnd, "tool_use": neutral.StopToolCall, "max_tokens": neutral.StopMaxTokens,
	"stop_sequence": neutral.StopSequence, "guardrail_intervened": neutral.StopContentFilter,
	"content_filtered": neutral.StopContentFilter, "model_context_window_exceeded": neutral.StopContextFull,
}

func stopReason(s string) neutral.StopReason {
	if r, ok := stopReasons[s]; ok {
		return r
	}
	if s == "" {
		return ""
	}
	return neutral.StopOther // malformed_model_output, malformed_tool_use, ...
}

func wireStop(r neutral.StopReason, detail string) string {
	if detail != "" && stopReason(detail) == r {
		return detail
	}
	switch r {
	case neutral.StopToolCall:
		return "tool_use"
	case neutral.StopMaxTokens:
		return "max_tokens"
	case neutral.StopSequence:
		return "stop_sequence"
	case neutral.StopContentFilter, neutral.StopRefusal:
		return "content_filtered"
	case neutral.StopContextFull:
		return "model_context_window_exceeded"
	}
	return "end_turn"
}

func (converse) DecodeResponse(wr *wire.Response) (*neutral.Response, error) {
	body := wr.Body
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, err
	}
	if _, ok := o["output"]; !ok {
		return nil, fmt.Errorf("the body is not a Converse response: %s", body)
	}
	r := &neutral.Response{Origin: ConverseName, Parts: []neutral.Part{}}
	out, _ := o.TakeRaw("output")
	oo, err := wirejson.Parse(out)
	if err != nil {
		return nil, fmt.Errorf("output: %w", err)
	}
	if mr, ok := oo.TakeRaw("message"); ok {
		m, err := wirejson.Parse(mr)
		if err != nil {
			return nil, fmt.Errorf("output.message: %w", err)
		}
		if role, ok := m["role"]; ok && string(role) == `"assistant"` {
			delete(m, "role")
		}
		content, _ := m.TakeRaw("content")
		if r.Parts, err = decodeBlocks(content); err != nil {
			return nil, fmt.Errorf("output.message.content%w", err)
		}
		answerOrigin(r.Parts)
		if rest := m.Rest(); rest != nil {
			r.Extra.Set(ConverseName, "@message", runtime.MustJSON(rest))
		}
	}
	if rest := oo.Rest(); rest != nil {
		r.Extra.Set(ConverseName, "@output", runtime.MustJSON(rest))
	}
	sr := o.String("stopReason")
	r.StopReason, r.StopDetail = stopReason(sr), sr
	if raw, ok := o.TakeRaw("usage"); ok {
		if r.Usage, err = decodeUsage(raw); err != nil {
			return nil, fmt.Errorf("usage: %w", err)
		}
		r.Usage.Raw = raw
	}
	if raw, ok := o.TakeRaw("serviceTier"); ok {
		if m := tierMode(raw); m != "" {
			r.ServiceMode = m
		} else {
			o["serviceTier"] = raw
		}
	}
	for k, v := range o.Rest() {
		r.Extra.Set(ConverseName, k, v)
	}
	return r, nil
}

// decodeUsage normalizes usage. With prompt caching, inputTokens counts only the input neither read
// from nor written to the cache: total input = inputTokens + cacheReadInputTokens +
// cacheWriteInputTokens (Bedrock user guide, Prompt caching). cacheDetails splits the writes by TTL.
// Only these counts are read as counts; other members are kept as they came, whatever their values. A
// count that is not one (a string, a fraction, a negative number) is left out and named in Unread, kept
// as it came, the others read; the total input, a sum of three counts, is then left out too where one
// of them is unread (inputTokens is kept as it came). The counts are Integers (TokenUsage,
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_TokenUsage.html, and CacheDetail):
// a fraction, 5.0 too, is none. Only a usage that is no object is an error.
func decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{}
	// Reported: each count whose member is read (present, not null); InputTokens, the sum, by
	// inputTokens, its base member (a cache count left out is none)
	var in, out, cr, cw int
	var stated, present [4]bool
	for i, c := range [...]struct {
		name  string
		n     *int
		count neutral.UsageCount
	}{{"inputTokens", &in, countIn}, {"outputTokens", &out, countOut},
		{"cacheReadInputTokens", &cr, countCacheRead}, {"cacheWriteInputTokens", &cw, countCacheWrite}} {
		v, ok := o[c.name]
		present[i] = ok
		if ok && wire.ReadCount(u, c.name, v, c.n, c.count) {
			stated[i] = true
			delete(o, c.name)
		}
	}
	// a required member the answer left out stays out, written back so (requiredUsage: inputTokens,
	// outputTokens, totalTokens); looked up once each, the totalTokens member read below
	total, hasTotal := o["totalTokens"]
	for i, ok := range [...]bool{present[0], present[1], hasTotal} {
		if !ok {
			u.Marks.Set(ConverseName, usageNo(i))
		}
	}
	u.Reported = 0 // set below, the input by its parts
	hasIn, hasOut, hasR, hasW := stated[0], stated[1], stated[2], stated[3]
	// the total input is known where none of its parts is unread
	inRead := len(u.Unread) == 0 || !unread(u, "inputTokens") && !unread(u, "cacheReadInputTokens") && !unread(u, "cacheWriteInputTokens")
	u.OutputTokens, u.CacheReadTokens = out, cr
	if inRead && hasIn {
		// the total input: inputTokens with the cache counts; with no inputTokens there is none (the
		// cache counts alone are no input total, and a usage holding them in InputTokens would state one)
		u.InputTokens = in + cr + cw
		u.Reported |= neutral.UsageInputTokens
	} else if hasIn {
		o["inputTokens"] = runtime.MustJSON(in) // the base of a sum left out, kept as it came
	}
	if hasOut {
		u.Reported |= neutral.UsageOutputTokens
	}
	if hasR {
		u.Reported |= neutral.UsageCacheReadTokens
	}
	if raw, ok := o.TakeRaw("cacheDetails"); ok {
		var ds []cacheDetail
		if !cacheDetailsRead(u, raw, hasW) {
			// an entry's count that is not one is unread: the list is kept as it came, its other entries read
			o["cacheDetails"] = raw
			if ds = goodCacheDetails(raw); len(ds) > 0 {
				u.CacheWriteTokens = detailsMap(ds)
			}
		} else if json.Unmarshal(raw, &ds) != nil {
			o["cacheDetails"] = raw // a shape this package does not model
			ds = nil
		} else if m := detailsMap(ds); wirejson.Equal(encodeCacheDetails(m), raw) {
			u.CacheWriteTokens = m
		} else {
			// members it does not read, counts stated as null, an order of its own: the entries that state
			// a count are read, the list written back as it came
			o["cacheDetails"] = raw
			if ds = goodCacheDetails(raw); len(ds) > 0 {
				u.CacheWriteTokens = detailsMap(ds)
			}
		}
		if u.CacheWriteTokens != nil && hasW {
			sum := 0
			for _, d := range ds {
				sum += d.InputTokens
			}
			if sum != cw {
				u.CacheWriteTokens[""] += cw - sum // writes whose TTL the list does not tell
			}
		}
	}
	if u.CacheWriteTokens == nil && hasW {
		u.CacheWriteTokens = map[string]int{"": cw}
	}
	// the total is written again as the sum where every count was read (the cache details too, read
	// above); else it stays as it came
	if hasTotal && len(u.Unread) == 0 {
		if t, ok := jsonscan.Int(total); ok && t == in+cr+cw+out {
			delete(o, "totalTokens")
		}
	}
	if rest := o.Rest(); rest != nil {
		u.Extra = neutral.Extra{ConverseName: rest}
	}
	return u, nil
}

// The counts of a Converse usage, as the unread ones stand for them: cacheWriteInputTokens is the writes
// of no TTL named (cacheDetails names them).
var (
	countIn         = neutral.CountOf(neutral.UsageInputTokens)
	countOut        = neutral.CountOf(neutral.UsageOutputTokens)
	countCacheRead  = neutral.CountOf(neutral.UsageCacheReadTokens)
	countCacheWrite = neutral.CountIn(neutral.UsageCacheWrites, "")
)

// cacheDetail is an entry of a usage's cacheDetails: the cache writes of one TTL.
type cacheDetail struct {
	InputTokens int    `json:"inputTokens"`
	TTL         string `json:"ttl"`
}

// cacheDetailsRead records, in u.Unread, each entry's inputTokens of a cacheDetails list that is no count
// ("cacheDetails.0.inputTokens"); it reports whether all are counts. It allocates nothing when they are.
func cacheDetailsRead(u *neutral.Usage, raw []byte, total bool) bool {
	i := jsonscan.SkipSpace(raw, 0)
	if i >= len(raw) || raw[i] != '[' {
		return true // no list of counts: a shape this package does not model
	}
	good, n := true, 0
	_, _ = jsonscan.Elements(raw, i, func(s, e int) bool {
		if v, ok := jsonscan.Find(raw[s:e], "inputTokens"); ok && raw[s] == '{' {
			if _, _, ok := jsonscan.Count(v); !ok {
				// the writes of its TTL, where it names one and the total does not hold them (where it
				// does, they are writes of no TTL named: the entry stands for no count apart)
				c := neutral.UsageCount{}
				if t, ok := jsonscan.Find(raw[s:e], "ttl"); ok && !total {
					if ttl, ok := jsonscan.String(bytes.TrimSpace(t)); ok {
						c = neutral.CountIn(neutral.UsageCacheWrites, ttl)
					}
				}
				u.AddUnread("cacheDetails."+strconv.Itoa(n)+".inputTokens", v, c)
				good = false
			}
		}
		n++
		return true
	})
	return good
}

// goodCacheDetails are the entries of a cacheDetails list whose inputTokens is a count (not null) and ttl
// a string.
func goodCacheDetails(raw []byte) []cacheDetail {
	var els []json.RawMessage
	_ = json.Unmarshal(raw, &els)
	ds := []cacheDetail{}
	for _, el := range els {
		var d cacheDetail
		if v, ok := jsonscan.Find(el, "inputTokens"); !ok || jsonscan.IsNull(bytes.TrimSpace(v)) {
			continue // an entry stating no count
		}
		if json.Unmarshal(el, &d) == nil {
			ds = append(ds, d)
		}
	}
	return ds
}

func detailsMap(ds []cacheDetail) map[string]int {
	m := map[string]int{}
	for _, d := range ds {
		m[d.TTL] += d.InputTokens
	}
	return m
}

// encodeCacheDetails lists cache writes by TTL, longest first (1h before 5m), as the API sorts them.
func encodeCacheDetails(m map[string]int) json.RawMessage {
	ttls := []string{}
	for k := range m {
		if k != "" {
			ttls = append(ttls, k)
		}
	}
	rank := map[string]int{"1h": 0, "5m": 1}
	sort.Slice(ttls, func(i, j int) bool {
		ri, okI := rank[ttls[i]]
		rj, okJ := rank[ttls[j]]
		if okI && okJ {
			return ri < rj
		}
		if okI != okJ {
			return okI
		}
		return ttls[i] < ttls[j]
	})
	out := []json.RawMessage{}
	for _, k := range ttls {
		var b wirejson.Builder
		b.Set("inputTokens", m[k])
		b.Set("ttl", k)
		out = append(out, json.RawMessage(b.Bytes()))
	}
	return runtime.MustJSON(out)
}

// requiredUsage are the members of TokenUsage the API requires
// (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_TokenUsage.html, checked
// 2026-11-22): inputTokens, outputTokens and totalTokens, integers; ConverseStream's metadata event
// requires its usage (API_runtime_ConverseStreamMetadataEvent.html, checked 2026-11-22), Converse's
// response lists it without saying (API_runtime_Converse.html, checked 2026-11-22).
var requiredUsage = [...]string{"inputTokens", "outputTokens", "totalTokens"}

// usageNo is the mark (neutral.Usage.Marks) of requiredUsage[i] left out by the answer the usage was read
// from: written again without it.
func usageNo(i int) uint32 { return 1 << i }

// encodeUsage writes the usage object. A count is written where the usage states it
// (neutral.Usage.States): one it does not state is no count of 0. One that came as no count, or as null,
// is written as it came (kept in Extra, b.Merge). inputTokens, the input neither read from nor written to
// the cache, is written where the input and the cache counts are stated and it is not negative;
// cacheWriteInputTokens, the sum of the writes, where none of them is unstated; totalTokens where the
// input and output are stated and no count was unread. A required member the usage does not state, and
// that its own answer did not leave out (its usageNo mark) or carry raw, is left out and reported
// (wire.UsageUnstated): the error, where the caller does not allow it.
func encodeUsage(u *neutral.Usage, opt wire.ResponseOptions) (json.RawMessage, error) {
	if u == nil {
		u = &neutral.Usage{}
	}
	extra := u.Extra.Of(ConverseName)
	cw := 0
	for _, v := range u.CacheWriteTokens {
		cw += v
	}
	writes := writesStated(u)
	inStated := u.States(countIn) && !u.Unstated(countCacheRead) && writes
	in := u.InputTokens - u.CacheReadTokens - cw
	var b wirejson.Builder
	if inStated && in >= 0 {
		b.Set("inputTokens", in)
	}
	outStated := u.States(countOut)
	if outStated {
		b.Set("outputTokens", u.OutputTokens)
	}
	if _, ok := extra["totalTokens"]; !ok && len(u.Unread) == 0 && inStated && in >= 0 && outStated {
		b.Set("totalTokens", u.InputTokens+u.OutputTokens)
	}
	var lost error
	for i, m := range requiredUsage {
		_, kept := extra[m]
		if !b.Has(m) && !kept && !u.Marks.Has(ConverseName, usageNo(i)) {
			if err := wire.UsageUnstated(opt, "usage."+m); err != nil && lost == nil {
				lost = err
			}
		}
	}
	if u.States(countCacheRead) { // a reported 0 is written as 0
		b.Set("cacheReadInputTokens", u.CacheReadTokens)
	}
	if len(u.CacheWriteTokens) > 0 {
		if writes {
			b.Set("cacheWriteInputTokens", cw)
		}
		named := false
		for k := range u.CacheWriteTokens {
			named = named || k != ""
		}
		if _, kept := extra["cacheDetails"]; named && !kept { // a list kept as it came stays so
			b.Set("cacheDetails", encodeCacheDetails(u.CacheWriteTokens))
		}
	}
	b.Merge(extra)
	return json.RawMessage(b.Bytes()), lost
}

// writesStated reports whether a usage states all its cache writes: none of them, by TTL or of no TTL
// named, is unstated (neutral.Usage.Unstated).
func writesStated(u *neutral.Usage) bool {
	for _, x := range u.Unread {
		if x.Count.Map == neutral.UsageCacheWrites && u.Unstated(x.Count) {
			return false
		}
	}
	return true
}

// unread reports whether the usage names a count it could not read (neutral.Usage.Unread).
func unread(u *neutral.Usage, name string) bool {
	for _, c := range u.Unread {
		if c.Name == name {
			return true
		}
	}
	return false
}

func (converse) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	freeform := freeformCalls([]neutral.Message{{Parts: resp.Parts}})
	e := &encoder{freeform: freeform}
	content, err := e.blocks("parts", resp.Parts)
	if err != nil {
		return nil, err
	}
	extra := map[string]json.RawMessage{}
	for k, v := range resp.Extra.Of(ConverseName) {
		extra[k] = v
	}
	var m wirejson.Builder
	m.Set("role", "assistant")
	m.Set("content", content)
	if raw := extra["@message"]; raw != nil {
		var rest map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rest); err != nil {
			return nil, fmt.Errorf("@message: %w", err)
		}
		m.Merge(rest)
	}
	var out wirejson.Builder
	out.Set("message", json.RawMessage(m.Bytes()))
	if raw := extra["@output"]; raw != nil {
		var rest map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rest); err != nil {
			return nil, fmt.Errorf("@output: %w", err)
		}
		out.Merge(rest)
	}
	var b wirejson.Builder
	b.Set("output", json.RawMessage(out.Bytes()))
	b.Set("stopReason", wireStop(resp.StopReason, resp.StopDetail))
	if resp.Usage != nil {
		u, _ := encodeUsage(resp.Usage, opt) // a loss refused is read from opt.Diag
		b.Set("usage", u)
	}
	if resp.ServiceMode == "priority" || resp.ServiceMode == "flex" {
		if _, kept := extra["serviceTier"]; !kept {
			b.Set("serviceTier", map[string]string{"type": resp.ServiceMode})
		}
	}
	b.Merge(extra)
	if opt.Diag != nil {
		lost := &wire.Diagnosis{}
		checkParts(lost, responseParts, resp.Parts, freeform, false, []string{ConverseName})
		opt.LostAll(lost)
	}
	reportUnwritten([]string{ConverseName}, resp, opt)
	return wire.JSONResponse(json.RawMessage(b.Bytes())), nil
}

// reportUnwritten reports what a Converse response has no field for: no id or model, a stop reason its
// words do not tell apart, and the usage counts it does not have.
func reportUnwritten(own []string, resp *neutral.Response, opt wire.ResponseOptions) {
	writes := []string{"usage.input_tokens", "usage.output_tokens", "usage.cache_read_tokens", "usage.cache_write_tokens"}
	stop := wireStop(resp.StopReason, resp.StopDetail)
	writes = append(writes, wire.StopDetailWrites(resp, stop)...)
	if stopReason(stop) == resp.StopReason {
		writes = append(writes, "stop_reason")
	} else {
		opt.Lost("stop_reason", "stop_reason", "Converse has no stop reason for %s", resp.StopReason)
	}
	if resp.ServiceMode == "priority" || resp.ServiceMode == "flex" {
		writes = append(writes, "service_mode")
	}
	wire.Unwritten(own, resp, opt, writes...)
}

// ---------------------------------------------------------------- errors

func (converse) DecodeError(wr *wire.Response) *neutral.Error {
	return runtime.DecodeError(ConverseName, wr)
}

func (converse) EncodeError(e *neutral.Error) *wire.Response {
	return runtime.EncodeError(ConverseName, e)
}

func (converse) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return newConverseDecoder(r, sc.Buffers())
}
func (converse) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeEventStream }

func (converse) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	return wire.ReportLost(converseLossKey, newConverseEncoder(w), opt, converse{}.EncodeResponse, streamLost)
}

// streamLost reports what ConverseStream loses beyond the whole answer: the parts it has no block for (it
// streams text, reasoning and tool calls), and the required members of the usage its metadata event
// requires (requiredUsage) where the answer has none.
func streamLost(r *neutral.Response, opt wire.ResponseOptions) {
	if r.Usage == nil {
		for _, m := range requiredUsage {
			_ = wire.UsageUnstated(opt, "usage."+m)
		}
	}
	for i, p := range r.Parts {
		switch p.Type {
		case neutral.PartText, neutral.PartRefusal, neutral.PartReasoning, neutral.PartToolCall:
		default:
			opt.Lost("part_"+string(p.Type), fmt.Sprintf("parts[%d]", i), "ConverseStream streams text, reasoning and tool calls only; it has no %s part", p.Type)
		}
	}
}

// converseLossKey is the key of what the Converse stream encoder loses (wire.ReportLost): it reads no option to decide.
var converseLossKey = wire.LossKey(ConverseName)

// answerOrigin marks the text parts of an answer as this dialect's: the model wrote them here, and a
// stream gives a text block citations of this dialect's form after its text, so the stream decoder opens
// every text part as this dialect's; the whole answer's text reads the same. Text a caller writes in a
// request has no origin.
func answerOrigin(parts []neutral.Part) {
	for i := range parts {
		if parts[i].Type == neutral.PartText {
			parts[i].Origin = ConverseName
		}
	}
}
