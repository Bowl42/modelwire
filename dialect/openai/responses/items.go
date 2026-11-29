package responses

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Extra keys of a part that are not fields of its wire object.
const (
	itemKey    = "@item"    // the other fields of the message item a part opens
	contentKey = "@content" // an opaque part that is a message content part, not an item
	roleKey    = "@role"    // a system part that came as a leading system or developer message item
)

// serverItems are the output items of tools the API runs itself; each is the call and its result.
var serverItems = map[string]bool{
	"web_search_call": true, "file_search_call": true, "code_interpreter_call": true,
	"image_generation_call": true, "mcp_call": true,
}

// toolOutputs are the input items that answer a client tool call.
var toolOutputs = map[string]bool{
	"function_call_output": true, "custom_tool_call_output": true, "computer_call_output": true,
}

// ---------------------------------------------------------------- decode

// decodeInput reads the input: a string (one user text) or a list of items. Leading system and
// developer messages of text become system parts (their role kept under "@role", the item under
// "@item", each item a Group); later ones are system messages.
func decodeInput(raw json.RawMessage) ([]neutral.Part, []neutral.Message, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return nil, []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{{Type: neutral.PartText, Text: s}}}}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, nil, err
	}
	m, err := decodeItems(items, 0, 0, false)
	if err != nil {
		return nil, nil, err
	}
	return m.System, m.Messages, nil
}

// DecodeMessages reads input or output items given one by one as DecodeRequest reads its input list,
// from offset on (wire.MessagesDecoder).
func (codec) DecodeMessages(raw []json.RawMessage, offset, messages int) (*wire.Messages, error) {
	return decodeItems(raw, offset, messages, true)
}

// decodeItems reads a list of items, as decodeInput says, the items given being the list's from offset
// on, after items that made before messages: an item without an id groups its parts by its position in
// the list (input_<offset+i>), and system items are leading only while no message came (before 0); from:
// with the index, among the items given, of the item each part came from.
func decodeItems(items []json.RawMessage, offset, before int, from bool) (*wire.Messages, error) {
	var system []neutral.Part
	var out []neutral.Message
	m := &wire.Messages{}
	indexes := func(i, n int) []int {
		x := make([]int, n)
		for j := range x {
			x[j] = i
		}
		return x
	}
	var cur int // the item read
	add := func(role neutral.Role, ps ...neutral.Part) {
		if n := len(out); n > 0 && out[n-1].Role == role && (role == neutral.RoleAssistant || role == neutral.RoleTool) {
			out[n-1].Parts = append(out[n-1].Parts, ps...)
			if from {
				m.From[n-1] = append(m.From[n-1], indexes(cur, len(ps))...)
			}
			return
		}
		out = append(out, neutral.Message{Role: role, Parts: ps})
		if from {
			m.From = append(m.From, indexes(cur, len(ps)))
		}
	}
	for i, raw := range items {
		cur = i
		o, err := wirejson.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("[%d]: %w", i, err)
		}
		typ := rawString(o["type"])
		group := fmt.Sprintf("input_%d", offset+i)
		switch {
		case (typ == "" || typ == "message") && rawString(o["role"]) == "assistant":
			ps, id, err := decodeMessageItem(o, raw)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			if id == "" && isContent(ps[0]) {
				for j := range ps {
					ps[j].Group = group // no id: the group keeps the item together
				}
			}
			add(neutral.RoleAssistant, ps...)
		case typ == "" || typ == "message":
			msg, err := decodeUserMessage(o)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			if msg.Role == neutral.RoleSystem && before == 0 && len(out) == 0 && len(msg.Parts) > 0 && allText(msg.Parts) {
				x := msg.Extra.Of(Name)
				role := x["role"]
				delete(x, "role")
				for j := range msg.Parts {
					msg.Parts[j].Group = group
				}
				msg.Parts[0].Extra.Set(Name, roleKey, role)
				if len(x) > 0 {
					msg.Parts[0].Extra.Set(Name, itemKey, mustJSON(x))
				}
				system = append(system, msg.Parts...)
				if from {
					m.SystemFrom = append(m.SystemFrom, indexes(i, len(msg.Parts))...)
				}
				continue
			}
			out = append(out, msg)
			if from {
				m.From = append(m.From, indexes(i, len(msg.Parts)))
			}
		case toolOutputs[typ]:
			p, err := decodeToolOutput(o, typ)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			add(neutral.RoleTool, p)
		default:
			ps, err := decodeItem(o, raw)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			role := neutral.RoleAssistant
			if ps[0].Type == neutral.PartOpaque && len(out) > 0 && out[len(out)-1].Role == neutral.RoleTool {
				role = neutral.RoleTool
			}
			add(role, ps...)
		}
	}
	m.System, m.Messages = system, out
	return m, nil
}

func allText(ps []neutral.Part) bool {
	for _, p := range ps {
		if p.Type != neutral.PartText {
			return false
		}
	}
	return true
}

// decodeOutputItem reads one output item of a response.
func decodeOutputItem(raw json.RawMessage) ([]neutral.Part, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, err
	}
	if t := rawString(o["type"]); t == "message" || t == "" && o["role"] != nil {
		ps, _, err := decodeMessageItem(o, raw)
		return ps, err
	}
	return decodeItem(o, raw)
}

// decodeMessageItem reads an assistant message item: its content parts carry the item id, and the
// first carries the item's other fields under "@item".
func decodeMessageItem(o wirejson.Object, raw json.RawMessage) ([]neutral.Part, string, error) {
	if rawString(o["type"]) == "message" {
		delete(o, "type")
	}
	if rawString(o["role"]) == "assistant" {
		delete(o, "role")
	}
	id := str(o, "id")
	content, _ := o.TakeRaw("content")
	parts, err := decodeContent(content, "assistant")
	if err != nil {
		return nil, id, err
	}
	if len(parts) == 0 {
		return []neutral.Part{opaque(raw, id)}, id, nil
	}
	for i := range parts {
		if id != "" {
			parts[i].ID, parts[i].Origin = id, Name
		}
	}
	if rest := o.Rest(); rest != nil {
		parts[0].Extra.Set(Name, itemKey, mustJSON(rest))
	}
	return parts, id, nil
}

// decodeUserMessage reads a user, system or developer message item; a system or developer message is
// a system message with its wire role kept in Extra.
func decodeUserMessage(o wirejson.Object) (neutral.Message, error) {
	if rawString(o["type"]) == "message" {
		delete(o, "type")
	}
	role := rawString(o["role"])
	if role == "user" {
		delete(o, "role")
	}
	content, _ := o.TakeRaw("content")
	parts, err := decodeContent(content, role)
	if err != nil {
		return neutral.Message{}, err
	}
	m := neutral.Message{Role: neutral.RoleUser, Parts: parts}
	if role == "system" || role == "developer" {
		m.Role = neutral.RoleSystem
	}
	if rest := o.Rest(); rest != nil {
		m.Extra = neutral.Extra{Name: rest}
	}
	return m, nil
}

// decodeContent reads message content: a string or a list of content parts.
func decodeContent(raw json.RawMessage, role string) ([]neutral.Part, error) {
	if raw == nil {
		return []neutral.Part{}, nil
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
	for i, c := range list {
		p, err := decodeContentPart(c, role)
		if err != nil {
			return nil, fmt.Errorf("content[%d]: %w", i, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// textType is the content type of text in a role's messages.
func textType(role string) string {
	if role == "assistant" {
		return "output_text"
	}
	return "input_text"
}

func decodeContentPart(raw json.RawMessage, role string) (neutral.Part, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Part{}, err
	}
	p := neutral.Part{}
	typ := rawString(o["type"])
	switch typ {
	case "input_text", "output_text":
		delete(o, "type")
		p.Type, p.Text = neutral.PartText, str(o, "text")
		if typ != textType(role) {
			p.Extra.Set(Name, "type", mustJSON(typ))
		}
		var anns []json.RawMessage
		if raw, ok := o["annotations"]; ok && json.Unmarshal(raw, &anns) == nil && len(anns) > 0 {
			delete(o, "annotations")
			for _, a := range anns {
				p.Citations = append(p.Citations, decodeAnnotation(a))
			}
			p.Origin = Name
		}
	case "refusal":
		delete(o, "type")
		p.Type, p.Text = neutral.PartRefusal, str(o, "refusal")
	case "input_image":
		delete(o, "type")
		m := &neutral.Media{}
		var u string
		if take(o, "image_url", &u) {
			if mime, data, ok := parseDataURL(u); ok {
				m.MIMEType, m.Data = mime, data
			} else {
				m.URL = u
			}
		}
		m.FileID, m.Detail = str(o, "file_id"), str(o, "detail")
		p.Type, p.Media = neutral.PartImage, m
	case "input_file":
		delete(o, "type")
		m := &neutral.Media{}
		if raw, ok := o["file_data"]; ok {
			if mime, data, ok := parseDataURL(rawString(raw)); ok {
				m.MIMEType, m.Data = mime, data
				delete(o, "file_data")
			}
		}
		m.URL, m.FileID, m.Filename, m.Detail = str(o, "file_url"), str(o, "file_id"), str(o, "filename"), str(o, "detail")
		p.Type, p.Media = neutral.PartFile, m
		if m.MIMEType == "application/pdf" || strings.HasSuffix(strings.ToLower(m.Filename), ".pdf") {
			p.Type = neutral.PartDocument
		}
	default:
		p = opaque(raw, "")
		p.Extra.Set(Name, contentKey, json.RawMessage("true"))
		return p, nil
	}
	if p.Media != nil && p.Media.FileID != "" {
		p.Origin = Name // a file id is valid only on this publisher's API
	}
	if raw, ok := o["prompt_cache_breakpoint"]; ok {
		if bo, ok := subObject(o, "prompt_cache_breakpoint"); ok {
			p.Cache = &neutral.Cache{TTL: str(bo, "ttl")}
			if len(bo) > 0 {
				o["prompt_cache_breakpoint"] = raw // fields the neutral form does not carry: kept whole
			}
		}
	}
	for k, v := range o {
		p.Extra.Set(Name, k, v)
	}
	return p, nil
}

func decodeAnnotation(raw json.RawMessage) neutral.Citation {
	var a struct {
		Type     string `json:"type"`
		URL      string `json:"url"`
		Title    string `json:"title"`
		FileID   string `json:"file_id"`
		Filename string `json:"filename"`
		Start    *int   `json:"start_index"`
		End      *int   `json:"end_index"`
		Index    *int   `json:"index"`
	}
	_ = json.Unmarshal(raw, &a)
	c := neutral.Citation{Type: a.Type, Raw: append(json.RawMessage(nil), raw...)}
	switch a.Type {
	case "url_citation":
		c.Type, c.URL, c.Title, c.Start, c.End = "url", a.URL, a.Title, a.Start, a.End
	case "file_citation", "file_path":
		c.Type, c.FileID, c.Title, c.Start = "file", a.FileID, a.Filename, a.Index
	case "container_file_citation":
		c.Type, c.FileID, c.Title, c.Start, c.End = "file", a.FileID, a.Filename, a.Start, a.End
	}
	return c
}

// decodeToolOutput reads an item answering a client tool call.
func decodeToolOutput(o wirejson.Object, typ string) (neutral.Part, error) {
	delete(o, "type")
	tr := &neutral.ToolResult{CallID: str(o, "call_id"), Name: rawString(o["name"])}
	p := neutral.Part{Type: neutral.PartToolResult, ToolResult: tr}
	if id := str(o, "id"); id != "" {
		p.ID, p.Origin = id, Name
	}
	if typ != "function_call_output" {
		p.Extra.Set(Name, "type", mustJSON(typ))
	} else {
		tr.Namespace = str(o, "namespace") // the namespace of the function that produced it
	}
	if typ == "computer_call_output" {
		if so, ok := subObject(o, "output"); ok {
			if rawString(so["type"]) == "computer_screenshot" {
				delete(so, "type")
			}
			img := neutral.Part{Type: neutral.PartImage, Media: &neutral.Media{FileID: str(so, "file_id")}}
			if img.Media.FileID != "" {
				img.Origin = Name
			}
			var u string
			if take(so, "image_url", &u) {
				if mime, data, ok := parseDataURL(u); ok {
					img.Media.MIMEType, img.Media.Data = mime, data
				} else {
					img.Media.URL = u
				}
			}
			for k, v := range so {
				img.Extra.Set(Name, k, v)
			}
			tr.Content = []neutral.Part{img}
		}
	} else if raw, ok := o["output"]; ok && string(raw) != "null" {
		c, err := decodeContent(raw, "user")
		if err != nil {
			return p, err
		}
		tr.Content = c
		delete(o, "output")
	}
	for k, v := range o {
		p.Extra.Set(Name, k, v) // name stays here too: the encoder writes it back only from here
	}
	return p, nil
}

// decodeItem reads an output item other than a message.
func decodeItem(o wirejson.Object, raw json.RawMessage) ([]neutral.Part, error) {
	typ := rawString(o["type"])
	p := neutral.Part{Origin: Name}
	switch {
	case typ == "function_call" || typ == "custom_tool_call" || typ == "computer_call":
		delete(o, "type")
		if typ == "computer_call" {
			p.Extra.Set(Name, "type", mustJSON(typ))
		}
		p.ID = str(o, "id")
		tc := &neutral.ToolCall{ID: str(o, "call_id")}
		switch typ {
		case "function_call":
			tc.Name, tc.Namespace = str(o, "name"), str(o, "namespace")
			var a string
			if raw, ok := o["arguments"]; ok && json.Unmarshal(raw, &a) == nil && json.Valid([]byte(a)) {
				tc.Arguments = json.RawMessage(a)
				delete(o, "arguments")
			}
		case "custom_tool_call":
			tc.Name, tc.Namespace = str(o, "name"), str(o, "namespace")
			tc.Freeform, tc.Input = true, str(o, "input")
		case "computer_call":
			tc.Name = computerName()
			args := map[string]json.RawMessage{}
			for _, k := range []string{"action", "actions"} {
				if v, ok := o[k]; ok {
					args[k] = v
					delete(o, k)
				}
			}
			tc.Arguments = mustJSON(args)
		}
		p.Type, p.ToolCall = neutral.PartToolCall, tc
	case typ == "reasoning":
		delete(o, "type")
		p.Type, p.ID = neutral.PartReasoning, str(o, "id")
		rs := &neutral.Reasoning{}
		if raw, ok := o["summary"]; ok {
			if texts, ok := summaryTexts(raw); ok {
				rs.Text, rs.Summary = strings.Join(texts, "\n\n"), len(texts) > 0
				if len(texts) <= 1 {
					delete(o, "summary")
				}
			}
		}
		rs.Encrypted = str(o, "encrypted_content")
		p.Reasoning = rs
	case serverItems[typ]:
		p.Extra.Set(Name, "type", mustJSON(typ))
		delete(o, "type")
		p.ID = str(o, "id")
		name, ok := builtinByType(strings.TrimSuffix(typ, "_call"))
		if !ok {
			name = strings.TrimSuffix(typ, "_call")
		}
		in := mustJSON(map[string]json.RawMessage(o))
		p.Type, p.ServerToolCall = neutral.PartServerToolCall, &neutral.ServerToolCall{ID: p.ID, Name: name, Input: in}
		return []neutral.Part{p}, nil
	default:
		return []neutral.Part{opaque(raw, rawString(o["id"]))}, nil
	}
	for k, v := range o {
		p.Extra.Set(Name, k, v)
	}
	return []neutral.Part{p}, nil
}

// summaryTexts reads a reasoning summary list; ok is false when it holds more than summary texts.
func summaryTexts(raw json.RawMessage) ([]string, bool) {
	var list []map[string]json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil, false
	}
	texts := []string{}
	for _, s := range list {
		if len(s) != 2 || rawString(s["type"]) != "summary_text" {
			return nil, false
		}
		var t string
		if json.Unmarshal(s["text"], &t) != nil {
			return nil, false
		}
		texts = append(texts, t)
	}
	return texts, true
}

func opaque(raw json.RawMessage, id string) neutral.Part {
	return neutral.Part{Type: neutral.PartOpaque, Origin: Name, ID: id, Raw: append(json.RawMessage(nil), raw...)}
}

// computerName is the catalog's neutral name of the computer use tool.
func computerName() string {
	if n, ok := builtinByType("computer"); ok {
		return n
	}
	return "computer"
}

// parseDataURL splits a base64 data URL; ok only when encoding it again gives the same text.
func parseDataURL(s string) (mime string, data []byte, ok bool) {
	rest, found := strings.CutPrefix(s, "data:")
	if !found {
		return "", nil, false
	}
	meta, b64, found := strings.Cut(rest, ",")
	if !found || !strings.HasSuffix(meta, ";base64") {
		return "", nil, false
	}
	mime = strings.TrimSuffix(meta, ";base64")
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || dataURL(mime, data) != s {
		return "", nil, false
	}
	return mime, data, true
}

func dataURL(mime string, data []byte) string {
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// ---------------------------------------------------------------- encode

// encoder renders parts as items, as they are: what it cannot render it leaves out (CheckRequest, and
// for a response the losses EncodeResponse reports, say what that is).
type encoder struct {
	// resp renders a response's output rather than a request's input: every item has an id and the
	// required output fields.
	resp bool
	n    int // items rendered, for ids of items that have none
	// freeform holds the call ids of freeform tool calls, whose outputs are custom tool outputs
	freeform map[string]bool
}

func (e *encoder) input(ms []neutral.Message) ([]json.RawMessage, error) {
	items := []json.RawMessage{}
	e.freeform = map[string]bool{}
	for _, m := range ms {
		for _, p := range m.Parts {
			if p.ToolCall != nil && p.ToolCall.Freeform {
				e.freeform[p.ToolCall.ID] = true
			}
		}
	}
	for i, m := range ms {
		its, err := e.message(indexed(fmt.Sprintf("messages[%d].parts", i)), m)
		if err != nil {
			return nil, err
		}
		items = append(items, its...)
	}
	return items, nil
}

// systemItems renders system parts that came as leading system or developer message items: each run
// of one Group is one message item again.
func (e *encoder) systemItems(ps []neutral.Part) ([]json.RawMessage, error) {
	var out []json.RawMessage
	for i := 0; i < len(ps); {
		j := i + 1
		for j < len(ps) && ps[j].Group == ps[i].Group && ps[j].Extra.Of(Name)[roleKey] == nil {
			j++
		}
		m := neutral.Message{Role: neutral.RoleSystem, Parts: ps[i:j]}
		m.Extra.Set(Name, "role", ps[i].Extra.Of(Name)[roleKey])
		first := i
		its, err := e.message(func(k int) string { return fmt.Sprintf("system[%d]", first+k) }, m)
		if err != nil {
			return nil, err
		}
		out = append(out, its...)
		i = j
	}
	return out, nil
}

func (e *encoder) output(ps []neutral.Part) ([]json.RawMessage, error) {
	return e.message(indexed("parts"), neutral.Message{Role: neutral.RoleAssistant, Parts: ps})
}

// pending is a message item being filled with content parts (paths name them in warnings).
type pending struct {
	role  string
	id    string
	mine  bool
	group string
	x     map[string]json.RawMessage
	parts []neutral.Part
	paths []string
}

// indexed names the parts of a list by their index.
func indexed(path string) func(int) string {
	return func(i int) string { return fmt.Sprintf("%s[%d]", path, i) }
}

// message renders a message as items: runs of content parts become message items, every other part
// its own item. path names part j in warnings.
func (e *encoder) message(path func(int) string, m neutral.Message) ([]json.RawMessage, error) {
	mx := m.Extra.Of(Name)
	role := "user"
	switch m.Role {
	case neutral.RoleAssistant:
		role = "assistant"
	case neutral.RoleSystem:
		role = "developer"
		if r := rawString(mx["role"]); r != "" {
			role = r
		}
	case neutral.RoleUser:
		if r := rawString(mx["role"]); r != "" {
			role = r
		}
	}
	items := []json.RawMessage{}
	var cur *pending
	flush := func() error {
		if cur == nil {
			return nil
		}
		it, err := e.messageItem(cur)
		if err != nil {
			return err
		}
		items = append(items, it)
		cur = nil
		return nil
	}
	first := true
	for j, p := range m.Parts {
		pp := path(j)
		if isContent(p) {
			if !contentOK(p, role) {
				continue
			}
			mine := p.Origin == Name && p.ID != ""
			ix := p.Extra.Of(Name)[itemKey]
			if cur == nil || role == "assistant" && (ix != nil || mine != cur.mine || mine && p.ID != cur.id || p.Group != cur.group) {
				if err := flush(); err != nil {
					return nil, err
				}
				cur = &pending{role: role, group: p.Group}
				if mine {
					cur.id, cur.mine = p.ID, true
				}
				if m.Role != neutral.RoleAssistant && first {
					cur.x = mx
				}
				if ix != nil {
					cur.x = nil
					_ = json.Unmarshal(ix, &cur.x)
				}
				first = false
			}
			cur.parts, cur.paths = append(cur.parts, p), append(cur.paths, pp)
			continue
		}
		if err := flush(); err != nil {
			return nil, err
		}
		it, err := e.item(pp, p)
		if err != nil {
			return nil, err
		}
		if it != nil {
			items = append(items, it)
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(m.Parts) == 0 && m.Role != neutral.RoleAssistant && m.Role != neutral.RoleTool {
		cur = &pending{role: role, x: mx}
		if err := flush(); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func isContent(p neutral.Part) bool {
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal, neutral.PartImage, neutral.PartAudio, neutral.PartVideo,
		neutral.PartDocument, neutral.PartFile:
		return true
	case neutral.PartOpaque:
		return p.Extra.Of(Name)[contentKey] != nil
	}
	return false
}

// contentOK reports whether a content part can be sent in a role's message (checker.content says why
// not).
func contentOK(p neutral.Part, role string) bool {
	switch p.Type {
	case neutral.PartAudio, neutral.PartVideo:
		return false
	case neutral.PartImage, neutral.PartDocument, neutral.PartFile:
		return role != "assistant" && p.Media != nil && !wire.ForeignFile(p, Name)
	case neutral.PartOpaque:
		return p.Origin == Name
	}
	return true
}

func (e *encoder) messageItem(c *pending) (json.RawMessage, error) {
	var b wirejson.Builder
	b.Set("type", "message")
	id := c.id
	if e.resp && id == "" {
		id = fmt.Sprintf("msg_%d", e.n)
	}
	if id != "" {
		b.Set("id", id)
	}
	if e.resp && !c.mine {
		b.Set("status", "completed")
	}
	b.Set("role", c.role)
	if !e.resp && c.id == "" && len(c.parts) == 1 && c.parts[0].Type == neutral.PartText && plain(c.parts[0]) {
		b.Set("content", c.parts[0].Text)
	} else {
		content := []json.RawMessage{}
		for i, p := range c.parts {
			cp, err := e.contentPart(c.paths[i], p, c.role)
			if err != nil {
				return nil, err
			}
			content = append(content, cp)
		}
		b.Set("content", content)
	}
	b.Merge(c.x)
	e.n++
	return b.Bytes(), nil
}

// plain reports whether a text part has nothing but its text.
func plain(p neutral.Part) bool {
	return len(p.Citations) == 0 && p.Cache == nil && len(fields(p)) == 0
}

// fields returns a part's Extra fields that are wire fields.
func fields(p neutral.Part) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range p.Extra.Of(Name) {
		if !strings.HasPrefix(k, "@") {
			out[k] = v
		}
	}
	return out
}

func (e *encoder) contentPart(path string, p neutral.Part, role string) (json.RawMessage, error) {
	x := fields(p)
	var b wirejson.Builder
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal:
		if p.Type == neutral.PartRefusal && role == "assistant" {
			b.Set("type", "refusal")
			b.Set("refusal", p.Text)
			break
		}
		typ := textType(role)
		if t := rawString(x["type"]); t != "" {
			typ = t
		}
		b.Set("type", typ)
		b.Set("text", p.Text)
		if p.Origin == Name && len(p.Citations) > 0 {
			raws := []json.RawMessage{}
			for _, c := range p.Citations {
				if c.Raw != nil {
					raws = append(raws, c.Raw)
				}
			}
			b.Set("annotations", raws)
		} else if typ == "output_text" && e.resp && x["annotations"] == nil {
			b.Set("annotations", []any{})
		}
	case neutral.PartImage:
		m := p.Media
		b.Set("type", "input_image")
		switch {
		case m.Data != nil:
			if m.MIMEType == "" {
				return nil, fmt.Errorf("%s: inline image without a media type", path)
			}
			b.Set("image_url", dataURL(m.MIMEType, m.Data))
		case m.URL != "":
			b.Set("image_url", m.URL)
		}
		if m.FileID != "" {
			b.Set("file_id", m.FileID)
		}
		if m.Detail != "" {
			b.Set("detail", m.Detail)
		}
	case neutral.PartDocument, neutral.PartFile:
		m := p.Media
		b.Set("type", "input_file")
		if m.Data != nil {
			b.Set("file_data", dataURL(m.MIMEType, m.Data))
		}
		if m.URL != "" {
			b.Set("file_url", m.URL)
		}
		if m.FileID != "" {
			b.Set("file_id", m.FileID)
		}
		if m.Filename != "" {
			b.Set("filename", m.Filename)
		}
		if m.Detail != "" {
			b.Set("detail", m.Detail)
		}
	case neutral.PartOpaque:
		return p.Raw, nil
	default:
		return nil, fmt.Errorf("%s: %s is not message content", path, p.Type)
	}
	if p.Cache != nil && x["prompt_cache_breakpoint"] == nil {
		bp := map[string]string{}
		if p.Cache.TTL != "" {
			bp["ttl"] = p.Cache.TTL
		}
		b.Set("prompt_cache_breakpoint", bp)
	}
	b.Merge(x)
	return b.Bytes(), nil
}

// item renders a part that is an item of its own; nil drops it.
func (e *encoder) item(path string, p neutral.Part) (json.RawMessage, error) {
	mine := p.Origin == Name
	x := fields(p)
	id := ""
	if mine {
		id = p.ID
	}
	var b wirejson.Builder
	switch p.Type {
	case neutral.PartToolCall:
		tc := p.ToolCall
		typ := rawString(x["type"])
		switch {
		case tc.Freeform:
			typ = "custom_tool_call"
		case typ == "":
			typ = "function_call"
		}
		b.Set("type", typ)
		if id == "" && e.resp {
			id = fmt.Sprintf("fc_%d", e.n)
		}
		if id != "" {
			b.Set("id", id)
		}
		b.Set("call_id", tc.ID)
		if tc.Namespace != "" && typ != "computer_call" {
			b.Set("namespace", tc.Namespace)
		}
		switch typ {
		case "custom_tool_call":
			b.Set("name", tc.Name)
			in := tc.Input
			if in == "" {
				in = string(tc.Arguments) // deltas of a call still streaming
			}
			b.Set("input", in)
		case "computer_call":
			var args map[string]json.RawMessage
			if len(tc.Arguments) > 0 {
				if err := json.Unmarshal(tc.Arguments, &args); err != nil {
					return nil, fmt.Errorf("%s: computer call arguments: %w", path, err)
				}
			}
			for _, k := range sortedKeys(args) {
				b.Set(k, args[k])
			}
		default:
			b.Set("name", tc.Name)
			if x["arguments"] == nil {
				args := tc.Arguments
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				if !json.Valid(args) {
					return nil, fmt.Errorf("%s: tool call arguments are not JSON", path)
				}
				b.Set("arguments", string(args))
			}
		}
		if e.resp && !mine {
			b.Set("status", "completed")
		}
	case neutral.PartToolResult:
		tr := p.ToolResult
		typ := rawString(x["type"])
		switch {
		case typ != "":
		case e.freeform[tr.CallID]:
			typ = "custom_tool_call_output"
		default:
			typ = "function_call_output"
		}
		b.Set("type", typ)
		if id != "" {
			b.Set("id", id)
		}
		b.Set("call_id", tr.CallID)
		if tr.Namespace != "" && typ == "function_call_output" {
			b.Set("namespace", tr.Namespace)
		}
		if typ == "computer_call_output" {
			var img *neutral.Part
			for i := range tr.Content {
				if tr.Content[i].Type == neutral.PartImage && tr.Content[i].Media != nil {
					img = &tr.Content[i]
					break
				}
			}
			if img == nil {
				return nil, fmt.Errorf("%s: a computer call output needs a screenshot", path)
			}
			if wire.ForeignFile(*img, Name) {
				return nil, nil // CheckRequest reports it
			}
			var ob wirejson.Builder
			ob.Set("type", "computer_screenshot")
			switch {
			case img.Media.Data != nil:
				ob.Set("image_url", dataURL(img.Media.MIMEType, img.Media.Data))
			case img.Media.URL != "":
				ob.Set("image_url", img.Media.URL)
			}
			if img.Media.FileID != "" {
				ob.Set("file_id", img.Media.FileID)
			}
			ob.Merge(fields(*img))
			b.Set("output", &ob)
		} else {
			out, err := e.toolOutput(path+".tool_result.content", tr.Content)
			if err != nil {
				return nil, err
			}
			b.Set("output", out)
		}
	case neutral.PartReasoning:
		if p.Reasoning == nil {
			return nil, nil
		}
		if !mine && (!e.resp || p.Reasoning.Text == "") {
			return nil, nil // only its own reasoning items go back
		}
		b.Set("type", "reasoning")
		if id == "" {
			id = fmt.Sprintf("rs_%d", e.n)
		}
		b.Set("id", id)
		if x["summary"] == nil {
			sums := []map[string]string{}
			if p.Reasoning.Text != "" {
				sums = append(sums, map[string]string{"type": "summary_text", "text": p.Reasoning.Text})
			}
			b.Set("summary", sums)
		}
		if mine && p.Reasoning.Encrypted != "" {
			b.Set("encrypted_content", p.Reasoning.Encrypted)
		}
	case neutral.PartServerToolCall:
		if !mine {
			return nil, nil // only its own built-in tool calls go back
		}
		b.Set("type", rawString(x["type"]))
		b.Set("id", p.ServerToolCall.ID)
		var in map[string]json.RawMessage
		if len(p.ServerToolCall.Input) > 0 {
			if err := json.Unmarshal(p.ServerToolCall.Input, &in); err != nil {
				return nil, fmt.Errorf("%s: built-in tool call input: %w", path, err)
			}
		}
		for _, k := range sortedKeys(in) {
			b.Set(k, in[k])
		}
	case neutral.PartServerToolResult:
		return nil, nil // part of its call item
	case neutral.PartOpaque:
		if !mine {
			return nil, nil // only its own items go back
		}
		e.n++
		return p.Raw, nil
	default:
		return nil, fmt.Errorf("%s: unknown part type %q", path, p.Type)
	}
	b.Merge(x)
	e.n++
	return b.Bytes(), nil
}

// toolOutput renders a tool result's content: a string when it is one plain text.
func (e *encoder) toolOutput(path string, ps []neutral.Part) (any, error) {
	if len(ps) == 0 {
		return "", nil
	}
	if len(ps) == 1 && ps[0].Type == neutral.PartText && plain(ps[0]) {
		return ps[0].Text, nil
	}
	out := []json.RawMessage{}
	for i, p := range ps {
		pp := fmt.Sprintf("%s[%d]", path, i)
		if !isContent(p) || !contentOK(p, "user") {
			continue // a tool output holds text, images and files only
		}
		c, err := e.contentPart(pp, p, "user")
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}
