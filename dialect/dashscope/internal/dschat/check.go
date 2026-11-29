package dschat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// CheckRequest reports what keeps a request from being sent as it is on the DashScope generation API:
// what its body has no place for (settings, built-in tools other than web search and the code
// interpreter, freeform tools, parts a message's content cannot carry, reasoning beyond one text), tool
// calls and results without ids; and, checking, what the catalog says of the model.
func (c *Codec) CheckRequest(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	wire.Foreign(r, d, c.name, opt.Dialect)
	wire.CheckChatAudio(wire.ChatAudio{Title: "DashScope generation"}, r, opt, d, c.name, opt.Dialect)
	if len(r.Features) > 0 || d.Checking() {
		wire.FeatureHeaders(c.name, r, opt, d)
	}
	wire.ToolIDs(r, d, wire.ToolIDRules{Names: true, FreeformRemoved: true})
	if _, err := wire.EncodeThinking(opt.For(c.name), "parameters", r.Thinking, opt, d); err != nil {
		d.Add(wire.Issue{Code: "thinking_control_unknown", Kind: wire.Invalid, Scope: wire.ScopeModel, Path: "thinking", Message: err.Error()})
	}
	c.checkSettings(r, d)
	c.checkTools(r, opt, d)
	k := checker{c: c, d: d, dialect: opt.Dialect, request: true, freeform: freeformCalls(r.Messages)}
	if len(r.Extra) > 0 && c.mark(r.Extra, "prompt") != "" && promptOnly(r) {
		if r.Messages[0].Parts[0].Cache != nil {
			d.Add(wire.Unrep("cache_unrepresentable", "messages[0].parts[0].cache", wire.ImpactRemovesMetadata, "input.prompt takes no cache breakpoint"))
		}
	} else {
		k.messages(r)
	}
	if d.Checking() {
		wire.CheckChat(c.name, r, opt, d)
	}
}

// checkSettings reports the settings a DashScope request has no field for.
func (c *Codec) checkSettings(r *neutral.Request, d *wire.Diagnosis) {
	none := func(code, path string, impact wire.Impact) {
		d.Add(wire.Unrep(code, path, impact, "the DashScope API has no such setting"))
	}
	if r.User != "" {
		none("field_unrepresentable", "user", wire.ImpactRemovesMetadata)
	}
	if r.Metadata != nil {
		none("field_unrepresentable", "metadata", wire.ImpactRemovesMetadata)
	}
	if r.Store != nil {
		none("field_unrepresentable", "store", wire.ImpactRemovesSetting)
	}
	if r.PreviousResponseID != "" {
		none("field_unrepresentable", "previous_response_id", wire.ImpactRemovesHistory)
	}
	if r.ServiceMode != "" {
		none("mode_unrepresentable", "service_mode", wire.ImpactRemovesSetting)
	}
	if r.InferenceGeo != "" {
		none("field_unrepresentable", "inference_geo", wire.ImpactRemovesSetting)
	}
}

// checkTools reports the tools DashScope has no form for: built-in tools other than web search and the
// code interpreter, freeform tools, and what a function tool has that its definition cannot carry.
func (c *Codec) checkTools(r *neutral.Request, opt wire.EncodeOptions, d *wire.Diagnosis) {
	for i := range r.Tools {
		t := &r.Tools[i]
		at := func() string { return fmt.Sprintf("tools[%d]", i) }
		switch {
		case t.Raw != nil:
			if _, ok := t.Raw[c.name]; !ok && opt.Dialect != "" && t.Raw[opt.Dialect] != nil {
				// a tool only in the form of the dialect rendered for (another's form: Foreign)
				d.Add(wire.Unrep("foreign_tool", at(), wire.ImpactRemovesTool, "a tool of %s: the DashScope API takes only its own", opt.Dialect))
			}
		case t.Builtin == "web_search", t.Builtin == "code_interpreter":
		case t.Builtin != "":
			d.Add(wire.Unrep("builtin_tool_unrepresentable", at(), wire.ImpactRemovesTool, "the DashScope API has no built-in tool %s", t.Builtin))
		case t.Freeform:
			d.Add(wire.Unrep("freeform_tool_unrepresentable", at(), wire.ImpactRemovesTool, "the DashScope API takes function tools only"))
		default:
			if t.Strict != nil {
				d.Add(wire.Unrep("field_unrepresentable", at()+".strict", wire.ImpactRemovesSetting, "the DashScope API's function tools have no strict setting"))
			}
			if t.Cache != nil {
				d.Add(wire.Unrep("cache_unrepresentable", at()+".cache", wire.ImpactRemovesMetadata, "the DashScope API takes cache breakpoints on content only"))
			}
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

// checker holds the rules of a message's parts, for a request's check and, as losses, for a response's
// encoding (the assistant message the answer's choice carries).
type checker struct {
	c *Codec
	d *wire.Diagnosis
	// dialect is the dialect the body is rendered for (EncodeOptions.Dialect), whose data the encoder
	// takes as its own
	dialect string
	// request: a request's parts, of which wire.Foreign reports what only another dialect takes; else a
	// response's, of which wire.Unwritten reports another dialect's signatures and encrypted reasoning
	request  bool
	freeform map[string]bool
}

// whole reports whether wire.Foreign reports a request's part as a whole.
func (k *checker) whole(p *neutral.Part) bool {
	return k.request && wire.ForeignPart(*p, k.c.name, k.dialect)
}

// elsewhere reports whether a part comes from another dialect, whose signature and encrypted reasoning
// wire.Foreign (a request) or wire.Unwritten (a response) report.
func (k *checker) elsewhere(p *neutral.Part) bool {
	return p.Origin != "" && p.Origin != k.c.name && (!k.request || p.Origin != k.dialect)
}

// where a message's content is: what the encoder renders elsewhere, and what removing a part of it does
const (
	inUser      = iota // a user or tool message: its tool results go as tool messages
	inSystem           // a system message: documents by file id go as one fileid:// string
	inAssistant        // an assistant message: reasoning and tool calls go in their own fields
	inResult           // a tool's output
)

func (k *checker) messages(r *neutral.Request) {
	for i := 0; i < len(r.System); {
		n := systemRun(r.System, i)
		first := i
		k.content(func(j int) string { return fmt.Sprintf("system[%d]", first+j) }, r.System[i:i+n], inSystem)
		i += n
	}
	for i := range r.Messages {
		m := &r.Messages[i]
		at := func(j int) string { return fmt.Sprintf("messages[%d].parts[%d]", i, j) }
		switch m.Role {
		case neutral.RoleSystem:
			k.content(at, m.Parts, inSystem)
		case neutral.RoleUser, neutral.RoleTool:
			others := false
			for j := range m.Parts {
				p := &m.Parts[j]
				if p.Type != neutral.PartToolResult {
					others = others || !k.whole(p)
					continue
				}
				if k.freeform[p.ToolResult.CallID] {
					d := at(j)
					k.d.Add(wire.Unrep("part_freeform_result", d, wire.ImpactRemovesHistory, "the DashScope API has no freeform tools; this is the result of a freeform call"))
					continue
				}
				k.toolResult(func() string { return at(j) }, p)
			}
			if m.Role == neutral.RoleTool && others {
				path := fmt.Sprintf("messages[%d].role", i)
				k.d.Add(wire.Issue{Code: "role_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path,
					Message: "a tool message carries one tool result; the other parts go as a user message",
					Actions: []wire.Action{wire.Set("as_user", wire.ImpactChangesRepresentation, path, neutral.RoleUser)}})
			}
			k.content(at, m.Parts, inUser)
		case neutral.RoleAssistant:
			k.assistant(at, m.Parts)
		default:
			k.d.Add(wire.Issue{Code: "role_unknown", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: fmt.Sprintf("messages[%d].role", i),
				Message: fmt.Sprintf("unknown role %q", m.Role)})
		}
	}
}

// toolResult checks a tool result, which goes as a tool message.
func (k *checker) toolResult(at func() string, p *neutral.Part) {
	tr := p.ToolResult
	if k.c.joinsToolOutput(k.c.messageForm(p.Extra), tr.Content) {
		if len(tr.Content) > 1 || len(tr.Content) == 1 && !plainText(tr.Content[0], k.c.name) {
			k.joinOutput(at, tr.Content)
		}
	} else {
		k.content(func(j int) string { return fmt.Sprintf("%s.tool_result.content[%d]", at(), j) }, tr.Content, inResult)
	}
	if tr.IsError {
		k.d.Add(wire.Unrep("field_unrepresentable", at()+".tool_result.is_error", wire.ImpactChangesRepresentation,
			"the DashScope API has no error flag for tool results; the result reads as a plain one"))
	}
}

// joinOutput reports a tool's output of texts on the text API, which takes it as one string: the texts
// joined, without cache breakpoints or fields of their own.
func (k *checker) joinOutput(at func() string, ps []neutral.Part) {
	base := at() + ".tool_result.content"
	var sb strings.Builder
	for _, p := range ps {
		sb.WriteString(p.Text)
	}
	var edits []wire.Edit
	if len(ps) > 1 {
		raw, _ := json.Marshal(sb.String())
		edits = append(edits, wire.Edit{Path: base + "[0].text", Op: wire.OpSet, After: raw})
	}
	if ps[0].Cache != nil {
		edits = append(edits, wire.Edit{Path: base + "[0].cache", Op: wire.OpRemove})
	}
	if len(mediawire.Wire(ps[0].Extra, k.c.name)) > 0 {
		edits = append(edits, wire.Edit{Path: fmt.Sprintf("%s[0].extra[%s]", base, k.c.name), Op: wire.OpRemove})
	}
	for j := 1; j < len(ps); j++ {
		edits = append(edits, wire.Edit{Path: fmt.Sprintf("%s[%d]", base, j), Op: wire.OpRemove})
	}
	k.d.Add(wire.Issue{Code: "tool_output_joined", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: base,
		Message: "the text generation API takes a tool's output as one string: its texts joined, without cache breakpoints or fields of their own",
		Actions: []wire.Action{{Key: "join", Impact: wire.ImpactChangesRepresentation, Edits: edits}}})
}

// assistant checks an assistant message's parts: reasoning_content holds one reasoning text (and
// encrypted_content the API's own encrypted reasoning), tool_calls function calls only.
func (k *checker) assistant(at func(int) string, ps []neutral.Part) {
	first := -1 // the first reasoning part with text
	var joined []int
	for j := range ps {
		p := &ps[j]
		if k.whole(p) {
			continue
		}
		switch p.Type {
		case neutral.PartReasoning:
			r := p.Reasoning
			if r == nil {
				d := at(j)
				k.d.Add(wire.Issue{Code: "reasoning_missing", Kind: wire.Invalid, Scope: wire.ScopeDialect, Path: d, Message: "reasoning part without reasoning",
					Actions: []wire.Action{wire.Remove(wire.ImpactRemovesHistory, d)}})
				continue
			}
			out := k.elsewhere(p)
			own := p.Origin == k.c.name && r.Encrypted != ""
			if r.Encrypted != "" && p.Origin != k.c.name && !out {
				if r.Text == "" {
					k.d.Add(wire.Unrep("part_reasoning", at(j), wire.ImpactRemovesHistory, "the DashScope API takes back only the encrypted reasoning it gave; this is another's"))
					continue
				}
				k.d.Add(wire.Unrep("encrypted_reasoning", at(j)+".reasoning.encrypted", wire.ImpactRemovesHistory, "the DashScope API takes back only the encrypted reasoning it gave; this is another's"))
			}
			if p.Signature != "" && !out {
				if r.Text == "" && !own {
					k.d.Add(wire.Unrep("part_reasoning", at(j), wire.ImpactRemovesHistory, "reasoning_content takes reasoning as text; this reasoning is shown only as a signature"))
					continue
				}
				k.d.Add(wire.Unrep("signature", at(j)+".signature", wire.ImpactRemovesHistory, "reasoning_content carries no signature"))
			}
			if r.Text == "" {
				if !k.request && !own && (r.Encrypted != "" || p.Signature != "") {
					// a response's reasoning shown only encrypted or as a signature: its parts report says
					// what of it goes (wire.Unwritten), and the part itself goes with it (a part with
					// nothing yet, as a stream's starts, loses nothing)
					k.d.Add(wire.Unrep("part_reasoning", at(j), wire.ImpactRemovesHistory, "reasoning_content takes reasoning as text; this part has none"))
				}
				continue
			}
			if r.Summary {
				k.d.Add(wire.Unrep("reasoning_summary", at(j)+".reasoning.summary", wire.ImpactChangesRepresentation, "reasoning_content does not say a reasoning text is a summary"))
			}
			if first < 0 {
				first = j
			} else {
				joined = append(joined, j)
			}
		case neutral.PartToolCall:
			if p.ToolCall != nil && p.ToolCall.Freeform {
				code := "part_freeform_call"
				if !k.request {
					code = "part_tool_call"
				}
				k.d.Add(wire.Unrep(code, at(j), wire.ImpactRemovesHistory, "the DashScope API has no freeform tools"))
			}
		}
	}
	k.content(at, ps, inAssistant)
	if len(joined) > 0 {
		k.joinReasoning(at, ps, first, joined)
	}
}

// joinReasoning reports reasoning texts of several parts, which reasoning_content holds as one: the
// action joins them in the first part and removes the others (their text only, where they carry the
// API's encrypted reasoning, which encrypted_content takes).
func (k *checker) joinReasoning(at func(int) string, ps []neutral.Part, first int, joined []int) {
	var sb strings.Builder
	sb.WriteString(ps[first].Reasoning.Text)
	edits := make([]wire.Edit, 1, len(joined)+1)
	for _, j := range joined {
		sb.WriteString(ps[j].Reasoning.Text)
		if ps[j].Origin == k.c.name && ps[j].Reasoning.Encrypted != "" {
			edits = append(edits, wire.Edit{Path: at(j) + ".reasoning.text", Op: wire.OpRemove})
		} else {
			edits = append(edits, wire.Edit{Path: at(j), Op: wire.OpRemove})
		}
	}
	if !k.request {
		// a response's losses carry no actions: each joined part, and the text they join, says it
		k.d.Add(wire.Unrep("reasoning_joined", at(first)+".reasoning.text", wire.ImpactChangesRepresentation,
			"reasoning_content holds one reasoning text; the reasoning of the parts after it goes joined to it"))
		for _, j := range joined {
			k.d.Add(wire.Unrep("reasoning_joined", at(j), wire.ImpactChangesRepresentation, "reasoning_content holds one reasoning text; this part's goes joined to %s", at(first)))
		}
		return
	}
	raw, _ := json.Marshal(sb.String())
	edits[0] = wire.Edit{Path: at(first) + ".reasoning.text", Op: wire.OpSet, After: raw}
	k.d.Add(wire.Issue{Code: "reasoning_joined", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at(joined[0]),
		Message: fmt.Sprintf("reasoning_content holds one reasoning text; the reasoning of %d parts goes joined, as that of %s", len(joined)+1, at(first)),
		Actions: []wire.Action{{Key: "join", Impact: wire.ImpactChangesRepresentation, Edits: edits}}})
}

var (
	sentURL  = []string{"url"}
	sentData = []string{"data", "mime_type"}
)

// mediaItem names a DashScope content item of a media part.
func mediaItem(t neutral.PartType) string {
	switch t {
	case neutral.PartImage:
		return "a DashScope image item"
	case neutral.PartVideo:
		return "a DashScope video item"
	}
	return "a DashScope audio item"
}

// content checks the parts a message's content carries as items (in: whose content; at: the path of the
// part at an index).
func (k *checker) content(at func(int) string, ps []neutral.Part, in int) {
	if in == inSystem && fileIDsOnly(ps) {
		return
	}
	impact := wire.ImpactRemovesInput
	if in == inAssistant {
		impact = wire.ImpactRemovesHistory
	}
	for j := 0; j < len(ps); j++ {
		p := &ps[j]
		switch {
		case in == inUser && p.Type == neutral.PartToolResult,
			in == inAssistant && (p.Type == neutral.PartReasoning || p.Type == neutral.PartToolCall || k.c.functionRecord(p)),
			k.whole(p):
			continue // rendered elsewhere, or reported by wire.Foreign
		}
		i := j
		path := func() string { return at(i) }
		switch {
		case p.Type == neutral.PartText:
		case k.c.framesAt(ps, j) > 0:
			n := k.c.framesAt(ps, j)
			for f := j + 1; f < j+n; f++ {
				if ps[f].Cache != nil {
					k.d.Add(wire.Unrep("cache_unrepresentable", at(f)+".cache", wire.ImpactRemovesMetadata, "a video given as frames takes the cache breakpoint of its first frame only"))
				}
			}
			j += n - 1
		case mediaKey(p.Type) != "" && p.Media != nil:
			if !k.c.multimodal {
				k.d.Add(wire.Unrep("part_"+string(p.Type), path(), impact, "the text generation API takes no %s (the multimodal generation API does)", p.Type))
				continue
			}
			if p.Media.URL == "" && p.Media.Data == nil {
				k.d.Add(wire.Unrep("media_file_id_unrepresentable", path(), impact, "the DashScope API takes media by URL or inline data, not by file id"))
				continue
			}
			sent := sentURL
			if p.Media.Data != nil {
				sent = sentData
			}
			wire.UnsentMedia(k.d, path, mediaItem(p.Type), p.Media, sent...)
		case p.Type == neutral.PartOpaque && p.Origin == k.c.name:
			continue
		case p.Type == neutral.PartDocument:
			k.d.Add(wire.Unrep("part_document", path(), impact, "the DashScope API takes documents as fileid:// system messages only"))
			continue
		default:
			k.d.Add(wire.Unrep("part_"+string(p.Type), path(), impact, "the DashScope API has no place for a %s part here", p.Type))
			continue
		}
		k.cache(path, p)
	}
}

// cache checks a part's cache breakpoint: DashScope's one lifetime is 5 minutes.
func (k *checker) cache(at func() string, p *neutral.Part) {
	if p.Cache == nil || p.Cache.TTL == "" || len(p.Extra) > 0 && p.Extra.Of(k.c.name)["@cache"] != nil {
		return
	}
	if p.Cache.TTL == "5m" {
		k.d.Note("cache_ttl", at()+".cache.ttl", "DashScope's one lifetime is 5 minutes; the breakpoint is sent without one")
		return
	}
	k.d.Add(wire.Issue{Code: "cache_ttl_unrepresentable", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: at() + ".cache",
		Message: fmt.Sprintf("DashScope caches for 5 minutes; lifetime %s is not available", p.Cache.TTL),
		Actions: []wire.Action{wire.Remove(wire.ImpactRemovesSetting, at()+".cache.ttl")}})
}

// textFormat reports the parts of a response output.text (result_format text) has no place for.
func (k *checker) textFormat(ps []neutral.Part) {
	for i, p := range ps {
		if p.Type != neutral.PartText {
			k.d.Add(wire.Unrep("part_"+string(p.Type), fmt.Sprintf("parts[%d]", i), wire.ImpactRemovesHistory, "the text format's output is one text; it has no %s part", p.Type))
		}
	}
}
