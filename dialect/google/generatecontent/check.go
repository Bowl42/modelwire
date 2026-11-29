package generatecontent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckRequest reports what keeps a request from being sent as it is on generateContent: what its body
// has no place for, the model its path names, tool results without the name of their function; and,
// checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.Foreign(r, d, Name, opt.Dialect)
	if len(r.Features) > 0 || d.Checking() {
		wire.FeatureHeaders(Name, r, opt, d)
	}
	if r.Model == "" {
		d.Add(wire.Issue{Code: "model_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "model",
			Message: "generateContent names the model in the path"})
	}
	if _, err := wire.EncodeThinking(opt.For(Name), "generationConfig", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	if o := r.Output; o != nil {
		switch o.Type {
		case "json_schema":
			if o.Name != "" {
				d.Add(wire.Unrep("field_unrepresentable", "output.name", wire.ImpactRemovesMetadata, "generateContent's response schema has no name"))
			}
			if o.Strict != nil {
				d.Add(wire.Unrep("field_unrepresentable", "output.strict", wire.ImpactRemovesSetting, "generateContent's response schema has no strict setting"))
			}
		case "json", "text":
		default:
			d.Add(wire.Unrep("output_format_unrepresentable", "output", wire.ImpactChangesGenerationControl, "generateContent takes no output format %s", o.Type))
		}
	}
	if p := r.ParallelToolCalls; p != nil {
		if *p {
			wire.AsAsked(d, "parallel_tool_calls", "generateContent may make parallel function calls")
		} else {
			d.Add(wire.Unrep("field_unrepresentable", "parallel_tool_calls", wire.ImpactRemovesSetting, "generateContent cannot turn off parallel function calls"))
		}
	}
	switch r.ServiceMode {
	case "", "flex", "priority":
	default:
		d.Add(wire.Unrep("mode_unrepresentable", "service_mode", wire.ImpactRemovesSetting, "mode %s is not set on a generateContent request", r.ServiceMode))
	}
	wire.CheckChatAudio(rules(), r, opt, d, Name, opt.Dialect)
	if r.PreviousResponseID != "" {
		d.Add(wire.Unrep("field_unrepresentable", "previous_response_id", wire.ImpactRemovesHistory, "generateContent keeps no conversations; the whole conversation must be sent"))
	}
	if r.InferenceGeo != "" {
		d.Add(wire.Unrep("field_unrepresentable", "inference_geo", wire.ImpactRemovesSetting, "generateContent takes no inference geo"))
	}
	checkCache(d, r)
	for i := range r.System {
		p := &r.System[i]
		if p.Type != neutral.PartText && !wire.ForeignPart(*p, Name, opt.Dialect) {
			path := fmt.Sprintf("system[%d]", i)
			d.Add(wire.Unrep("system_part_unrepresentable", path, wire.ImpactRemovesInput, "system instructions take text only; this is a %s part", p.Type))
		}
	}
	checkParts(d, func() string { return "system" }, r.System, nil, true, Name, opt.Dialect)
	freeform := freeformCalls(r.Messages)
	checkTurns(d, r.Messages)
	for i := range r.Messages {
		m := &r.Messages[i]
		if m.Role == neutral.RoleSystem {
			continue // checkTurns reports it
		}
		if len(m.Parts) == 0 && len(m.Extra.Of(Name)) == 0 {
			p := fmt.Sprintf("messages[%d]", i)
			d.Add(wire.Unrep("message_empty", p, wire.ImpactRemovesHistory, "a content has parts; this message has none"))
			continue
		}
		if len(m.Parts) > 0 {
			checkParts(d, func() string { return fmt.Sprintf("messages[%d].parts", i) }, m.Parts, freeform, true, Name, opt.Dialect)
		}
	}
	toolNames(d, r, freeform)
	for i := range r.Tools {
		checkTool(d, i, &r.Tools[i], opt)
	}
	if d.Checking() {
		candidateCount(d, r, opt)
		toolMedia(d, r.Messages, opt, freeform)
		wire.CheckChat(Name, r, opt, d)
	}
}

// checkTurns reports instructions in the middle of the conversation (generateContent has only
// systemInstruction), and the fields of a tool message merged into the user turn before it.
func checkTurns(d *wire.Diagnosis, ms []neutral.Message) {
	prev, prevTool := "", false // the role of the turn before and whether its last message was a tool's
	for i := range ms {
		m := &ms[i]
		if m.Role == neutral.RoleSystem {
			path := fmt.Sprintf("messages[%d]", i)
			d.Add(wire.Unrep("mid_system_unrepresentable", path, wire.ImpactRemovesInput, "generateContent takes no instructions mid-conversation (only systemInstruction)"))
			continue
		}
		role := "user"
		if m.Role == neutral.RoleAssistant {
			role = "model"
		}
		if role == "user" && prev == "user" && (m.Role == neutral.RoleTool || prevTool) && len(m.Extra[Name]) > 0 {
			path := fmt.Sprintf("messages[%d].extra[%s]", i, Name)
			d.Add(wire.Unrep("field_unrepresentable", path, wire.ImpactRemovesMetadata, "the message joins the user turn before it, whose fields are sent"))
		}
		prev, prevTool = role, m.Role == neutral.RoleTool
	}
}

// checkCache reports cache breakpoints: generateContent caches automatically or by cachedContent.
func checkCache(d *wire.Diagnosis, r *neutral.Request) {
	if !hasCache(r) {
		return
	}
	report := func(path string) {
		d.Add(wire.Unrep("cache_unrepresentable", path, wire.ImpactRemovesMetadata, "generateContent takes no cache breakpoints (it caches automatically or by cachedContent)"))
	}
	var parts func(base func() string, ps []neutral.Part)
	parts = func(base func() string, ps []neutral.Part) {
		for j := range ps {
			if ps[j].Cache != nil {
				report(fmt.Sprintf("%s[%d].cache", base(), j))
			}
			if tr := ps[j].ToolResult; tr != nil && len(tr.Content) > 0 {
				parts(func() string { return fmt.Sprintf("%s[%d].tool_result.content", base(), j) }, tr.Content)
			}
		}
	}
	parts(func() string { return "system" }, r.System)
	for i := range r.Messages {
		parts(func() string { return fmt.Sprintf("messages[%d].parts", i) }, r.Messages[i].Parts)
	}
	for i := range r.Tools {
		if r.Tools[i].Cache != nil {
			report(fmt.Sprintf("tools[%d].cache", i))
		}
	}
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

// toolNames reports tool results without the name of their function, which a functionResponse needs:
// one issue whose action gives each the name of its call (the call of its id, else the earliest
// unanswered call), and an issue without action for a result no call answers to.
func toolNames(d *wire.Diagnosis, r *neutral.Request, freeform map[string]bool) {
	if !unnamedResults(r.Messages) {
		return
	}
	type open struct{ id, name string }
	var pending []open
	var edits []wire.Edit
	first := ""
	for i := range r.Messages {
		system := r.Messages[i].Role == neutral.RoleSystem
		for j := range r.Messages[i].Parts {
			p := &r.Messages[i].Parts[j]
			switch {
			case p.ToolCall != nil:
				pending = append(pending, open{p.ToolCall.ID, p.ToolCall.Name})
			case p.ToolResult != nil:
				res := p.ToolResult
				k := -1
				for x, c := range pending {
					if res.CallID != "" && c.id == res.CallID || res.CallID == "" && (res.Name == "" || c.name == res.Name) {
						k = x
						break
					}
				}
				sent := !system && !(res.CallID != "" && freeform[res.CallID])
				switch {
				case res.Name != "" || !sent:
				case k < 0:
					d.Add(wire.Issue{Code: "tool_result_name_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect,
						Path:    fmt.Sprintf("messages[%d].parts[%d].tool_result.name", i, j),
						Message: fmt.Sprintf("a function response needs the function's name, and no earlier call has id %q", res.CallID)})
				default:
					path := fmt.Sprintf("messages[%d].parts[%d].tool_result.name", i, j)
					if first == "" {
						first = path
					}
					raw, _ := json.Marshal(pending[k].name)
					edits = append(edits, wire.Edit{Path: path, Op: wire.OpSet, After: raw})
				}
				if k >= 0 {
					pending = append(pending[:k], pending[k+1:]...)
				}
			}
		}
	}
	if len(edits) == 0 {
		return
	}
	d.Add(wire.Issue{Code: "tool_result_name_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: first,
		Message: "a functionResponse names its function; some tool results have no name",
		Actions: []wire.Action{{Key: "name_results", Impact: wire.ImpactChangesToolIdentity, Edits: edits,
			Reason: "each result takes the name of the call of its id, else of the earliest unanswered call"}}})
}

func unnamedResults(ms []neutral.Message) bool {
	for _, m := range ms {
		for _, p := range m.Parts {
			if p.ToolResult != nil && p.ToolResult.Name == "" {
				return true
			}
		}
	}
	return false
}

// candidateCount reports candidateCount kept in the request's Extra where the catalog says the model
// does not take candidate_count; the action sets the kept generationConfig without it.
func candidateCount(d *wire.Diagnosis, r *neutral.Request, opt wire.EncodeOptions) {
	m := opt.Model
	if m == nil {
		return
	}
	raw, ok := r.Extra.Of(Name)["generationConfig"]
	if !ok {
		return
	}
	if takes, known := m.Field("candidate_count"); !known || takes {
		return
	}
	kept := remObject(raw)
	if _, ok := kept["candidateCount"]; !ok {
		return
	}
	delete(kept, "candidateCount")
	path := "extra[" + Name + "][generationConfig]"
	d.Add(wire.Issue{Code: "field_unsupported", Kind: wire.Unsupported, Scope: wire.ScopeModel, Path: path + ".candidateCount",
		Message: fmt.Sprintf("%s does not take candidate_count", m.ID), Source: wire.FactSource(m, "request_fields.candidate_count", nil),
		Actions: []wire.Action{wire.Set("remove", wire.ImpactRemovesSetting, path, mustJSON(kept))}})
}

// checkTool reports what a tool definition has that generateContent cannot carry.
func checkTool(d *wire.Diagnosis, i int, t *neutral.Tool, opt wire.EncodeOptions) {
	if t.Raw != nil {
		return // its own form, or another API's (Foreign)
	}
	path := func() string { return fmt.Sprintf("tools[%d]", i) }
	switch {
	case t.Freeform:
		d.Add(wire.Unrep("freeform_tool_unrepresentable", path(), wire.ImpactRemovesTool, "generateContent has no freeform tools"))
	case t.Builtin != "":
		if _, ok := t.Config[Name]; ok {
			return
		}
		if _, ok := builtinKey(t.Builtin, opt.Model); !ok {
			d.Add(wire.Unrep("builtin_tool_unrepresentable", path(), wire.ImpactRemovesTool, "no generateContent tool is known for built-in %s", t.Builtin))
			return
		}
		if x := opt.Dialect; x != "" && x != Name && t.Config[x] != nil {
			d.Add(wire.Unrep("foreign_tool_config", path()+".config", wire.ImpactRemovesSetting, "the settings of built-in tool %s are for another API (%s)", t.Builtin, x))
		}
	default:
		if len(t.Parameters) > 0 && !json.Valid(t.Parameters) {
			if old, ok := t.Extra.Of(Name)["parameters"]; !ok || !jsonEqual(old, t.Parameters) {
				d.Add(wire.Issue{Code: "tool_parameters_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: path() + ".parameters", Message: "parameters are not JSON"})
			}
		}
		if t.Strict != nil && *t.Strict {
			d.Add(wire.Unrep("field_unrepresentable", path()+".strict", wire.ImpactRemovesSetting, "generateContent takes no strict flag per function; use toolConfig mode VALIDATED"))
		}
	}
}

// checkParts reports what parts at base hold that a generateContent part cannot carry: for a request's
// check, and, as losses, for a response's encoding. own are the dialects whose data the parts carry;
// request: a request's parts, of which wire.Foreign reports those only another dialect takes.
func checkParts(d *wire.Diagnosis, base func() string, ps []neutral.Part, freeform map[string]bool, request bool, own ...string) {
	for j := range ps {
		p := &ps[j]
		if request && wire.ForeignPart(*p, own...) {
			continue // the whole part goes (Foreign)
		}
		at := func() string { return fmt.Sprintf("%s[%d]", base(), j) }
		mine := p.Origin == Name
		if request && p.Origin == "" && p.Signature != "" && p.Type != neutral.PartReasoning {
			d.Add(wire.Unrep("signature", at()+".signature", wire.ImpactRemovesHistory, "generateContent takes back only the signatures it gave"))
		}
		if request && mine && len(p.Citations) > 0 {
			d.Add(wire.Unrep("citations", at()+".citations", wire.ImpactRemovesMetadata, "a generateContent request carries no citations"))
		}
		switch p.Type {
		case neutral.PartText:
		case neutral.PartRefusal:
			refusal(d, at())
		case neutral.PartReasoning:
			if p.Reasoning == nil || !mine && (request || p.Reasoning.Text == "") {
				d.Add(wire.Unrep("part_reasoning", at(), wire.ImpactRemovesHistory, "generateContent takes back only its own thoughts; this is reasoning of another API"))
			}
		case neutral.PartImage, neutral.PartAudio, neutral.PartVideo, neutral.PartDocument, neutral.PartFile:
			checkMedia(d, at, p, request)
		case neutral.PartToolCall:
			if p.ToolCall.Freeform {
				d.Add(wire.Unrep("part_freeform_call", at(), wire.ImpactRemovesHistory, "generateContent has no freeform tools"))
			} else if a := p.ToolCall.Arguments; len(a) > 0 && !json.Valid(a) {
				d.Add(wire.Issue{Code: "tool_arguments_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".tool_call.arguments", Message: "tool call arguments are not JSON"})
			}
		case neutral.PartToolResult:
			if id := p.ToolResult.CallID; id != "" && freeform[id] {
				d.Add(wire.Unrep("part_freeform_result", at(), wire.ImpactRemovesHistory, "generateContent has no freeform tools; this is the result of a freeform call"))
				continue
			}
			checkResult(d, func() string { return at() + ".tool_result.content" }, p.ToolResult, request, own...)
		case neutral.PartServerToolCall, neutral.PartServerToolResult, neutral.PartOpaque:
			if !mine {
				d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesHistory, "a %s the caller made: only generateContent's own go back", p.Type))
			}
		default:
			d.Add(wire.Issue{Code: "part_type_unknown", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: fmt.Sprintf("unknown part type %q", p.Type)})
		}
	}
}

// refusal reports a refusal: generateContent has no refusal part, and sends it as text.
func refusal(d *wire.Diagnosis, path string) {
	d.Add(wire.Issue{Code: "part_refusal", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path,
		Message: "generateContent has no refusal part; as text the refusal reads back as text",
		Actions: []wire.Action{wire.Set("as_text", wire.ImpactChangesRepresentation, path+".type", neutral.PartText),
			wire.Remove(wire.ImpactRemovesHistory, path)}})
}

// checkResult reports what the content of a tool result at base holds that a functionResponse cannot
// carry: it holds one JSON object (the text, or the text under "result") and media.
func checkResult(d *wire.Diagnosis, base func() string, tr *neutral.ToolResult, request bool, own ...string) {
	texts, firstText, secondText := 0, -1, -1
	for k := range tr.Content {
		c := &tr.Content[k]
		if request && wire.ForeignPart(*c, own...) {
			continue
		}
		at := func() string { return fmt.Sprintf("%s[%d]", base(), k) }
		switch c.Type {
		case neutral.PartText, neutral.PartRefusal:
			if c.Type == neutral.PartRefusal {
				refusal(d, at())
			}
			texts++
			if firstText < 0 {
				firstText = k
			} else if secondText < 0 {
				secondText = k
			}
		case neutral.PartImage, neutral.PartAudio, neutral.PartVideo, neutral.PartDocument, neutral.PartFile:
			checkMedia(d, at, c, request)
		default:
			d.Add(wire.Unrep("part_"+string(c.Type), at(), wire.ImpactRemovesInput, "a %s part cannot be in a function response", c.Type))
		}
	}
	if texts == 0 {
		return
	}
	if texts > 1 {
		var idx []int
		for k, c := range tr.Content {
			if c.Type != neutral.PartText && c.Type != neutral.PartRefusal || request && wire.ForeignPart(c, own...) {
				continue
			}
			idx = append(idx, k)
		}
		wire.JoinTexts(d, func(k int) string { return fmt.Sprintf("%s[%d]", base(), k) }, tr.Content, idx, "\n", "a function response")
		return
	}
	if t := tr.Content[firstText].Text; !(strings.HasPrefix(strings.TrimSpace(t), "{") && json.Valid([]byte(t))) {
		key := "result"
		if tr.IsError {
			key = "error"
		}
		d.Note("text_as_member", fmt.Sprintf("%s[%d]", base(), firstText), "a function response is a JSON object; the text is sent as its %q member", key)
	}
}

// checkMedia reports what a media part at holds that generateContent's inlineData or fileData cannot
// carry.
func checkMedia(d *wire.Diagnosis, at func() string, p *neutral.Part, request bool) {
	m := p.Media
	switch {
	case m == nil:
		d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: string(p.Type) + " part without media",
			Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, at())}})
		return
	case wire.ForeignFile(*p, Name):
		d.Add(wire.Unrep("foreign_file", at(), wire.ImpactRemovesInput, "a file id issued by another API (%s)", p.Origin))
		return
	}
	key := "fileData"
	switch {
	case m.Data != nil:
		if m.MIMEType == "" {
			d.Add(wire.Issue{Code: "media_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".media.mime_type", Message: fmt.Sprintf("inline %s without a MIME type", p.Type)})
			return
		}
		key = "inlineData"
	case m.URL != "" || m.FileID != "":
		if m.MIMEType == "" && (m.URL == "" || p.Type != neutral.PartDocument || p.Origin == Name) {
			msg := fmt.Sprintf("fileData without a media type does not say it is %s; the API reads the kind from the file", p.Type)
			if request {
				d.Note("media_type_unstated", at(), "%s", msg)
			} else {
				d.Add(wire.Issue{Code: "media_type_unstated", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at(), Message: msg})
			}
		}
	default:
		d.Add(wire.Issue{Code: "media_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".media", Message: fmt.Sprintf("%s without data, URL or file id", p.Type)})
		return
	}
	wire.UnsentMedia(d, at, "generateContent "+key, m, "data", "url", "file_id", "mime_type", "filename", "detail")
	switch m.Detail {
	case "":
	case "auto":
		wire.AsAsked(d, at()+".media.detail", "detail auto is the API's default media resolution")
	default:
		if _, ok := mediaWire(m.Detail); !ok {
			d.Add(wire.Unrep("media_detail_unrepresentable", at()+".media.detail", wire.ImpactRemovesSetting, "no media resolution %s on generateContent; the API's default applies", m.Detail))
		}
	}
}
