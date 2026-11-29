package chat

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- decode

// decodeMessages reads the conversation. The leading system and developer messages become the
// request's system parts; tool messages become tool messages, one result each.
func decodeMessages(raws []json.RawMessage) (system []neutral.Part, msgs []neutral.Message, err error) {
	leading := true
	for i, raw := range raws {
		o, err := wirejson.Parse(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		var role string
		_ = json.Unmarshal(o["role"], &role)
		if leading && (role == "system" || role == "developer") {
			content, _ := o.TakeRaw("content")
			parts, err := decodeContent(content)
			if err != nil {
				return nil, nil, fmt.Errorf("messages[%d]: %w", i, err)
			}
			if len(parts) == 0 {
				parts = []neutral.Part{{Type: neutral.PartText}}
			}
			env, _ := json.Marshal(map[string]json.RawMessage(o))
			parts[0].Extra.Set(Name, "@message", env)
			system = append(system, parts...)
			continue
		}
		leading = false
		var m neutral.Message
		switch role {
		case "user":
			delete(o, "role")
			content, _ := o.TakeRaw("content")
			parts, err := decodeContent(content)
			if err != nil {
				return nil, nil, fmt.Errorf("messages[%d]: %w", i, err)
			}
			m = neutral.Message{Role: neutral.RoleUser, Parts: parts}
		case "assistant":
			delete(o, "role")
			if m, err = decodeAssistant(o); err != nil {
				return nil, nil, fmt.Errorf("messages[%d]: %w", i, err)
			}
		case "tool":
			delete(o, "role")
			tr := &neutral.ToolResult{CallID: o.String("tool_call_id")}
			if content, ok := o.TakeRaw("content"); ok {
				if tr.Content, err = decodeContent(content); err != nil {
					return nil, nil, fmt.Errorf("messages[%d]: %w", i, err)
				}
			}
			m = neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: tr}}}
		case "system", "developer":
			// an instruction inside the conversation; the wire role stays in Extra
			content, _ := o.TakeRaw("content")
			parts, err := decodeContent(content)
			if err != nil {
				return nil, nil, fmt.Errorf("messages[%d]: %w", i, err)
			}
			m = neutral.Message{Role: neutral.RoleSystem, Parts: parts}
		case "function":
			// the legacy function result: a tool result by name; the wire role stays in Extra
			tr := &neutral.ToolResult{Name: o.String("name")}
			if content, ok := o.TakeRaw("content"); ok {
				if tr.Content, err = decodeContent(content); err != nil {
					return nil, nil, fmt.Errorf("messages[%d]: %w", i, err)
				}
			}
			m = neutral.Message{Role: neutral.RoleTool, Parts: []neutral.Part{{Type: neutral.PartToolResult, ToolResult: tr}}}
		default:
			return nil, nil, fmt.Errorf("messages[%d]: unknown role %q", i, role)
		}
		for k, v := range o.Rest() {
			m.Extra.Set(Name, k, v)
		}
		msgs = append(msgs, m)
	}
	return system, msgs, nil
}

func decodeAssistant(o wirejson.Object) (neutral.Message, error) {
	m := neutral.Message{Role: neutral.RoleAssistant, Parts: []neutral.Part{}}
	rs, err := takeReasoning(o)
	if err != nil {
		return m, err
	}
	m.Parts = append(m.Parts, rs...)
	if content, ok := o.TakeRaw("content"); ok {
		parts, err := decodeContent(content)
		if err != nil {
			return m, err
		}
		m.Parts = append(m.Parts, parts...)
	}
	if refusal := o.String("refusal"); refusal != "" {
		m.Parts = append(m.Parts, neutral.Part{Type: neutral.PartRefusal, Text: refusal})
	}
	if raw, ok := o.TakeRaw("audio"); ok && string(raw) != "null" {
		// an earlier answer's audio, sent back by the id the API gave it
		p, err := decodeAudioOut(raw)
		if err != nil {
			return m, err
		}
		m.Parts = append(m.Parts, p)
	}
	if raw, ok := o.TakeRaw("tool_calls"); ok && string(raw) != "null" {
		calls, err := decodeToolCalls(raw)
		if err != nil {
			return m, err
		}
		m.Parts = append(m.Parts, calls...)
	}
	return m, nil
}

func decodeToolCalls(raw json.RawMessage) ([]neutral.Part, error) {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("tool_calls: %w", err)
	}
	out := make([]neutral.Part, 0, len(list))
	for i, r := range list {
		p, err := decodeToolCall(r)
		if err != nil {
			return nil, fmt.Errorf("tool_calls[%d]: %w", i, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// decodeToolCall reads a function or custom (freeform) call. Arguments that are not JSON, and call
// types this package does not model, stay whole as an opaque part.
func decodeToolCall(raw json.RawMessage) (neutral.Part, error) {
	opaque := neutral.Part{Type: neutral.PartOpaque, Origin: Name, Raw: append(json.RawMessage(nil), raw...)}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Part{}, err
	}
	typ := o.String("type")
	if typ != "function" && typ != "custom" {
		return opaque, nil
	}
	fr, _ := o.TakeRaw(typ)
	f, err := wirejson.Parse(fr)
	if err != nil {
		return neutral.Part{}, fmt.Errorf("%s: %w", typ, err)
	}
	tc := &neutral.ToolCall{ID: o.String("id"), Name: f.String("name")}
	if typ == "custom" {
		tc.Freeform, tc.Input = true, f.String("input")
	} else if args := f.String("arguments"); args != "" {
		if !json.Valid([]byte(args)) {
			return opaque, nil
		}
		tc.Arguments = json.RawMessage(args)
	}
	if f.Rest() != nil {
		return opaque, nil
	}
	p := neutral.Part{Type: neutral.PartToolCall, ToolCall: tc}
	if rest := o.Rest(); rest != nil {
		p.Extra = neutral.Extra{Name: rest}
	}
	return p, nil
}

// decodeContent reads a message's content: a string, an array of parts, or null.
func decodeContent(raw json.RawMessage) ([]neutral.Part, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []neutral.Part{{Type: neutral.PartText, Text: s}}, nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("content: %w", err)
	}
	out := make([]neutral.Part, 0, len(list))
	for i, r := range list {
		p, err := decodePart(r)
		if err != nil {
			return nil, fmt.Errorf("content[%d]: %w", i, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func decodePart(raw json.RawMessage) (neutral.Part, error) {
	opaque := neutral.Part{Type: neutral.PartOpaque, Origin: Name, Raw: append(json.RawMessage(nil), raw...)}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Part{}, err
	}
	var p neutral.Part
	if br, ok := o.TakeRaw("prompt_cache_breakpoint"); ok {
		c, ok := decodeBreakpoint(br)
		if !ok {
			return opaque, nil
		}
		p.Cache = c
	}
	switch o.String("type") {
	case "text":
		p.Type, p.Text = neutral.PartText, o.String("text")
	case "refusal":
		p.Type, p.Text = neutral.PartRefusal, o.String("refusal")
		p.Extra.Set(Name, "@part", json.RawMessage("true"))
	case "image_url":
		sub, ok := subObject(o, "image_url")
		if !ok {
			return opaque, nil
		}
		m := mediaOfURL(sub.String("url"))
		m.Detail = sub.String("detail")
		if sub.Rest() != nil {
			return opaque, nil
		}
		p.Type, p.Media = neutral.PartImage, m
	case "input_audio":
		sub, ok := subObject(o, "input_audio")
		if !ok {
			return opaque, nil
		}
		data, err := base64.StdEncoding.DecodeString(sub.String("data"))
		format := sub.String("format")
		if err != nil || sub.Rest() != nil || format == "" {
			return opaque, nil
		}
		p.Type, p.Media = neutral.PartAudio, &neutral.Media{MIMEType: audioMIME(format), Data: data}
	case "file":
		sub, ok := subObject(o, "file")
		if !ok {
			return opaque, nil
		}
		m := &neutral.Media{FileID: sub.String("file_id"), Filename: sub.String("filename")}
		if fd := sub.String("file_data"); fd != "" {
			if dm := mediaOfURL(fd); dm.Data != nil {
				m.Data, m.MIMEType = dm.Data, dm.MIMEType
			} else if b, err := base64.StdEncoding.DecodeString(fd); err == nil {
				m.Data = b // bare base64: no media type said
			} else {
				return opaque, nil
			}
		}
		if sub.Rest() != nil || (m.Data == nil) == (m.FileID == "") {
			return opaque, nil
		}
		p.Type, p.Media = neutral.PartDocument, m
		if m.FileID != "" {
			p.Origin = Name // the file id is valid on OpenAI's API only
		}
	default:
		return opaque, nil
	}
	for k, v := range o.Rest() {
		p.Extra.Set(Name, k, v)
	}
	return p, nil
}

func subObject(o wirejson.Object, name string) (wirejson.Object, bool) {
	raw, ok := o.TakeRaw(name)
	if !ok {
		return nil, false
	}
	sub, err := wirejson.Parse(raw)
	return sub, err == nil
}

func decodeBreakpoint(raw json.RawMessage) (*neutral.Cache, bool) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, false
	}
	if mode := o.String("mode"); mode != "" && mode != "explicit" {
		return nil, false
	}
	c := &neutral.Cache{TTL: o.String("ttl")}
	return c, o.Rest() == nil
}

func encodeBreakpoint(c *neutral.Cache) map[string]string {
	b := map[string]string{"mode": "explicit"}
	if c.TTL != "" {
		b["ttl"] = c.TTL
	}
	return b
}

// mediaOfURL reads a URL that may be a base64 data: URL.
func mediaOfURL(u string) *neutral.Media {
	if rest, ok := strings.CutPrefix(u, "data:"); ok {
		head, data, ok := strings.Cut(rest, ",")
		if mime, ok2 := strings.CutSuffix(head, ";base64"); ok && ok2 {
			if b, err := base64.StdEncoding.DecodeString(data); err == nil {
				return &neutral.Media{MIMEType: mime, Data: b}
			}
		}
	}
	return &neutral.Media{URL: u}
}

func dataURL(m *neutral.Media) string {
	return "data:" + m.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(m.Data)
}

// input_audio formats: the reference names wav and mp3
var audioFormats = map[string]string{"wav": "audio/wav", "mp3": "audio/mpeg"}

func audioMIME(format string) string {
	if m, ok := audioFormats[format]; ok {
		return m
	}
	return "audio/" + format
}

func audioFormat(mime string) string {
	for f, m := range audioFormats {
		if m == mime {
			return f
		}
	}
	switch mime {
	case "audio/x-wav", "audio/wave":
		return "wav"
	case "audio/mp3":
		return "mp3"
	}
	return ""
}

// ---------------------------------------------------------------- encode

// messages renders the system parts and the conversation.
func (e *encoder) messages(r *neutral.Request) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	if len(r.System) > 0 {
		out = append(out, e.system(r.System)...)
	}
	for i, m := range r.Messages {
		path := fmt.Sprintf("messages[%d]", i)
		var ms []json.RawMessage
		var err error
		switch m.Role {
		case neutral.RoleSystem:
			if c := textContent(m.Parts); c != nil {
				extra := ownExtra(m.Extra)
				var b wirejson.Builder
				role := "developer"
				var kept string
				if json.Unmarshal(extra["role"], &kept) == nil && (kept == "system" || kept == "developer") {
					role = kept
				}
				delete(extra, "role")
				b.Set("role", role)
				b.Set("content", c)
				b.Merge(extra)
				ms = []json.RawMessage{b.Bytes()}
			}
		case neutral.RoleUser, neutral.RoleTool:
			ms, err = e.userOrTool(path, m)
		case neutral.RoleAssistant:
			var am json.RawMessage
			am, err = e.assistant(path, m)
			if am != nil {
				ms = []json.RawMessage{am}
			}
		default:
			err = fmt.Errorf("%s: unknown role %q", path, m.Role)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, ms...)
	}
	return out, nil
}

// system renders the system parts as messages: one per part marked as the start of a message, with that
// message's role and fields; parts written by the caller go in one developer message.
func (e *encoder) system(ps []neutral.Part) []json.RawMessage {
	type group struct {
		env   wirejson.Object
		parts []neutral.Part
	}
	var groups []*group
	for _, p := range ps {
		env := mark(p.Extra, "@message")
		if env != nil || len(groups) == 0 {
			g := &group{}
			if env != nil {
				g.env, _ = wirejson.Parse(env)
			}
			groups = append(groups, g)
		}
		g := groups[len(groups)-1]
		g.parts = append(g.parts, p)
	}
	var out []json.RawMessage
	for _, g := range groups {
		content := textContent(g.parts)
		if content == nil {
			continue
		}
		var b wirejson.Builder
		role := "developer" // the reference's name for instructions to newer models
		if g.env != nil {
			if r := g.env.String("role"); r != "" {
				role = r
			}
		}
		b.Set("role", role)
		b.Set("content", content)
		b.Merge(g.env.Rest())
		out = append(out, b.Bytes())
	}
	return out
}

// textContent renders parts of a message that takes text only (system, developer, tool), as a string
// when they are one plain text part; nil when nothing is left.
func textContent(ps []neutral.Part) json.RawMessage {
	if len(ps) == 1 && ps[0].Type == neutral.PartText && plain(ps[0]) {
		return mustJSON(ps[0].Text)
	}
	var parts []json.RawMessage
	for _, p := range ps {
		switch {
		case p.Type == neutral.PartText, p.Type == neutral.PartRefusal:
			parts = append(parts, textPart(p))
		case p.Type == neutral.PartDocument && textDocument(p.Media):
			parts = append(parts, textPart(neutral.Part{Type: neutral.PartText, Text: string(p.Media.Data), Cache: p.Cache}))
		case p.Type == neutral.PartOpaque && p.Origin == Name:
			parts = append(parts, p.Raw)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return mustJSON(parts)
}

func plain(p neutral.Part) bool {
	return p.Cache == nil && ownExtra(p.Extra) == nil
}

func textDocument(m *neutral.Media) bool {
	return m != nil && m.Data != nil && strings.HasPrefix(m.MIMEType, "text/")
}

func textPart(p neutral.Part) json.RawMessage {
	var b wirejson.Builder
	b.Set("type", "text")
	b.Set("text", p.Text)
	if p.Cache != nil {
		b.Set("prompt_cache_breakpoint", encodeBreakpoint(p.Cache))
	}
	b.Merge(ownExtra(p.Extra))
	return b.Bytes()
}

// userOrTool renders a user or tool message: tool results become tool messages, one each, and other
// parts user messages, in order. The message's own fields go on the first message of its role.
func (e *encoder) userOrTool(path string, m neutral.Message) ([]json.RawMessage, error) {
	var out []json.RawMessage
	extra := ownExtra(m.Extra)
	var pending []neutral.Part
	var pendingIdx []int
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		content, err := e.userContent(path, pending, pendingIdx)
		pending, pendingIdx = nil, nil
		if err != nil || content == nil {
			return err
		}
		var b wirejson.Builder
		b.Set("role", "user")
		b.Set("content", content)
		if m.Role == neutral.RoleUser {
			b.Merge(extra)
			extra = nil
		}
		out = append(out, b.Bytes())
		return nil
	}
	for j, p := range m.Parts {
		if p.Type != neutral.PartToolResult {
			pending, pendingIdx = append(pending, p), append(pendingIdx, j)
			continue
		}
		if err := flush(); err != nil {
			return nil, err
		}
		tm := toolMessage(p, legacy(m))
		if m.Role == neutral.RoleTool {
			tm.Merge(extra)
			extra = nil
		}
		out = append(out, tm.Bytes())
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}

// legacy reports whether a tool message was a legacy function message (its wire role kept in Extra).
func legacy(m neutral.Message) bool {
	return string(m.Extra.Of(Name)["role"]) == `"function"`
}

func toolMessage(p neutral.Part, function bool) *wirejson.Builder {
	tr := p.ToolResult
	content := tr.Content
	if p.Cache != nil && len(content) > 0 && content[len(content)-1].Cache == nil {
		// a breakpoint on the result as a whole goes on its last part
		content = append([]neutral.Part(nil), content...)
		last := content[len(content)-1]
		last.Cache = p.Cache
		content[len(content)-1] = last
	}
	c := textContent(content)
	if c == nil {
		c = mustJSON("")
	}
	var b wirejson.Builder
	if function {
		b.Set("role", "function")
		b.Set("name", tr.Name)
	} else {
		b.Set("role", "tool")
		b.Set("tool_call_id", tr.CallID)
	}
	b.Set("content", c)
	b.Merge(ownExtra(p.Extra))
	return &b
}

// userContent renders a user message's parts, as a string when they are one plain text part.
func (e *encoder) userContent(path string, ps []neutral.Part, idx []int) (json.RawMessage, error) {
	if len(ps) == 1 && ps[0].Type == neutral.PartText && plain(ps[0]) {
		return mustJSON(ps[0].Text), nil
	}
	var parts []json.RawMessage
	for k, p := range ps {
		pp := fmt.Sprintf("%s.parts[%d]", path, idx[k])
		raw, err := e.userPart(pp, p)
		if err != nil {
			return nil, err
		}
		if raw != nil {
			parts = append(parts, raw)
		}
	}
	if len(parts) == 0 {
		return nil, nil
	}
	return mustJSON(parts), nil
}

func (e *encoder) userPart(path string, p neutral.Part) (json.RawMessage, error) {
	var b wirejson.Builder
	switch p.Type {
	case neutral.PartText:
		return textPart(neutral.Part{Type: neutral.PartText, Text: p.Text, Cache: p.Cache, Extra: p.Extra}), nil
	case neutral.PartRefusal:
		return textPart(neutral.Part{Type: neutral.PartText, Text: p.Text, Cache: p.Cache, Extra: p.Extra}), nil
	case neutral.PartImage:
		m := p.Media
		if m == nil {
			return nil, fmt.Errorf("%s: image part without media", path)
		}
		var img wirejson.Builder
		switch {
		case m.Data != nil:
			if m.MIMEType == "" {
				return nil, nil
			}
			img.Set("url", dataURL(m))
		case m.URL != "":
			img.Set("url", m.URL)
		default:
			return nil, nil
		}
		if m.Detail != "" {
			img.Set("detail", m.Detail)
		}
		b.Set("type", "image_url")
		b.Set("image_url", &img)
	case neutral.PartAudio:
		m := p.Media
		format := ""
		if m != nil {
			format = audioFormat(m.MIMEType)
		}
		if m == nil || m.Data == nil || format == "" {
			return nil, nil
		}
		b.Set("type", "input_audio")
		b.Set("input_audio", map[string]string{"data": base64.StdEncoding.EncodeToString(m.Data), "format": format})
	case neutral.PartDocument, neutral.PartFile:
		m := p.Media
		if m == nil {
			return nil, fmt.Errorf("%s: %s part without media", path, p.Type)
		}
		if wire.ForeignFile(p, Name) {
			return nil, nil
		}
		if textDocument(m) {
			return textPart(neutral.Part{Type: neutral.PartText, Text: string(m.Data), Cache: p.Cache, Extra: p.Extra}), nil
		}
		if m.MIMEType != "" && m.MIMEType != "application/pdf" {
			return nil, nil
		}
		var f wirejson.Builder
		switch {
		case m.FileID != "":
			f.Set("file_id", m.FileID)
		case m.Data != nil:
			if m.MIMEType == "" {
				f.Set("file_data", base64.StdEncoding.EncodeToString(m.Data))
			} else {
				f.Set("file_data", dataURL(m))
			}
		default:
			return nil, nil
		}
		if m.Filename != "" {
			f.Set("filename", m.Filename)
		}
		b.Set("type", "file")
		b.Set("file", &f)
	case neutral.PartOpaque:
		if p.Origin == Name {
			return p.Raw, nil
		}
		return nil, nil
	default:
		return nil, nil
	}
	if p.Cache != nil {
		b.Set("prompt_cache_breakpoint", encodeBreakpoint(p.Cache))
	}
	b.Merge(ownExtra(p.Extra))
	return b.Bytes(), nil
}

// assistant renders an assistant turn: text and refusal content, then tool calls.
func (e *encoder) assistant(path string, m neutral.Message) (json.RawMessage, error) {
	var content, calls []json.RawMessage
	var refusal []string
	var texts []neutral.Part
	var reasoning reasoningOut
	audioID := ""
	for j, p := range m.Parts {
		pp := fmt.Sprintf("%s.parts[%d]", path, j)
		switch p.Type {
		case neutral.PartText:
			texts = append(texts, p)
			content = append(content, textPart(neutral.Part{Type: neutral.PartText, Text: p.Text, Cache: p.Cache, Extra: p.Extra}))
		case neutral.PartRefusal:
			if mark(p.Extra, "@part") != nil {
				var b wirejson.Builder
				b.Set("type", "refusal")
				b.Set("refusal", p.Text)
				b.Merge(ownExtra(p.Extra))
				content = append(content, b.Bytes())
			} else {
				refusal = append(refusal, p.Text)
			}
		case neutral.PartToolCall:
			raw, err := toolCall(pp, p)
			if err != nil {
				return nil, err
			}
			calls = append(calls, raw)
		case neutral.PartReasoning:
			// OpenAI's API takes no reasoning back; compatible APIs take it in a field of their own
			reasoning.add(p, replayField(e.opt.Model), "")
		case neutral.PartAudio:
			if p.Origin == Name && p.ID != "" && audioID == "" {
				audioID = p.ID // the API keeps the audio: it goes back by its id (CheckRequest reports others)
			}
		case neutral.PartOpaque:
			if p.Origin != Name {
				continue
			}
			var head struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			}
			_ = json.Unmarshal(p.Raw, &head)
			if head.ID != "" && head.Type != "text" && head.Type != "refusal" {
				calls = append(calls, p.Raw) // a tool call of a kind this package does not model
			} else {
				content = append(content, p.Raw)
			}
		}
	}
	extra := ownExtra(m.Extra)
	var b wirejson.Builder
	b.Set("role", "assistant")
	switch {
	case len(texts) == 1 && len(content) == 1 && plain(texts[0]):
		b.Set("content", texts[0].Text)
	case len(content) > 0:
		b.Set("content", content)
	case len(calls) == 0 && len(refusal) == 0 && extra == nil && audioID == "":
		b.Set("content", "")
	}
	reasoning.set(&b)
	if len(refusal) > 0 {
		b.Set("refusal", strings.Join(refusal, ""))
	}
	if len(calls) > 0 {
		b.Set("tool_calls", calls)
	}
	if audioID != "" {
		b.Set("audio", map[string]string{"id": audioID})
	}
	b.Merge(extra)
	return b.Bytes(), nil
}

func toolCall(path string, p neutral.Part) (json.RawMessage, error) {
	tc := p.ToolCall
	var b wirejson.Builder
	b.Set("id", tc.ID)
	if tc.Freeform {
		input := tc.Input
		if input == "" && len(tc.Arguments) > 0 {
			input = string(tc.Arguments)
		}
		b.Set("type", "custom")
		b.Set("custom", map[string]string{"name": tc.Name, "input": input})
	} else {
		args := ""
		if a := tc.Arguments; len(a) > 0 && string(a) != "null" {
			if !json.Valid(a) {
				return nil, fmt.Errorf("%s: tool call arguments are not JSON", path)
			}
			args = string(a)
		}
		var f wirejson.Builder
		f.Set("name", tc.Name)
		f.Set("arguments", args)
		b.Set("type", "function")
		b.Set("function", &f)
	}
	if p.Origin == Name || p.Origin == "" {
		b.Merge(ownExtra(p.Extra))
	}
	return b.Bytes(), nil
}
