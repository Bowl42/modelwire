package dschat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/dataurl"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

const fileIDPrefix = "fileid://"

// ---------------------------------------------------------------- decode

// decodeMessages reads input.messages: leading system messages become the system parts (each message's
// parts one Group when there are several), later ones RoleSystem messages; tool messages RoleTool
// messages with one result each.
func (c *Codec) decodeMessages(raws []json.RawMessage) (system []neutral.Part, msgs []neutral.Message, err error) {
	leading := 0
	for _, raw := range raws {
		var h struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(raw, &h) != nil || h.Role != "system" {
			break
		}
		leading++
	}
	msgs = []neutral.Message{}
	for i, raw := range raws {
		o, err := wirejson.Parse(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("%s messages[%d]: %w", c.name, i, err)
		}
		role := o.String("role")
		content, hasContent := o.TakeRaw("content")
		switch role {
		case "system":
			parts, form, err := c.decodeContent(content)
			if err != nil {
				return nil, nil, fmt.Errorf("%s messages[%d]: %w", c.name, i, err)
			}
			if i < leading {
				if len(parts) == 0 {
					parts = []neutral.Part{{Type: neutral.PartText}}
				}
				if leading > 1 {
					for j := range parts {
						parts[j].Group = fmt.Sprintf("system-%d", i)
					}
				}
				if form != "" {
					c.setMark(&parts[0].Extra, form, "1")
				}
				if rest := o.Rest(); rest != nil {
					parts[0].Extra.Set(c.name, "@message", mediawire.JSON(rest))
				}
				system = append(system, parts...)
				continue
			}
			m := neutral.Message{Role: neutral.RoleSystem, Parts: parts}
			c.keepMessage(&m, form, o)
			msgs = append(msgs, m)
		case "user":
			parts, form, err := c.decodeContent(content)
			if err != nil {
				return nil, nil, fmt.Errorf("%s messages[%d]: %w", c.name, i, err)
			}
			m := neutral.Message{Role: neutral.RoleUser, Parts: parts}
			c.keepMessage(&m, form, o)
			msgs = append(msgs, m)
		case "assistant":
			m, err := c.decodeAssistant(o, content, hasContent)
			if err != nil {
				return nil, nil, fmt.Errorf("%s messages[%d]: %w", c.name, i, err)
			}
			msgs = append(msgs, m)
		case "tool":
			parts, form, err := c.decodeContent(content)
			if err != nil {
				return nil, nil, fmt.Errorf("%s messages[%d]: %w", c.name, i, err)
			}
			res := neutral.Part{Type: neutral.PartToolResult, ToolResult: &neutral.ToolResult{
				CallID: o.String("tool_call_id"), Name: o.String("name"), Content: parts}}
			if form != "" {
				c.setMark(&res.Extra, form, "1")
			}
			mediawire.Keep(&res.Extra, c.name, o.Rest())
			msgs = append(msgs, neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{res}})
		default:
			return nil, nil, fmt.Errorf("%s messages[%d]: unknown role %q", c.name, i, role)
		}
	}
	return system, msgs, nil
}

func (c *Codec) keepMessage(m *neutral.Message, form string, o wirejson.Object) {
	if form != "" {
		c.setMark(&m.Extra, form, "1")
	}
	mediawire.Keep(&m.Extra, c.name, o.Rest())
}

// contentForm is the marker for a content's wire form where it is not the dialect's usual one: a string
// on the multimodal API, a list on the text API.
func (c *Codec) contentForm(isString bool) string {
	switch {
	case isString && c.multimodal:
		return "string"
	case !isString && !c.multimodal:
		return "array"
	}
	return ""
}

// decodeContent reads a message's content: a string (fileid:// references are documents) or a list of
// items.
func (c *Codec) decodeContent(raw json.RawMessage) ([]neutral.Part, string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if ids, ok := fileIDs(s); ok {
			var parts []neutral.Part
			for _, id := range ids {
				parts = append(parts, neutral.Part{Type: neutral.PartDocument, Media: &neutral.Media{FileID: id}})
			}
			return parts, c.contentForm(true), nil
		}
		if s == "" {
			return []neutral.Part{}, c.contentForm(true), nil
		}
		return []neutral.Part{{Type: neutral.PartText, Text: s}}, c.contentForm(true), nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, "", err
	}
	parts := []neutral.Part{}
	for i, it := range items {
		ps, err := c.decodeItem(it, i)
		if err != nil {
			return nil, "", fmt.Errorf("content[%d]: %w", i, err)
		}
		parts = append(parts, ps...)
	}
	return parts, c.contentForm(false), nil
}

// fileIDs reads "fileid://a,fileid://b".
func fileIDs(s string) ([]string, bool) {
	if !strings.HasPrefix(s, fileIDPrefix) {
		return nil, false
	}
	var ids []string
	for _, x := range strings.Split(s, ",") {
		id, ok := strings.CutPrefix(strings.TrimSpace(x), fileIDPrefix)
		if !ok || id == "" {
			return nil, false
		}
		ids = append(ids, id)
	}
	return ids, true
}

// mediaKinds are the keys of a content item holding one medium, in a fixed order.
var mediaKinds = []struct {
	key string
	typ neutral.PartType
}{{"image", neutral.PartImage}, {"video", neutral.PartVideo}, {"audio", neutral.PartAudio}}

// decodeItem reads one content item; a video given as a list of frames becomes one image part per frame,
// in one Group.
func (c *Codec) decodeItem(raw json.RawMessage, index int) ([]neutral.Part, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	opaque := []neutral.Part{{Type: neutral.PartOpaque, Origin: c.name, Raw: raw}}
	var p neutral.Part
	if cc, ok := o.TakeRaw("cache_control"); ok {
		p.Cache = &neutral.Cache{}
		if !jsonEqual(cc, ephemeral) {
			p.Extra.Set(c.name, "@cache", cc)
		}
	}
	if !c.multimodal {
		if t := string(o["type"]); t == `"text"` {
			delete(o, "type")
		} else if t != "" {
			return opaque, nil
		}
	}
	switch {
	case o["text"] != nil:
		if json.Unmarshal(o["text"], &p.Text) != nil {
			return opaque, nil
		}
		delete(o, "text")
		p.Type = neutral.PartText
	case o["video"] != nil && o["video"][0] == '[':
		var frames []string
		if err := json.Unmarshal(o["video"], &frames); err != nil {
			return opaque, nil
		}
		delete(o, "video")
		var parts []neutral.Part
		for _, f := range frames {
			m := dataurl.Parse(f)
			fp := neutral.Part{Type: neutral.PartImage, Media: &m, Group: fmt.Sprintf("video-%d", index)}
			c.setMark(&fp.Extra, "frames", "1")
			parts = append(parts, fp)
		}
		if len(parts) > 0 {
			mediawire.Keep(&parts[0].Extra, c.name, o.Rest())
			parts[0].Cache = p.Cache
		}
		return parts, nil
	default:
		// an item holds one medium; one naming several is no item the codec reads (kept whole, as it
		// came)
		found := -1
		for i, k := range mediaKinds {
			if _, ok := o[k.key]; ok {
				if found >= 0 {
					return opaque, nil
				}
				found = i
			}
		}
		var u string
		if found < 0 || json.Unmarshal(o[mediaKinds[found].key], &u) != nil {
			return opaque, nil
		}
		delete(o, mediaKinds[found].key)
		m := dataurl.Parse(u)
		p.Type, p.Media = mediaKinds[found].typ, &m
	}
	mediawire.Keep(&p.Extra, c.name, o.Rest())
	return []neutral.Part{p}, nil
}

var ephemeral = json.RawMessage(`{"type":"ephemeral"}`)

func (c *Codec) decodeAssistant(o wirejson.Object, content json.RawMessage, has bool) (neutral.Message, error) {
	m := neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{}}
	var rc, enc string
	if _, err := o.Take("reasoning_content", &rc); err != nil {
		return m, err
	}
	if _, err := o.Take("encrypted_content", &enc); err != nil {
		return m, err
	}
	if rc != "" || enc != "" {
		m.Parts = append(m.Parts, neutral.Part{Type: neutral.PartReasoning, Origin: c.name,
			Reasoning: &neutral.Reasoning{Text: rc, Encrypted: enc}})
	}
	parts, form, err := c.decodeContent(content)
	if err != nil {
		return m, err
	}
	if len(parts) == 0 && has {
		m.Extra.Set(c.name, "@content", content)
	} else if form != "" {
		c.setMark(&m.Extra, form, "1")
	}
	m.Parts = append(m.Parts, parts...)
	if raw, ok := o.TakeRaw("tool_calls"); ok && string(raw) != "null" {
		calls, err := c.decodeToolCalls(raw)
		if err != nil {
			return m, err
		}
		m.Parts = append(m.Parts, calls...)
	}
	mediawire.Keep(&m.Extra, c.name, o.Rest())
	return m, nil
}

func (c *Codec) decodeToolCalls(raw json.RawMessage) ([]neutral.Part, error) {
	var calls []json.RawMessage
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil, fmt.Errorf("tool_calls: %w", err)
	}
	var parts []neutral.Part
	for _, cr := range calls {
		co, err := wirejson.Parse(cr)
		if err != nil {
			return nil, err
		}
		fo, err := wirejson.Parse(co["function"])
		if err != nil || string(co["type"]) != `"function"` {
			parts = append(parts, neutral.Part{Type: neutral.PartOpaque, Origin: c.name, Raw: cr})
			continue
		}
		delete(co, "function")
		delete(co, "type")
		call := &neutral.ToolCall{ID: co.String("id"), Name: fo.String("name")}
		args := fo.String("arguments")
		call.Arguments = arguments(args)
		p := neutral.Part{Type: neutral.PartToolCall, ToolCall: call, Origin: c.name}
		if !json.Valid([]byte(args)) {
			p.Extra.Set(c.name, "@arguments", mediawire.JSON(args))
		}
		mediawire.Keep(&p.Extra, c.name, co.Rest())
		if rest := fo.Rest(); rest != nil {
			p.Extra.Set(c.name, "@function", mediawire.JSON(rest))
		}
		parts = append(parts, p)
	}
	return parts, nil
}

// arguments reads a tool call's arguments string as JSON; text that is not JSON becomes a JSON string.
func arguments(s string) json.RawMessage {
	if s == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	return mediawire.JSON(s)
}

// ---------------------------------------------------------------- encode

// messageForm is the content form a message (or a tool result, or a run of system parts) came in, where
// it is not the dialect's usual one: "string", "array" or "".
func (c *Codec) messageForm(x neutral.Extra) string {
	if len(x) == 0 {
		return ""
	}
	if c.mark(x, "string") != "" {
		return "string"
	}
	if c.mark(x, "array") != "" {
		return "array"
	}
	return ""
}

// systemRun is the length of the run of system parts at i that goes as one message: the parts of one
// Group.
func systemRun(ps []neutral.Part, i int) int {
	j := i + 1
	for j < len(ps) && ps[j].Group == ps[i].Group {
		j++
	}
	return j - i
}

func (e *encoder) messages(r *neutral.Request) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	// leading system parts: one message per Group
	for i := 0; i < len(r.System); {
		run := r.System[i : i+systemRun(r.System, i)]
		var b wirejson.Builder
		b.Set("role", "system")
		b.Set("content", e.content(run, e.c.messageForm(run[0].Extra), true))
		if raw := run[0].Extra.Of(e.c.name)["@message"]; raw != nil {
			var rest map[string]json.RawMessage
			_ = json.Unmarshal(raw, &rest)
			b.Merge(rest)
		}
		out = append(out, b.Bytes())
		i += len(run)
	}
	for i, m := range r.Messages {
		form := e.c.messageForm(m.Extra)
		switch m.Role {
		case neutral.RoleSystem:
			var b wirejson.Builder
			b.Set("role", "system")
			b.Set("content", e.content(m.Parts, form, true))
			b.Merge(mediawire.Wire(m.Extra, e.c.name))
			out = append(out, b.Bytes())
		case neutral.RoleUser, neutral.RoleTool:
			var rest []neutral.Part
			for _, p := range m.Parts {
				if p.Type != neutral.PartToolResult {
					rest = append(rest, p)
					continue
				}
				if !e.freeform[p.ToolResult.CallID] {
					out = append(out, e.toolMessage(p))
				}
			}
			if len(rest) > 0 || m.Role == neutral.RoleUser && len(m.Parts) == 0 {
				var b wirejson.Builder
				b.Set("role", "user")
				b.Set("content", e.content(rest, form, false))
				b.Merge(mediawire.Wire(m.Extra, e.c.name))
				out = append(out, b.Bytes())
			}
		case neutral.RoleAssistant:
			out = append(out, e.assistant(m, form))
		default:
			return nil, fmt.Errorf("%s: messages[%d]: unknown role %q", e.c.name, i, m.Role)
		}
	}
	return out, nil
}

// joinsToolOutput reports whether the text API takes a tool's output, the parts, as one string: their
// texts joined.
func (c *Codec) joinsToolOutput(form string, content []neutral.Part) bool {
	if c.multimodal || form != "" {
		return false
	}
	for _, x := range content {
		if x.Type != neutral.PartText {
			return false
		}
	}
	return true
}

func (e *encoder) toolMessage(p neutral.Part) json.RawMessage {
	tr := p.ToolResult
	var b wirejson.Builder
	b.Set("role", "tool")
	form := e.c.messageForm(p.Extra)
	content := tr.Content
	if e.c.joinsToolOutput(form, content) {
		var sb strings.Builder
		for _, x := range content {
			sb.WriteString(x.Text)
		}
		content = []neutral.Part{{Type: neutral.PartText, Text: sb.String()}}
	}
	b.Set("content", e.content(content, form, false))
	if tr.CallID != "" {
		b.Set("tool_call_id", tr.CallID)
	}
	if tr.Name != "" {
		b.Set("name", tr.Name)
	}
	b.Merge(mediawire.Wire(p.Extra, e.c.name))
	return b.Bytes()
}

// fileIDsOnly reports whether parts are documents by file id only, which a system message carries as a
// fileid:// string.
func fileIDsOnly(ps []neutral.Part) bool {
	for _, p := range ps {
		if p.Type != neutral.PartDocument || p.Media == nil || p.Media.FileID == "" {
			return false
		}
	}
	return len(ps) > 0
}

// framesAt is the number of parts at i that go as one video item given as a list of frames: the images
// of the Group of a part marked as a frame; 0 where the part at i is not one.
func (c *Codec) framesAt(ps []neutral.Part, i int) int {
	p := &ps[i]
	if !c.multimodal || p.Media == nil || len(p.Extra) == 0 || c.mark(p.Extra, "frames") == "" {
		return 0
	}
	j := i
	for j < len(ps) && ps[j].Group == p.Group && ps[j].Type == neutral.PartImage && ps[j].Media != nil {
		j++
	}
	return j - i
}

// content renders parts as a message's content: a string where the parts are one plain text (always on
// the text API unless the message came as a list; on the multimodal API only when it came as a string),
// a fileid:// string for documents of a system message, else a list of items. A part no item carries is
// left out (CheckRequest reports it).
func (e *encoder) content(parts []neutral.Part, form string, system bool) json.RawMessage {
	if system && fileIDsOnly(parts) {
		ids := make([]string, len(parts))
		for i, p := range parts {
			ids[i] = fileIDPrefix + p.Media.FileID
		}
		return mediawire.JSON(strings.Join(ids, ","))
	}
	stringForm := form == "string" || !e.c.multimodal && form != "array"
	if stringForm && (len(parts) == 0 || len(parts) == 1 && plainText(parts[0], e.c.name)) {
		if len(parts) == 0 {
			return mediawire.JSON("")
		}
		return mediawire.JSON(parts[0].Text)
	}
	items := []json.RawMessage{}
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		var b wirejson.Builder
		switch {
		case p.Type == neutral.PartText:
			if !e.c.multimodal {
				b.Set("type", "text")
			}
			b.Set("text", p.Text)
		case e.c.framesAt(parts, i) > 0:
			n := e.c.framesAt(parts, i)
			frames := make([]string, n)
			for k := range frames {
				frames[k] = dataurl.Of(*parts[i+k].Media)
			}
			i += n - 1
			b.Set("video", frames)
		case mediaKey(p.Type) != "" && p.Media != nil && e.c.multimodal && (p.Media.URL != "" || p.Media.Data != nil):
			b.Set(mediaKey(p.Type), dataurl.Of(*p.Media))
		case p.Type == neutral.PartOpaque && p.Origin == e.c.name:
			items = append(items, p.Raw)
			continue
		default:
			continue
		}
		if p.Cache != nil {
			cc := p.Extra.Of(e.c.name)["@cache"]
			if cc == nil {
				cc = ephemeral // DashScope's one lifetime (CheckRequest reports another)
			}
			b.Set("cache_control", cc)
		}
		b.Merge(mediawire.Wire(p.Extra, e.c.name))
		items = append(items, b.Bytes())
	}
	return mediawire.JSON(items)
}

func mediaKey(t neutral.PartType) string {
	switch t {
	case neutral.PartImage:
		return "image"
	case neutral.PartVideo:
		return "video"
	case neutral.PartAudio:
		return "audio"
	}
	return ""
}

// plainText reports whether a part is text with nothing an item would carry.
func plainText(p neutral.Part, name string) bool {
	return p.Type == neutral.PartText && p.Cache == nil && len(mediawire.Wire(p.Extra, name)) == 0
}

// functionRecord reports whether an opaque part is a tool call of the API's that it did not read as one,
// which goes back in tool_calls.
func (c *Codec) functionRecord(p *neutral.Part) bool {
	return p.Type == neutral.PartOpaque && p.Origin == c.name && p.Raw != nil && strings.Contains(string(p.Raw), `"function"`)
}

// assistant renders an assistant message: its reasoning texts joined in reasoning_content, its own
// encrypted reasoning in encrypted_content, its calls in tool_calls, the rest as content.
func (e *encoder) assistant(m neutral.Message, form string) json.RawMessage {
	var b wirejson.Builder
	b.Set("role", "assistant")
	var rc, enc strings.Builder
	var content []neutral.Part
	var calls []json.RawMessage
	for _, p := range m.Parts {
		switch {
		case p.Type == neutral.PartReasoning:
			if p.Reasoning == nil {
				continue
			}
			if p.Reasoning.Encrypted != "" && p.Origin == e.c.name {
				enc.WriteString(p.Reasoning.Encrypted)
			}
			rc.WriteString(p.Reasoning.Text)
		case p.Type == neutral.PartToolCall:
			if !p.ToolCall.Freeform {
				calls = append(calls, e.toolCall(p))
			}
		case e.c.functionRecord(&p):
			calls = append(calls, p.Raw)
		default:
			content = append(content, p)
		}
	}
	if len(content) > 0 {
		b.Set("content", e.content(content, form, false))
	} else if raw := m.Extra.Of(e.c.name)["@content"]; raw != nil {
		b.Set("content", raw)
	} else {
		b.Set("content", "")
	}
	if rc.Len() > 0 {
		b.Set("reasoning_content", rc.String())
	}
	if enc.Len() > 0 {
		b.Set("encrypted_content", enc.String())
	}
	if calls != nil {
		b.Set("tool_calls", calls)
	}
	b.Merge(mediawire.Wire(m.Extra, e.c.name))
	return b.Bytes()
}

func (e *encoder) toolCall(p neutral.Part) json.RawMessage {
	return encodeToolCall(e.c.name, p)
}

func encodeToolCall(name string, p neutral.Part) json.RawMessage {
	tc := p.ToolCall
	args := string(tc.Arguments)
	var s string
	if raw := p.Extra.Of(name)["@arguments"]; raw != nil && json.Unmarshal(raw, &s) == nil {
		args = s
	} else if args == "" || args == "null" {
		args = "{}"
	}
	var fb wirejson.Builder
	fb.Set("name", tc.Name)
	fb.Set("arguments", args)
	if raw := p.Extra.Of(name)["@function"]; raw != nil {
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(raw, &rest)
		fb.Merge(rest)
	}
	var b wirejson.Builder
	if tc.ID != "" {
		b.Set("id", tc.ID)
	}
	b.Set("type", "function")
	b.Set("function", json.RawMessage(fb.Bytes()))
	b.Merge(mediawire.Wire(p.Extra, name))
	return b.Bytes()
}

func jsonEqual(a, b json.RawMessage) bool { return wirejson.Equal(a, b) }
