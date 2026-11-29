package responses

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// NamespaceTools: the Responses API carries namespace tools and names them in calls (wire.NamespaceTools).
func (codec) NamespaceTools() {}

// CheckRequest reports what keeps a request from being sent as it is on the Responses API
// (https://developers.openai.com/api/reference/resources/responses/methods/create, checked 2026-11-19):
// what its body has no place for, a json_schema format without the name the API requires, tool calls and
// results without ids, malformed parts; and, checking, what the catalog says of the model.
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.Foreign(r, d, Name, opt.Dialect)
	wire.CheckChatAudio(wire.ChatAudio{Title: "Responses"}, r, opt, d, Name, opt.Dialect)
	if len(r.Features) > 0 || d.Checking() {
		wire.FeatureHeaders(Name, r, opt, d)
	}
	wire.ToolIDs(r, d, wire.ToolIDRules{})
	if _, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	var m *catalog.Model // the model whose cache lifetimes a check holds parts to
	if d.Checking() {
		m = opt.Model
	}
	c := &checker{d: d, m: m, request: true, own: []string{Name, opt.Dialect}}
	if len(r.System) > 0 {
		checkInstructions(d, r.System, c)
	}
	for i := range r.Messages {
		msg := &r.Messages[i]
		if len(msg.Parts) > 0 {
			c.parts(func() string { return fmt.Sprintf("messages[%d].parts", i) }, msg.Parts, msg.Role == neutral.RoleAssistant)
		}
	}
	for i, t := range r.Tools {
		if t.Tools != nil {
			checkNamespace(d, fmt.Sprintf("tools[%d]", i), t)
			continue
		}
		checkTool(d, i, t, opt.Model)
	}
	checkResultNamespaces(d, r)
	if c := r.ToolChoice; c != nil && c.Mode == neutral.ToolNamed {
		named, isNS := false, false
		for _, t := range r.Tools {
			named = named || t.Tools == nil && t.Name == c.Name
			isNS = isNS || t.Tools != nil && t.Name == c.Name
			for _, ch := range t.Tools {
				named = named || ch.Name == c.Name
			}
		}
		if isNS && !named {
			// no tool_choice form names a namespace (the reference's ToolChoice variants)
			d.Add(wire.Unrep("tool_choice_unrepresentable", "tool_choice", wire.ImpactChangesGenerationControl,
				"the Responses API's tool choice names a function or custom tool, not namespace %s", c.Name))
		}
	}
	if o := r.Output; o != nil {
		switch o.Type {
		case "text", "json":
		case "json_schema":
			if o.Name == "" {
				d.Add(wire.Issue{Code: "output_name_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "output.name",
					Message: "a json_schema format on the Responses API needs a name",
					Actions: []wire.Action{wire.Set("set_default", wire.ImpactChangesRepresentation, "output.name", "output")}})
			}
		default:
			d.Add(wire.Unrep("output_format_unrepresentable", "output", wire.ImpactChangesGenerationControl, "the Responses API takes no output format %s", o.Type))
		}
	}
	if r.TopK != nil {
		d.Add(wire.Unrep("field_unrepresentable", "top_k", wire.ImpactRemovesSetting, "the Responses API takes no top_k"))
	}
	if len(r.Stop) > 0 {
		d.Add(wire.Unrep("field_unrepresentable", "stop", wire.ImpactRemovesSetting, "the Responses API takes no stop sequences"))
	}
	if r.Seed != nil {
		d.Add(wire.Unrep("field_unrepresentable", "seed", wire.ImpactRemovesSetting, "the Responses API takes no seed"))
	}
	if r.InferenceGeo != "" {
		d.Add(wire.Unrep("field_unrepresentable", "inference_geo", wire.ImpactRemovesSetting, "the Responses API takes no inference geo; the region's host chooses where inference runs"))
	}
	if r.ServiceMode != "" {
		if _, ok := requestTiers[r.ServiceMode]; !ok {
			if sel, ok := wire.ModeSelect(opt.Model, r.ServiceMode); ok && sel.PerRequest() {
				wire.SelectNote(d, r.ServiceMode, sel)
			} else {
				d.Add(wire.Unrep("mode_unrepresentable", "service_mode", wire.ImpactRemovesSetting, "mode %s is not a service_tier of the Responses API", r.ServiceMode))
			}
		}
	}
	if d.Checking() {
		wire.CheckChat(Name, r, opt, d)
	}
}

// checkInstructions reports what the system parts that go as instructions (those before the first that
// came as an input message item) hold that instructions, one text, cannot carry, its texts joined into
// one among them.
func checkInstructions(d *wire.Diagnosis, ps []neutral.Part, c *checker) {
	var texts []int
	for i := range ps {
		p := &ps[i]
		if p.Extra.Of(Name)[roleKey] != nil {
			// this part and the rest go as input message items
			c.parts(func() string { return "system" }, ps, false, i)
			joinInstructions(d, ps, texts)
			return
		}
		if wire.ForeignPart(*p, c.own...) {
			continue
		}
		at := func() string { return fmt.Sprintf("system[%d]", i) }
		if p.Type != neutral.PartText {
			d.Add(wire.Unrep("instructions_part_unrepresentable", at(), wire.ImpactRemovesInput, "instructions take text only; this is a %s part", p.Type))
			continue
		}
		if p.Cache != nil {
			d.Add(wire.Unrep("cache_unrepresentable", at()+".cache", wire.ImpactRemovesMetadata, "instructions take no cache breakpoint"))
		}
		texts = append(texts, i)
	}
	joinInstructions(d, ps, texts)
}

// joinInstructions reports the texts instructions take joined (wire.JoinTexts).
func joinInstructions(d *wire.Diagnosis, ps []neutral.Part, texts []int) {
	if len(texts) > 1 {
		wire.JoinTexts(d, func(i int) string { return fmt.Sprintf("system[%d]", i) }, ps, texts, "\n\n", "instructions")
	}
}

// checkNamespace reports what a namespace tool (Tool.Tools) has that the Responses API cannot carry: it
// needs a name and a description, and holds function and custom tools only (the reference's Namespace,
// https://developers.openai.com/api/reference/resources/responses/methods/create, checked 2026-11-25).
func checkNamespace(d *wire.Diagnosis, path string, t neutral.Tool) {
	if t.Name == "" {
		d.Add(wire.Issue{Code: "namespace_name_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: path + ".name",
			Message: "a namespace needs a name, which its tools' calls name"})
	}
	if t.Description == "" {
		d.Add(wire.Issue{Code: "namespace_description_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: path + ".description",
			Message: "a namespace needs a description, shown to the model"})
	}
	if t.Cache != nil {
		d.Add(wire.Unrep("cache_unrepresentable", path+".cache", wire.ImpactRemovesMetadata, "a namespace takes no cache breakpoint"))
	}
	for _, f := range []struct {
		name string
		set  bool
	}{{"parameters", len(t.Parameters) > 0}, {"strict", t.Strict != nil}, {"freeform", t.Freeform}, {"grammar", t.Grammar != nil},
		{"builtin", t.Builtin != ""}, {"config", t.Config != nil}, {"raw", t.Raw != nil}} {
		if f.set {
			d.Add(wire.Unrep("namespace_field_unrepresentable", path+"."+f.name, wire.ImpactRemovesSetting,
				"a namespace has a name, a description and its tools only"))
		}
	}
	if len(t.Tools) == 0 {
		d.Add(wire.Issue{Code: "namespace_tools_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: path + ".tools",
			Message: "a namespace holds one tool or more"})
	}
	for j, c := range t.Tools {
		at := fmt.Sprintf("%s.tools[%d]", path, j)
		switch {
		case c.Tools != nil || c.Builtin != "" || c.Raw != nil:
			d.Add(wire.Unrep("namespace_tool_unrepresentable", at, wire.ImpactRemovesTool,
				"a namespace holds function and custom tools only"))
		case c.Cache != nil:
			d.Add(wire.Unrep("cache_unrepresentable", at+".cache", wire.ImpactRemovesMetadata, "the Responses API takes no cache breakpoint on tools"))
		}
	}
}

// checkResultNamespaces reports the namespace of a custom tool's result, which its output item
// (custom_tool_call_output) has no place for; a function's (function_call_output) carries it.
func checkResultNamespaces(d *wire.Diagnosis, r *neutral.Request) {
	freeform := map[string]bool{}
	for _, m := range r.Messages {
		for _, p := range m.Parts {
			if p.ToolCall != nil && p.ToolCall.Freeform {
				freeform[p.ToolCall.ID] = true
			}
		}
	}
	for i, m := range r.Messages {
		for j, p := range m.Parts {
			if tr := p.ToolResult; tr != nil && tr.Namespace != "" && (freeform[tr.CallID] || rawString(fields(p)["type"]) != "" && rawString(fields(p)["type"]) != "function_call_output") {
				d.Add(wire.Unrep("tool_result_namespace_unrepresentable", fmt.Sprintf("messages[%d].parts[%d].tool_result.namespace", i, j),
					wire.ImpactRemovesMetadata, "a custom tool's output item has no namespace"))
			}
		}
	}
}

// checkTool reports what a tool definition has that the Responses API cannot carry.
func checkTool(d *wire.Diagnosis, i int, t neutral.Tool, m *catalog.Model) {
	if t.Raw != nil {
		return // its own form, or another API's (Foreign)
	}
	path := func() string { return fmt.Sprintf("tools[%d]", i) }
	if t.Cache != nil {
		d.Add(wire.Unrep("cache_unrepresentable", path()+".cache", wire.ImpactRemovesMetadata, "the Responses API takes no cache breakpoint on tools"))
	}
	if t.Freeform || t.Builtin == "" {
		return
	}
	var cfg map[string]json.RawMessage
	if raw := t.Config[Name]; raw != nil {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			d.Add(wire.Issue{Code: "tool_config_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: path() + ".config[" + Name + "]",
				Message: fmt.Sprintf("the settings of built-in tool %s are not a JSON object: %v", t.Builtin, err)})
			return
		}
	}
	if _, ok := cfg["type"]; ok {
		return
	}
	if m == nil {
		d.Add(wire.Unrep("builtin_tool_unrepresentable", path(), wire.ImpactRemovesTool, "no tool type known for built-in %s without a catalog model", t.Builtin))
		return
	}
	if bt, ok := m.Tools.BuiltinFor(t.Builtin, t.Client); !ok || len(bt.Types) == 0 {
		d.Add(wire.Unrep("builtin_tool_unrepresentable", path(), wire.ImpactRemovesTool, "no tool type known for built-in %s", t.Builtin))
	}
}

// checker holds the rules of how parts become items and content parts, for a request's check and, as
// losses, for a response's encoding.
type checker struct {
	d *wire.Diagnosis
	// m is the model whose cache lifetimes parts are held to (a request being checked); nil: none
	m *catalog.Model
	// request: a request's parts, of which wire.Foreign reports those only another dialect takes;
	// otherwise a response's output
	request bool
	own     []string
}

// parts checks the parts of a message at path (from index from on), as an assistant's or another role's.
func (c *checker) parts(path func() string, ps []neutral.Part, assistant bool, from ...int) {
	start := 0
	if len(from) > 0 {
		start = from[0]
	}
	for j := start; j < len(ps); j++ {
		p := &ps[j]
		if c.request && wire.ForeignPart(*p, c.own...) {
			continue // the whole part goes (Foreign)
		}
		at := func() string { return fmt.Sprintf("%s[%d]", path(), j) }
		if isContent(*p) {
			c.content(at, p, assistant)
			continue
		}
		c.item(at, p)
	}
}

// content checks a content part of a message (or of a tool output), as an assistant's or another role's.
func (c *checker) content(at func() string, p *neutral.Part, assistant bool) {
	d := c.d
	switch p.Type {
	case neutral.PartAudio, neutral.PartVideo:
		d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesInput, "the Responses API takes no %s input", p.Type))
		return
	case neutral.PartImage, neutral.PartDocument, neutral.PartFile:
		if assistant {
			d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesInput, "an assistant message holds text and refusals only; this is a %s part", p.Type))
			return
		}
		if p.Media == nil {
			d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: string(p.Type) + " part without media",
				Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, at())}})
			return
		}
		if wire.ForeignFile(*p, Name) {
			d.Add(wire.Unrep("foreign_file", at(), wire.ImpactRemovesInput, "a file id issued by another API (%s)", p.Origin))
			return
		}
	case neutral.PartOpaque:
		if p.Origin != Name {
			d.Add(wire.Unrep("part_opaque", at(), wire.ImpactRemovesHistory, "a content block the caller made: only the Responses API's own go back"))
		}
		return
	}
	m := p.Media
	switch p.Type {
	case neutral.PartRefusal:
		if !assistant {
			a := wire.Set("as_text", wire.ImpactChangesRepresentation, at()+".type", neutral.PartText)
			d.Add(wire.Issue{Code: "part_refusal", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at(),
				Message: "only an assistant message holds a refusal; as text it reads back as text",
				Actions: []wire.Action{a, wire.Remove(wire.ImpactRemovesInput, at())}})
		}
	case neutral.PartImage:
		if m.Data != nil && m.MIMEType == "" {
			d.Add(wire.Issue{Code: "media_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".media", Message: "inline image without a media type"})
			return
		}
		wire.UnsentMedia(d, at, "an input_image", m, "data", "url", "file_id", "mime_type", "detail")
	case neutral.PartDocument, neutral.PartFile:
		// an input_file says it is a PDF document by its data's type or its file name only
		pdf := m.Data != nil && m.MIMEType == "application/pdf" || strings.HasSuffix(strings.ToLower(m.Filename), ".pdf")
		if pdf != (p.Type == neutral.PartDocument) {
			as := neutral.PartFile
			if pdf {
				as = neutral.PartDocument
			}
			d.Add(wire.Issue{Code: "not_read_back", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at(),
				Message: fmt.Sprintf("an input_file says it is a PDF document only by its data's type or its file name; this %s reads back as a %s part", p.Type, as),
				Actions: []wire.Action{wire.Set("as_"+string(as), wire.ImpactChangesRepresentation, at()+".type", as)}})
		}
		wire.UnsentMedia(d, at, "an input_file", m, "data", "url", "file_id", "mime_type", "filename", "detail")
	}
	if p.Cache != nil && p.Cache.TTL != "" && c.m != nil && c.m.Cache != nil && len(c.m.Cache.Lifetimes) > 0 && p.Extra.Of(Name)["prompt_cache_breakpoint"] == nil {
		for _, l := range c.m.Cache.Lifetimes {
			if l.Name == p.Cache.TTL {
				return
			}
		}
		d.Add(wire.Issue{Code: "cache_ttl_unsupported", Kind: wire.Unsupported, Scope: wire.ScopeModel, Path: at() + ".cache.ttl",
			Message: fmt.Sprintf("%s has no cache lifetime %s; without one the request's lifetime applies", c.m.ID, p.Cache.TTL),
			Source:  wire.FactSource(c.m, "cache.lifetimes", nil), Actions: []wire.Action{wire.Remove(wire.ImpactRemovesMetadata, at()+".cache.ttl")}})
	}
}

// item checks a part that is an item of its own.
func (c *checker) item(at func() string, p *neutral.Part) {
	d := c.d
	mine := p.Origin == Name
	x := p.Extra.Of(Name)
	switch p.Type {
	case neutral.PartToolCall:
		tc := p.ToolCall
		typ := rawString(x["type"])
		switch {
		case tc.Freeform:
		case typ == "computer_call":
			if len(tc.Arguments) > 0 {
				var args map[string]json.RawMessage
				if json.Unmarshal(tc.Arguments, &args) != nil {
					d.Add(wire.Issue{Code: "tool_arguments_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".tool_call.arguments", Message: "computer call arguments are not a JSON object"})
				}
			}
		default:
			if x["arguments"] == nil && len(tc.Arguments) > 0 && !json.Valid(tc.Arguments) {
				d.Add(wire.Issue{Code: "tool_arguments_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".tool_call.arguments", Message: "tool call arguments are not JSON"})
			}
		}
	case neutral.PartToolResult:
		tr := p.ToolResult
		if rawString(x["type"]) == "computer_call_output" {
			c.screenshot(at, tr)
		} else {
			c.toolOutput(func() string { return at() + ".tool_result.content" }, tr.Content)
		}
		if tr.IsError {
			d.Add(wire.Unrep("tool_error_flag", at()+".tool_result.is_error", wire.ImpactRemovesMetadata, "tool outputs carry no error flag"))
		}
	case neutral.PartReasoning:
		rs := p.Reasoning
		if rs == nil {
			d.Add(wire.Unrep("part_reasoning", at(), wire.ImpactRemovesHistory, "a reasoning part without reasoning has no item"))
			return
		}
		if !mine && (c.request || rs.Text == "") {
			d.Add(wire.Unrep("part_reasoning", at(), wire.ImpactRemovesHistory, "the Responses API takes back only its own reasoning items; this is reasoning of another API"))
			return
		}
		if rs.Text != "" && !rs.Summary && x["summary"] == nil {
			d.Add(wire.Issue{Code: "reasoning_summary", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at() + ".reasoning.summary",
				Message: "a reasoning item shows its reasoning as a summary only",
				Actions: []wire.Action{wire.Set("as_summary", wire.ImpactChangesRepresentation, at()+".reasoning.summary", true)}})
		}
	case neutral.PartServerToolCall:
		if !mine {
			d.Add(wire.Unrep("part_server_tool_call", at(), wire.ImpactRemovesHistory, "a built-in tool call the caller made: only the Responses API's own go back"))
			return
		}
		if in := p.ServerToolCall.Input; len(in) > 0 {
			var obj map[string]json.RawMessage
			if json.Unmarshal(in, &obj) != nil {
				d.Add(wire.Issue{Code: "server_tool_input_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".server_tool_call.input", Message: "built-in tool call input is not a JSON object"})
			}
		}
	case neutral.PartServerToolResult:
		d.Add(wire.Unrep("part_server_tool_result", at(), wire.ImpactRemovesHistory, "a built-in tool's result is part of its call item on the Responses API; it has no item of its own"))
	case neutral.PartOpaque:
		if !mine {
			d.Add(wire.Unrep("part_opaque", at(), wire.ImpactRemovesHistory, "an item the caller made: only the Responses API's own go back"))
		}
	default:
		d.Add(wire.Issue{Code: "part_type_unknown", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(), Message: fmt.Sprintf("unknown part type %q", p.Type)})
	}
}

// toolOutput checks a tool result's content: text, images and files.
func (c *checker) toolOutput(path func() string, ps []neutral.Part) {
	for k := range ps {
		p := &ps[k]
		if c.request && wire.ForeignPart(*p, c.own...) {
			continue
		}
		at := func() string { return fmt.Sprintf("%s[%d]", path(), k) }
		if !isContent(*p) {
			c.d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesInput, "a tool output holds text, images and files only; this is a %s part", p.Type))
			continue
		}
		c.content(at, p, false)
	}
}

// screenshot checks a computer call output: its first image is the screenshot, and it carries nothing
// else.
func (c *checker) screenshot(at func() string, tr *neutral.ToolResult) {
	d := c.d
	shot := -1
	for k := range tr.Content {
		if tr.Content[k].Type == neutral.PartImage && tr.Content[k].Media != nil {
			shot = k
			break
		}
	}
	if shot < 0 {
		d.Add(wire.Issue{Code: "screenshot_required", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".tool_result.content",
			Message: "a computer call output needs a screenshot"})
		return
	}
	img := &tr.Content[shot]
	if wire.ForeignFile(*img, Name) {
		d.Add(wire.Unrep("foreign_file", at(), wire.ImpactRemovesHistory, "the screenshot is a file id issued by another API (%s)", img.Origin))
		return
	}
	in := func(k int) string { return fmt.Sprintf("%s.tool_result.content[%d]", at(), k) }
	for k := range tr.Content {
		if k != shot {
			d.Add(wire.Unrep("part_"+string(tr.Content[k].Type), in(k), wire.ImpactRemovesInput, "a computer call output holds one screenshot only"))
		}
	}
	wire.UnsentMedia(d, func() string { return in(shot) }, "a computer_screenshot", img.Media, "data", "url", "file_id", "mime_type")
	if img.Cache != nil {
		d.Add(wire.Unrep("cache_unrepresentable", in(shot)+".cache", wire.ImpactRemovesMetadata, "a computer_screenshot takes no cache breakpoint"))
	}
}
