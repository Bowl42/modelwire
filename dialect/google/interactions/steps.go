package interactions

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// stepKey, in the Extra of a model_output step's first part, holds the step's own fields this package
// does not model (see the package comment).
const stepKey = "$step"

// stepGroup is the Group of the parts of the n-th step; an opaque part that is a whole step has the
// group with wholeStep appended, which tells it from an opaque content block.
func stepGroup(n int) string { return fmt.Sprintf("s%d", n) }

const wholeStep = ".step"

// contentTypes are the content block types and the parts they become.
var contentTypes = map[string]neutral.PartType{
	"text": neutral.PartText, "image": neutral.PartImage, "audio": neutral.PartAudio,
	"video": neutral.PartVideo, "document": neutral.PartDocument,
}

// ---------------------------------------------------------------- decode

// decodeContentList reads a list of content blocks, or the short forms: a string, one block.
func decodeContentList(raw json.RawMessage) ([]neutral.Part, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []neutral.Part{{Type: neutral.PartText, Text: s}}, nil
	}
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] == '{' {
		p, err := decodeContent(raw)
		if err != nil {
			return nil, err
		}
		return []neutral.Part{p}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("content: %w", err)
	}
	out := make([]neutral.Part, 0, len(items))
	for i, it := range items {
		p, err := decodeContent(it)
		if err != nil {
			return nil, fmt.Errorf("content[%d]: %w", i, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// decodeContent reads one content block; a block of a type this package does not model is opaque.
func decodeContent(raw json.RawMessage) (neutral.Part, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Part{}, err
	}
	typ := peekString(o, "type")
	pt, ok := contentTypes[typ]
	if !ok {
		return neutral.Part{Type: neutral.PartOpaque, Origin: Name, Raw: append(json.RawMessage(nil), raw...)}, nil
	}
	delete(o, "type")
	p := neutral.Part{Type: pt}
	if typ == "text" {
		p.Text, p.Origin = o.String("text"), Name // the dialect's own text, whose annotations are its own
		if ar, ok := o["annotations"]; ok {
			var list []json.RawMessage
			if json.Unmarshal(ar, &list) == nil && len(list) > 0 {
				delete(o, "annotations")
				for _, a := range list {
					p.Citations = append(p.Citations, decodeAnnotation(a))
				}
			}
		}
	} else {
		m := &neutral.Media{MIMEType: takeNonEmpty(o, "mime_type"), URL: takeNonEmpty(o, "uri"),
			Detail: takeNonEmpty(o, "resolution")}
		if isFilesURI(m.URL) {
			// a file the Files API stored: valid only on this publisher's APIs
			m.FileID, m.URL, p.Origin = m.URL, "", Name
		}
		if data := takeNonEmpty(o, "data"); data != "" {
			b, err := base64.StdEncoding.DecodeString(data)
			if err != nil {
				return p, fmt.Errorf("%s data: %w", typ, err)
			}
			m.Data = b
		}
		p.Media = m
	}
	if rest := o.Rest(); rest != nil {
		p.Extra = neutral.Extra{Name: rest}
	}
	return p, nil
}

// isFilesURI reports whether a uri names a file the Gemini Files API stored
// (https://generativelanguage.googleapis.com/v1beta/files/FILE_ID in the docs).
func isFilesURI(u string) bool {
	rest, ok := strings.CutPrefix(u, "https://generativelanguage.googleapis.com/")
	if !ok {
		return false
	}
	_, file, ok := strings.Cut(rest, "/files/")
	return ok && file != "" && !strings.Contains(file, "/")
}

// decodeAnnotation reads a text annotation. Its start and end index bytes of the text.
func decodeAnnotation(raw json.RawMessage) neutral.Citation {
	var a struct {
		Type        string `json:"type"`
		URL         string `json:"url"`
		Title       string `json:"title"`
		Name        string `json:"name"`
		DocumentURI string `json:"document_uri"`
		FileName    string `json:"file_name"`
		Start       *int   `json:"start_index"`
		End         *int   `json:"end_index"`
	}
	_ = json.Unmarshal(raw, &a)
	c := neutral.Citation{Start: a.Start, End: a.End, Raw: append(json.RawMessage(nil), raw...)}
	switch a.Type {
	case "url_citation":
		c.Type, c.URL, c.Title = "url", a.URL, a.Title
	case "place_citation":
		c.Type, c.URL, c.Title = "url", a.URL, a.Name
	case "file_citation":
		c.Type, c.URL, c.Title = "file", a.DocumentURI, a.FileName
	default:
		c.Type = a.Type // speech_metadata, word_info: annotations rather than sources
	}
	return c
}

// decodeStep reads one step: its type, the role of the turn it belongs to, its parts, and, for a
// user_input step, its own unmodeled fields. group is the Group its parts get; inResponse reads the
// steps of an interaction, where input steps are kept opaque.
func decodeStep(raw json.RawMessage, group string, inResponse bool) (typ string, role neutral.Role, parts []neutral.Part, mextra map[string]json.RawMessage, err error) {
	defer func() {
		for i := range parts {
			if parts[i].Group == "" {
				parts[i].Group = group
			}
		}
	}()
	o, err := wirejson.Parse(raw)
	if err != nil {
		return "", "", nil, nil, err
	}
	typ = peekString(o, "type")
	opaque := neutral.Part{Type: neutral.PartOpaque, Origin: Name, Raw: append(json.RawMessage(nil), raw...),
		Group: group + wholeStep}
	assistant := neutral.RoleAssistant
	p := neutral.Part{}
	switch {
	case typ == "user_input" && !inResponse:
		delete(o, "type")
		parts := []neutral.Part{}
		if c, ok := o.TakeRaw("content"); ok {
			if parts, err = decodeContentList(c); err != nil {
				return typ, "", nil, nil, err
			}
		}
		return typ, neutral.RoleUser, parts, o.Rest(), nil
	case typ == "model_output":
		delete(o, "type")
		c, ok := o.TakeRaw("content")
		if !ok {
			return typ, assistant, []neutral.Part{opaque}, nil, nil
		}
		parts, err := decodeContentList(c)
		if err != nil {
			return typ, "", nil, nil, err
		}
		if len(parts) == 0 {
			return typ, assistant, []neutral.Part{opaque}, nil, nil
		}
		if rest := o.Rest(); rest != nil {
			parts[0].Extra.Set(Name, stepKey, mustJSON(rest))
		}
		return typ, assistant, parts, nil, nil
	case typ == "thought":
		delete(o, "type")
		p = neutral.Part{Type: neutral.PartReasoning, Origin: Name, Reasoning: &neutral.Reasoning{},
			Signature: takeNonEmpty(o, "signature")}
		if s, ok := o["summary"]; ok {
			text := summaryText(s)
			p.Reasoning.Text, p.Reasoning.Summary = text, text != ""
			if wirejson.Equal(s, renderSummary(text)) {
				delete(o, "summary")
			}
		}
	case typ == "function_call":
		delete(o, "type")
		tc := &neutral.ToolCall{ID: takeNonEmpty(o, "id"), Name: o.String("name")}
		tc.Arguments, _ = o.TakeRaw("arguments")
		p = neutral.Part{Type: neutral.PartToolCall, ToolCall: tc, Signature: takeNonEmpty(o, "signature")}
		if p.Signature != "" {
			p.Origin = Name
		}
	case typ == "function_result" && !inResponse:
		delete(o, "type")
		tr := &neutral.ToolResult{CallID: takeNonEmpty(o, "call_id"), Name: takeNonEmpty(o, "name"), IsError: takeTrue(o, "is_error")}
		if r, ok := o["result"]; ok {
			if tr.Content, err = decodeResult(r); err != nil {
				return typ, "", nil, nil, fmt.Errorf("result: %w", err)
			}
			if rendered, err := (&encoder{}).result("", tr.Content, nil); err == nil && wirejson.Equal(r, rendered) {
				delete(o, "result")
			}
		}
		p = neutral.Part{Type: neutral.PartToolResult, ToolResult: tr}
		if rest := o.Rest(); rest != nil {
			p.Extra = neutral.Extra{Name: rest}
		}
		return typ, neutral.RoleTool, []neutral.Part{p}, nil, nil
	case strings.HasSuffix(typ, "_call") && typ != "function_call":
		delete(o, "type")
		sc := &neutral.ServerToolCall{ID: takeNonEmpty(o, "id"), Name: toolOfStep(typ)}
		sc.Input, _ = o.TakeRaw("arguments")
		p = neutral.Part{Type: neutral.PartServerToolCall, Origin: Name, ServerToolCall: sc, Signature: takeNonEmpty(o, "signature")}
	case strings.HasSuffix(typ, "_result") && typ != "function_result":
		delete(o, "type")
		sr := &neutral.ServerToolResult{CallID: takeNonEmpty(o, "call_id"), Name: toolOfStep(typ), Type: typ,
			IsError: takeTrue(o, "is_error")}
		sr.Content, _ = o.TakeRaw("result")
		p = neutral.Part{Type: neutral.PartServerToolResult, Origin: Name, ServerToolResult: sr, Signature: takeNonEmpty(o, "signature")}
	default:
		return typ, assistant, []neutral.Part{opaque}, nil, nil
	}
	if rest := o.Rest(); rest != nil {
		p.Extra = neutral.Extra{Name: rest}
	}
	return typ, assistant, []neutral.Part{p}, nil, nil
}

// summaryText joins the text of a thought summary's blocks.
func summaryText(raw json.RawMessage) string {
	var items []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &items)
	var b strings.Builder
	for _, it := range items {
		if it.Type == "text" {
			b.WriteString(it.Text)
		}
	}
	return b.String()
}

// renderSummary is the summary the encoder writes for a reasoning text; nil for none.
func renderSummary(text string) json.RawMessage {
	if text == "" {
		return nil
	}
	return mustJSON([]json.RawMessage{textBlock(text)})
}

// decodeResult reads a function result: text and image blocks, a string, or a JSON object (which becomes
// one text part holding the object).
func decodeResult(raw json.RawMessage) ([]neutral.Part, error) {
	t := bytes.TrimSpace(raw)
	if len(t) > 0 && (t[0] == '"' || t[0] == '[') {
		return decodeContentList(raw)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, err
	}
	return []neutral.Part{{Type: neutral.PartText, Text: buf.String()}}, nil
}

// ---------------------------------------------------------------- encode

// encoder renders parts as steps and content blocks, as they are: what it cannot render it skips, and
// CheckRequest (a request) or checkParts (a response) reports.
type encoder struct{}

// isContent reports whether a part is a content block rather than a step of its own.
func isContent(p neutral.Part) bool {
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal, neutral.PartImage, neutral.PartAudio, neutral.PartVideo,
		neutral.PartDocument, neutral.PartFile:
		return true
	case neutral.PartOpaque:
		return !strings.HasSuffix(p.Group, wholeStep)
	}
	return false
}

// content renders a content part as a block; nil skips it (CheckRequest reports it).
func (e *encoder) content(path string, p neutral.Part) (json.RawMessage, error) {
	mine := p.Origin == Name
	var b wirejson.Builder
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal:
		b.Set("type", "text")
		b.Set("text", p.Text)
		if mine && len(p.Citations) > 0 {
			var raws []json.RawMessage
			for _, c := range p.Citations {
				if c.Raw != nil {
					raws = append(raws, c.Raw)
				}
			}
			if raws != nil {
				b.Set("annotations", raws)
			}
		}
	case neutral.PartImage, neutral.PartAudio, neutral.PartVideo, neutral.PartDocument, neutral.PartFile:
		typ := string(p.Type)
		if p.Type == neutral.PartFile {
			typ = "document"
		}
		m := p.Media
		if m == nil {
			return nil, fmt.Errorf("%s: %s part without media", path, p.Type)
		}
		if wire.ForeignFile(p, Name) {
			return nil, nil
		}
		if m.Data == nil && m.URL == "" && m.FileID == "" {
			return nil, fmt.Errorf("%s: %s without data or uri", path, p.Type)
		}
		b.Set("type", typ)
		if m.Data != nil {
			b.Set("data", base64.StdEncoding.EncodeToString(m.Data))
		}
		if m.URL != "" {
			b.Set("uri", m.URL)
		} else if m.FileID != "" {
			b.Set("uri", m.FileID) // the Files API names a file by its uri
		}
		if m.MIMEType != "" {
			b.Set("mime_type", m.MIMEType)
		}
		if m.Detail != "" {
			b.Set("resolution", m.Detail)
		}
	case neutral.PartOpaque:
		if !mine {
			return nil, nil
		}
		return p.Raw, nil
	default:
		return nil, fmt.Errorf("%s: a %s part is not a content block", path, p.Type)
	}
	b.Merge(without(p.Extra.Of(Name), stepKey))
	return b.Bytes(), nil
}

// input renders the conversation: one user turn as a string or a list of blocks, anything else as steps.
func (e *encoder) input(ms []neutral.Message) (json.RawMessage, error) {
	if len(ms) == 0 {
		return nil, nil
	}
	if m := ms[0]; len(ms) == 1 && m.Role == neutral.RoleUser && m.Extra.Of(Name) == nil && len(m.Parts) > 0 {
		short := true
		for _, p := range m.Parts {
			short = short && isContent(p)
		}
		if short {
			if p := m.Parts[0]; len(m.Parts) == 1 && p.Type == neutral.PartText && len(p.Citations) == 0 && p.Extra.Of(Name) == nil {
				return json.Marshal(p.Text)
			}
			items := []json.RawMessage{}
			for i, p := range m.Parts {
				c, err := e.content(fmt.Sprintf("messages[0].parts[%d]", i), p)
				if err != nil {
					return nil, err
				}
				if c != nil {
					items = append(items, c)
				}
			}
			return json.Marshal(items)
		}
	}
	steps := []json.RawMessage{}
	for i, m := range ms {
		path := fmt.Sprintf("messages[%d].parts", i)
		switch m.Role {
		case neutral.RoleUser, neutral.RoleTool:
			if err := e.steps(path, m.Parts, "user_input", m.Extra.Of(Name), &steps); err != nil {
				return nil, err
			}
		case neutral.RoleAssistant:
			if err := e.steps(path, m.Parts, "model_output", nil, &steps); err != nil {
				return nil, err
			}
		case neutral.RoleSystem: // CheckRequest reports it
		default:
			return nil, fmt.Errorf("messages[%d]: role %q", i, m.Role)
		}
	}
	return json.Marshal(steps)
}

// steps renders parts as steps: runs of content parts become one runType step (user_input or
// model_output), the others a step each. fields are the first run's own step fields.
func (e *encoder) steps(path string, ps []neutral.Part, runType string, fields map[string]json.RawMessage, out *[]json.RawMessage) error {
	var run []json.RawMessage
	open, group := false, ""
	flush := func() {
		if open && len(run) > 0 {
			var b wirejson.Builder
			b.Set("type", runType)
			b.Set("content", run)
			b.Merge(fields)
			*out = append(*out, b.Bytes())
			fields = nil
		}
		open, run = false, nil
	}
	for i, p := range ps {
		pp := fmt.Sprintf("%s[%d]", path, i)
		mine := p.Origin == Name
		if isContent(p) {
			// parts of another group were another step
			if open && runType == "model_output" && p.Group != "" && p.Group != group {
				flush()
			}
			if !open {
				group = p.Group
			}
			if sf, ok := p.Extra.Of(Name)[stepKey]; ok && runType == "model_output" {
				var f map[string]json.RawMessage
				_ = json.Unmarshal(sf, &f)
				fields = f
			}
			c, err := e.content(pp, p)
			if err != nil {
				return err
			}
			if c != nil {
				open, run = true, append(run, c)
			}
			continue
		}
		flush()
		var b wirejson.Builder
		extra := p.Extra.Of(Name)
		switch p.Type {
		case neutral.PartOpaque: // a whole step
			if !mine {
				continue
			}
			*out = append(*out, p.Raw)
			continue
		case neutral.PartReasoning:
			if !mine || p.Reasoning == nil {
				continue
			}
			b.Set("type", "thought")
			if p.Signature != "" {
				b.Set("signature", p.Signature)
			}
			if s, ok := extra["summary"]; ok && summaryText(s) == p.Reasoning.Text {
				b.Set("summary", s)
			} else if s := renderSummary(p.Reasoning.Text); s != nil {
				b.Set("summary", s)
			}
			extra = without(extra, "summary")
		case neutral.PartToolCall:
			tc := p.ToolCall
			if tc.Freeform {
				continue
			}
			b.Set("type", "function_call")
			if tc.ID != "" {
				b.Set("id", tc.ID)
			}
			b.Set("name", tc.Name)
			args := tc.Arguments
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			if !json.Valid(args) {
				return fmt.Errorf("%s: tool call arguments are not JSON", pp)
			}
			b.Set("arguments", args)
			if p.Signature != "" && mine {
				b.Set("signature", p.Signature)
			}
		case neutral.PartToolResult:
			tr := p.ToolResult
			b.Set("type", "function_result")
			if tr.Name != "" {
				b.Set("name", tr.Name)
			}
			b.Set("call_id", tr.CallID)
			res, err := e.result(pp+".tool_result.content", tr.Content, extra["result"])
			if err != nil {
				return err
			}
			b.Set("result", res)
			if tr.IsError {
				b.Set("is_error", true)
			}
			extra = without(extra, "result")
		case neutral.PartServerToolCall:
			if !mine {
				continue
			}
			sc := p.ServerToolCall
			b.Set("type", stepOfTool(sc.Name, "_call"))
			if sc.ID != "" {
				b.Set("id", sc.ID)
			}
			if len(sc.Input) > 0 {
				b.Set("arguments", sc.Input)
			}
			if p.Signature != "" {
				b.Set("signature", p.Signature)
			}
		case neutral.PartServerToolResult:
			if !mine {
				continue
			}
			sr := p.ServerToolResult
			typ := sr.Type
			if typ == "" {
				typ = stepOfTool(sr.Name, "_result")
			}
			b.Set("type", typ)
			if sr.CallID != "" {
				b.Set("call_id", sr.CallID)
			}
			if sr.Content != nil {
				b.Set("result", sr.Content)
			}
			if sr.IsError {
				b.Set("is_error", true)
			}
			if p.Signature != "" {
				b.Set("signature", p.Signature)
			}
		default:
			return fmt.Errorf("%s: unknown part type %q", pp, p.Type)
		}
		b.Merge(without(extra, stepKey))
		*out = append(*out, b.Bytes())
	}
	flush()
	return nil
}

// result renders a function result: the value it came as while it still says what the content says,
// else the content as text and image blocks.
func (e *encoder) result(path string, content []neutral.Part, kept json.RawMessage) (json.RawMessage, error) {
	if kept != nil {
		if was, err := decodeResult(kept); err == nil {
			a, _ := json.Marshal(was)
			b, _ := json.Marshal(content)
			if bytes.Equal(a, b) {
				return kept, nil
			}
		}
	}
	if len(content) == 0 {
		return json.Marshal("")
	}
	items := []json.RawMessage{}
	for i, p := range content {
		if p.Type != neutral.PartText && p.Type != neutral.PartImage {
			continue // CheckRequest reports it
		}
		c, err := e.content(fmt.Sprintf("%s[%d]", path, i), p)
		if err != nil {
			return nil, err
		}
		if c != nil {
			items = append(items, c)
		}
	}
	return json.Marshal(items)
}
