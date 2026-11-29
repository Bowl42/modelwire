// Package mistralchat is the codec of Mistral AI chat completion bodies on Amazon Bedrock InvokeModel
// (bedrock.mistral_chat_completion), read from
// https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-mistral-chat-completion.html
// (checked 2026-11-18): a body {messages, tools, tool_choice, max_tokens, top_p, temperature, stop}, a
// response {choices: [{index, message: {role, content, tool_calls}, stop_reason}]}. The page says the
// body works with InvokeModelWithResponseStream too but documents no chunk format, so the dialect has
// no stream here: its API does not stream (Streams is false). Message content that is not a string
// (an image_url part list) travels whole.
package mistralchat

import (
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Name of the dialect.
const Name = "bedrock.mistral_chat_completion"

// Private Extra keys: the first choice's other fields, and the choices after it, as they came.
const (
	choiceRest  = "@choice"
	moreChoices = "@choices"
)

// ChatCompletion is Mistral chat completion bodies on Bedrock (bedrock.mistral_chat_completion).
var ChatCompletion = apis.New[neutral.Request, neutral.Response, neutral.Event](codec{})

// codec is the bedrock.mistral_chat_completion codec.
type codec struct{}

var _ wire.Endpoint[neutral.Request, neutral.Response] = codec{}

func (codec) RequestIDHeader() string { return "" } // Bedrock documents no request id header (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html, checked 2026-11-19)

func (codec) Name() string { return Name }

type toolCall struct {
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// CheckRequest reports what keeps a request from being a Mistral chat completion body: a model id for the
// path, no stream, messages whose content is one text, function tools only, a tool choice the body can
// say, tool calls and results without ids, the fields the body has no place for; and, checking, what the
// catalog says of the model.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	runtime.ModelRequired(d, r.Model)
	runtime.NoStream(d, Name, r.Stream)
	runtime.CheckFields(d, Name, r, opt, "tools", "tool_choice", "max_output_tokens", "top_p", "temperature", "stop", "stream")
	wire.ToolIDs(r, d, wire.ToolIDRules{})
	own := [2]string{Name, opt.Dialect}
	checkTexts(d, indexed("system"), r.System, true, own[:])
	freeform := freeformCalls(r.Messages)
	for i := range r.Messages {
		m := &r.Messages[i]
		checkMessage(d, func(j int) string { return fmt.Sprintf("messages[%d].parts[%d]", i, j) }, m.Role, m.Parts, freeform, true, own[:])
	}
	for i := range r.Tools {
		t := &r.Tools[i]
		at := func() string { return fmt.Sprintf("tools[%d]", i) }
		if _, ok := t.Raw[Name]; ok {
			continue
		}
		switch {
		case t.Raw != nil:
			if _, body := t.Raw[opt.Dialect]; body && opt.Dialect != "" { // else wire.Foreign reports it
				d.Add(wire.Unrep("foreign_tool", at(), wire.ImpactRemovesTool, "a tool in the form of %s, which the body has no place for", opt.Dialect))
			}
			continue
		case t.Builtin != "" || t.Freeform:
			d.Add(wire.Unrep("tool_unrepresentable", at(), wire.ImpactRemovesTool, "the body takes function tools only"))
			continue
		}
		if t.Strict != nil {
			d.Add(wire.Unrep("field_unrepresentable", at()+".strict", wire.ImpactRemovesSetting, "the body's function tools have no strict setting"))
		}
		if t.Cache != nil {
			d.Add(wire.Unrep("cache_unrepresentable", at()+".cache", wire.ImpactRemovesMetadata, "the body takes no cache breakpoints"))
		}
	}
	if c := r.ToolChoice; c != nil {
		switch c.Mode {
		case neutral.ToolAuto, neutral.ToolNone, neutral.ToolRequired:
		case neutral.ToolNamed:
			a := wire.Action{Key: "as_required", Impact: wire.ImpactChangesGenerationControl, Reason: "the body asks for any tool call instead",
				Edits: []wire.Edit{{Path: "tool_choice.mode", Op: wire.OpSet, After: json.RawMessage(`"required"`)}, {Path: "tool_choice.name", Op: wire.OpRemove}}}
			d.Add(wire.Issue{Code: "tool_choice_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "tool_choice",
				Message: "the body cannot name one tool; it can ask for any tool call", Actions: []wire.Action{a, wire.Remove(wire.ImpactChangesGenerationControl, "tool_choice")}})
		default:
			d.Add(wire.Issue{Code: "tool_choice_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "tool_choice",
				Message: fmt.Sprintf("unknown tool choice mode %q", c.Mode), Actions: []wire.Action{wire.Remove(wire.ImpactChangesGenerationControl, "tool_choice")}})
		}
	}
	if d.Checking() {
		wire.CheckChat(Name, r, opt, d)
	}
}

// freeformCalls are the ids of the freeform tool calls of a conversation, which the body has no form for,
// nor for their results; nil where there are none.
func freeformCalls(ms []neutral.Message) map[string]bool {
	var out map[string]bool
	for _, m := range ms {
		for _, p := range m.Parts {
			if p.ToolCall != nil && p.ToolCall.Freeform {
				if out == nil {
					out = map[string]bool{}
				}
				out[p.ToolCall.ID] = true
			}
		}
	}
	return out
}

// checkTexts reports what parts (at: the path of part j) a content that is one text cannot carry: parts
// other than text, cache breakpoints, and texts after the first, which are joined to it. request: a
// request's parts, of which wire.Foreign reports those only another dialect than own takes.
func checkTexts(d *wire.Diagnosis, at func(int) string, ps []neutral.Part, request bool, own []string) {
	var texts []int
	for j := range ps {
		p := &ps[j]
		if request && wire.ForeignPart(*p, own...) {
			continue // the whole part goes (Foreign)
		}
		if p.Type != neutral.PartText {
			d.Add(wire.Unrep("part_"+string(p.Type), at(j), wire.ImpactRemovesInput, "the content is one text; it has no %s part", p.Type))
			continue
		}
		texts = append(texts, j)
		cache(d, at, j, p)
	}
	wire.JoinTexts(d, at, ps, texts, "", "the content")
}

func cache(d *wire.Diagnosis, at func(int) string, j int, p *neutral.Part) {
	runtime.Cache(d, func() string { return at(j) }, p)
}

// checkMessage reports what the parts of a message of a role (at: the path of part j) the body cannot
// carry: a tool message carries tool results, each one text (or its content kept as it came); another
// message one text (or its content kept as it came) and, from the assistant, tool calls.
func checkMessage(d *wire.Diagnosis, at func(int) string, role neutral.Role, ps []neutral.Part, freeform map[string]bool, request bool, own []string) {
	if role == neutral.RoleTool {
		for j := range ps {
			p := &ps[j]
			if request && wire.ForeignPart(*p, own...) {
				continue
			}
			tr := p.ToolResult
			switch {
			case p.Type != neutral.PartToolResult:
				d.Add(wire.Unrep("part_"+string(p.Type), at(j), wire.ImpactRemovesInput, "a tool message carries tool results only"))
				continue
			case tr == nil:
				d.Add(wire.Issue{Code: "tool_result_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(j), Message: "tool_result part without a result",
					Actions: []wire.Action{wire.Remove(wire.ImpactRemovesHistory, at(j))}})
				continue
			case freeform[tr.CallID]:
				d.Add(wire.Unrep("part_freeform_result", at(j), wire.ImpactRemovesHistory, "the body has no freeform tools; this is the result of a freeform call"))
				continue
			}
			if c := tr.Content; !(len(c) == 1 && c[0].Type == neutral.PartOpaque && c[0].Origin == Name) {
				checkTexts(d, func(k int) string { return fmt.Sprintf("%s.tool_result.content[%d]", at(j), k) }, c, request, own)
			}
			if tr.IsError {
				d.Add(wire.Unrep("tool_result_error_flag", at(j)+".tool_result.is_error", wire.ImpactChangesRepresentation, "the body has no error flag on tool results; the result goes as a plain one"))
			}
			cache(d, at, j, p)
		}
		return
	}
	kept := -1 // the content kept as it came: the last such part is the content
	for j := range ps {
		if ps[j].Type == neutral.PartOpaque && ps[j].Origin == Name {
			kept = j
		}
	}
	var texts []int
	for j := range ps {
		p := &ps[j]
		if request && wire.ForeignPart(*p, own...) {
			continue
		}
		switch {
		case (p.Type == neutral.PartText || p.Type == neutral.PartOpaque && p.Origin == Name) && kept >= 0 && j != kept:
			d.Add(wire.Unrep("part_"+string(p.Type), at(j), wire.ImpactRemovesInput, "the message's content is %s, kept as it came", at(kept)))
			continue
		case p.Type == neutral.PartText:
			texts = append(texts, j)
		case p.Type == neutral.PartOpaque && p.Origin == Name:
		case p.Type == neutral.PartToolCall && role == neutral.RoleAssistant:
			switch {
			case p.ToolCall == nil:
				d.Add(wire.Issue{Code: "tool_call_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(j), Message: "tool_call part without a call",
					Actions: []wire.Action{wire.Remove(wire.ImpactRemovesHistory, at(j))}})
				continue
			case p.ToolCall.Freeform:
				d.Add(wire.Unrep("part_freeform_call", at(j), wire.ImpactRemovesHistory, "the body has no freeform tools"))
				continue
			}
		default:
			d.Add(wire.Unrep("part_"+string(p.Type), at(j), wire.ImpactRemovesInput, "the body takes text and tool calls; it has no %s part here", p.Type))
			continue
		}
		cache(d, at, j, p)
	}
	wire.JoinTexts(d, at, ps, texts, "", "the content")
}

// EncodeRequest renders a request as it is (CheckRequest says what it must hold).
func (codec) EncodeRequest(r *neutral.Request, opt wire.EncodeOptions) (*wire.Outbound, error) {
	if r == nil || r.Model == "" {
		return nil, fmt.Errorf("%s: the request names no model id for the path", Name)
	}
	if r.Stream {
		return nil, fmt.Errorf("%s: AWS documents no stream format for these bodies; send the request without stream", Name)
	}
	var msgs []json.RawMessage
	if len(r.System) > 0 {
		msgs = append(msgs, runtime.MustJSON(map[string]string{"role": "system", "content": texts(r.System)}))
	}
	freeform := freeformCalls(r.Messages)
	for _, m := range r.Messages {
		msgs = append(msgs, encodeMessage(m, freeform)...)
	}
	var b wirejson.Builder
	b.Set("messages", msgs)
	var tools []json.RawMessage
	for _, t := range r.Tools {
		if raw, ok := t.Raw[Name]; ok {
			tools = append(tools, raw)
			continue
		}
		if t.Builtin != "" || t.Freeform || t.Raw != nil {
			continue // CheckRequest reports it
		}
		params := t.Parameters
		if params == nil {
			params = json.RawMessage(`{"type":"object"}`)
		}
		var fb wirejson.Builder
		fb.Set("name", t.Name)
		if t.Description != "" {
			fb.Set("description", t.Description)
		}
		fb.Set("parameters", params)
		var tb wirejson.Builder
		tb.Set("type", "function")
		tb.Set("function", &fb)
		tb.Merge(t.Extra.Of(Name))
		tools = append(tools, tb.Bytes())
	}
	if tools != nil {
		b.Set("tools", tools)
	}
	if c := r.ToolChoice; c != nil {
		switch c.Mode {
		case neutral.ToolAuto:
			b.Set("tool_choice", "auto")
		case neutral.ToolNone:
			b.Set("tool_choice", "none")
		case neutral.ToolRequired, neutral.ToolNamed: // named: CheckRequest reports it
			b.Set("tool_choice", "any")
		}
	}
	if r.MaxOutputTokens != nil {
		b.Set("max_tokens", *r.MaxOutputTokens)
	}
	if r.TopP != nil {
		b.Set("top_p", *r.TopP)
	}
	if r.Temperature != nil {
		b.Set("temperature", *r.Temperature)
	}
	if len(r.Stop) > 0 {
		b.Set("stop", r.Stop)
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
	return wire.WithHeaders(runtime.InvokeRequest(r.Model, false, b.Bytes()), wire.FeatureHeaders(Name, r, opt, nil)), nil
}

// indexed names the parts of a list by their index.
func indexed(path string) func(int) string {
	return func(i int) string { return fmt.Sprintf("%s[%d]", path, i) }
}

// texts joins text parts, as the body's content is one string (checkTexts reports what else they hold).
func texts(ps []neutral.Part) string {
	var s string
	for _, p := range ps {
		if p.Type == neutral.PartText {
			s += p.Text
		}
	}
	return s
}

// encodeMessage renders a message: tool results become one tool message each. Freeform calls, which the
// body has no form for, go with their results (freeform holds their ids). checkMessage reports what
// else the body cannot carry.
func encodeMessage(m neutral.Message, freeform map[string]bool) []json.RawMessage {
	if m.Role == neutral.RoleTool {
		var out []json.RawMessage
		for _, p := range m.Parts {
			if p.Type != neutral.PartToolResult || p.ToolResult == nil || freeform[p.ToolResult.CallID] {
				continue
			}
			var content json.RawMessage
			if c := p.ToolResult.Content; len(c) == 1 && c[0].Type == neutral.PartOpaque && c[0].Origin == Name {
				content = c[0].Raw
			} else {
				content = runtime.MustJSON(texts(c))
			}
			var b wirejson.Builder
			b.Set("role", "tool")
			b.Set("tool_call_id", p.ToolResult.CallID)
			b.Set("content", content)
			b.Merge(p.Extra.Of(Name))
			out = append(out, b.Bytes())
		}
		return out
	}
	var b wirejson.Builder
	b.Set("role", string(m.Role))
	var content json.RawMessage
	var calls []json.RawMessage
	for _, p := range m.Parts {
		switch {
		case p.Type == neutral.PartOpaque && p.Origin == Name:
			content = p.Raw
		case p.Type == neutral.PartToolCall && m.Role == neutral.RoleAssistant && p.ToolCall != nil && !p.ToolCall.Freeform:
			var c toolCall
			c.ID, c.Function.Name = p.ToolCall.ID, p.ToolCall.Name
			c.Function.Arguments = string(p.ToolCall.Arguments)
			if p.ToolCall.Arguments == nil {
				c.Function.Arguments = "{}"
			}
			if raw := p.Extra.Of(Name)["type"]; raw != nil {
				_ = json.Unmarshal(raw, &c.Type)
			}
			calls = append(calls, runtime.MustJSON(c))
		}
	}
	if content == nil {
		content = runtime.MustJSON(texts(m.Parts))
	}
	b.Set("content", content)
	if calls != nil {
		b.Set("tool_calls", calls)
	}
	b.Merge(m.Extra.Of(Name))
	return []json.RawMessage{b.Bytes()}
}

func (codec) DecodeRequest(w *wire.Inbound) (*neutral.Request, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	if err != nil {
		return nil, err
	}
	if stream {
		return nil, fmt.Errorf("%s: AWS documents no stream format for these bodies", Name)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	r := &neutral.Request{Model: model}
	var msgs []json.RawMessage
	if _, err := o.Take("messages", &msgs); err != nil {
		return nil, fmt.Errorf("messages: %w", err)
	}
	for i, raw := range msgs {
		if err := decodeMessage(r, i, raw); err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
	}
	var tools []json.RawMessage
	if _, err := o.Take("tools", &tools); err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	for _, raw := range tools {
		r.Tools = append(r.Tools, decodeTool(raw))
	}
	if raw, ok := o["tool_choice"]; ok {
		var s string
		_ = json.Unmarshal(raw, &s)
		mode := map[string]neutral.ToolChoiceMode{"auto": neutral.ToolAuto, "none": neutral.ToolNone, "any": neutral.ToolRequired}[s]
		if mode != "" {
			delete(o, "tool_choice")
			r.ToolChoice = &neutral.ToolChoice{Mode: mode}
		}
	}
	var n int
	if ok, _ := o.Take("max_tokens", &n); ok {
		r.MaxOutputTokens = &n
	}
	var f float64
	if ok, _ := o.Take("top_p", &f); ok {
		v := f
		r.TopP = &v
	}
	if ok, _ := o.Take("temperature", &f); ok {
		v := f
		r.Temperature = &v
	}
	if raw, ok := o["stop"]; ok && json.Unmarshal(raw, &r.Stop) == nil {
		delete(o, "stop")
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

func decodeMessage(r *neutral.Request, i int, raw json.RawMessage) error {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return err
	}
	role := o.String("role")
	content, _ := o.TakeRaw("content")
	var text string
	isText := content == nil || json.Unmarshal(content, &text) == nil
	switch role {
	case "tool":
		res := &neutral.ToolResult{CallID: o.String("tool_call_id"), Content: []neutral.Part{{Type: neutral.PartText, Text: text}}}
		p := neutral.Part{Type: neutral.PartToolResult, ToolResult: res}
		if !isText {
			res.Content = []neutral.Part{{Type: neutral.PartOpaque, Origin: Name, Raw: content}}
		}
		if rest := o.Rest(); rest != nil {
			p.Extra = neutral.Extra{Name: rest}
		}
		if n := len(r.Messages); n > 0 && r.Messages[n-1].Role == neutral.RoleTool {
			r.Messages[n-1].Parts = append(r.Messages[n-1].Parts, p)
		} else {
			r.Messages = append(r.Messages, neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{p}})
		}
		return nil
	case "system", "user", "assistant":
	default:
		return fmt.Errorf("role %q", role)
	}
	var parts []neutral.Part
	switch {
	case !isText:
		parts = append(parts, neutral.Part{Type: neutral.PartOpaque, Origin: Name, Raw: content})
	case text != "" || role != "assistant":
		parts = append(parts, neutral.Part{Type: neutral.PartText, Text: text})
	}
	var calls []json.RawMessage
	if _, err := o.Take("tool_calls", &calls); err != nil {
		return fmt.Errorf("tool_calls: %w", err)
	}
	for _, c := range calls {
		p, err := decodeCall(c)
		if err != nil {
			return err
		}
		parts = append(parts, p)
	}
	if role == "assistant" && len(parts) == 0 {
		parts = []neutral.Part{{Type: neutral.PartText}}
	}
	if role == "system" && i == 0 && o.Rest() == nil && isText {
		r.System = parts
		return nil
	}
	m := neutral.Message{Role: neutral.Role(role), Parts: parts}
	if rest := o.Rest(); rest != nil {
		m.Extra = neutral.Extra{Name: rest}
	}
	r.Messages = append(r.Messages, m)
	return nil
}

func decodeCall(raw json.RawMessage) (neutral.Part, error) {
	var c toolCall
	if err := json.Unmarshal(raw, &c); err != nil {
		return neutral.Part{}, fmt.Errorf("tool call: %w", err)
	}
	p := neutral.Part{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: c.ID, Name: c.Function.Name,
		Arguments: json.RawMessage(c.Function.Arguments)}}
	if c.Type != "" {
		p.Extra.Set(Name, "type", runtime.MustJSON(c.Type))
	}
	return p, nil
}

func decodeTool(raw json.RawMessage) neutral.Tool {
	o, err := wirejson.Parse(raw)
	if err != nil || o.String("type") != "function" {
		return neutral.Tool{Raw: map[string]json.RawMessage{Name: raw}}
	}
	fr, _ := o.TakeRaw("function")
	f, err := wirejson.Parse(fr)
	if err != nil {
		return neutral.Tool{Raw: map[string]json.RawMessage{Name: raw}}
	}
	t := neutral.Tool{Name: f.String("name"), Description: f.String("description")}
	t.Parameters, _ = f.TakeRaw("parameters")
	if f.Rest() != nil {
		return neutral.Tool{Raw: map[string]json.RawMessage{Name: raw}}
	}
	if rest := o.Rest(); rest != nil {
		t.Extra = neutral.Extra{Name: rest}
	}
	return t
}

func (codec) Peek(w *wire.Inbound) (wire.Peek, error) {
	model, stream, err := runtime.ParseInvoke(w.Path)
	return wire.Peek{Model: model, Stream: stream}, err
}

// ---------------------------------------------------------------- responses

var stopReasons = map[string]neutral.StopReason{"stop": neutral.StopEnd, "length": neutral.StopMaxTokens, "tool_calls": neutral.StopToolCall}

func stopReason(s string) neutral.StopReason {
	if r, ok := stopReasons[s]; ok {
		return r
	}
	if s == "" {
		return ""
	}
	return neutral.StopOther
}

func wireStop(r neutral.StopReason, detail string) string {
	if detail != "" && stopReason(detail) == r {
		return detail
	}
	switch r {
	case neutral.StopMaxTokens, neutral.StopContextFull:
		return "length"
	case neutral.StopToolCall:
		return "tool_calls"
	}
	return "stop"
}

func (codec) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, err
	}
	var choices []json.RawMessage
	if ok, err := o.Take("choices", &choices); !ok || err != nil || len(choices) == 0 {
		return nil, fmt.Errorf("%s: the body is not a chat completion: %s", Name, w.Body)
	}
	r := &neutral.Response{Origin: Name, Parts: []neutral.Part{}}
	c, err := wirejson.Parse(choices[0])
	if err != nil {
		return nil, err
	}
	if idx, ok := c["index"]; ok && string(idx) == "0" {
		delete(c, "index")
	}
	sr := c.String("stop_reason")
	r.StopReason, r.StopDetail = stopReason(sr), sr
	if mr, ok := c.TakeRaw("message"); ok {
		var tmp neutral.Request
		if err := decodeMessage(&tmp, 1, mr); err != nil {
			return nil, fmt.Errorf("choices[0].message: %w", err)
		}
		if len(tmp.Messages) != 1 || tmp.Messages[0].Role != neutral.RoleAssistant {
			return nil, fmt.Errorf("choices[0].message: not an assistant message")
		}
		r.Parts = tmp.Messages[0].Parts
		for k, v := range tmp.Messages[0].Extra.Of(Name) {
			r.Extra.Set(Name, "@message."+k, v)
		}
	}
	if rest := c.Rest(); rest != nil {
		r.Extra.Set(Name, choiceRest, runtime.MustJSON(rest))
	}
	if len(choices) > 1 {
		r.Extra.Set(Name, moreChoices, runtime.MustJSON(choices[1:]))
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	x := resp.Extra.Of(Name)
	m := neutral.Message{Role: neutral.RoleAssistant, Parts: resp.Parts}
	for k, v := range x {
		if name, ok := cutPrefix(k, "@message."); ok {
			m.Extra.Set(Name, name, v)
		}
	}
	freeform := freeformCalls([]neutral.Message{m})
	msgs := encodeMessage(m, freeform)
	if opt.Diag != nil {
		lost := &wire.Diagnosis{}
		checkMessage(lost, indexed("parts"), m.Role, m.Parts, freeform, false, []string{Name})
		opt.LostAll(lost)
	}
	var c wirejson.Builder
	c.Set("index", 0)
	c.Set("message", msgs[0])
	if raw := x[choiceRest]; raw != nil {
		var rest map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rest); err != nil {
			return nil, fmt.Errorf("%s: %w", choiceRest, err)
		}
		c.Merge(rest)
	}
	c.Set("stop_reason", wireStop(resp.StopReason, resp.StopDetail))
	choices := []json.RawMessage{c.Bytes()}
	if raw := x[moreChoices]; raw != nil {
		var more []json.RawMessage
		if err := json.Unmarshal(raw, &more); err != nil {
			return nil, fmt.Errorf("%s: %w", moreChoices, err)
		}
		choices = append(choices, more...)
	}
	var b wirejson.Builder
	b.Set("choices", choices)
	b.Merge(x)
	stop := wireStop(resp.StopReason, resp.StopDetail)
	writes := wire.StopDetailWrites(resp, stop)
	if stopReason(stop) == resp.StopReason {
		writes = append(writes, "stop_reason")
	} else {
		opt.Lost("stop_reason", "stop_reason", "the body has no stop_reason for stop reason %s", resp.StopReason)
	}
	wire.Unwritten([]string{Name}, resp, opt, writes...)
	return wire.JSONResponse(b.Bytes()), nil
}

func cutPrefix(s, p string) (string, bool) {
	if len(s) >= len(p) && s[:len(p)] == p {
		return s[len(p):], true
	}
	return "", false
}

func (codec) DecodeError(w *wire.Response) *neutral.Error { return runtime.DecodeError(Name, w) }
func (codec) EncodeError(e *neutral.Error) *wire.Response { return runtime.EncodeError(Name, e) }
