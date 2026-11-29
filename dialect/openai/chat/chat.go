// Package chat is the codec of the OpenAI Chat Completions API (openai.chat_completions).
//
// Wire format read from OpenAI's own reference and guides (checked 2026-11-18):
//   - https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create
//   - https://developers.openai.com/api/reference/resources/chat/subresources/completions/streaming-events
//   - https://developers.openai.com/api/docs/guides/prompt-caching (breakpoints, cache write usage)
//   - https://developers.openai.com/api/docs/guides/file-inputs (Chat Completions takes PDF files only)
//   - https://developers.openai.com/api/docs/guides/error-codes (error body, types and statuses)
//   - https://developers.openai.com/api/docs/guides/reasoning (reasoning_effort)
//   - the create reference's modalities and audio {voice, format} (audio output, checked 2026-11-20): the
//     format values wav, aac, mp3, flac, opus and pcm16 are described as the registry audio_formats words
//     of the same name (pcm16 as pcm), as audio.go says
//
// and the extensions of compatible APIs (checked 2026-11-18):
//   - https://api-docs.deepseek.com/api/create-chat-completion and
//     https://api-docs.deepseek.com/guides/thinking_mode (reasoning_content; prompt_cache_hit_tokens and
//     prompt_cache_miss_tokens, which sum to prompt_tokens)
//   - https://platform.kimi.ai/docs/guide/use-kimi-k2-thinking-model and
//     https://docs.z.ai/guides/capabilities/thinking-mode (reasoning_content, sent back unmodified)
//   - https://openrouter.ai/docs/use-cases/reasoning-tokens (reasoning, reasoning_details) and
//     https://openrouter.ai/docs/use-cases/usage-accounting (usage cost, in credits)
//
// Chat Completions has fields the neutral form does not model. They are kept in Extra under this
// dialect's name; keys that start with "@" are this codec's own bookkeeping and never go on the wire:
//
//   - "@message" on the first part of Request.System of each leading system or developer message: the message
//     without its content (its role, name, ...), so the messages come back as they were.
//
// System and developer messages inside the conversation are RoleSystem messages, and legacy function
// messages RoleTool messages; their wire role is kept in Extra as the "role" field.
//   - "@part" on a refusal part: the refusal was a content part, not the message's refusal field.
//   - "@choice", "@message" and "@choices" on a response: the first choice's and its message's fields
//     the neutral form does not model, and the other choices, whole.
//   - "@field", "@detail" and "@raw" on a reasoning part: the message field it came in, and a
//     reasoning_details block's other fields (or the whole block, of a type this package does not know).
//   - "@prompt_cache", "@no_prompt_tokens_details" and "@no_completion_tokens_details" on usage: DeepSeek's
//     cache counts came and agree with the neutral counts; a details object did not come.
//   - "@no_prompt_tokens", "@no_completion_tokens" and "@no_total_tokens" on usage: a compatible API left
//     the count out (a count it did not state is not written again as 0).
package chat

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"

	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/apis"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/apierror"
	"github.com/Bowl42/modelwire/internal/peek"
	"github.com/Bowl42/modelwire/internal/ratelimit"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "openai.chat_completions"

// Path of the endpoint, relative to the API base URL.
const Path = "chat/completions"

type codec struct{}

// Completions is the OpenAI Chat Completions API (openai.chat_completions).
var Completions = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

func (codec) RequestIDHeader() string { return "x-request-id" }

func (codec) Name() string { return Name }

func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.Event] {
	return newStreamDecoder(r, sc.Buffers())
}
func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.Event] {
	force, err := forcedField(opt.ReasoningField)
	replay := replayField(opt.Model)
	enc := newStreamEncoder(w, replay, force)
	enc.err, enc.clock = err, opt.Created
	// what the encoder loses of reasoning depends on the field it writes reasoning in: the forced one,
	// else the model's replay field
	return wire.ReportLost(wire.LossKey(Name, replay, opt.ReasoningField), enc, opt, codec{}.EncodeResponse, streamLost)
}

// ---------------------------------------------------------------- requests

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	e := &encoder{m: opt.Model, opt: opt}
	extra := ownExtra(r.Extra)
	headers := wire.FeatureHeaders(Name, r, opt, nil)

	var b wirejson.Builder
	b.Set("model", r.Model)
	msgs, err := e.messages(r)
	if err != nil {
		return nil, err
	}
	b.Set("messages", msgs)

	var webSearch json.RawMessage
	if len(r.Tools) > 0 {
		tools := []json.RawMessage{}
		for _, t := range r.Tools {
			switch {
			case t.Raw != nil:
				if raw, ok := t.Raw[Name]; ok {
					tools = append(tools, raw)
				}
			case t.Builtin != "" && typed(t.Config[Name]):
				// a compatible API's built-in tool entry ({"type": "web_search", ...}), as it came
				tools = append(tools, t.Config[Name])
			case t.Builtin == "web_search" && typeOf(e.m, t) == "":
				// OpenAI searches the web through web_search_options, not a tool entry
				webSearch = t.Config[Name]
				if webSearch == nil {
					webSearch = json.RawMessage(`{}`)
				}
			case t.Builtin != "":
				if typ := typeOf(e.m, t); typ != "" {
					tools = append(tools, mustJSON(map[string]string{"type": typ}))
				}
			case t.Freeform:
				tools = append(tools, encodeCustom(t))
			default:
				tools = append(tools, encodeFunction(t))
			}
		}
		if len(tools) > 0 {
			b.Set("tools", tools)
		}
	}
	if tc := toolChoice(r); tc != nil {
		b.Set("tool_choice", tc)
	}
	if r.ParallelToolCalls != nil {
		b.Set("parallel_tool_calls", *r.ParallelToolCalls)
	}
	if rf := responseFormat(r.Output); rf != nil {
		b.Set("response_format", rf)
	}
	encodeAudio(&b, r, opt)
	thinking, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, nil)
	if err != nil {
		return nil, err
	}
	if r.MaxOutputTokens != nil {
		// a request that used the legacy max_tokens gets it back (from Extra) when the value is unchanged
		var legacy int
		if raw, ok := extra["max_tokens"]; !ok || json.Unmarshal(raw, &legacy) != nil || legacy != *r.MaxOutputTokens {
			delete(extra, "max_tokens")
			b.Set("max_completion_tokens", *r.MaxOutputTokens)
		}
	}
	if r.Temperature != nil {
		b.Set("temperature", *r.Temperature)
	}
	if r.TopP != nil {
		b.Set("top_p", *r.TopP)
	}
	if len(r.Stop) > 0 {
		b.Set("stop", r.Stop)
	}
	if r.Seed != nil {
		b.Set("seed", *r.Seed)
	}
	if tier, ok := serviceTier(r.ServiceMode, extra); ok {
		b.Set("service_tier", tier)
	}
	if r.Store != nil {
		b.Set("store", *r.Store)
	}
	if r.Metadata != nil {
		b.Set("metadata", r.Metadata)
	}
	if r.User != "" {
		b.Set("safety_identifier", r.User)
	}
	if r.Stream {
		b.Set("stream", true)
		if _, kept := extra["stream_options"]; !kept {
			if asked, _ := streamUsage(opt); asked {
				b.Set("stream_options", map[string]bool{"include_usage": true})
			}
		}
	}
	if webSearch != nil {
		b.Set("web_search_options", webSearch)
	}
	b.Merge(extra)
	for _, f := range thinking {
		b.SetPath(f.Path, f.Value)
	}
	return wire.WithHeaders(&wire.Outbound{Method: "POST", Path: Path,
		Headers: wire.JSONHeader(), Body: ibody.Bytes(b.Bytes())}, headers), nil
}

// streamLost reports what a chunk stream carries less of than a whole chat completion: annotations.
func streamLost(r *neutral.Response, opt wire.ResponseOptions) {
	for i, p := range r.Parts {
		if p.Type == neutral.PartText && len(p.Citations) > 0 {
			opt.Lost("citations", fmt.Sprintf("parts[%d].citations", i), "the chunk stream carries no annotations")
		}
	}
}

// typed reports whether a tool config is a whole tool entry (it names its type).
func typed(cfg json.RawMessage) bool {
	var h struct {
		Type string `json:"type"`
	}
	return cfg != nil && json.Unmarshal(cfg, &h) == nil && h.Type != ""
}

// typeOf is the tool type a built-in tool takes on this dialect: the model's newest of it, else none (the
// API's own built-in is web_search_options; a compatible API's types are the model's facts).
func typeOf(m *catalog.Model, t neutral.Tool) string {
	if m == nil {
		return ""
	}
	if bt, ok := m.Tools.BuiltinFor(t.Builtin, t.Client); ok && len(bt.Types) > 0 {
		return bt.Types[len(bt.Types)-1]
	}
	return ""
}

func encodeFunction(t neutral.Tool) json.RawMessage {
	var f wirejson.Builder
	f.Set("name", t.Name)
	if t.Description != "" {
		f.Set("description", t.Description)
	}
	if len(t.Parameters) > 0 && string(t.Parameters) != "null" {
		f.Set("parameters", t.Parameters)
	}
	if t.Strict != nil {
		f.Set("strict", *t.Strict)
	}
	var b wirejson.Builder
	b.Set("type", "function")
	b.Set("function", &f)
	b.Merge(ownExtra(t.Extra))
	return b.Bytes()
}

func encodeCustom(t neutral.Tool) json.RawMessage {
	var c wirejson.Builder
	c.Set("name", t.Name)
	if t.Description != "" {
		c.Set("description", t.Description)
	}
	if g, ok := t.Grammar[Name]; ok {
		c.Set("format", g)
	}
	var b wirejson.Builder
	b.Set("type", "custom")
	b.Set("custom", &c)
	b.Merge(ownExtra(t.Extra))
	return b.Bytes()
}

// customTool reports whether the request defines a custom (freeform) tool of that name.
func customTool(r *neutral.Request, name string) bool {
	for _, t := range r.Tools {
		if t.Freeform && t.Name == name {
			return true
		}
	}
	return false
}

func toolChoice(r *neutral.Request) any {
	c := r.ToolChoice
	if c == nil {
		return nil
	}
	switch c.Mode {
	case neutral.ToolAuto, neutral.ToolNone, neutral.ToolRequired:
		return string(c.Mode)
	case neutral.ToolNamed:
		if customTool(r, c.Name) {
			return map[string]any{"type": "custom", "custom": map[string]string{"name": c.Name}}
		}
		return map[string]any{"type": "function", "function": map[string]string{"name": c.Name}}
	}
	return nil
}

func responseFormat(o *neutral.OutputFormat) any {
	if o == nil {
		return nil
	}
	switch o.Type {
	case "text":
		return map[string]string{"type": "text"}
	case "json":
		return map[string]string{"type": "json_object"}
	case "json_schema":
		var js wirejson.Builder
		if o.Name != "" {
			js.Set("name", o.Name)
		}
		if len(o.Schema) > 0 {
			js.Set("schema", o.Schema)
		}
		if o.Strict != nil {
			js.Set("strict", *o.Strict)
		}
		var b wirejson.Builder
		b.Set("type", "json_schema")
		b.Set("json_schema", &js)
		return &b
	}
	return nil
}

// service tiers: the catalog mode each wire value selects, and the value written for a mode
func modeOfTier(s string) string {
	switch s {
	case "flex":
		return "flex"
	case "fast", "priority":
		return "fast" // priority processing was renamed fast mode; the API takes both
	}
	return ""
}

func tierOfMode(mode string, response bool) string {
	switch mode {
	case "flex":
		return "flex"
	case "fast":
		if response {
			return "priority" // responses show priority for fast mode
		}
		return "fast"
	}
	return ""
}

// serviceTier picks the service_tier to write: a value kept in Extra when it selects the same mode
// (auto, default, scale, priority), else the mode's own value. It removes the kept value from extra.
func serviceTier(mode string, extra map[string]json.RawMessage) (string, bool) {
	kept := keptTier(extra)
	delete(extra, "service_tier")
	if kept != "" && modeOfTier(kept) == mode {
		return kept, true
	}
	t := tierOfMode(mode, false)
	return t, t != ""
}

// keptTier is the service_tier a request keeps in Extra; empty where it keeps none.
func keptTier(extra map[string]json.RawMessage) string {
	raw, ok := extra["service_tier"]
	if !ok {
		return ""
	}
	var kept string
	_ = json.Unmarshal(raw, &kept)
	return kept
}

func note(c catalog.Constraint) string {
	if c.Note != "" {
		return " (" + c.Note + ")"
	}
	return ""
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.Request{Model: o.String("model"), Thinking: wire.DecodeThinking(Name, "", o)}
	var msgs []json.RawMessage
	if _, err := o.Take("messages", &msgs); err != nil {
		return nil, fmt.Errorf("messages: %w", err)
	}
	if r.System, r.Messages, err = decodeMessages(msgs); err != nil {
		return nil, err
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
	if raw, ok := o.TakeRaw("web_search_options"); ok && string(raw) != "null" {
		r.Tools = append(r.Tools, neutral.Tool{Builtin: "web_search", Config: map[string]json.RawMessage{Name: raw}})
	}
	if raw, ok := o.TakeRaw("tool_choice"); ok {
		if r.ToolChoice = decodeToolChoice(raw); r.ToolChoice == nil {
			o["tool_choice"] = raw // allowed_tools and other shapes: keep whole
		}
	}
	var par bool
	if ok, _ := o.Take("parallel_tool_calls", &par); ok {
		r.ParallelToolCalls = &par
	}
	if raw, ok := o.TakeRaw("response_format"); ok {
		if r.Output = decodeResponseFormat(raw); r.Output == nil {
			o["response_format"] = raw
		}
	}
	var n int
	if ok, _ := o.Take("max_completion_tokens", &n); ok {
		r.MaxOutputTokens = &n
	} else if raw, ok := o["max_tokens"]; ok {
		// the legacy field: modeled, and kept so it comes back as it was
		var mt int
		if json.Unmarshal(raw, &mt) == nil {
			r.MaxOutputTokens = &mt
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
	if raw, ok := o.TakeRaw("stop"); ok && string(raw) != "null" {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			r.Stop = []string{s}
		} else if err := json.Unmarshal(raw, &r.Stop); err != nil {
			return nil, fmt.Errorf("stop: %w", err)
		}
	}
	var seed int64
	if ok, _ := o.Take("seed", &seed); ok {
		r.Seed = &seed
	}
	if raw, ok := o.TakeRaw("service_tier"); ok {
		var s string
		_ = json.Unmarshal(raw, &s)
		r.ServiceMode = modeOfTier(s)
		if tierOfMode(r.ServiceMode, false) != s {
			o["service_tier"] = raw // auto, default, scale, priority: kept as written
		}
	}
	var store bool
	if ok, _ := o.Take("store", &store); ok {
		r.Store = &store
	}
	if raw, ok := o.TakeRaw("metadata"); ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &r.Metadata); err != nil {
			o["metadata"] = raw
			r.Metadata = nil
		}
	}
	r.User = o.String("safety_identifier")
	_, _ = o.Take("stream", &r.Stream)
	decodeAudio(o, r)
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

func decodeTool(raw json.RawMessage) (neutral.Tool, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Tool{}, err
	}
	keepRaw := neutral.Tool{Raw: map[string]json.RawMessage{Name: append(json.RawMessage(nil), raw...)}}
	typ := o.String("type")
	switch typ {
	case "function":
	case "custom":
		cr, _ := o.TakeRaw("custom")
		c, err := wirejson.Parse(cr)
		if err != nil {
			return neutral.Tool{}, fmt.Errorf("custom: %w", err)
		}
		t := neutral.Tool{Freeform: true, Name: c.String("name"), Description: c.String("description")}
		if g, ok := c.TakeRaw("format"); ok && string(g) != "null" {
			t.Grammar = map[string]json.RawMessage{Name: g}
		}
		if c.Rest() != nil {
			return keepRaw, nil
		}
		if rest := o.Rest(); rest != nil {
			t.Extra = neutral.Extra{Name: rest}
		}
		return t, nil
	default:
		// a compatible API's built-in tool, by the registry's tool types of this dialect
		if tt, ok := catalog.Vocabulary().ToolType(Name, typ); ok {
			return neutral.Tool{Builtin: tt.Tool, Client: tt.Runs == "client",
				Config: map[string]json.RawMessage{Name: append(json.RawMessage(nil), raw...)}}, nil
		}
		return keepRaw, nil // kinds this package does not model
	}
	fr, _ := o.TakeRaw("function")
	f, err := wirejson.Parse(fr)
	if err != nil {
		return neutral.Tool{}, fmt.Errorf("function: %w", err)
	}
	t := neutral.Tool{Name: f.String("name"), Description: f.String("description")}
	if p, ok := f.TakeRaw("parameters"); ok && string(p) != "null" {
		t.Parameters = p
	}
	var s bool
	if ok, _ := f.Take("strict", &s); ok {
		t.Strict = &s
	}
	if f.Rest() != nil {
		return keepRaw, nil // function fields the neutral form cannot carry
	}
	if rest := o.Rest(); rest != nil {
		t.Extra = neutral.Extra{Name: rest}
	}
	return t, nil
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
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil
	}
	typ := o.String("type")
	if typ != "function" && typ != "custom" {
		return nil
	}
	var fn struct {
		Name string `json:"name"`
	}
	if ok, err := o.Take(typ, &fn); !ok || err != nil || o.Rest() != nil {
		return nil
	}
	return &neutral.ToolChoice{Mode: neutral.ToolNamed, Name: fn.Name}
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
	return nil // a description or a shape this package does not model: keep it whole
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	return peek.Body(w.Body, true)
}

// PeekAt reads what Peek reads from a body read through src (dialect.WithBodyAt).
func (codec) PeekAt(src io.ReaderAt, size int64) (wire.Peek, error) {
	return peek.At(src, size, true)
}

// ---------------------------------------------------------------- errors

// DecodeError reads {"error": {message, type, param, code}} (internal/apierror: the codes and metadata
// OpenAI and OpenRouter document classify it; the headers give the retry delay). The API sends
// invalid_request_error with 401 and 404 statuses too, so the status classifies first and the type only
// when the status does not.
func (codec) DecodeError(wr *wire.Response) *neutral.Error {
	return apierror.DecodeResponse(Name, wr)
}

// errorBody is the body of an error: {"error": {...}} with the members kept from this dialect.
func errorBody(e *neutral.Error) []byte {
	_, b := apierror.Encode(Name, e)
	return b
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(apierror.Encode(Name, e))
}

// ---------------------------------------------------------------- helpers

// encoder renders the neutral form as it is: what has no place on the wire CheckRequest reports, and the
// encoder leaves out.
type encoder struct {
	m   *catalog.Model
	opt wire.EncodeOptions
}

// streamUsageField is the request field that asks a stream to report usage.
const streamUsageField = "stream_options.include_usage"

// streamUsage reports whether a streamed request asks for usage (EncodeOptions.StreamUsage): as the
// caller says, else when the catalog says the model takes stream_options.include_usage (a page that only
// says stream_options is supported leaves it to the caller); never where the catalog says the model
// refuses either (refused: the caller asked and the model refuses).
func streamUsage(opt wire.EncodeOptions) (asked, refused bool) {
	takes, known := false, false
	if m := opt.Model; m != nil {
		// default on only where the source names include_usage; stream_options refused refuses it too
		takes, known = m.RequestFields[streamUsageField]
		if whole, ok := m.RequestFields["stream_options"]; ok && !whole {
			takes, known = false, true
		}
	}
	switch {
	case opt.StreamUsage == nil:
		return takes, false
	case *opt.StreamUsage && known && !takes:
		return false, true
	}
	return *opt.StreamUsage, false
}

// ownExtra returns a copy of this dialect's Extra without private markers, for the encoder to change.
// (Builder.Merge skips markers too; the copy keeps the request's own Extra untouched.)
func ownExtra(x neutral.Extra) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for k, v := range x.Of(Name) {
		if wirejson.Private(k) {
			continue
		}
		if out == nil {
			out = map[string]json.RawMessage{}
		}
		out[k] = v
	}
	return out
}

// extraPath is the neutral path of a top-level field kept in this dialect's Extra.
func extraPath(field string) string { return "extra[" + Name + "][" + field + "]" }

// mark returns one of the codec's own "@" keys.
func mark(x neutral.Extra, key string) json.RawMessage { return x.Of(Name)[key] }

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

// ReadMeta reads the rate-limit headers OpenAI documents (internal/ratelimit).
func (codec) ReadMeta(h http.Header, m neutral.Meta) neutral.Meta {
	m.RateLimits = ratelimit.OpenAI(h)
	return m
}

// SessionPlaces: a request may carry prompt_cache_key, which Codex sets to its conversation id.
func (codec) SessionPlaces() wire.SessionPlaces { return wire.SessionPlaces{CacheKey: true} }
