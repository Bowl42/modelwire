package bedrock

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckRequest reports what keeps a request from being sent as it is on Converse (the request body of
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_Converse.html, checked 2026-11-19):
// what its body has no place for, tool calls and results without ids, what the encoder cannot render;
// and, checking, what the catalog says of the model, and the beta flags of additionalModelRequestFields
// the model's API rejects.
func (converse) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.Foreign(r, d, ConverseName, opt.Dialect)
	wire.CheckChatAudio(wire.ChatAudio{Title: "Converse"}, r, opt, d, ConverseName, opt.Dialect)
	if len(r.Features) > 0 || d.Checking() {
		wire.FeatureHeaders(ConverseName, r, opt, d)
	}
	wire.ToolIDs(r, d, wire.ToolIDRules{FreeformRemoved: true})
	if _, err := wire.EncodeThinking(opt.For(ConverseName), "additionalModelRequestFields", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	if r.TopK != nil {
		d.Add(wire.Unrep("field_unrepresentable", "top_k", wire.ImpactRemovesSetting, "Converse takes top_k only in additionalModelRequestFields, by model"))
	}
	if r.Seed != nil {
		d.Add(wire.Unrep("field_unrepresentable", "seed", wire.ImpactRemovesSetting, "Converse takes no seed"))
	}
	if o := r.Output; o != nil {
		switch o.Type {
		case "json_schema":
			if o.Strict != nil {
				d.Add(wire.Unrep("field_unrepresentable", "output.strict", wire.ImpactRemovesSetting, "Converse's output format has no strict setting"))
			}
		case "text":
			wire.AsAsked(d, "output", "Converse answers in plain text")
		default:
			d.Add(wire.Unrep("output_format_unrepresentable", "output", wire.ImpactChangesGenerationControl, "Converse takes no output format %s", o.Type))
		}
	}
	if r.ServiceMode != "" && r.ServiceMode != "priority" && r.ServiceMode != "flex" {
		if sel, ok := wire.ModeSelect(opt.Model, r.ServiceMode); !ok || !sel.PerRequest() {
			d.Add(wire.Unrep("mode_unrepresentable", "service_mode", wire.ImpactRemovesSetting, "mode %s is not set on a Converse request", r.ServiceMode))
		}
	}
	if r.User != "" {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "Converse takes no end-user id"))
	}
	if r.Store != nil {
		d.Add(wire.Unrep("field_unrepresentable", "store", wire.ImpactRemovesSetting, "Converse keeps no conversations"))
	}
	if r.PreviousResponseID != "" {
		d.Add(wire.Unrep("field_unrepresentable", "previous_response_id", wire.ImpactRemovesHistory, "Converse keeps no conversations; the whole conversation must be sent"))
	}
	if r.InferenceGeo != "" {
		d.Add(inferenceGeo("inference_geo"))
	}
	for i := range r.Messages {
		if r.Messages[i].Role == neutral.RoleSystem {
			p := fmt.Sprintf("messages[%d]", i)
			d.Add(wire.Issue{Code: "system_message_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: p,
				Message: "Converse takes instructions only in system; as a user message the message reads back as the user's",
				Actions: []wire.Action{wire.Set("as_user", wire.ImpactChangesRepresentation, p+".role", neutral.RoleUser), wire.Remove(wire.ImpactRemovesInput, p)}})
		}
	}
	checkTools(d, r, opt)
	freeform := freeformCalls(r.Messages)
	own := [2]string{ConverseName, opt.Dialect}
	checkParts(d, systemParts, r.System, freeform, true, own[:])
	for i := range r.Messages {
		checkParts(d, i, r.Messages[i].Parts, freeform, true, own[:])
	}
	if d.Checking() {
		if raw := r.Extra.Of(ConverseName)["additionalModelRequestFields"]; raw != nil {
			rejectedBetas(d, runtime.ExtraPath(ConverseName, "additionalModelRequestFields"), raw, true, opt.Model)
		}
		wire.CheckChat(ConverseName, r, opt, d)
	}
}

// inferenceGeo: on Bedrock the model id (an inference profile) chooses where inference runs.
func inferenceGeo(path string) wire.Issue {
	return wire.Unrep("field_unrepresentable", path, wire.ImpactRemovesSetting, "on Bedrock the model id chooses where inference runs (an inference profile)")
}

// rejectedBetas reports the anthropic_beta flags the catalog says the model's API rejects, in the list
// kept at path (in, the anthropic_beta member of the object kept there); the action sends the list without
// them.
func rejectedBetas(d *wire.Diagnosis, path string, raw json.RawMessage, in bool, m *catalog.Model) {
	if m == nil || len(m.RejectedHeaders) == 0 {
		return
	}
	var obj wirejson.Object
	list := raw
	if in {
		var err error
		if obj, err = wirejson.Parse(raw); err != nil || obj["anthropic_beta"] == nil {
			return
		}
		list = obj["anthropic_beta"]
	}
	var flags []string
	if json.Unmarshal(list, &flags) != nil {
		return // not a list of strings: sent as it is
	}
	var keep, rejected []string
	for _, x := range flags {
		if wire.Rejects(m, "anthropic-beta", x) {
			rejected = append(rejected, x)
		} else {
			keep = append(keep, x)
		}
	}
	if rejected == nil {
		return
	}
	var a wire.Action
	switch {
	case in && len(keep) == 0:
		delete(obj, "anthropic_beta")
		a = wire.Set("drop_rejected", wire.ImpactRemovesSetting, path, json.RawMessage(mustJSON(obj)))
	case in:
		obj["anthropic_beta"] = mustJSON(keep)
		a = wire.Set("drop_rejected", wire.ImpactRemovesSetting, path, json.RawMessage(mustJSON(obj)))
	case len(keep) == 0:
		a = wire.Remove(wire.ImpactRemovesSetting, path)
		a.Key = "drop_rejected"
	default:
		a = wire.Set("drop_rejected", wire.ImpactRemovesSetting, path, keep)
	}
	a.Reason = "the list without the flags the API rejects"
	d.Add(wire.Issue{Code: "beta_flag_rejected", Kind: wire.Unsupported, Scope: wire.ScopeModel, Path: path,
		Message: fmt.Sprintf("%s rejects the beta flags %s", m.ID, strings.Join(rejected, ", ")),
		Source:  wire.FactSource(m, "rejected_headers", nil), Actions: []wire.Action{a}})
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// freeformCalls are the ids of the freeform tool calls of a conversation, which Converse has no form for,
// nor for their results; nil where there are none.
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

// checkTools reports the tools and tool settings toolConfig has no place for.
func checkTools(d *wire.Diagnosis, r *neutral.Request, opt wire.EncodeOptions) {
	for i := range r.Tools {
		t := &r.Tools[i]
		at := func() string { return fmt.Sprintf("tools[%d]", i) }
		switch {
		case t.Raw != nil:
			if _, ok := t.Raw[ConverseName]; !ok && opt.Dialect != "" {
				if _, body := t.Raw[opt.Dialect]; body { // else wire.Foreign reports it
					d.Add(wire.Unrep("foreign_tool", at(), wire.ImpactRemovesTool, "a tool in the form of %s, which the body has no place for", opt.Dialect))
				}
			}
		case t.Builtin != "":
			if _, cfg := t.Config[ConverseName]; !cfg {
				if _, ok := builtinType(*t, opt.Model); !ok {
					d.Add(wire.Unrep("builtin_tool_unrepresentable", at(), wire.ImpactRemovesTool, "no Converse tool type is known for built-in %s", t.Builtin))
					continue
				}
			}
			if t.Cache != nil {
				d.Add(wire.Unrep("cache_unrepresentable", at()+".cache", wire.ImpactRemovesMetadata, "a built-in tool goes in additionalModelRequestFields, without a cache point"))
			}
		case t.Freeform:
			d.Add(wire.Unrep("freeform_tool_unrepresentable", at(), wire.ImpactRemovesTool, "Converse has no freeform tools"))
		}
	}
	if c := r.ToolChoice; c != nil {
		switch c.Mode {
		case neutral.ToolAuto, neutral.ToolRequired, neutral.ToolNamed:
		case neutral.ToolNone:
			d.Add(wire.Unrep("tool_choice_unrepresentable", "tool_choice", wire.ImpactChangesGenerationControl, "Converse has no tool choice none; without it the model's default applies"))
		default:
			d.Add(wire.Issue{Code: "tool_choice_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "tool_choice",
				Message: fmt.Sprintf("unknown tool choice mode %q", c.Mode), Actions: []wire.Action{wire.Remove(wire.ImpactChangesGenerationControl, "tool_choice")}})
		}
	}
	if r.ParallelToolCalls != nil {
		d.Add(wire.Unrep("field_unrepresentable", "parallel_tool_calls", wire.ImpactRemovesSetting, "Converse takes no parallel tool call setting"))
	}
}

// Lists of parts, for checkParts: the system parts, a response's parts; else the index of a message.
const (
	systemParts   = -1
	responseParts = -2
)

// partPath names part j of list i (systemParts, responseParts, or message i), or, k ≥ 0, part k of the
// content of that part's tool result.
func partPath(i, j, k int) string {
	var p string
	switch i {
	case systemParts:
		p = "system[" + strconv.Itoa(j) + "]"
	case responseParts:
		p = "parts[" + strconv.Itoa(j) + "]"
	default:
		p = "messages[" + strconv.Itoa(i) + "].parts[" + strconv.Itoa(j) + "]"
	}
	if k >= 0 {
		p += ".tool_result.content[" + strconv.Itoa(k) + "]"
	}
	return p
}

// checkParts reports what the parts of list i (partPath) hold that Converse content blocks cannot carry:
// for a request's check, and, as losses, for a response's encoding. own are the dialects whose data the
// blocks carry; request: a request's parts, of which wire.Foreign reports those only another dialect
// takes.
func checkParts(d *wire.Diagnosis, i int, ps []neutral.Part, freeform map[string]bool, request bool, own []string) {
	for j := range ps {
		p := &ps[j]
		if request && wire.ForeignPart(*p, own...) {
			continue // the whole part goes (Foreign)
		}
		checkPart(d, func() string { return partPath(i, j, -1) }, p, freeform, false, own)
		if tr := p.ToolResult; p.Type == neutral.PartToolResult && tr != nil && !freeform[tr.CallID] {
			for k := range tr.Content {
				c := &tr.Content[k]
				if request && wire.ForeignPart(*c, own...) {
					continue
				}
				checkPart(d, func() string { return partPath(i, j, k) }, c, freeform, true, own)
			}
		}
	}
}

// checkPart reports what a part (at its path) holds that a Converse content block cannot carry; result:
// the part is in the content of a tool result, whose blocks are text, json, media and Converse's own
// (ToolResultContentBlock), without cache points.
func checkPart(d *wire.Diagnosis, at func() string, p *neutral.Part, freeform map[string]bool, result bool, own []string) {
	mine := p.Origin == ConverseName
	written := true
	switch p.Type {
	case neutral.PartText:
		// this dialect's citations go back as a citationsContent block (not in a tool result's content);
		// others': Foreign, Unwritten
		if len(p.Citations) > 0 && isOwn(p.Origin, own) && !(mine && !result && ownCitations(p.Citations)) {
			d.Add(wire.Unrep("citations", at()+".citations", wire.ImpactRemovesMetadata,
				"only Converse's own citations go back, as a citationsContent block outside a tool result"))
		}
	case neutral.PartRefusal:
		d.Add(wire.Issue{Code: "part_refusal", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at(),
			Message: "Converse has no refusal block; as text the refusal reads back as text",
			Actions: []wire.Action{wire.Set("as_text", wire.ImpactChangesRepresentation, at()+".type", neutral.PartText), wire.Remove(wire.ImpactRemovesHistory, at())}})
	case neutral.PartImage, neutral.PartDocument, neutral.PartVideo, neutral.PartAudio:
		written = checkMedia(d, at, p)
	case neutral.PartOpaque:
		if !mine {
			d.Add(wire.Unrep("part_opaque", at(), wire.ImpactRemovesHistory, "a content block the caller made: only Converse's own go back"))
			written = false
		}
	default:
		if result {
			d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesInput, "the content of a Converse tool result has no %s block", p.Type))
			return
		}
		written = checkTurnPart(d, at, p, freeform)
	}
	if written && result && p.Cache != nil {
		d.Add(wire.Unrep("cache_unrepresentable", at()+".cache", wire.ImpactRemovesMetadata, "the content of a Converse tool result takes no cache point"))
	}
}

// checkTurnPart reports what a part of a turn other than content (reasoning, a tool call or result)
// holds that a Converse block cannot carry; false: the part has no block.
func checkTurnPart(d *wire.Diagnosis, at func() string, p *neutral.Part, freeform map[string]bool) bool {
	switch p.Type {
	case neutral.PartReasoning:
		r := p.Reasoning
		switch {
		case r == nil:
			d.Add(wire.Issue{Code: "reasoning_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "reasoning part without reasoning",
				Actions: []wire.Action{wire.Remove(wire.ImpactRemovesHistory, at())}})
			return false
		case p.Origin != ConverseName && (p.Origin != "" || r.Encrypted != "" || p.Signature != ""):
			d.Add(wire.Unrep("part_reasoning", at(), wire.ImpactRemovesHistory, "Converse takes reasoning back only as it gave it; this is reasoning of another API"))
			return false
		case r.Summary:
			d.Add(wire.Unrep("reasoning_summary", at()+".reasoning.summary", wire.ImpactChangesRepresentation, "a reasoningContent block does not say whether it is a summary"))
		}
	case neutral.PartToolCall:
		switch c := p.ToolCall; {
		case c == nil:
			d.Add(wire.Issue{Code: "tool_call_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "tool_call part without a call",
				Actions: []wire.Action{wire.Remove(wire.ImpactRemovesHistory, at())}})
			return false
		case c.Freeform:
			d.Add(wire.Unrep("part_freeform_call", at(), wire.ImpactRemovesHistory, "Converse has no freeform tools"))
			return false
		case len(c.Arguments) > 0 && !json.Valid(c.Arguments):
			d.Add(wire.Issue{Code: "tool_arguments_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".tool_call.arguments", Message: "tool call arguments are not JSON"})
		}
	case neutral.PartToolResult:
		switch tr := p.ToolResult; {
		case tr == nil:
			d.Add(wire.Issue{Code: "tool_result_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: "tool_result part without a result",
				Actions: []wire.Action{wire.Remove(wire.ImpactRemovesHistory, at())}})
			return false
		case freeform[tr.CallID]:
			d.Add(wire.Unrep("part_freeform_result", at(), wire.ImpactRemovesHistory, "Converse has no freeform tools; this is the result of a freeform call"))
			return false
		}
	case neutral.PartServerToolCall, neutral.PartServerToolResult:
		d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesHistory, "Converse has no block for a %s", p.Type))
		return false
	default:
		d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesInput, "Converse has no block for a %s part", p.Type))
		return false
	}
	return true
}

func isOwn(origin string, own []string) bool {
	for _, o := range own {
		if o != "" && o == origin {
			return true
		}
	}
	return false
}

// checkMedia reports what a media part (at) holds that a Converse block cannot carry; false: the part has
// no block.
func checkMedia(d *wire.Diagnosis, at func() string, p *neutral.Part) bool {
	kind := mediaKind[p.Type]
	m := p.Media
	if m == nil {
		d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: fmt.Sprintf("a %s part without media", p.Type),
			Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, at())}})
		return false
	}
	if _, ok := formatOf(kind, m.MIMEType); !ok {
		d.Add(wire.Unrep("media_type_unrepresentable", at(), wire.ImpactRemovesInput, "Converse takes no %s of type %q", kind, m.MIMEType))
		return false
	}
	source := 0
	switch {
	case m.Data != nil:
	case strings.HasPrefix(m.URL, "s3://"):
		source = 1
	default:
		d.Add(wire.Unrep("media_source_unrepresentable", at(), wire.ImpactRemovesInput, "Converse takes media inline or from Amazon S3 only"))
		return false
	}
	fields := 0
	if kind == "document" {
		fields = 1
		if m.Title == "" && m.Filename != "" {
			fields = 2 // reported here
			// the file name goes as the document's name, which reads back as its title: the action makes
			// the request say what is sent
			p := at() + ".media"
			raw, _ := json.Marshal(m.Filename)
			d.Add(wire.Issue{Code: "media_field_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: p + ".filename",
				Message: "a Converse document block has no file name; it is sent as the document's name, which reads back as its title",
				Actions: []wire.Action{{Key: "as_title", Impact: wire.ImpactChangesRepresentation, Edits: []wire.Edit{
					{Path: p + ".title", Op: wire.OpSet, After: raw}, {Path: p + ".filename", Op: wire.OpRemove}}}}})
		}
	}
	wire.UnsentMedia(d, at, blockNames[kind], m, sentFields[source][fields]...)
	return true
}

// sentFields are the media fields a block carries, by source (bytes, S3) and kind (not a document, a
// document, a document whose file name is reported apart).
var sentFields = [2][3][]string{
	{{"data", "mime_type"}, {"data", "mime_type", "title", "context", "citations"}, {"data", "mime_type", "title", "context", "citations", "filename"}},
	{{"url", "mime_type"}, {"url", "mime_type", "title", "context", "citations"}, {"url", "mime_type", "title", "context", "citations", "filename"}},
}

var blockNames = map[string]string{"image": "a Converse image block", "document": "a Converse document block",
	"video": "a Converse video block", "audio": "a Converse audio block"}

var mediaKind = map[neutral.PartType]string{neutral.PartImage: "image", neutral.PartDocument: "document",
	neutral.PartVideo: "video", neutral.PartAudio: "audio"}

// ownCitations reports whether every citation is one this dialect gave, its Citation object as Raw.
func ownCitations(cs []neutral.Citation) bool {
	for _, c := range cs {
		if c.Raw == nil {
			return false
		}
	}
	return true
}
