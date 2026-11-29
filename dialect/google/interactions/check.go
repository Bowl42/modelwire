package interactions

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckRequest reports what keeps a request from being sent as it is on the Interactions API: what its
// body has no place for, tool calls and results without ids; and, checking, what the catalog says of
// the model.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.Foreign(r, d, Name, opt.Dialect)
	if len(r.Features) > 0 || d.Checking() {
		wire.FeatureHeaders(Name, r, opt, d)
	}
	wire.ToolIDs(r, d, wire.ToolIDRules{Names: true})
	if _, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	checkSystem(d, r.System, opt)
	for i := range r.Tools {
		checkTool(d, i, &r.Tools[i], opt)
	}
	if o := r.Output; o != nil {
		switch o.Type {
		case "json_schema":
			if o.Name != "" {
				d.Add(wire.Unrep("field_unrepresentable", "output.name", wire.ImpactRemovesMetadata, "the Interactions API's response format has no name"))
			}
		case "json", "text":
		default:
			d.Add(wire.Unrep("output_format_unrepresentable", "output", wire.ImpactChangesGenerationControl, "the Interactions API takes no output format %s", o.Type))
		}
		if o.Strict != nil {
			d.Add(wire.Unrep("field_unrepresentable", "output.strict", wire.ImpactRemovesSetting, "the Interactions API has no strict flag (the schema is enforced as documented)"))
		}
	}
	if p := r.ParallelToolCalls; p != nil {
		if *p {
			wire.AsAsked(d, "parallel_tool_calls", "the Interactions API may make parallel tool calls")
		} else {
			d.Add(wire.Unrep("field_unrepresentable", "parallel_tool_calls", wire.ImpactRemovesSetting, "the Interactions API cannot limit the model to one tool call"))
		}
	}
	if raw, ok := r.Extra.Of(Name)["generation_config"]; ok && !isJSONObject(raw) {
		d.Add(wire.Issue{Code: "extra_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "extra[" + Name + "][generation_config]",
			Message: "the kept generation_config is not a JSON object"})
	}
	switch r.ServiceMode {
	case "", "flex", "priority":
	default:
		if sel, ok := wire.ModeSelect(opt.Model, r.ServiceMode); ok && sel.PerRequest() {
			wire.SelectNote(d, r.ServiceMode, sel)
		} else {
			d.Add(wire.Unrep("mode_unrepresentable", "service_mode", wire.ImpactRemovesSetting, "mode %s is not a service_tier of the Interactions API", r.ServiceMode))
		}
	}
	checkAudio(r, opt, d)
	if r.User != "" {
		d.Add(wire.Unrep("field_unrepresentable", "user", wire.ImpactRemovesMetadata, "the Interactions API takes no end-user id"))
	}
	if r.InferenceGeo != "" {
		d.Add(wire.Unrep("field_unrepresentable", "inference_geo", wire.ImpactRemovesSetting, "the Interactions API takes no inference geo"))
	}
	if len(r.Metadata) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "metadata", wire.ImpactRemovesMetadata, "the Interactions API takes no request metadata"))
	}
	for i := range r.Messages {
		m := &r.Messages[i]
		switch m.Role {
		case neutral.RoleUser, neutral.RoleTool, neutral.RoleAssistant:
			if len(m.Parts) > 0 {
				checkParts(d, func() string { return fmt.Sprintf("messages[%d].parts", i) }, m.Parts, true, Name, opt.Dialect)
			}
		case neutral.RoleSystem:
			path := fmt.Sprintf("messages[%d]", i)
			d.Add(wire.Unrep("mid_system_unrepresentable", path, wire.ImpactRemovesInput, "the Interactions API takes no instructions mid-conversation"))
		default:
			path := fmt.Sprintf("messages[%d].role", i)
			d.Add(wire.Issue{Code: "role_unknown", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: path, Message: fmt.Sprintf("role %q", m.Role)})
		}
	}
	if d.Checking() {
		wire.CheckChat(Name, r, opt, d)
	}
}

func isJSONObject(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{' && json.Valid(raw)
}

// checkSystem reports what system parts hold that system_instruction, one text, cannot carry: parts
// other than text, cache breakpoints, and texts beyond the first (joined to it).
func checkSystem(d *wire.Diagnosis, ps []neutral.Part, opt wire.EncodeOptions) {
	first, second, n := -1, -1, 0
	for i := range ps {
		p := &ps[i]
		if wire.ForeignPart(*p, Name, opt.Dialect) {
			continue
		}
		if p.Type != neutral.PartText {
			path := fmt.Sprintf("system[%d]", i)
			d.Add(wire.Unrep("system_part_unrepresentable", path, wire.ImpactRemovesInput, "system_instruction takes text only; this is a %s part", p.Type))
			continue
		}
		if p.Cache != nil {
			cache(d, fmt.Sprintf("system[%d]", i))
		}
		n++
		if first < 0 {
			first = i
		} else if second < 0 {
			second = i
		}
	}
	if n < 2 {
		return
	}
	var idx []int
	for i, p := range ps {
		if p.Type == neutral.PartText && !wire.ForeignPart(p, Name, opt.Dialect) {
			idx = append(idx, i)
		}
	}
	wire.JoinTexts(d, func(i int) string { return fmt.Sprintf("system[%d]", i) }, ps, idx, "\n\n", "system_instruction")
}

func cache(d *wire.Diagnosis, path string) {
	d.Add(wire.Unrep("cache_unrepresentable", path+".cache", wire.ImpactRemovesMetadata, "the Interactions API takes no cache breakpoints (caching is implicit)"))
}

// checkTool reports what a tool definition has that the Interactions API cannot carry.
func checkTool(d *wire.Diagnosis, i int, t *neutral.Tool, opt wire.EncodeOptions) {
	if t.Raw != nil {
		return // its own form, or another API's (Foreign)
	}
	path := func() string { return fmt.Sprintf("tools[%d]", i) }
	if t.Cache != nil {
		cache(d, path())
	}
	switch {
	case t.Builtin != "":
		if raw := t.Config[Name]; raw != nil {
			var cfg map[string]json.RawMessage
			if err := json.Unmarshal(raw, &cfg); err != nil {
				d.Add(wire.Issue{Code: "tool_config_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: path() + ".config[" + Name + "]", Message: err.Error()})
				return
			}
			if _, ok := cfg["type"]; ok {
				return
			}
		}
		if m := opt.Model; m != nil {
			if bt, ok := m.Tools.BuiltinFor(t.Builtin, t.Client); ok && len(bt.Types) > 0 {
				return
			}
		}
		d.Add(wire.Unrep("builtin_tool_unrepresentable", path(), wire.ImpactRemovesTool, "no tool type known for built-in %s", t.Builtin))
	case t.Freeform:
		d.Add(wire.Unrep("freeform_tool_unrepresentable", path(), wire.ImpactRemovesTool, "the Interactions API has no freeform tools"))
	default:
		if t.Strict != nil && *t.Strict {
			d.Add(wire.Unrep("field_unrepresentable", path()+".strict", wire.ImpactRemovesSetting, "the Interactions API has no strict flag for functions; use tool_choice validated"))
		}
	}
}

// checkParts reports what parts at base hold that the Interactions API's steps and content blocks
// cannot carry: for a request's check, and, as losses, for a response's encoding. own are the dialects
// whose data the parts carry; request: a request's parts, of which wire.Foreign reports those only
// another dialect takes.
func checkParts(d *wire.Diagnosis, base func() string, ps []neutral.Part, request bool, own ...string) {
	for j := range ps {
		p := &ps[j]
		if request && wire.ForeignPart(*p, own...) {
			continue // the whole part goes (Foreign)
		}
		at := func() string { return fmt.Sprintf("%s[%d]", base(), j) }
		if isContent(*p) {
			checkContent(d, at, p, request)
			continue
		}
		mine := p.Origin == Name
		switch p.Type {
		case neutral.PartOpaque:
			if !mine {
				d.Add(wire.Unrep("part_opaque", at(), wire.ImpactRemovesHistory, "a step the caller made: only the Interactions API's own go back"))
			}
		case neutral.PartReasoning:
			if !mine || p.Reasoning == nil {
				d.Add(wire.Unrep("part_reasoning", at(), wire.ImpactRemovesHistory, "the Interactions API takes back only its own thoughts; this is reasoning of another API"))
			}
		case neutral.PartToolCall:
			tc := p.ToolCall
			if tc.Freeform {
				d.Add(wire.Unrep("part_freeform_call", at(), wire.ImpactRemovesHistory, "the Interactions API has no freeform tools"))
				continue
			}
			if len(tc.Arguments) > 0 && !json.Valid(tc.Arguments) {
				d.Add(wire.Issue{Code: "tool_arguments_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".tool_call.arguments", Message: "tool call arguments are not JSON"})
			}
			if request && p.Signature != "" && p.Origin == "" {
				d.Add(wire.Unrep("signature", at()+".signature", wire.ImpactRemovesHistory, "the Interactions API takes back only the signatures it gave"))
			}
		case neutral.PartToolResult:
			checkResult(d, func() string { return at() + ".tool_result.content" }, p, request, own...)
		case neutral.PartServerToolCall, neutral.PartServerToolResult:
			if !mine {
				d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesHistory, "a %s the caller made: only the Interactions API's own go back", p.Type))
			}
		default:
			d.Add(wire.Issue{Code: "part_type_unknown", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: fmt.Sprintf("unknown part type %q", p.Type)})
		}
	}
}

// checkResult reports what a function result's content holds that it cannot carry (text and images
// only), unless the result goes as the value it came as (kept in Extra), which still says the same.
func checkResult(d *wire.Diagnosis, base func() string, p *neutral.Part, request bool, own ...string) {
	if d == nil {
		return
	}
	n, notes := len(d.Issues), len(d.Notes)
	for k := range p.ToolResult.Content {
		c := &p.ToolResult.Content[k]
		if request && wire.ForeignPart(*c, own...) {
			continue
		}
		at := func() string { return fmt.Sprintf("%s[%d]", base(), k) }
		if c.Type != neutral.PartText && c.Type != neutral.PartImage {
			d.Add(wire.Unrep("part_"+string(c.Type), at(), wire.ImpactRemovesInput, "a function result takes text and images only"))
			continue
		}
		checkContent(d, at, c, request)
	}
	if len(d.Issues) == n && len(d.Notes) == notes {
		return
	}
	if kept := p.Extra.Of(Name)["result"]; kept != nil {
		if was, err := decodeResult(kept); err == nil {
			a, _ := json.Marshal(was)
			b, _ := json.Marshal(p.ToolResult.Content)
			if bytes.Equal(a, b) {
				d.Issues, d.Notes = d.Issues[:n], d.Notes[:notes] // it goes as it came
			}
		}
	}
}

// checkContent reports what a content part at holds that a content block cannot carry.
func checkContent(d *wire.Diagnosis, at func() string, p *neutral.Part, request bool) {
	if request && p.Cache != nil {
		cache(d, at())
	}
	switch p.Type {
	case neutral.PartText:
	case neutral.PartRefusal:
		path := at()
		d.Add(wire.Issue{Code: "part_refusal", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path,
			Message: "the Interactions API has no refusal block; as text the refusal reads back as text",
			Actions: []wire.Action{wire.Set("as_text", wire.ImpactChangesRepresentation, path+".type", neutral.PartText),
				wire.Remove(wire.ImpactRemovesHistory, path)}})
	case neutral.PartImage, neutral.PartAudio, neutral.PartVideo, neutral.PartDocument, neutral.PartFile:
		typ := string(p.Type)
		if p.Type == neutral.PartFile {
			typ = "document"
			path := at()
			d.Add(wire.Issue{Code: "part_file", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path,
				Message: "the Interactions API has no block for a file of another kind; as a document it reads back as a document",
				Actions: []wire.Action{wire.Set("as_document", wire.ImpactChangesRepresentation, path+".type", neutral.PartDocument),
					wire.Remove(wire.ImpactRemovesInput, path)}})
		}
		m := p.Media
		switch {
		case m == nil:
			d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: string(p.Type) + " part without media",
				Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, at())}})
		case wire.ForeignFile(*p, Name):
			d.Add(wire.Unrep("foreign_file", at(), wire.ImpactRemovesInput, "a file id issued by another API (%s)", p.Origin))
		case m.Data == nil && m.URL == "" && m.FileID == "":
			d.Add(wire.Issue{Code: "media_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".media", Message: fmt.Sprintf("%s without data or uri", p.Type)})
		default:
			if m.URL != "" && m.FileID != "" {
				d.Add(wire.Unrep("media_field_unrepresentable", at()+".media.file_id", wire.ImpactRemovesMetadata, "an Interactions %s block has one uri; the URL goes", typ))
			}
			wire.UnsentMedia(d, at, "an Interactions "+typ+" block", m, "data", "url", "file_id", "mime_type", "detail")
		}
	case neutral.PartOpaque:
		if p.Origin != Name {
			d.Add(wire.Unrep("part_opaque", at(), wire.ImpactRemovesHistory, "a content block the caller made: only the Interactions API's own go back"))
		}
	}
}
