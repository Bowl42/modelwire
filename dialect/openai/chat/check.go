package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckRequest reports what keeps a request from being sent as it is on Chat Completions (the request
// body of https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create,
// checked 2026-11-18): what its body has no place for, a json_schema output without the name the API
// requires, tool calls and results without ids, what the encoder cannot render; and, checking, what the
// catalog says of the model (opt.Model viewed for the dialect the body is for: opt.Dialect, else this
// one).
func (codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	c := checker{d: d, opt: opt, own: [2]string{Name, opt.Dialect}}
	wire.Foreign(r, d, Name, opt.Dialect)
	if len(r.Features) > 0 || d.Checking() {
		wire.FeatureHeaders(Name, r, opt, d)
	}
	wire.ToolIDs(r, d, wire.ToolIDRules{})
	c.textOnly(r.System, -1, -1)
	for i := range r.Messages {
		c.message(i, &r.Messages[i])
	}
	c.toolMedia(r.Messages)
	for i := range r.Tools {
		c.tool(i, &r.Tools[i])
	}
	if tc := r.ToolChoice; tc != nil {
		switch tc.Mode {
		case neutral.ToolAuto, neutral.ToolNone, neutral.ToolRequired, neutral.ToolNamed:
		default:
			d.Add(wire.Issue{Code: "tool_choice_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: "tool_choice",
				Message: fmt.Sprintf("unknown tool choice mode %q", tc.Mode), Actions: []wire.Action{wire.Remove(wire.ImpactChangesGenerationControl, "tool_choice")}})
		}
	}
	if o := r.Output; o != nil {
		switch o.Type {
		case "text", "json":
		case "json_schema":
			if o.Name == "" {
				a := wire.Set("set_default", wire.ImpactChangesRepresentation, "output.name", "response")
				a.Reason = "the API requires a name, which other dialects' output formats have none of; response is a neutral one"
				d.Add(wire.Issue{Code: "output_name_required", Kind: wire.Required, Scope: wire.ScopeDialect, Path: "output.name",
					Message: "a Chat Completions json_schema response format requires a name", Actions: []wire.Action{a}})
			}
		default:
			d.Add(wire.Unrep("output_format_unrepresentable", "output", wire.ImpactChangesGenerationControl, "Chat Completions takes no output format %s", o.Type))
		}
	}
	if _, err := wire.EncodeThinking(opt.For(Name), "", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	if r.TopK != nil {
		d.Add(wire.Unrep("field_unrepresentable", "top_k", wire.ImpactRemovesSetting, "Chat Completions takes no top_k"))
	}
	if r.InferenceGeo != "" {
		d.Add(wire.Unrep("field_unrepresentable", "inference_geo", wire.ImpactRemovesSetting, "Chat Completions takes no inference geo"))
	}
	wire.CheckChatAudio(audioRules(opt), r, opt, d, c.own[:]...)
	if r.PreviousResponseID != "" {
		d.Add(wire.Unrep("field_unrepresentable", "previous_response_id", wire.ImpactRemovesHistory, "Chat Completions keeps no conversations; the whole conversation must be sent"))
	}
	extra := r.Extra.Of(Name)
	if kept := keptTier(extra); kept != "" && modeOfTier(kept) != r.ServiceMode {
		p := extraPath("service_tier")
		d.Add(wire.Issue{Code: "service_tier_conflict", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: p,
			Message: fmt.Sprintf("service_tier %s selects another service mode than the request's", kept), Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, p)}})
	}
	if r.ServiceMode != "" && tierOfMode(r.ServiceMode, false) == "" {
		d.Add(wire.Unrep("mode_unrepresentable", "service_mode", wire.ImpactRemovesSetting, "mode %s is not set on a Chat Completions request", r.ServiceMode))
	}
	if _, kept := extra["stream_options"]; r.Stream && !kept {
		if _, refused := streamUsage(opt); refused {
			d.Note("stream_usage_unsupported", "stream_options", "%s does not take %s; usage is not asked for", opt.Model.ID, streamUsageField)
		}
	}
	if m := opt.Model; d.Checking() && m != nil && m.Modes != nil && r.ServiceMode != "" && !m.HasMode(r.ServiceMode) {
		if kept := keptTier(extra); kept != "" && modeOfTier(kept) == r.ServiceMode {
			// the service_tier the request keeps says the mode the model does not offer, as service_mode does
			// (wire.CheckChat): removing one without the other would leave the request asking for the mode
			p := extraPath("service_tier")
			d.Add(wire.Issue{Code: "mode_unsupported", Kind: wire.Unsupported, Scope: wire.ScopeModel, Path: p,
				Message: fmt.Sprintf("%s does not offer mode %s; service_tier %s selects it", m.ID, r.ServiceMode, kept),
				Source:  wire.FactSource(m, "modes."+r.ServiceMode, nil), Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, p)}})
		}
	}
	if d.Checking() {
		c.catalog(r)
		wire.CheckChat(Name, r, opt, d)
	}
}

type checker struct {
	d   *wire.Diagnosis
	opt wire.EncodeOptions
	// own are the dialects whose data the encoding carries: this one, and the one the body is for
	own [2]string
	// audio: the assistant message checked has an audio part going back already
	audio bool
}

// partPath names part j of message i (i < 0: of the system parts), or, k ≥ 0, part k of the content of
// that part's tool result.
func partPath(i, j, k int) string {
	switch {
	case i < 0:
		return fmt.Sprintf("system[%d]", j)
	case k < 0:
		return fmt.Sprintf("messages[%d].parts[%d]", i, j)
	}
	return fmt.Sprintf("messages[%d].parts[%d].tool_result.content[%d]", i, j, k)
}

func (c *checker) foreign(p *neutral.Part) bool { return wire.ForeignPart(*p, c.own[:]...) }

// message checks a message by its role's rules.
func (c *checker) message(i int, m *neutral.Message) {
	// an assistant message may be all its own fields (a legacy function_call); other messages are their
	// content
	if len(m.Parts) == 0 && (m.Role != neutral.RoleAssistant || len(m.Extra.Of(Name)) == 0) {
		p := fmt.Sprintf("messages[%d]", i)
		c.d.Add(wire.Unrep("message_empty", p, wire.ImpactRemovesHistory, "a Chat Completions message has content; this one has none"))
		return
	}
	switch m.Role {
	case neutral.RoleSystem:
		c.textOnly(m.Parts, i, -1)
	case neutral.RoleUser, neutral.RoleTool:
		for j := range m.Parts {
			if p := &m.Parts[j]; p.Type == neutral.PartToolResult {
				c.toolResult(i, j, p)
			} else {
				c.userPart(i, j, p)
			}
		}
	case neutral.RoleAssistant:
		c.assistant(i, m.Parts)
	default:
		c.d.Add(wire.Issue{Code: "role_unknown", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: fmt.Sprintf("messages[%d].role", i),
			Message: fmt.Sprintf("unknown role %q", m.Role)})
	}
}

// textOnly checks the parts of a message that takes text only: the system parts (i < 0), a system or
// developer message i, or the content of the tool result in part j of message i.
func (c *checker) textOnly(ps []neutral.Part, i, j int) {
	for k := range ps {
		p := &ps[k]
		if c.foreign(p) || j >= 0 && movable(p) {
			continue // movable media of a tool result: toolMedia reports them
		}
		at := func() string {
			if j < 0 {
				return partPath(i, k, -1)
			}
			return partPath(i, j, k)
		}
		switch {
		case p.Type == neutral.PartText:
			c.citations(at, p)
		case p.Type == neutral.PartRefusal:
			c.refusalAsText(at(), "this message takes no refusal")
		case p.Type == neutral.PartDocument && textDocument(p.Media):
			c.documentAsText(at(), p.Media)
		case p.Type == neutral.PartOpaque && p.Origin == Name:
		default:
			c.d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesInput, "this message takes text only; it has no %s part", p.Type))
		}
	}
}

// citations: a request has no place for citations (wire.Foreign reports another API's).
func (c *checker) citations(at func() string, p *neutral.Part) {
	if len(p.Citations) > 0 && mine(p.Origin, c.own[:]) {
		c.d.Add(wire.Unrep("citations", at()+".citations", wire.ImpactRemovesMetadata, "a Chat Completions request carries no annotations"))
	}
}

// cache: a part the encoder writes without a breakpoint.
func (c *checker) cache(at func() string, p *neutral.Part) {
	if p.Cache != nil {
		c.d.Add(wire.Unrep("cache_unrepresentable", at()+".cache", wire.ImpactRemovesMetadata, "Chat Completions takes no cache breakpoint on a %s part", p.Type))
	}
}

func (c *checker) refusalAsText(path, why string) {
	c.d.Add(wire.Issue{Code: "part_refusal", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path,
		Message: why + "; as text the refusal reads back as text",
		Actions: []wire.Action{wire.Set("as_text", wire.ImpactChangesRepresentation, path+".type", neutral.PartText), wire.Remove(wire.ImpactRemovesHistory, path)}})
}

// documentAsText: a text document goes as its text.
func (c *checker) documentAsText(path string, m *neutral.Media) {
	text, _ := json.Marshal(string(m.Data))
	typ, _ := json.Marshal(neutral.PartText)
	c.d.Add(wire.Issue{Code: "document_as_text", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path,
		Message: fmt.Sprintf("Chat Completions reads files as PDF only; the %s document goes as its text, without its file name, title or context", m.MIMEType),
		Actions: []wire.Action{{Key: "as_text", Impact: wire.ImpactChangesRepresentation, Edits: []wire.Edit{
			{Path: path + ".type", Op: wire.OpSet, After: typ}, {Path: path + ".text", Op: wire.OpSet, After: text}, {Path: path + ".media", Op: wire.OpRemove}}},
			wire.Remove(wire.ImpactRemovesInput, path)}})
}

// userPart checks part j of user message i.
func (c *checker) userPart(i, j int, p *neutral.Part) {
	if c.foreign(p) {
		return
	}
	at := func() string { return partPath(i, j, -1) }
	rm := func(code, format string, a ...any) {
		c.d.Add(wire.Unrep(code, at(), wire.ImpactRemovesInput, format, a...))
	}
	m := p.Media
	switch p.Type {
	case neutral.PartText:
		c.citations(at, p)
	case neutral.PartRefusal:
		c.refusalAsText(at(), "a user message takes no refusal")
	case neutral.PartImage:
		switch {
		case m == nil:
			c.mediaMissing(at(), p.Type)
		case m.Data != nil:
			if m.MIMEType == "" {
				c.d.Add(wire.Issue{Code: "media_type_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(),
					Message: "an inline image without a media type", Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, at())}})
				return
			}
			wire.UnsentMedia(c.d, at, "a Chat Completions image", m, "data", "mime_type", "detail")
		case m.URL != "":
			wire.UnsentMedia(c.d, at, "a Chat Completions image URL", m, "url", "detail")
		default:
			rm("media_source_unrepresentable", "Chat Completions takes images by URL or inline, not by file id")
		}
	case neutral.PartAudio:
		if m == nil || m.Data == nil || audioFormat(m.MIMEType) == "" {
			rm("media_source_unrepresentable", "Chat Completions takes audio inline as wav or mp3 only")
			return
		}
		wire.UnsentMedia(c.d, at, "Chat Completions audio", m, "data", "mime_type")
	case neutral.PartDocument, neutral.PartFile:
		switch {
		case m == nil:
			c.mediaMissing(at(), p.Type)
			return
		case wire.ForeignFile(*p, Name):
			rm("foreign_file", "a file id issued by another API (%s)", p.Origin)
			return
		case textDocument(m):
			c.documentAsText(at(), m)
			return
		case m.MIMEType != "" && m.MIMEType != "application/pdf":
			rm("file_type_unrepresentable", "Chat Completions takes PDF files only; this is a %s file", m.MIMEType)
			return
		case m.FileID == "" && m.Data == nil:
			rm("media_source_unrepresentable", "Chat Completions takes no file URLs")
			return
		}
		if p.Type == neutral.PartFile {
			path := at()
			c.d.Add(wire.Issue{Code: "part_file", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path,
				Message: "Chat Completions reads files as PDF documents; the file goes as one",
				Actions: []wire.Action{wire.Set("as_document", wire.ImpactChangesRepresentation, path+".type", neutral.PartDocument), wire.Remove(wire.ImpactRemovesInput, path)}})
		}
		wire.UnsentMedia(c.d, at, "a Chat Completions file", m, "file_id", "data", "mime_type", "filename")
	case neutral.PartVideo:
		rm("part_video", "Chat Completions takes no video input")
	case neutral.PartOpaque:
		if p.Origin != Name {
			rm("part_opaque", "a content block the caller made: only Chat Completions' own go back")
		}
	default:
		rm("part_"+string(p.Type), "a user message has no %s part", p.Type)
	}
}

func (c *checker) mediaMissing(path string, t neutral.PartType) {
	c.d.Add(wire.Issue{Code: "media_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: path, Message: fmt.Sprintf("%s part without media", t),
		Actions: []wire.Action{wire.Remove(wire.ImpactRemovesInput, path)}})
}

// toolResult checks the tool result in part j of message i, sent as a tool message.
func (c *checker) toolResult(i, j int, p *neutral.Part) {
	tr := p.ToolResult
	if tr == nil {
		c.d.Add(wire.Issue{Code: "tool_result_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: partPath(i, j, -1),
			Message: "tool_result part without a result", Actions: []wire.Action{wire.Remove(wire.ImpactRemovesHistory, partPath(i, j, -1))}})
		return
	}
	if tr.IsError {
		path := partPath(i, j, -1)
		c.d.Add(wire.Issue{Code: "tool_result_error_flag", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path,
			Message: "Chat Completions has no error flag on tool results; the result goes as a plain result",
			Actions: []wire.Action{wire.Remove(wire.ImpactChangesRepresentation, path+".tool_result.is_error")}})
	}
	if p.Cache != nil && (len(tr.Content) == 0 || tr.Content[len(tr.Content)-1].Cache != nil) {
		// the breakpoint of a result goes on its last part, unless that has its own
		c.cache(func() string { return partPath(i, j, -1) }, p)
	}
	c.textOnly(tr.Content, i, j)
}

// assistant checks the parts of assistant message i.
func (c *checker) assistant(i int, ps []neutral.Part) {
	reasoning := false
	c.audio = false
	for j := range ps {
		p := &ps[j]
		if c.foreign(p) {
			continue
		}
		at := func() string { return partPath(i, j, -1) }
		switch p.Type {
		case neutral.PartText:
			c.citations(at, p)
		case neutral.PartRefusal:
			c.cache(at, p)
		case neutral.PartToolCall:
			c.cache(at, p)
			if tc := p.ToolCall; tc == nil {
				c.d.Add(wire.Issue{Code: "tool_call_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at(),
					Message: "tool_call part without a call", Actions: []wire.Action{wire.Remove(wire.ImpactRemovesHistory, at())}})
			} else if a := tc.Arguments; !tc.Freeform && len(a) > 0 && string(a) != "null" && !json.Valid(a) {
				c.d.Add(wire.Issue{Code: "tool_arguments_invalid", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: at() + ".tool_call.arguments",
					Message: "tool call arguments are not JSON"})
			}
		case neutral.PartReasoning:
			reasoning = true
			c.cache(at, p)
		case neutral.PartOpaque:
			if p.Origin != Name {
				c.d.Add(wire.Unrep("part_opaque", at(), wire.ImpactRemovesHistory, "a content block the caller made: only Chat Completions' own go back"))
			}
		case neutral.PartAudio:
			switch {
			case p.Origin != Name || p.ID == "":
				c.d.Add(wire.Unrep("part_audio", at(), wire.ImpactRemovesHistory, "an assistant message takes back only audio the API keeps, by its id"))
			case c.audio:
				c.d.Add(wire.Unrep("part_audio", at(), wire.ImpactRemovesHistory, "an assistant message takes back one audio"))
			}
			c.audio = true
		case neutral.PartServerToolCall, neutral.PartServerToolResult:
			c.d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesHistory, "a record of a built-in tool %s of another API", strings.TrimPrefix(string(p.Type), "server_")))
		default:
			c.d.Add(wire.Unrep("part_"+string(p.Type), at(), wire.ImpactRemovesHistory, "an assistant message takes no %s part", p.Type))
		}
	}
	if reasoning {
		// OpenAI's API takes no reasoning back; compatible APIs take it in a field of their own
		checkReasoning(c.d, func(j int) string { return partPath(i, j, -1) }, ps, replayField(c.opt.Model), "", true, c.own[:]...)
	}
}

// tool checks tool definition i.
func (c *checker) tool(i int, t *neutral.Tool) {
	at := func() string { return fmt.Sprintf("tools[%d]", i) }
	switch {
	case t.Raw != nil:
		if _, ok := t.Raw[Name]; !ok && c.opt.Dialect != "" {
			if _, body := t.Raw[c.opt.Dialect]; body { // else wire.Foreign reports it
				c.d.Add(wire.Unrep("foreign_tool", at(), wire.ImpactRemovesTool, "a tool in the form of %s, which the body has no place for", c.opt.Dialect))
			}
		}
	case t.Builtin != "" && typed(t.Config[Name]):
	case t.Builtin == "web_search" && typeOf(c.opt.Model, *t) == "":
	case t.Builtin != "":
		if typ := typeOf(c.opt.Model, *t); typ == "" {
			c.d.Add(wire.Unrep("builtin_tool_unrepresentable", at(), wire.ImpactRemovesTool, "no Chat Completions tool type is known for built-in %s", t.Builtin))
		} else if t.Config[Name] != nil {
			c.d.Add(wire.Unrep("tool_config_unrepresentable", at()+".config", wire.ImpactRemovesSetting,
				"built-in %s is a tool entry of type %s here, which takes none of the web_search_options settings", t.Builtin, typ))
		}
	case t.Freeform:
		if _, ok := t.Grammar[Name]; !ok && c.opt.Dialect != "" {
			if _, body := t.Grammar[c.opt.Dialect]; body { // else wire.Foreign reports it
				c.d.Add(wire.Unrep("foreign_tool_grammar", at()+".grammar", wire.ImpactRemovesSetting, "the grammar is in the form of %s; without it the tool takes any text", c.opt.Dialect))
			}
		}
	}
	if t.Cache != nil {
		c.d.Add(wire.Unrep("cache_unrepresentable", at()+".cache", wire.ImpactRemovesMetadata, "Chat Completions takes cache breakpoints on content only"))
	}
}

// catalog reports what the model's facts say against what this codec carries beyond the neutral
// fields: function tools a constraint makes unavailable, kept fields the model does not take, and
// breakpoint lifetimes it does not offer.
func (c *checker) catalog(r *neutral.Request) {
	m := c.opt.Model
	if m == nil {
		return
	}
	functions := false
	for _, con := range m.Applying(wire.Attrs(r, m, c.opt.As(Name))) {
		if con.Effect != "unavailable" {
			continue
		}
		if con.Target == "tools.function" && !functions {
			functions = true
			left := 0
			for _, t := range r.Tools {
				if t.Builtin != "" || t.Raw != nil {
					left++
				}
			}
			for i, t := range r.Tools {
				if t.Builtin != "" || t.Raw != nil {
					continue
				}
				p := fmt.Sprintf("tools[%d]", i)
				a := wire.Remove(wire.ImpactRemovesTool, p)
				if left == 0 && r.ToolChoice != nil {
					// no tool left: the tool choice goes with them
					a.Edits = append(a.Edits, wire.Edit{Path: "tool_choice", Op: wire.OpRemove})
				}
				c.d.Add(wire.Issue{Code: "tool_unavailable", Kind: wire.Unsupported, Scope: wire.ConstraintScope(con), Path: p,
					Message: "function tools are not available here" + note(con), Source: wire.FactSource(m, con.Target, con.Sources), Actions: []wire.Action{a}})
			}
		}
		if k, ok := strings.CutPrefix(con.Target, "request_fields."); ok {
			if _, kept := r.Extra.Of(Name)[k]; kept && !wirejson.Private(k) {
				if takes, known := m.Field(k); !known || takes {
					p := extraPath(k)
					c.d.Add(wire.Issue{Code: "field_unavailable", Kind: wire.Unsupported, Scope: wire.ConstraintScope(con), Path: p,
						Message: k + " is not available here" + note(con), Source: wire.FactSource(m, con.Target, con.Sources),
						Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, p)}})
				}
			}
		}
	}
	extra := r.Extra.Of(Name)
	if len(extra) > 0 {
		for _, k := range sortedKeys(extra) {
			if takes, known := m.Field(k); known && !takes && !wirejson.Private(k) {
				p := extraPath(k)
				c.d.Add(wire.Issue{Code: "field_unsupported", Kind: wire.Unsupported, Scope: wire.ScopeModel, Path: p,
					Message: fmt.Sprintf("%s does not take %s", m.ID, k), Source: wire.FactSource(m, "request_fields."+k, nil),
					Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, p)}})
			}
		}
	}
	if m.Cache == nil || m.Cache.Lifetimes == nil {
		return
	}
	ttl := func(at func() string, p *neutral.Part) {
		if p.Cache == nil || p.Cache.TTL == "" {
			return
		}
		for _, l := range m.Cache.Lifetimes {
			if l.Name == p.Cache.TTL {
				return
			}
		}
		path := at()
		c.d.Add(wire.Issue{Code: "cache_ttl_unsupported", Kind: wire.Unsupported, Scope: wire.ScopeModel, Path: path,
			Message: fmt.Sprintf("%s has no cache lifetime %s on %s; without it the default applies", m.ID, p.Cache.TTL, Name),
			Source:  wire.FactSource(m, "cache.lifetimes", nil), Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, path+".cache.ttl")}})
	}
	for j := range r.System {
		ttl(func() string { return partPath(-1, j, -1) }, &r.System[j])
	}
	for i := range r.Messages {
		for j := range r.Messages[i].Parts {
			p := &r.Messages[i].Parts[j]
			ttl(func() string { return partPath(i, j, -1) }, p)
			if p.ToolResult != nil {
				for k := range p.ToolResult.Content {
					ttl(func() string { return partPath(i, j, k) }, &p.ToolResult.Content[k])
				}
			}
		}
	}
}
