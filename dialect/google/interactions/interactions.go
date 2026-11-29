// Package interactions is the codec of the Gemini Interactions API (google.interactions).
//
// Wire format from the publisher's own documentation:
//   - https://aistudio.google.com/api-reference/interactions-api.md (Interaction resource, Content, Tool,
//     Step, InteractionSseEvent, ResponseFormat, ToolChoiceConfig, Usage)
//   - https://aistudio.google.com/api-reference/interactions-api/create-interaction.md (request body)
//   - https://aistudio.google.com/docs/api-errors.md (error codes and the error body)
//   - https://aistudio.google.com/docs/streaming.md, thinking.md, function-calling.md, structured-output.md,
//     tools.md, google-search.md, code-execution.md, url-context.md, computer-use.md, long-decode.md,
//     tokens.md, caching.md, interactions-overview.md, whats-new-gemini-3.6.md (sampling parameters)
//   - https://aistudio.google.com/docs/speech-generation.md (audio output: an audio response_format,
//     generation_config.speech_config; the mime_type values' table is in audio.go)
//
// The request's input is a string, one content block, a list of content blocks, or a list of steps
// (user_input, model_output, thought, function_call, function_result and built-in tool steps). A
// conversation is encoded as steps; a single user turn as a string or a list of content blocks.
//
// Two conventions keep a same-dialect round trip lossless where the neutral form has no place for a
// detail:
//   - Every part carries the Group of the step it came from (s0, s1, ...), so adjacent model_output
//     steps stay apart; an opaque part whose Group ends in ".step" is a whole step of a type this
//     package does not model, kept in Raw. A model_output step's own unmodeled fields are kept in its
//     first part's Extra under the key "$step".
//   - A wire value the neutral form carries in a normalized way (a thought summary, a function result, a
//     modality breakdown) is also kept as it came in Extra; the encoder writes the kept value back only
//     while it still says what the neutral fields say.
package interactions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "google.interactions"

// Path of interactions.create, relative to the API base URL.
const Path = "v1beta/interactions"

type codec struct{}

// Interactions is the Gemini Interactions API (google.interactions).
var Interactions = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

func (codec) RequestIDHeader() string { return "" }

func (codec) Name() string { return Name }

// ---------------------------------------------------------------- requests

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	e := &encoder{}
	m := opt.Model
	headers := wire.FeatureHeaders(Name, r, opt, nil)
	extra := r.Extra.Of(Name)
	var b wirejson.Builder
	if r.Model != "" {
		b.Set("model", r.Model)
	}
	in, err := e.input(r.Messages)
	if err != nil {
		return nil, err
	}
	if in != nil {
		b.Set("input", in)
	}
	if len(r.System) > 0 {
		var texts []string
		for _, p := range r.System {
			if p.Type == neutral.PartText { // CheckRequest reports the others
				texts = append(texts, p.Text)
			}
		}
		if len(texts) > 0 {
			b.Set("system_instruction", strings.Join(texts, "\n\n"))
		}
	}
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
	if rf := responseFormat(r, m, extra); rf != nil {
		b.Set("response_format", rf)
	}
	thinking, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	gc, err := generationConfig(r, extra)
	if err != nil {
		return nil, err
	}
	if gc != nil {
		b.Set("generation_config", gc)
	}
	if r.PreviousResponseID != "" {
		b.Set("previous_interaction_id", r.PreviousResponseID)
	}
	switch r.ServiceMode {
	case "":
	case "flex", "priority":
		b.Set("service_tier", r.ServiceMode)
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
	if r.Stream {
		b.Set("stream", true)
	}
	if r.Store != nil {
		b.Set("store", *r.Store)
	}
	b.Merge(without(extra, "generation_config"))
	for _, f := range thinking {
		b.SetPath(f.Path, f.Value)
	}
	return wire.WithHeaders(&wire.Outbound{Method: "POST", Path: Path,
		Headers: wire.JSONHeader(), Body: body.Bytes(b.Bytes())}, headers), nil
}

// generationConfig renders generation_config; nil when nothing is set.
func generationConfig(r *neutral.Request, extra map[string]json.RawMessage) (*wirejson.Builder, error) {
	var gc wirejson.Builder
	if r.Seed != nil {
		gc.Set("seed", *r.Seed)
	}
	if len(r.Stop) > 0 {
		gc.Set("stop_sequences", r.Stop)
	}
	if tc := toolChoice(r.ToolChoice); tc != nil {
		gc.Set("tool_choice", tc)
	}
	if r.MaxOutputTokens != nil {
		gc.Set("max_output_tokens", *r.MaxOutputTokens)
	}
	if r.Temperature != nil {
		gc.Set("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		gc.Set("top_p", *r.TopP)
	}
	if r.TopK != nil {
		gc.Set("top_k", *r.TopK)
	}
	if name, sc := speechConfig(r.Speech); sc != nil {
		gc.Set(name, sc)
	}
	raw, kept := extra["generation_config"]
	if kept {
		rest, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("extra generation_config: %w", err)
		}
		gc.Merge(rest)
	}
	if !kept && string(gc.Bytes()) == "{}" {
		return nil, nil
	}
	return &gc, nil
}

func toolChoice(c *neutral.ToolChoice) any {
	if c == nil {
		return nil
	}
	switch c.Mode {
	case neutral.ToolAuto:
		return "auto"
	case neutral.ToolNone:
		return "none"
	case neutral.ToolRequired:
		return "any"
	case neutral.ToolNamed:
		return map[string]any{"allowed_tools": map[string]any{"mode": "any", "tools": []string{c.Name}}}
	}
	return nil
}

func (e *encoder) tool(path string, t neutral.Tool, m *catalog.Model) (json.RawMessage, error) {
	if raw, ok := t.Raw[Name]; ok {
		return raw, nil
	} else if t.Raw != nil {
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
		if typ, ok := cfg["type"]; ok {
			b.Set("type", typ)
		} else {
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
	} else if t.Freeform {
		return nil, nil // CheckRequest reports it
	} else {
		b.Set("type", "function")
		b.Set("name", t.Name)
		if t.Description != "" {
			b.Set("description", t.Description)
		}
		if len(t.Parameters) > 0 {
			b.Set("parameters", t.Parameters)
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
	r := &neutral.Request{Model: o.String("model"), Thinking: wire.DecodeThinking(Name, "", o)}
	if raw, ok := o.TakeRaw("input"); ok {
		if r.Messages, err = decodeInput(raw); err != nil {
			return nil, fmt.Errorf("input: %w", err)
		}
	}
	if raw, ok := o["system_instruction"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			delete(o, "system_instruction")
			r.System = []neutral.Part{{Type: neutral.PartText, Text: s}}
		}
	}
	var tools []json.RawMessage
	if _, err := o.Take("tools", &tools); err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	for i, raw := range tools {
		t, err := decodeTool(raw)
		if err != nil {
			return nil, fmt.Errorf("tools[%d]: %w", i, err)
		}
		r.Tools = append(r.Tools, t)
	}
	decodeResponseFormat(o, r) // a shape this package does not model stays in o, kept whole
	if raw, ok := o.TakeRaw("generation_config"); ok {
		rest, err := decodeGenerationConfig(raw, r)
		if err != nil {
			return nil, fmt.Errorf("generation_config: %w", err)
		}
		if rest != nil {
			r.Extra.Set(Name, "generation_config", rest)
		}
	}
	r.PreviousResponseID = takeNonEmpty(o, "previous_interaction_id")
	if raw, ok := o["service_tier"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil && (s == "flex" || s == "priority") {
			delete(o, "service_tier")
			r.ServiceMode = s
		}
	}
	if raw, ok := o["stream"]; ok && string(raw) == "true" {
		delete(o, "stream")
		r.Stream = true
	}
	var store bool
	if ok, _ := o.Take("store", &store); ok {
		r.Store = &store
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

// decodeGenerationConfig reads generation_config into the request; it returns the fields it does not
// model, as an object, or nil.
func decodeGenerationConfig(raw json.RawMessage, r *neutral.Request) (json.RawMessage, error) {
	gc, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	var seed int64
	if ok, err := gc.Take("seed", &seed); err != nil {
		return nil, err
	} else if ok {
		r.Seed = &seed
	}
	if _, err := gc.Take("stop_sequences", &r.Stop); err != nil {
		return nil, err
	}
	if tr, ok := gc.TakeRaw("tool_choice"); ok {
		if r.ToolChoice = decodeToolChoice(tr); r.ToolChoice == nil {
			gc["tool_choice"] = tr
		}
	}
	var n int
	if ok, err := gc.Take("max_output_tokens", &n); err != nil {
		return nil, err
	} else if ok {
		r.MaxOutputTokens = &n
	}
	for _, f := range []struct {
		name string
		dst  **float64
	}{{"temperature", &r.Temperature}, {"top_p", &r.TopP}} {
		var v float64
		if ok, err := gc.Take(f.name, &v); err != nil {
			return nil, err
		} else if ok {
			*f.dst = &v
		}
	}
	var k int
	if ok, err := gc.Take("top_k", &k); err != nil {
		return nil, err
	} else if ok {
		r.TopK = &k
	}
	decodeSpeechConfig(gc, r)
	if gc.Rest() == nil && string(bytes.TrimSpace(raw)) != "{}" {
		return nil, nil
	}
	return json.Marshal(map[string]json.RawMessage(gc))
}

func decodeToolChoice(raw json.RawMessage) *neutral.ToolChoice {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "auto":
			return &neutral.ToolChoice{Mode: neutral.ToolAuto}
		case "none":
			return &neutral.ToolChoice{Mode: neutral.ToolNone}
		case "any":
			return &neutral.ToolChoice{Mode: neutral.ToolRequired}
		}
		return nil // validated, or a mode this package does not model
	}
	var c struct {
		AllowedTools struct {
			Mode  string   `json:"mode"`
			Tools []string `json:"tools"`
		} `json:"allowed_tools"`
	}
	if json.Unmarshal(raw, &c) != nil || c.AllowedTools.Mode != "any" || len(c.AllowedTools.Tools) != 1 {
		return nil
	}
	tc := &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: c.AllowedTools.Tools[0]}
	if b, _ := json.Marshal(toolChoice(tc)); !wirejson.Equal(b, raw) {
		return nil // fields this package does not model
	}
	return tc
}

// decodeOutput reads response_format; nil when it is not one text format this package models.
func decodeOutput(raw json.RawMessage) *neutral.OutputFormat {
	o, err := wirejson.Parse(raw)
	if err != nil || o.String("type") != "text" {
		return nil
	}
	mime := o.String("mime_type")
	schema, hasSchema := o.TakeRaw("schema")
	if o.Rest() != nil {
		return nil
	}
	switch {
	case mime == "application/json" && hasSchema:
		return &neutral.OutputFormat{Type: "json_schema", Schema: schema}
	case mime == "application/json":
		return &neutral.OutputFormat{Type: "json"}
	case mime == "text/plain" && !hasSchema:
		return &neutral.OutputFormat{Type: "text"}
	}
	return nil
}

func decodeTool(raw json.RawMessage) (neutral.Tool, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Tool{}, err
	}
	typ := peekString(o, "type")
	if typ == "function" {
		delete(o, "type")
		t := neutral.Tool{Name: o.String("name"), Description: takeNonEmpty(o, "description")}
		t.Parameters, _ = o.TakeRaw("parameters")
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

// decodeInput reads the input: a string, one content block, a list of content blocks or a list of steps.
func decodeInput(raw json.RawMessage) ([]neutral.Message, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: s}}}}, nil
	}
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] == '{' {
		p, err := decodeContent(raw)
		if err != nil {
			return nil, err
		}
		return []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{p}}}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if isContentList(items) {
		parts, err := decodeContentList(raw)
		if err != nil {
			return nil, err
		}
		return []neutral.Message{{Role: neutral.RoleUser, Parts: parts}}, nil
	}
	var out []neutral.Message
	for i, it := range items {
		_, role, parts, mextra, err := decodeStep(it, stepGroup(i), false)
		if err != nil {
			return nil, fmt.Errorf("[%d]: %w", i, err)
		}
		n := len(out)
		if role != neutral.RoleUser && n > 0 && out[n-1].Role == role {
			out[n-1].Parts = append(out[n-1].Parts, parts...)
			continue
		}
		m := neutral.Message{Role: role, Parts: parts}
		if mextra != nil {
			m.Extra = neutral.Extra{Name: mextra}
		}
		out = append(out, m)
	}
	return out, nil
}

// isContentList reports whether a non-empty list holds content blocks rather than steps.
func isContentList(items []json.RawMessage) bool {
	if len(items) == 0 {
		return false
	}
	for _, it := range items {
		var h struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(it, &h)
		if _, ok := contentTypes[h.Type]; !ok {
			return false
		}
	}
	return true
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	var p struct {
		Model  string `json:"model"`
		Agent  string `json:"agent"`
		Stream bool   `json:"stream"`
	}
	err := json.Unmarshal(w.Body, &p)
	if p.Model == "" {
		p.Model = p.Agent
	}
	return wire.Peek{Model: p.Model, Stream: p.Stream}, err
}

// ---------------------------------------------------------------- built-in tools from the registry

// builtinByType finds the neutral name of a tool type in the registry's Interactions API tool types.
func builtinByType(typ string) (string, bool) {
	t, ok := catalog.Vocabulary().ToolType(Name, typ)
	return t.Tool, ok
}

// typeOfBuiltin is the Interactions API tool type of a neutral tool, where the registry has exactly one.
func typeOfBuiltin(name string) (string, bool) {
	return catalog.Vocabulary().TypeOf(Name, name)
}

// mcpStep is the stem of the MCP server tool steps (mcp_server_tool_call, mcp_server_tool_result).
const mcpStep = "mcp_server_tool"

// toolOfStep is the tool name of a built-in tool step type (google_search_call -> web_search).
func toolOfStep(stepType string) string {
	stem := strings.TrimSuffix(strings.TrimSuffix(stepType, "_call"), "_result")
	if stem == mcpStep {
		return "mcp_server"
	}
	if n, ok := builtinByType(stem); ok {
		return n
	}
	return stem
}

// stepOfTool is the step type of a built-in tool's call or result (suffix "_call" or "_result").
func stepOfTool(name, suffix string) string {
	if name == "mcp_server" {
		return mcpStep + suffix
	}
	if t, ok := typeOfBuiltin(name); ok {
		return t + suffix
	}
	return name + suffix
}

// ---------------------------------------------------------------- responses

// statusStop maps an interaction status to a stop reason; in_progress has none yet.
var statusStop = map[string]neutral.StopReason{
	"completed": neutral.StopEnd, "requires_action": neutral.StopToolCall,
	"requires_continuation": neutral.StopPause, "incomplete": neutral.StopMaxTokens,
	"failed": neutral.StopOther, "cancelled": neutral.StopOther, "in_progress": "",
}

// blockedCodes are the error codes of generation blocked by policy (api-errors "Generation blocked codes").
var blockedCodes = map[string]bool{
	"safety": true, "recitation": true, "language": true, "prohibited_content": true, "spii": true,
	"blocklist": true, "image_safety": true, "image_prohibited_content": true, "image_recitation": true,
	"image_other": true, "content_blocked": true,
}

func stopReason(status string, errs json.RawMessage) neutral.StopReason {
	if status == "failed" && errs != nil {
		var list []struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(errs, &list)
		for _, e := range list {
			if blockedCodes[e.Code] {
				return neutral.StopContentFilter
			}
		}
	}
	if r, ok := statusStop[status]; ok {
		return r
	}
	return neutral.StopOther
}

func wireStatus(r neutral.StopReason, detail string) string {
	if detail != "" {
		if s, ok := statusStop[detail]; ok && (s == r || detail == "failed" && r == neutral.StopContentFilter) {
			return detail
		}
	}
	switch r {
	case neutral.StopToolCall:
		return "requires_action"
	case neutral.StopPause:
		return "requires_continuation"
	case neutral.StopMaxTokens, neutral.StopContextFull:
		return "incomplete"
	case neutral.StopContentFilter, neutral.StopOther:
		return "failed"
	}
	return "completed"
}

func (codec) DecodeResponse(wr *wire.Response) (*neutral.Response, error) {
	body := wr.Body
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, err
	}
	if _, isErr := o["error"]; isErr && o["id"] == nil {
		return nil, fmt.Errorf("the body is an error: %s", body)
	}
	r := &neutral.Response{ID: o.String("id"), Model: takeNonEmpty(o, "model"), Origin: Name}
	if raw, ok := o.TakeRaw("steps"); ok {
		if r.Parts, err = decodeResponseSteps(raw); err != nil {
			return nil, fmt.Errorf("steps: %w", err)
		}
	}
	status := o.String("status")
	r.StopReason, r.StopDetail = stopReason(status, o["errors"]), status
	if raw, ok := o.TakeRaw("usage"); ok {
		if r.Usage, err = decodeUsage(raw); err != nil {
			return nil, fmt.Errorf("usage: %w", err)
		}
		if r.Usage != nil {
			r.Usage.Raw = raw
		}
	}
	r.ServiceMode = serviceMode(o["service_tier"]) // service_tier stays in Extra as it came
	if rest := o.Rest(); rest != nil {
		r.Extra = neutral.Extra{Name: rest}
	}
	return r, nil
}

func serviceMode(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil && (s == "flex" || s == "priority") {
		return s
	}
	return ""
}

func decodeResponseSteps(raw json.RawMessage) ([]neutral.Part, error) {
	var steps []json.RawMessage
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, err
	}
	parts := []neutral.Part{}
	for i, s := range steps {
		_, _, ps, _, err := decodeStep(s, stepGroup(i), true)
		if err != nil {
			return nil, fmt.Errorf("[%d]: %w", i, err)
		}
		parts = append(parts, ps...)
	}
	return parts, nil
}

func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	e := &encoder{}
	extra := resp.Extra.Of(Name)
	var b wirejson.Builder
	b.Set("id", resp.ID)
	if resp.Model != "" {
		b.Set("model", resp.Model)
	}
	b.Set("status", wireStatus(resp.StopReason, resp.StopDetail))
	steps := []json.RawMessage{}
	if err := e.steps("parts", resp.Parts, "model_output", nil, &steps); err != nil {
		return nil, err
	}
	b.Set("steps", steps)
	if resp.Usage != nil {
		b.Set("usage", encodeUsage(resp.Usage))
	}
	tier := serviceMode(mustJSON(resp.ServiceMode)) // the modes the response says: flex, priority
	if _, ok := extra["service_tier"]; !ok && tier != "" {
		b.Set("service_tier", tier)
	}
	b.Merge(extra)
	if opt.Diag != nil {
		lost := &wire.Diagnosis{}
		checkParts(lost, func() string { return "parts" }, resp.Parts, false, Name)
		opt.LostAll(lost)
	}
	writes := []string{"id", "model", "usage.input_tokens", "usage.output_tokens", "usage.cache_read_tokens",
		"usage.input_by_modality"}
	// the tool-use and reasoning counts, but where a part of a sum not stated (lost)
	if u := resp.Usage; u != nil {
		left := gc.PartsLeftOut(u, u.Extra.Of(Name), "total_tool_use_tokens", "total_thought_tokens")
		for _, f := range [...]string{"usage.tool_input_tokens", "usage.reasoning_tokens"} {
			if !slices.Contains(left, f) {
				writes = append(writes, f)
			}
		}
	}
	if tier == resp.ServiceMode {
		writes = append(writes, "service_mode")
	}
	for _, meter := range groundingMeters {
		writes = append(writes, "usage.tool_uses["+meter+"]")
	}
	status := wireStatus(resp.StopReason, resp.StopDetail)
	writes = append(writes, wire.StopDetailWrites(resp, status)...)
	if stopReason(status, nil) == resp.StopReason {
		writes = append(writes, "stop_reason")
	} else {
		opt.Lost("stop_reason", "stop_reason", "an interaction has no status for stop reason %s", resp.StopReason)
	}
	wire.Unwritten([]string{Name}, resp, opt, writes...)
	return wire.JSONResponse(b.Bytes()), nil
}

// ---------------------------------------------------------------- usage

// Usage meters of the grounding tool counts (the catalog's price meters).
var groundingMeters = map[string]string{"google_search": "google_search_queries", "google_maps": "google_maps_queries"}

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder). An
// interaction states its service tier outside the usage object.
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

// usageCounts are the counts of a usage object decodeUsage reads, in the order decodeUsage takes them:
// the Reported field each sets where read, and the count each stands for where unread (the sum it is a
// part of: InputTokens is total_input_tokens + total_tool_use_tokens, OutputTokens total_output_tokens +
// total_thought_tokens).
var usageCounts = [...]struct {
	name  string
	f     neutral.UsageFields
	count neutral.UsageCount
}{{"total_input_tokens", neutral.UsageInputTokens, neutral.CountOf(neutral.UsageInputTokens)},
	{"total_output_tokens", neutral.UsageOutputTokens, neutral.CountOf(neutral.UsageOutputTokens)},
	{"total_thought_tokens", neutral.UsageReasoningTokens, neutral.CountOf(neutral.UsageOutputTokens)},
	{"total_cached_tokens", neutral.UsageCacheReadTokens, neutral.CountOf(neutral.UsageCacheReadTokens)},
	{"total_tool_use_tokens", neutral.UsageToolInputTokens, neutral.CountOf(neutral.UsageInputTokens)}}

// decodeUsage normalizes usage: total_output_tokens leaves out thought tokens, and tool-use prompt tokens
// (total_tool_use_tokens, ToolInputTokens) are input counted apart from total_input_tokens. Every member
// stays in Extra as it came but the counts read (a count stated as null stays too); the modality
// breakdowns and grounding_tool_count, which the neutral form only derives, are written back from there
// while they still say what it says.
//
// Usage (https://aistudio.google.com/api-reference/interactions-api, checked 2026-11-19) gives
// total_input_tokens ("Number of tokens in the prompt (context)") with input_tokens_by_modality, and
// total_tool_use_tokens ("Number of tokens present in tool-use prompt(s)") with tool_use_tokens_by_modality
// apart. InputTokens is their sum, so InputByModality, which splits InputTokens, adds the two modality
// lists, as the generateContent codec does with promptTokensDetails and toolUsePromptTokensDetails.
//
// A count that is no count (a string, a fraction, a negative number), the object's own or a list
// entry's, is left out, recorded in Usage.Unread ("total_output_tokens",
// "input_tokens_by_modality.1.tokens", "grounding_tool_count.0.count") standing for the count it is part
// of (InputTokens or OutputTokens, which are then not stated, the other part of the sum kept in Extra as
// it came; CacheReadTokens; its modality's or meter's key), and kept in Extra as it came. An error is
// only for an object that cannot be read.
func decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	// Reported: each count whose member is present and not null, a zero one too (written again as 0);
	// InputTokens by total_input_tokens, OutputTokens by total_output_tokens, their base members
	u := &neutral.Usage{}
	var n [len(usageCounts)]int
	var read, bad uint8 // by bit (1 << index)
	for i, c := range &usageCounts {
		v, ok := o[c.name]
		if !ok {
			continue
		}
		switch x, stated, good := jsonscan.Count(v); {
		case !good:
			u.AddUnread(c.name, v, c.count) // kept in Extra as it came
			bad |= 1 << i
		case stated:
			n[i], u.Reported, read = x, u.Reported|c.f, read|1<<i
		}
	}
	// a sum with a part unread is not stated, its other part kept as it came
	for _, s := range [...]struct {
		a, b int
		f    neutral.UsageFields
	}{{0, 4, neutral.UsageInputTokens}, {1, 2, neutral.UsageOutputTokens}} {
		if bad&(1<<s.a|1<<s.b) != 0 {
			u.Reported &^= s.f
			read &^= 1<<s.a | 1<<s.b
		}
	}
	for i, c := range &usageCounts {
		if read&(1<<i) != 0 {
			delete(o, c.name)
		}
	}
	in, out, thought, cached, tool := n[0], n[1], n[2], n[3], n[4]
	u.InputTokens, u.ToolInputTokens, u.CacheReadTokens = in+tool, tool, cached
	u.OutputTokens, u.ReasoningTokens = out+thought, thought
	if bad&(1<<0|1<<4) != 0 {
		u.InputTokens = 0
	}
	if bad&(1<<1|1<<2) != 0 {
		u.OutputTokens = 0
	}
	u.InputByModality = inputByModality(u, o["input_tokens_by_modality"], o["tool_use_tokens_by_modality"])
	u.ToolUses = toolUses(u, o["grounding_tool_count"])
	if rest := o.Rest(); rest != nil {
		u.Extra = neutral.Extra{Name: rest}
	}
	return u, nil
}

type modalityTokens struct {
	Modality string `json:"modality"`
	Tokens   int    `json:"tokens"`
}

// inputByModality adds the input_tokens_by_modality and tool_use_tokens_by_modality lists (countList),
// their unread counts recorded in u (nil: not recorded); a modality either does not know is left out,
// every one where either is no list.
func inputByModality(u *neutral.Usage, in, tool json.RawMessage) map[string]int {
	var m map[string]int
	for _, l := range [...]struct {
		name string
		raw  json.RawMessage
	}{{"input_tokens_by_modality", in}, {"tool_use_tokens_by_modality", tool}} {
		if l.raw == nil || jsonscan.IsNull(l.raw) {
			continue
		}
		var ok bool
		if m, ok = countList(u, m, l.name, l.raw, "modality", "tokens", modalityName, neutral.UsageInputByModality); !ok {
			return nil
		}
	}
	return known(m)
}

// toolUses reads grounding_tool_count ([{type, count}], countList) by the meter of each type, its unread
// counts recorded in u (nil: not recorded).
func toolUses(u *neutral.Usage, raw json.RawMessage) map[string]int {
	if raw == nil || jsonscan.IsNull(raw) {
		return nil
	}
	m, _ := countList(u, nil, "grounding_tool_count", raw, "type", "count", meterOf, neutral.UsageToolUses)
	return known(m)
}

// meterOf is the usage meter of a grounding tool type.
func meterOf(typ []byte) string {
	if meter := groundingMeters[string(typ)]; meter != "" {
		return meter
	}
	return string(typ)
}

// countList adds a list of counted entries ({"modality", "tokens"}, {"type", "count"}), the usage member
// named list, to m (made where nil and needed) by each entry's key member as name maps it, the counts of
// one name added up. An entry whose count is no count (a string, a fraction, a negative number) is
// recorded in u.Unread (u nil: not recorded) as list.i.count, standing for its name's key of the count
// map cm, and its name's count is not known (-1), as
// is one stating its count as null or leaving it out; an entry's other members are not read. ok is false
// for a value that is not a list, recorded unread as list.
func countList(u *neutral.Usage, m map[string]int, list string, raw []byte, key, count string, name func([]byte) string, cm neutral.UsageMap) (map[string]int, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		unread(u, list, raw)
		return m, false
	}
	i := -1
	_, err := jsonscan.Elements(raw, 0, func(s, e int) bool {
		i++
		nm, n, counted, ok := countEntry(u, list, i, raw[s:e], key, count, name, cm)
		if !ok {
			return true // no name to count it by
		}
		if m == nil {
			m = map[string]int{}
		}
		if p := m[nm]; !counted || p < 0 {
			m[nm] = -1
		} else {
			m[nm] = p + n
		}
		return true
	})
	if err != nil {
		unread(u, list, raw)
		return m, false
	}
	return m, true
}

// countEntry reads entry i of a list countList adds, el: its key member's name as name maps it and its
// count, counted where it is stated and a count, an unreadable one recorded in u as list.i.count
// standing for the name's key of cm (for none apart where the entry has no name); ok is false for an
// entry with no name to count it by. It is a function of its own so that its iterator is
// not in the frame the counts are added up in.
func countEntry(u *neutral.Usage, list string, i int, el []byte, key, count string, name func([]byte) string, cm neutral.UsageMap) (nm string, n int, counted, ok bool) {
	var k, v []byte
	var kn string
	it := jsonscan.Open(el)
	for {
		mb, ok := it.Next()
		if !ok {
			break
		}
		switch {
		case mb.Is(key):
			k = el[mb.Start:mb.End]
		case mb.Is(count):
			v, kn = el[mb.Start:mb.End], mb.Name()
		}
	}
	if it.Err() != nil || len(k) < 2 || k[0] != '"' {
		if v != nil {
			if _, _, ok := jsonscan.Count(v); !ok {
				unreadEntry(u, list, i, kn, v, neutral.UsageCount{})
			}
		}
		return "", 0, false, false
	}
	if bytes.IndexByte(k, '\\') >= 0 { // a name with escapes, read as encoding/json reads one
		q, _ := jsonscan.String(k)
		k = []byte(q)
	} else {
		k = k[1 : len(k)-1]
	}
	nm = name(k)
	n, stated, ok := jsonscan.Count(v)
	if !ok {
		unreadEntry(u, list, i, kn, v, neutral.CountIn(cm, nm))
	}
	return nm, n, ok && stated, true
}

// unread records a value that could not be read in u (nil: not recorded), standing for no count apart
// (a list that is no list).
func unread(u *neutral.Usage, name string, v []byte) {
	if u != nil {
		u.AddUnread(name, v, neutral.UsageCount{})
	}
}

// unreadEntry records entry i's count member that could not be read in u (nil: not recorded), as
// list.i.member standing for c. It is not inlined: the name's buffers stay out of the list walk's frame, which the
// usage of a streamed event is read on.
//
//go:noinline
func unreadEntry(u *neutral.Usage, list string, i int, member string, v []byte, c neutral.UsageCount) {
	if u != nil {
		u.AddUnread(list+"."+strconv.Itoa(i)+"."+member, v, c)
	}
}

// known is counts less the names whose count is not known (-1).
func known(counts map[string]int) map[string]int {
	for k, n := range counts {
		if n < 0 {
			delete(counts, k)
		}
	}
	if len(counts) == 0 {
		return nil
	}
	return counts
}

// modalityName is a modality as a string, without allocating for the API's own.
func modalityName(b []byte) string {
	for _, m := range []string{"text", "image", "audio", "video", "document"} {
		if string(b) == m {
			return m
		}
	}
	return string(b)
}

var modalityOrder = []string{"text", "image", "audio", "video", "document"}

func encodeUsage(u *neutral.Usage) json.RawMessage {
	// a kept list holds no readable count u names unread (gc.UnstatedLists)
	extra := gc.UnstatedLists(u, u.Extra.Of(Name), countLists[:]...)
	tool := u.ToolInputTokens
	var b wirejson.Builder
	// each count u states (neutral.Usage.States; a reported 0 is written as 0), never below 0; one kept
	// is written as it came. total_input_tokens and total_output_tokens are differences: left out where a
	// part is not stated (a subtrahend of 0 not named unread takes nothing away). The Usage object marks
	// no member required, nor the Interaction its usage
	// (https://aistudio.google.com/api-reference/interactions-api, checked 2026-11-22): a count not
	// stated is left out, no loss.
	stated := func(_ int, f neutral.UsageFields) bool { return u.States(neutral.CountOf(f)) }
	part := func(v int, f neutral.UsageFields) bool {
		return stated(v, f) || v == 0 && !u.Unstated(neutral.CountOf(f))
	}
	count := func(k string, v int, ok bool) {
		if _, kept := extra[k]; !kept && ok && v >= 0 {
			b.Set(k, v)
		}
	}
	count("total_input_tokens", u.InputTokens-tool, stated(u.InputTokens, neutral.UsageInputTokens) && part(tool, neutral.UsageToolInputTokens))
	count("total_cached_tokens", u.CacheReadTokens, stated(u.CacheReadTokens, neutral.UsageCacheReadTokens))
	count("total_output_tokens", u.OutputTokens-u.ReasoningTokens,
		stated(u.OutputTokens, neutral.UsageOutputTokens) && part(u.ReasoningTokens, neutral.UsageReasoningTokens))
	// a part of a sum decodeUsage forms only where the sum is stated (gc.PartsLeftOut)
	count("total_thought_tokens", u.ReasoningTokens, stated(u.ReasoningTokens, neutral.UsageReasoningTokens) &&
		stated(u.OutputTokens, neutral.UsageOutputTokens))
	count("total_tool_use_tokens", tool, stated(tool, neutral.UsageToolInputTokens) && stated(u.InputTokens, neutral.UsageInputTokens))
	// total_tokens is written as it came, if it came: the API's total may hold tokens the neutral counts
	// do not (other internal tokens)
	// the modality breakdown and the grounding counts: as they came while they still say what
	// InputByModality and ToolUses say, or where the usage has counts that could not be read and the list
	// came
	var stale []string
	unread := len(u.Unread) > 0
	if !(unread && extra["input_tokens_by_modality"] != nil) && !sameCounts(inputByModality(nil, extra["input_tokens_by_modality"], extra["tool_use_tokens_by_modality"]), u.InputByModality) {
		stale = append(stale, "input_tokens_by_modality")
		toolBy := inputByModality(nil, nil, extra["tool_use_tokens_by_modality"])
		l := []modalityTokens{}
		for _, k := range orderedKeys(u.InputByModality, modalityOrder) {
			if v := u.InputByModality[k] - toolBy[k]; v > 0 {
				l = append(l, modalityTokens{k, v})
			}
		}
		if len(l) > 0 {
			b.Set("input_tokens_by_modality", l)
		}
	}
	if !(unread && extra["grounding_tool_count"] != nil) && !sameCounts(toolUses(nil, extra["grounding_tool_count"]), u.ToolUses) {
		stale = append(stale, "grounding_tool_count")
		type count struct {
			Type  string `json:"type"`
			Count int    `json:"count"`
		}
		back := map[string]string{}
		for k, v := range groundingMeters {
			back[v] = k
		}
		var l []count
		for _, k := range orderedKeys(u.ToolUses, nil) {
			if u.ToolUses[k] < 0 {
				continue
			}
			typ := back[k]
			if typ == "" {
				typ = k
			}
			l = append(l, count{typ, u.ToolUses[k]})
		}
		if len(l) > 0 {
			b.Set("grounding_tool_count", l)
		}
	}
	b.Merge(without(extra, stale...))
	return b.Bytes()
}

// countLists are the count lists of a usage object whose counts decodeUsage reads.
var countLists = [...]gc.CountList{
	{Name: "input_tokens_by_modality", Key: "modality", Count: "tokens", Map: neutral.UsageInputByModality, Of: modalityName},
	{Name: "tool_use_tokens_by_modality", Key: "modality", Count: "tokens", Map: neutral.UsageInputByModality, Of: modalityName},
	{Name: "grounding_tool_count", Key: "type", Count: "count", Map: neutral.UsageToolUses, Of: meterOf},
}

func sameCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- errors

// Error codes, as https://ai.google.dev/gemini-api/docs/api-errors lists them for the Interactions API
// (checked 2026-11-19): the standard codes with their statuses, the generation blocked codes (moderation,
// the code as its category), payment_required (a depleted Prepay balance) and quota_exceeded (the daily
// quota).

var errorKinds = map[string]neutral.ErrorKind{
	"payment_required": neutral.ErrPayment, "invalid_request": neutral.ErrInvalidRequest, "failed_precondition": neutral.ErrInvalidRequest,
	"out_of_range": neutral.ErrInvalidRequest, "parameter_unknown": neutral.ErrInvalidRequest,
	"unimplemented": neutral.ErrInvalidRequest, "authentication": neutral.ErrAuthentication,
	"permission_denied": neutral.ErrPermission, "not_found": neutral.ErrNotFound,
	"model_not_found": neutral.ErrNotFound, "rate_limit_exceeded": neutral.ErrRateLimit,
	"quota_exceeded": neutral.ErrRateLimit, "too_many_requests": neutral.ErrRateLimit,
	"api_error": neutral.ErrServer, "service_unavailable": neutral.ErrOverloaded,
	"deadline_exceeded": neutral.ErrTimeout, "gateway_timeout": neutral.ErrTimeout,
}

// errorCodes are the code and HTTP status an error kind is sent with. A too-large body has no code of
// its own; the API falls back to the snake_case HTTP status name.
var errorCodes = map[neutral.ErrorKind]struct {
	code   string
	status int
}{
	neutral.ErrInvalidRequest: {"invalid_request", 400}, neutral.ErrAuthentication: {"authentication", 401},
	neutral.ErrPayment:    {"payment_required", 402},
	neutral.ErrPermission: {"permission_denied", 403}, neutral.ErrNotFound: {"not_found", 404},
	neutral.ErrTooLarge: {"payload_too_large", 413}, neutral.ErrRateLimit: {"rate_limit_exceeded", 429},
	neutral.ErrServer: {"api_error", 500}, neutral.ErrOverloaded: {"service_unavailable", 503},
	neutral.ErrTimeout: {"deadline_exceeded", 504}, neutral.ErrOther: {"api_error", 500},
}

// neutralError reads an error object, {"code", "message"}; the older Google body ({"code": <status>,
// "message", "status"}) reads too, its status name lowercased as the code. Other members are kept.
func neutralError(raw json.RawMessage, status int) *neutral.Error {
	var w struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Status  string          `json:"status"`
	}
	_ = json.Unmarshal(raw, &w)
	e := &neutral.Error{Status: status, Message: w.Message, Origin: Name}
	known := []string{"message"}
	var code string
	if json.Unmarshal(w.Code, &code) == nil {
		known = append(known, "code")
	} else {
		code = strings.ToLower(w.Status)
	}
	e.Code = code
	wire.KeepMembers(e, raw, "", known...)
	if k, ok := errorKinds[code]; ok {
		e.Kind = k
	}
	switch {
	case code == "payment_required":
		e.Reason = neutral.ReasonInsufficientBalance
	case code == "quota_exceeded":
		e.Reason = neutral.ReasonQuotaExhausted
	case blockedCodes[code]:
		e.Reason, e.Category = neutral.ReasonModeration, code
	}
	return e
}

func (codec) DecodeError(wr *wire.Response) *neutral.Error {
	status, body := wr.Status, wr.Body
	var w struct {
		Error json.RawMessage `json:"error"`
	}
	var e *neutral.Error
	if json.Unmarshal(body, &w) == nil && len(w.Error) > 0 && w.Error[0] == '{' {
		e = neutralError(w.Error, status)
		wire.KeepMembers(e, body, wire.BodyMember, "error")
	} else {
		e = &neutral.Error{Status: status, Message: string(body), Origin: Name}
	}
	if e.Kind == "" {
		e.Kind = wire.KindOfStatus(status)
	}
	return e
}

// errorObject is the error object of an error, {"code", "message"} with the members kept from this
// dialect (an older body's numeric code and status name included).
func errorObject(e *neutral.Error) map[string]any {
	c, ok := errorCodes[e.Kind]
	if !ok {
		c = errorCodes[neutral.ErrOther]
	}
	code := c.code
	if e.Origin == Name && e.Code != "" {
		code = e.Code
	}
	obj := map[string]any{"code": code, "message": e.Message}
	for k, v := range wire.KeptMembers(e, Name, "") {
		obj[k] = v
	}
	return obj
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	c, ok := errorCodes[e.Kind]
	if !ok {
		c = errorCodes[neutral.ErrOther]
	}
	status := c.status
	if e.Origin == Name && e.Status != 0 {
		status = e.Status
	}
	body := wire.Merge(map[string]any{"error": errorObject(e)}, wire.KeptMembers(e, Name, wire.BodyMember))
	b, _ := json.Marshal(body)
	return wire.JSONError(status, b)
}

// ---------------------------------------------------------------- helpers

// peekString reads a string field without removing it.
func peekString(o wirejson.Object, name string) string {
	var s string
	if raw, ok := o[name]; ok {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

// takeNonEmpty removes a string field when it is a non-empty string; otherwise it stays for Rest.
func takeNonEmpty(o wirejson.Object, name string) string {
	s := peekString(o, name)
	if s != "" {
		delete(o, name)
	}
	return s
}

// takeTrue removes a boolean field when it is true.
func takeTrue(o wirejson.Object, name string) bool {
	if string(o[name]) == "true" {
		delete(o, name)
		return true
	}
	return false
}

func intOf(raw json.RawMessage) int {
	if n, ok := jsonscan.Int(raw); ok {
		return n
	}
	var n int
	if raw != nil && json.Unmarshal(raw, &n) == nil {
		return n
	}
	return 0
}

// without returns the fields but the named ones.
func without(m map[string]json.RawMessage, names ...string) map[string]json.RawMessage {
	if m == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		out[k] = v
	}
	for _, n := range names {
		delete(out, n)
	}
	return out
}

func sortedKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// orderedKeys lists a map's keys: those in first in its order, then the rest sorted.
func orderedKeys(m map[string]int, first []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range first {
		if _, ok := m[k]; ok {
			out, seen[k] = append(out, k), true
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return newStreamDecoder(r, sc.Buffers())
}
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	return wire.ReportLost(lossKey, newStreamEncoder(w), opt, codec{}.EncodeResponse)
}

// lossKey is the key of what this dialect's stream encoder loses (wire.ReportLost): it reads no option to decide.
var lossKey = wire.LossKey(Name)
