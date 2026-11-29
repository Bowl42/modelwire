package generatecontent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// dataKeys are the members of the Part data union; a part with none of them is kept opaque.
var dataKeys = []string{"text", "inlineData", "fileData", "functionCall", "functionResponse",
	"executableCode", "codeExecutionResult", "toolCall", "toolResponse"}

// ---------------------------------------------------------------- decode

func decodeParts(raws []json.RawMessage) ([]neutral.Part, error) {
	out := make([]neutral.Part, 0, len(raws))
	for i, raw := range raws {
		p, err := decodePart(raw)
		if err != nil {
			return nil, fmt.Errorf("parts[%d]: %w", i, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// decodePart reads one Part. Fields of the part, or of its data object, that the neutral form does not
// model stay in Extra: the part's own under their names, a data object's under the data key.
func decodePart(raw json.RawMessage) (neutral.Part, error) {
	o, err := parse(raw)
	if err != nil {
		return neutral.Part{}, err
	}
	kind := ""
	for _, k := range dataKeys {
		if _, ok := o[k]; ok {
			if kind != "" {
				kind = "" // two data members: not a shape this package knows
				break
			}
			kind = k
		}
	}
	if kind == "" {
		return neutral.Part{Type: neutral.PartOpaque, Origin: Name, Raw: append(json.RawMessage(nil), raw...)}, nil
	}
	p := neutral.Part{}
	extra := map[string]json.RawMessage{}
	sig := o.String("thoughtSignature")
	thought := false
	if v, ok := o["thought"]; ok && string(bytes.TrimSpace(v)) == "true" {
		thought = true
		delete(o, "thought")
	}
	switch kind {
	case "text":
		text := o.String("text")
		if thought {
			p.Type, p.Origin = neutral.PartReasoning, Name
			p.Reasoning = &neutral.Reasoning{Text: text, Summary: true}
			thought = false
		} else {
			p.Type, p.Text = neutral.PartText, text
		}
	case "inlineData", "fileData":
		m, rem, err := decodeMedia(kind, o[kind])
		if err != nil {
			return p, fmt.Errorf("%s: %w", kind, err)
		}
		delete(o, kind)
		if rem != nil {
			extra[kind] = rem
		}
		p.Type, p.Media = mediaType(m.MIMEType), m
		if m.FileID != "" {
			p.Origin = Name
		}
		if lvl, ok := mediaLevel(o["mediaResolution"]); ok {
			m.Detail = lvl
			delete(o, "mediaResolution")
		}
	case "functionCall":
		fc, err := parse(o[kind])
		if err != nil {
			return p, fmt.Errorf("functionCall: %w", err)
		}
		delete(o, kind)
		tc := &neutral.ToolCall{ID: fc.String("id"), Name: fc.String("name")}
		tc.Arguments, _ = fc.TakeRaw("args")
		p.Type, p.ToolCall, p.Origin = neutral.PartToolCall, tc, Name
		if r := rest(fc); r != nil {
			extra[kind] = r
		}
	case "functionResponse":
		tr, rem, err := decodeFunctionResponse(o[kind])
		if err != nil {
			return p, fmt.Errorf("functionResponse: %w", err)
		}
		delete(o, kind)
		p.Type, p.ToolResult = neutral.PartToolResult, tr
		if rem != nil {
			extra[kind] = rem
		}
	case "executableCode", "toolCall":
		body, _ := o.TakeRaw(kind)
		var head struct {
			ID       string `json:"id"`
			ToolType string `json:"toolType"`
		}
		_ = json.Unmarshal(body, &head)
		name := builtinName("codeExecution")
		if kind == "toolCall" {
			name = serverToolName(head.ToolType)
		}
		p.Type, p.Origin = neutral.PartServerToolCall, Name
		p.ServerToolCall = &neutral.ServerToolCall{ID: head.ID, Name: name, Input: body}
	case "codeExecutionResult", "toolResponse":
		body, _ := o.TakeRaw(kind)
		var head struct {
			ID       string `json:"id"`
			ToolType string `json:"toolType"`
			Outcome  string `json:"outcome"`
		}
		_ = json.Unmarshal(body, &head)
		name := builtinName("codeExecution")
		if kind == "toolResponse" {
			name = serverToolName(head.ToolType)
		}
		p.Type, p.Origin = neutral.PartServerToolResult, Name
		p.ServerToolResult = &neutral.ServerToolResult{CallID: head.ID, Name: name, Type: kind, Content: body,
			IsError: kind == "codeExecutionResult" && head.Outcome != "OUTCOME_OK"}
	}
	if thought {
		o["thought"] = json.RawMessage("true")
	}
	if sig != "" {
		p.Signature, p.Origin = sig, Name
	}
	for k, v := range o {
		extra[k] = v
	}
	if len(extra) > 0 {
		p.Extra = neutral.Extra{Name: extra}
	}
	return p, nil
}

// decodeMedia reads a Blob or FileData; rem holds its fields the neutral form does not model.
func decodeMedia(kind string, raw json.RawMessage) (*neutral.Media, json.RawMessage, error) {
	b, err := parse(raw)
	if err != nil {
		return nil, nil, err
	}
	m := &neutral.Media{MIMEType: b.String("mimeType"), Filename: b.String("displayName")}
	if kind == "inlineData" {
		s := b.String("data")
		d, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			if d, err = base64.URLEncoding.DecodeString(s); err != nil {
				return nil, nil, fmt.Errorf("data: %w", err)
			}
		}
		if d == nil {
			d = []byte{}
		}
		m.Data = d
	} else if u := b.String("fileUri"); filesAPI(u) {
		m.FileID = u // a file this API stored: valid only here
	} else {
		m.URL = u
	}
	return m, rest(b), nil
}

// filesAPI reports whether a URI names a file the Files API stored
// (https://generativelanguage.googleapis.com/v1beta/files/{id}), as opposed to a public URL or a
// Cloud Storage URI.
func filesAPI(uri string) bool {
	rest, ok := strings.CutPrefix(uri, "https://generativelanguage.googleapis.com/")
	return ok && strings.Contains("/"+rest, "/files/")
}

// mediaType is the neutral part type of a MIME type.
func mediaType(mime string) neutral.PartType {
	switch {
	case strings.HasPrefix(mime, "image/"):
		return neutral.PartImage
	case strings.HasPrefix(mime, "audio/"):
		return neutral.PartAudio
	case strings.HasPrefix(mime, "video/"):
		return neutral.PartVideo
	case mime == "application/pdf" || strings.HasPrefix(mime, "text/"):
		return neutral.PartDocument
	}
	return neutral.PartFile
}

const mediaPrefix = "MEDIA_RESOLUTION_"

// mediaLevel reads a part's mediaResolution {level: MEDIA_RESOLUTION_HIGH} as a detail name (high).
func mediaLevel(raw json.RawMessage) (string, bool) {
	if raw == nil {
		return "", false
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil || len(m) != 1 || !strings.HasPrefix(m["level"], mediaPrefix) {
		return "", false
	}
	l := strings.ToLower(strings.TrimPrefix(m["level"], mediaPrefix))
	if l == "unspecified" {
		return "", false
	}
	return l, true
}

// decodeFunctionResponse reads a functionResponse: its response object becomes the result's first
// part, as JSON text, and its media parts follow.
func decodeFunctionResponse(raw json.RawMessage) (*neutral.ToolResult, json.RawMessage, error) {
	fr, err := parse(raw)
	if err != nil {
		return nil, nil, err
	}
	tr := &neutral.ToolResult{CallID: fr.String("id"), Name: fr.String("name")}
	if resp, ok := fr.TakeRaw("response"); ok && !(fr["parts"] != nil && wirejson.Equal(resp, []byte("{}"))) {
		// an empty response beside media parts is the encoder's for a result of media alone
		tr.Content = append(tr.Content, neutral.Part{Type: neutral.PartText, Text: string(resp)})
		var m map[string]json.RawMessage
		if json.Unmarshal(resp, &m) == nil && len(m) == 1 && m["error"] != nil {
			tr.IsError = true
		}
	}
	if rawParts, ok := fr["parts"]; ok {
		var list []json.RawMessage
		if err := json.Unmarshal(rawParts, &list); err != nil {
			return nil, nil, fmt.Errorf("parts: %w", err)
		}
		var media []neutral.Part
		clean := true
		for _, r := range list {
			po, err := parse(r)
			if err != nil {
				return nil, nil, err
			}
			kind := ""
			for _, k := range []string{"inlineData", "fileData"} {
				if _, ok := po[k]; ok {
					kind = k
				}
			}
			if kind == "" || len(po) != 1 {
				clean = false
				break
			}
			m, rem, err := decodeMedia(kind, po[kind])
			if err != nil {
				return nil, nil, err
			}
			p := neutral.Part{Type: mediaType(m.MIMEType), Media: m}
			if m.FileID != "" {
				p.Origin = Name
			}
			if rem != nil {
				p.Extra = neutral.Extra{Name: {kind: rem}}
			}
			media = append(media, p)
		}
		if clean {
			delete(fr, "parts")
			tr.Content = append(tr.Content, media...)
		}
	}
	return tr, rest(fr), nil
}

// builtinName is the neutral name of a built-in tool key (googleSearch -> web_search), from the registry's
// tool types of this dialect; the key itself when the registry does not know it.
func builtinName(key string) string {
	if n, ok := builtinByKey(key); ok {
		return n
	}
	return key
}

func builtinByKey(key string) (string, bool) {
	t, ok := catalog.Vocabulary().ToolType(Name, key)
	return t.Tool, ok
}

// builtinKey is a built-in tool's key on this dialect: from the model, else the registry's one key for it.
func builtinKey(name string, m *catalog.Model) (string, bool) {
	if m != nil {
		if bt, _, ok := m.Tools.Builtin(name); ok && len(bt.Types) > 0 {
			return bt.Types[len(bt.Types)-1], true
		}
		return "", false
	}
	return catalog.Vocabulary().TypeOf(Name, name)
}

// toolTypeKeys are the Tool keys the server-side ToolCall.toolType values stand for, as the API
// reference describes them (GOOGLE_SEARCH_WEB maps to Tool.google_search, ...).
var toolTypeKeys = map[string]string{
	"GOOGLE_SEARCH_WEB": "googleSearch", "GOOGLE_SEARCH_IMAGE": "googleSearch", "URL_CONTEXT": "urlContext",
	"GOOGLE_MAPS": "googleMaps", "FILE_SEARCH": "fileSearch",
}

func serverToolName(toolType string) string {
	if k, ok := toolTypeKeys[toolType]; ok {
		return builtinName(k)
	}
	return strings.ToLower(toolType)
}

// decodeTools reads the tools list: function declarations become one neutral tool each, a built-in tool
// key a tool with its settings in Config, and keys this package does not know a Raw tool. Keys of one
// Tool object are read in name order.
func decodeTools(raws []json.RawMessage) ([]neutral.Tool, error) {
	var out []neutral.Tool
	for i, raw := range raws {
		o, err := parse(raw)
		if err != nil {
			return nil, fmt.Errorf("tools[%d]: %w", i, err)
		}
		keys := make([]string, 0, len(o))
		for k := range o {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			single := mustJSON(map[string]json.RawMessage{k: o[k]})
			if k == "functionDeclarations" {
				var decls []json.RawMessage
				if err := json.Unmarshal(o[k], &decls); err != nil {
					return nil, fmt.Errorf("tools[%d].functionDeclarations: %w", i, err)
				}
				for j, d := range decls {
					t, err := decodeDeclaration(d)
					if err != nil {
						return nil, fmt.Errorf("tools[%d].functionDeclarations[%d]: %w", i, j, err)
					}
					out = append(out, t)
				}
				continue
			}
			if n, ok := builtinByKey(k); ok {
				out = append(out, neutral.Tool{Builtin: n, Config: map[string]json.RawMessage{Name: single}})
				continue
			}
			out = append(out, neutral.Tool{Raw: map[string]json.RawMessage{Name: single}})
		}
	}
	return out, nil
}

func decodeDeclaration(raw json.RawMessage) (neutral.Tool, error) {
	o, err := parse(raw)
	if err != nil {
		return neutral.Tool{}, err
	}
	t := neutral.Tool{Name: o.String("name"), Description: o.String("description")}
	if s, ok := o.TakeRaw("parametersJsonSchema"); ok {
		t.Parameters = s
	} else if s, ok := o["parameters"]; ok {
		// the OpenAPI-subset schema: the neutral form carries it, and Extra keeps which field it came in
		t.Parameters = s
	}
	if r := o.Rest(); r != nil {
		t.Extra = neutral.Extra{Name: r}
	}
	return t, nil
}

// ---------------------------------------------------------------- encode

// encoder renders neutral values as wire JSON, as they are: what it cannot render it skips, and
// CheckRequest (a request) or checkParts (a response) reports.
type encoder struct {
	model *catalog.Model
	// freeform holds the ids of freeform calls, which are not rendered, nor their results
	freeform map[string]bool
	// response is set while rendering a response: reasoning text of another API is then shown as
	// thought parts instead of skipped.
	response bool
}

func (e *encoder) parts(path string, ps []neutral.Part) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	for i, p := range ps {
		b, err := e.part(fmt.Sprintf("%s[%d]", path, i), p)
		if err != nil {
			return nil, err
		}
		if b != nil {
			out = append(out, b)
		}
	}
	return out, nil
}

// part renders one part; nil drops it.
func (e *encoder) part(path string, p neutral.Part) (json.RawMessage, error) {
	mine := p.Origin == Name
	ex := copyMap(p.Extra.Of(Name))
	var b obj
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal:
		b.set("text", p.Text)
	case neutral.PartReasoning:
		if p.Reasoning == nil || !mine && !(e.response && p.Reasoning.Text != "") {
			return nil, nil
		}
		b.set("text", p.Reasoning.Text)
		b.set("thought", true)
	case neutral.PartImage, neutral.PartAudio, neutral.PartVideo, neutral.PartDocument, neutral.PartFile:
		key, inner, err := e.media(path, p, ex)
		if err != nil || key == "" {
			return nil, err
		}
		b.set(key, inner)
		if lvl, ok := mediaWire(p.Media.Detail); ok {
			b.set("mediaResolution", map[string]string{"level": lvl})
		}
	case neutral.PartToolCall:
		tc := p.ToolCall
		if tc.Freeform {
			return nil, nil
		}
		var fc obj
		if tc.ID != "" {
			fc.set("id", tc.ID)
		}
		fc.set("name", tc.Name)
		if len(tc.Arguments) > 0 {
			if !json.Valid(tc.Arguments) {
				return nil, fmt.Errorf("%s: tool call arguments are not JSON", path)
			}
			fc.set("args", tc.Arguments)
		}
		fc.merge(takeRem(ex, "functionCall"))
		b.set("functionCall", &fc)
	case neutral.PartToolResult:
		if id := p.ToolResult.CallID; id != "" && e.freeform[id] {
			return nil, nil
		}
		fr, err := e.functionResponse(path, p.ToolResult, takeRem(ex, "functionResponse"))
		if err != nil {
			return nil, err
		}
		b.set("functionResponse", fr)
	case neutral.PartServerToolCall:
		if !mine {
			return nil, nil
		}
		key := "executableCode"
		var head map[string]json.RawMessage
		if json.Unmarshal(p.ServerToolCall.Input, &head) == nil && head["toolType"] != nil {
			key = "toolCall"
		}
		in := p.ServerToolCall.Input
		if len(in) == 0 {
			in = json.RawMessage(`{}`)
		}
		b.set(key, in)
	case neutral.PartServerToolResult:
		if !mine {
			return nil, nil
		}
		c := p.ServerToolResult.Content
		if len(c) == 0 {
			c = json.RawMessage(`{}`)
		}
		b.set(p.ServerToolResult.Type, c)
	case neutral.PartOpaque:
		if !mine {
			return nil, nil
		}
		return p.Raw, nil
	default:
		return nil, fmt.Errorf("%s: unknown part type %q", path, p.Type)
	}
	if mine && p.Signature != "" {
		b.set("thoughtSignature", p.Signature)
	}
	b.merge(rest(wirejson.Object(ex)))
	return b.bytes(), nil
}

// media renders a part's media as inlineData (bytes) or fileData (a URI); key "" drops the part.
func (e *encoder) media(path string, p neutral.Part, ex map[string]json.RawMessage) (string, *obj, error) {
	m := p.Media
	if m == nil {
		return "", nil, fmt.Errorf("%s: %s part without media", path, p.Type)
	}
	if wire.ForeignFile(p, Name) {
		return "", nil, nil
	}
	var in obj
	key := ""
	switch {
	case m.Data != nil:
		if m.MIMEType == "" {
			return "", nil, fmt.Errorf("%s: inline %s without a MIME type", path, p.Type)
		}
		key = "inlineData"
		in.set("mimeType", m.MIMEType)
		in.set("data", base64.StdEncoding.EncodeToString(m.Data))
	case m.URL != "":
		key = "fileData"
		mime := m.MIMEType
		if mime == "" && p.Type == neutral.PartDocument && p.Origin != Name {
			mime = "application/pdf" // a document of unstated type, as other dialects pass PDFs
		}
		if mime != "" {
			in.set("mimeType", mime)
		}
		in.set("fileUri", m.URL)
	case m.FileID != "":
		// a Files API URI this API issued, or the caller's own reference
		key = "fileData"
		if m.MIMEType != "" {
			in.set("mimeType", m.MIMEType)
		}
		in.set("fileUri", m.FileID)
	default:
		return "", nil, fmt.Errorf("%s: %s without data, URL or file id", path, p.Type)
	}
	if m.Filename != "" {
		in.set("displayName", m.Filename)
	}
	in.merge(takeRem(ex, key))
	return key, &in, nil
}

func mediaWire(detail string) (string, bool) {
	switch detail {
	case "low", "medium", "high", "ultra_high":
		return mediaPrefix + strings.ToUpper(detail), true
	}
	return "", false
}

// functionResponse renders a tool result. The response object is the result's text when that is one
// JSON object; other text goes under "result" ("error" for a failed call). Media go in parts.
func (e *encoder) functionResponse(path string, tr *neutral.ToolResult, rem json.RawMessage) (*obj, error) {
	var fr obj
	if tr.CallID != "" {
		fr.set("id", tr.CallID)
	}
	if tr.Name == "" {
		return nil, fmt.Errorf("%s: a function response needs the function's name, and no earlier call has id %q", path, tr.CallID)
	}
	fr.set("name", tr.Name)
	var texts []string
	var media []json.RawMessage
	for i, c := range tr.Content {
		cp := fmt.Sprintf("%s.tool_result.content[%d]", path, i)
		switch c.Type {
		case neutral.PartText, neutral.PartRefusal:
			texts = append(texts, c.Text)
		case neutral.PartImage, neutral.PartAudio, neutral.PartVideo, neutral.PartDocument, neutral.PartFile:
			key, inner, err := e.media(cp, c, copyMap(c.Extra.Of(Name)))
			if err != nil {
				return nil, err
			}
			if key != "" {
				media = append(media, mustJSON(map[string]any{key: inner}))
			}
		}
	}
	var resp json.RawMessage
	switch {
	case len(texts) == 1 && isObject(json.RawMessage(texts[0])) && json.Valid([]byte(texts[0])):
		resp = json.RawMessage(texts[0])
	case len(texts) > 0:
		key := "result"
		if tr.IsError {
			key = "error"
		}
		resp = mustJSON(map[string]string{key: strings.Join(texts, "\n")})
	case tr.IsError:
		resp = json.RawMessage(`{"error":"the tool failed"}`)
	default:
		resp = json.RawMessage(`{}`)
	}
	fr.set("response", resp)
	if len(media) > 0 {
		fr.set("parts", media)
	}
	fr.merge(rem)
	return &fr, nil
}

// tools renders the tool list: all function declarations in one Tool, where the first of them is, and
// each built-in tool in its own.
func (e *encoder) tools(ts []neutral.Tool) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	var decls []json.RawMessage
	declAt := -1
	for i, t := range ts {
		path := fmt.Sprintf("tools[%d]", i)
		if raw, ok := t.Raw[Name]; ok {
			out = append(out, raw)
			continue
		} else if t.Raw != nil || t.Freeform {
			continue // CheckRequest reports it
		}
		if t.Builtin != "" {
			if cfg, ok := t.Config[Name]; ok {
				out = append(out, cfg)
				continue
			}
			key, ok := builtinKey(t.Builtin, e.model)
			if !ok {
				continue // CheckRequest reports it
			}
			out = append(out, mustJSON(map[string]json.RawMessage{key: json.RawMessage(`{}`)}))
			continue
		}
		d, err := e.declaration(path, t)
		if err != nil {
			return nil, err
		}
		if declAt < 0 {
			declAt = len(out)
			out = append(out, nil)
		}
		decls = append(decls, d)
	}
	if declAt >= 0 {
		out[declAt] = mustJSON(map[string]any{"functionDeclarations": decls})
	}
	return out, nil
}

func (e *encoder) declaration(path string, t neutral.Tool) (json.RawMessage, error) {
	ex := copyMap(t.Extra.Of(Name))
	var b obj
	b.set("name", t.Name)
	if t.Description != "" {
		b.set("description", t.Description)
	}
	if len(t.Parameters) > 0 {
		if old, ok := ex["parameters"]; ok && jsonEqual(old, t.Parameters) {
			b.set("parameters", old)
		} else {
			if !json.Valid(t.Parameters) {
				return nil, fmt.Errorf("%s: parameters are not JSON", path)
			}
			b.set("parametersJsonSchema", t.Parameters)
		}
		delete(ex, "parameters")
	}
	b.merge(rest(wirejson.Object(ex)))
	return b.bytes(), nil
}
