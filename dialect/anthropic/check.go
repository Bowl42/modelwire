package anthropic

import (
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckRequest reports what keeps a request from being sent as it is on the Messages API
// (https://docs.anthropic.com/en/api/messages, checked 2026-11-19): what its body has no place for, that
// max_tokens is required, tool calls and results without ids or with ids, and tools with names, outside
// the patterns the API holds them to (toolpatterns.go); and, checking, what the catalog says of
// the model.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.Foreign(r, d, Name, opt.Dialect)
	wire.CheckChatAudio(wire.ChatAudio{Title: "Messages"}, r, opt, d, Name, opt.Dialect)
	if len(r.Features) > 0 || d.Checking() {
		wire.FeatureHeaders(Name, r, opt, d)
	}
	if r.MaxOutputTokens == nil {
		d.Add(maxTokensRequired(opt))
	}
	wire.ToolIDs(r, d, wire.ToolIDRules{IDChar: idChar, FreeformRemoved: true})
	checkToolNames(d, r.Tools)
	if _, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	if o := r.Output; o != nil {
		switch o.Type {
		case "json_schema":
			if o.Name != "" {
				d.Add(wire.Unrep("field_unrepresentable", "output.name", wire.ImpactRemovesMetadata, "the Messages API's output format has no name"))
			}
			if o.Strict != nil {
				d.Add(wire.Unrep("field_unrepresentable", "output.strict", wire.ImpactRemovesSetting, "the Messages API's output format has no strict setting (the schema always binds)"))
			}
		case "text":
			wire.AsAsked(d, "output", "the Messages API answers in plain text")
		default:
			d.Add(wire.Unrep("output_format_unrepresentable", "output", wire.ImpactChangesGenerationControl, "the Messages API takes no output format %s", o.Type))
		}
	}
	if r.Seed != nil {
		d.Add(wire.Unrep("field_unrepresentable", "seed", wire.ImpactRemovesSetting, "the Messages API takes no seed"))
	}
	for _, k := range wire.SortedKeys(r.Metadata) {
		p := "metadata[" + k + "]"
		d.Add(wire.Unrep("field_unrepresentable", p, wire.ImpactRemovesMetadata, "the Messages API's metadata takes user_id only"))
	}
	switch r.ServiceMode {
	case "", "fast":
	default:
		if sel, ok := wire.ModeSelect(opt.Model, r.ServiceMode); ok && sel.PerRequest() {
			wire.SelectNote(d, r.ServiceMode, sel)
		} else {
			d.Add(wire.Unrep("mode_unrepresentable", "service_mode", wire.ImpactRemovesSetting, "mode %s is not set on a Messages request", r.ServiceMode))
		}
	}
	if r.Store != nil {
		d.Add(wire.Unrep("field_unrepresentable", "store", wire.ImpactRemovesSetting, "the Messages API keeps no conversations"))
	}
	if r.PreviousResponseID != "" {
		d.Add(wire.Unrep("field_unrepresentable", "previous_response_id", wire.ImpactRemovesHistory, "the Messages API keeps no conversations; the whole conversation must be sent"))
	}
	freeform := freeformCalls(r.Messages)
	checkParts(d, wire.PartsAt("system"), r.System, freeform, true, Name, opt.Dialect)
	for i, m := range r.Messages {
		if len(m.Parts) > 0 {
			checkParts(d, wire.MessageParts(i), m.Parts, freeform, true, Name, opt.Dialect)
		}
	}
	for i, t := range r.Tools {
		checkTool(d, i, t, opt)
	}
	if d.Checking() {
		wire.CheckChat(Name, r, opt, d)
	}
}

// maxTokensRequired: the Messages API requires max_tokens; the action sets the catalog model's output
// limit, where the model states one.
func maxTokensRequired(opt wire.EncodeOptions) wire.Issue {
	is := wire.Issue{Code: "max_tokens_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "max_output_tokens",
		Message: "the Messages API requires max_tokens"}
	if m := opt.Model; m != nil && m.Text != nil && m.Text.MaxOutputTokens != nil {
		a := wire.Set("set_limit", wire.ImpactInsertsLimit, "max_output_tokens", *m.Text.MaxOutputTokens)
		a.Reason = fmt.Sprintf("the output limit of %s in the catalog (text.max_output_tokens): %d", m.ID, *m.Text.MaxOutputTokens)
		is.Source = wire.FactSource(m, "text.max_output_tokens", nil)
		is.Actions = []wire.Action{a}
	}
	return is
}

// freeformCalls are the ids of the freeform tool calls of a conversation, whose results go with them;
// nil where there are none.
func freeformCalls(ms []neutral.Message) map[string]bool {
	var out map[string]bool
	for _, m := range ms {
		for _, p := range m.Parts {
			if p.ToolCall != nil && p.ToolCall.Freeform && p.ToolCall.ID != "" {
				if out == nil {
					out = map[string]bool{}
				}
				out[p.ToolCall.ID] = true
			}
		}
	}
	return out
}

// checkTool reports what a tool definition has that the Messages API cannot carry.
func checkTool(d *wire.Diagnosis, i int, t neutral.Tool, opt wire.EncodeOptions) {
	if t.Raw != nil {
		return // its own form, or another API's (Foreign)
	}
	path := func() string { return fmt.Sprintf("tools[%d]", i) }
	if t.Freeform {
		d.Add(wire.Unrep("freeform_tool_unrepresentable", path(), wire.ImpactRemovesTool, "the Messages API has no freeform tools"))
		return
	}
	if t.Builtin != "" && !configHasType(t.Config[Name]) {
		m := opt.Model
		if m == nil {
			d.Add(wire.Unrep("builtin_tool_unrepresentable", path(), wire.ImpactRemovesTool, "no tool type known for built-in %s without a catalog model", t.Builtin))
			return
		}
		if bt, ok := m.Tools.BuiltinFor(t.Builtin, t.Client); !ok || len(bt.Types) == 0 {
			d.Add(wire.Unrep("builtin_tool_unrepresentable", path(), wire.ImpactRemovesTool, "no tool type known for built-in %s", t.Builtin))
		}
	}
}

// checkParts reports what parts hold that a Messages API block cannot carry: for a request's check, and,
// as losses, for a response's encoding. list locates the parts (a path is built only to report an
// issue: a check that finds nothing allocates nothing); own are the dialects whose data the blocks carry;
// request: a request's parts, of which wire.Foreign reports those only another dialect takes.
func checkParts(d *wire.Diagnosis, list wire.Parts, ps []neutral.Part, freeform map[string]bool, request bool, own ...string) {
	for j := range ps {
		p := &ps[j]
		if request && wire.ForeignPart(*p, own...) {
			continue // the whole part goes (Foreign)
		}
		at := func() string { return list.Part(j) }
		mine := p.Origin == Name
		switch p.Type {
		case neutral.PartRefusal:
			a := wire.Set("as_text", wire.ImpactChangesRepresentation, at()+".type", neutral.PartText)
			d.Add(wire.Issue{Code: "part_refusal", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at(),
				Message: "the Messages API has no refusal block; as text the refusal reads back as text",
				Actions: []wire.Action{a, wire.Remove(wire.ImpactRemovesHistory, at())}})
		case neutral.PartText:
			// citations of another API: Foreign (a request), Unwritten (a response)
		case neutral.PartImage, neutral.PartDocument:
			typ := "image"
			if p.Type == neutral.PartDocument {
				typ = "document"
			}
			if p.Media == nil {
				d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: typ + " part without media",
					Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, at())}})
				continue
			}
			if wire.ForeignFile(*p, Name) {
				d.Add(wire.Unrep("foreign_file", at(), wire.ImpactRemovesInput, "a file id issued by another API (%s)", p.Origin))
				continue
			}
			if err := checkSource(p.Media, typ); err != nil {
				d.Add(wire.Issue{Code: "media_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".media", Message: err.Error()})
				continue
			}
			sent := []string{"data", "mime_type", "file_id"}
			if p.Media.Data == nil && p.Media.URL != "" {
				sent = []string{"url"}
			}
			if typ == "document" {
				sent = append(sent, "title", "context", "citations")
			}
			what := "a Messages API image block"
			if typ == "document" {
				what = "a Messages API document block"
			}
			wire.UnsentMedia(d, at, what, p.Media, sent...)
		case neutral.PartAudio, neutral.PartVideo, neutral.PartFile:
			d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesInput, "the Messages API takes no %s input", p.Type))
		case neutral.PartReasoning:
			if !mine || p.Reasoning == nil {
				d.Add(wire.Unrep("part_reasoning", at(), wire.ImpactRemovesHistory, "the Messages API takes thinking back only with the signature it gave it; this is reasoning of another API"))
				continue
			}
			if p.Reasoning.Encrypted != "" {
				if p.Reasoning.Text != "" {
					d.Add(wire.Unrep("reasoning_text", at()+".reasoning.text", wire.ImpactRemovesHistory, "a redacted_thinking block carries its data only"))
				}
				if p.Signature != "" {
					d.Add(wire.Unrep("signature", at()+".signature", wire.ImpactRemovesHistory, "a redacted_thinking block carries its data only"))
				}
			}
			if p.Reasoning.Summary {
				d.Add(wire.Unrep("reasoning_summary", at()+".reasoning.summary", wire.ImpactChangesRepresentation, "a thinking block does not say whether it is a summary"))
			}
		case neutral.PartToolCall:
			if p.ToolCall.Freeform {
				d.Add(wire.Unrep("part_freeform_call", at(), wire.ImpactRemovesHistory, "the Messages API has no freeform tools"))
			} else if a := p.ToolCall.Arguments; len(a) > 0 && !json.Valid(a) {
				d.Add(wire.Issue{Code: "tool_arguments_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".tool_call.arguments", Message: "tool call arguments are not JSON"})
			}
		case neutral.PartToolResult:
			if freeform[p.ToolResult.CallID] {
				d.Add(wire.Unrep("part_freeform_result", at(), wire.ImpactRemovesHistory, "the Messages API has no freeform tools; this is the result of a freeform call"))
				continue
			}
			checkParts(d, list.Content(j), p.ToolResult.Content, freeform, request, own...)
		case neutral.PartServerToolCall, neutral.PartServerToolResult, neutral.PartOpaque:
			if !mine {
				d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesHistory, "a %s the caller made: only the Messages API's own go back", p.Type))
			}
		default:
			d.Add(wire.Issue{Code: "part_type_unknown", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: fmt.Sprintf("unknown part type %q", p.Type)})
		}
	}
}

// configHasType reports whether a built-in tool's settings for the Messages API name its type.
func configHasType(raw json.RawMessage) bool {
	var cfg map[string]json.RawMessage
	if raw == nil || json.Unmarshal(raw, &cfg) != nil {
		return false
	}
	_, ok := cfg["type"]
	return ok
}
