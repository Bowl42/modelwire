package bedrock

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Converse content blocks are unions: an object with one member naming the kind (text, image,
// toolUse, ...). A cachePoint block marks the end of a cached prefix; it becomes the Cache of the part
// before it. A citationsContent block (CitationsContentBlock,
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_CitationsContentBlock.html, checked
// 2026-11-22: content, the generated text, CitationGeneratedContent objects; citations, Citation objects)
// is a text part of this dialect: its content's text joined, each citation a document Citation with the
// Citation object as its Raw, as the stream's citation deltas give them; it is written back as one. A
// block this package does not model (guardContent, searchResult, ...) becomes an opaque part holding the
// whole block.

// Formats by kind, as the Converse API names them (ImageBlock, DocumentBlock, VideoBlock, AudioBlock),
// with their media types; where several formats share a type, the first is the one sent for it.
var formats = map[string][][2]string{
	"image": {{"png", "image/png"}, {"jpeg", "image/jpeg"}, {"gif", "image/gif"}, {"webp", "image/webp"}},
	"document": {{"pdf", "application/pdf"}, {"csv", "text/csv"}, {"doc", "application/msword"},
		{"docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"xls", "application/vnd.ms-excel"},
		{"xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"html", "text/html"}, {"txt", "text/plain"}, {"md", "text/markdown"}},
	"video": {{"mkv", "video/x-matroska"}, {"mov", "video/quicktime"}, {"mp4", "video/mp4"}, {"webm", "video/webm"},
		{"flv", "video/x-flv"}, {"mpeg", "video/mpeg"}, {"mpg", "video/mpg"}, {"wmv", "video/x-ms-wmv"},
		{"three_gp", "video/3gpp"}},
	"audio": {{"mp3", "audio/mpeg"}, {"opus", "audio/opus"}, {"wav", "audio/wav"}, {"aac", "audio/aac"},
		{"flac", "audio/flac"}, {"mp4", "audio/mp4"}, {"ogg", "audio/ogg"}, {"mkv", "audio/x-matroska"},
		{"mka", "audio/x-matroska"}, {"x-aac", "audio/x-aac"}, {"m4a", "audio/x-m4a"}, {"mpeg", "audio/mpeg"},
		{"mpga", "audio/mpeg"}, {"pcm", "audio/pcm"}, {"webm", "audio/webm"}},
}

var partOfKind = map[string]neutral.PartType{"image": neutral.PartImage, "document": neutral.PartDocument,
	"video": neutral.PartVideo, "audio": neutral.PartAudio}

// mimeOf is the media type of a Converse format.
func mimeOf(kind, format string) (string, bool) {
	for _, f := range formats[kind] {
		if f[0] == format {
			return f[1], true
		}
	}
	return "", false
}

// formatOf is the Converse format of a media type for a kind.
func formatOf(kind, mime string) (string, bool) {
	for _, f := range formats[kind] {
		if strings.EqualFold(f[1], mime) {
			return f[0], true
		}
	}
	if kind == "image" && strings.EqualFold(mime, "image/jpg") {
		return "jpeg", true
	}
	return "", false
}

func opaque(raw json.RawMessage) neutral.Part {
	return neutral.Part{Type: neutral.PartOpaque, Origin: ConverseName, Raw: append(json.RawMessage(nil), raw...)}
}

// decodeBlocks reads a content list (message content, system, tool result content).
func decodeBlocks(raw json.RawMessage) ([]neutral.Part, error) {
	var blocks []json.RawMessage
	if raw != nil && string(raw) != "null" {
		if err := json.Unmarshal(raw, &blocks); err != nil {
			return nil, err
		}
	}
	out := make([]neutral.Part, 0, len(blocks))
	for i, b := range blocks {
		if c, ok := cachePoint(b); ok && len(out) > 0 && out[len(out)-1].Cache == nil && out[len(out)-1].Type != neutral.PartOpaque {
			out[len(out)-1].Cache = c
			continue
		}
		p, err := decodeBlock(b)
		if err != nil {
			return nil, fmt.Errorf("[%d]: %w", i, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// cachePoint reads a cachePoint block this package models: type default and an optional ttl.
func cachePoint(raw json.RawMessage) (*neutral.Cache, bool) {
	var b map[string]json.RawMessage
	if json.Unmarshal(raw, &b) != nil || len(b) != 1 || b["cachePoint"] == nil {
		return nil, false
	}
	o, err := wirejson.Parse(b["cachePoint"])
	if err != nil || o.String("type") != "default" {
		return nil, false
	}
	c := &neutral.Cache{TTL: o.String("ttl")}
	if o.Rest() != nil {
		return nil, false
	}
	return c, true
}

func encodeCachePoint(c *neutral.Cache) json.RawMessage {
	var b wirejson.Builder
	b.Set("type", "default")
	if c.TTL != "" {
		b.Set("ttl", c.TTL)
	}
	return runtime.MustJSON(map[string]json.RawMessage{"cachePoint": json.RawMessage(b.Bytes())})
}

func decodeBlock(raw json.RawMessage) (neutral.Part, error) {
	var b map[string]json.RawMessage
	if err := json.Unmarshal(raw, &b); err != nil {
		return neutral.Part{}, err
	}
	if len(b) != 1 {
		return opaque(raw), nil
	}
	for kind, v := range b {
		switch kind {
		case "text":
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return neutral.Part{}, fmt.Errorf("text: %w", err)
			}
			return neutral.Part{Type: neutral.PartText, Text: s}, nil
		case "image", "document", "video", "audio":
			if p, ok := decodeMedia(kind, v); ok {
				return p, nil
			}
		case "toolUse":
			o, err := wirejson.Parse(v)
			if err != nil {
				return neutral.Part{}, err
			}
			c := &neutral.ToolCall{ID: o.String("toolUseId"), Name: o.String("name")}
			c.Arguments, _ = o.TakeRaw("input")
			if o.Rest() == nil {
				return neutral.Part{Type: neutral.PartToolCall, ToolCall: c}, nil
			}
		case "toolResult":
			if p, ok, err := decodeToolResult(v); err != nil || ok {
				return p, err
			}
		case "reasoningContent":
			if p, ok := decodeReasoning(v); ok {
				return p, nil
			}
		case "citationsContent":
			if p, ok := decodeCitations(v); ok {
				return p, nil
			}
		}
	}
	return opaque(raw), nil
}

// decodeCitations reads a citationsContent block: members content (objects with text alone) and
// citations (objects); ok is false for anything else, which stays opaque.
func decodeCitations(v json.RawMessage) (neutral.Part, bool) {
	var b map[string]json.RawMessage
	if json.Unmarshal(v, &b) != nil {
		return neutral.Part{}, false
	}
	p := neutral.Part{Type: neutral.PartText, Origin: ConverseName}
	for k, m := range b {
		switch k {
		case "content":
			var content []map[string]json.RawMessage
			if json.Unmarshal(m, &content) != nil {
				return p, false
			}
			var text strings.Builder
			for _, c := range content {
				var s string
				if len(c) != 1 || json.Unmarshal(c["text"], &s) != nil {
					return p, false
				}
				text.WriteString(s)
			}
			p.Text = text.String()
		case "citations":
			var cs []json.RawMessage
			if json.Unmarshal(m, &cs) != nil {
				return p, false
			}
			for _, c := range cs {
				if len(c) == 0 || c[0] != '{' {
					return p, false
				}
				p.Citations = append(p.Citations, neutral.Citation{Type: "document", Raw: c})
			}
		default:
			return p, false
		}
	}
	return p, true
}

// encodeCitations writes a text part with this dialect's citations as a citationsContent block.
func encodeCitations(p neutral.Part) json.RawMessage {
	cs := make([]json.RawMessage, 0, len(p.Citations))
	for _, c := range p.Citations {
		if c.Raw != nil {
			cs = append(cs, c.Raw)
		}
	}
	if len(cs) == 0 {
		return one("text", p.Text)
	}
	return one("citationsContent", map[string]any{"content": []map[string]string{{"text": p.Text}}, "citations": cs})
}

func decodeMedia(kind string, v json.RawMessage) (neutral.Part, bool) {
	o, err := wirejson.Parse(v)
	if err != nil {
		return neutral.Part{}, false
	}
	m := &neutral.Media{}
	f := o.String("format")
	mime, ok := mimeOf(kind, f)
	if !ok {
		return neutral.Part{}, false
	}
	m.MIMEType = mime
	p := neutral.Part{Type: partOfKind[kind], Media: m}
	if sent, _ := formatOf(kind, mime); sent != f {
		p.Extra.Set(ConverseName, "@format", runtime.MustJSON(f)) // one of several formats of the type
	}
	if kind == "document" {
		m.Title = o.String("name")
		m.Context = o.String("context")
		if raw, ok := o.TakeRaw("citations"); ok {
			var c map[string]bool
			if json.Unmarshal(raw, &c) != nil || len(c) != 1 || !c["enabled"] {
				return neutral.Part{}, false
			}
			m.Citations = true
		}
	}
	src, _ := o.TakeRaw("source")
	s, err := wirejson.Parse(src)
	if err != nil || o.Rest() != nil || len(s) != 1 {
		return neutral.Part{}, false
	}
	if raw, ok := s.TakeRaw("bytes"); ok {
		var b []byte
		if json.Unmarshal(raw, &b) != nil {
			return neutral.Part{}, false
		}
		m.Data = b
		return p, true
	}
	if raw, ok := s.TakeRaw("s3Location"); ok {
		loc, err := wirejson.Parse(raw)
		if err != nil {
			return neutral.Part{}, false
		}
		m.URL = loc.String("uri")
		if owner := loc.String("bucketOwner"); owner != "" {
			p.Extra.Set(ConverseName, "bucketOwner", runtime.MustJSON(owner))
		}
		if loc.Rest() != nil || m.URL == "" {
			return neutral.Part{}, false
		}
		return p, true
	}
	return neutral.Part{}, false
}

func decodeToolResult(v json.RawMessage) (neutral.Part, bool, error) {
	o, err := wirejson.Parse(v)
	if err != nil {
		return neutral.Part{}, false, err
	}
	r := &neutral.ToolResult{CallID: o.String("toolUseId")}
	p := neutral.Part{Type: neutral.PartToolResult, ToolResult: r}
	switch st := o.String("status"); st {
	case "":
	case "error":
		r.IsError = true
	default:
		p.Extra.Set(ConverseName, "@status", runtime.MustJSON(st))
	}
	var items []json.RawMessage
	if _, err := o.Take("content", &items); err != nil {
		return neutral.Part{}, false, err
	}
	if o.Rest() != nil {
		return neutral.Part{}, false, nil
	}
	r.Content = []neutral.Part{}
	for _, it := range items {
		var b map[string]json.RawMessage
		if err := json.Unmarshal(it, &b); err != nil {
			return neutral.Part{}, false, err
		}
		if j, ok := b["json"]; ok && len(b) == 1 {
			// JSON content is carried as its text, compact (the value, not its layout, is the content);
			// the marker sends it back as json
			var c bytes.Buffer
			if err := json.Compact(&c, j); err != nil {
				return neutral.Part{}, false, err
			}
			cp := neutral.Part{Type: neutral.PartText, Text: c.String()}
			cp.Extra.Set(ConverseName, "@json", json.RawMessage("true"))
			r.Content = append(r.Content, cp)
			continue
		}
		cp, err := decodeBlock(it)
		if err != nil {
			return neutral.Part{}, false, err
		}
		r.Content = append(r.Content, cp)
	}
	return p, true, nil
}

func decodeReasoning(v json.RawMessage) (neutral.Part, bool) {
	var b map[string]json.RawMessage
	if json.Unmarshal(v, &b) != nil || len(b) != 1 {
		return neutral.Part{}, false
	}
	p := neutral.Part{Type: neutral.PartReasoning, Origin: ConverseName, Reasoning: &neutral.Reasoning{}}
	if raw, ok := b["redactedContent"]; ok {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return neutral.Part{}, false
		}
		p.Reasoning.Encrypted = s
		return p, true
	}
	raw, ok := b["reasoningText"]
	if !ok {
		return neutral.Part{}, false
	}
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Part{}, false
	}
	p.Reasoning.Text = o.String("text")
	p.Signature = o.String("signature")
	if o.Rest() != nil {
		return neutral.Part{}, false
	}
	return p, true
}

// ---------------------------------------------------------------- encode

// encoder renders parts as blocks. What a block cannot carry checkParts reports (a request's check, a
// response's losses); the encoder leaves it out.
type encoder struct {
	// builtins are the built-in tools of the request, for additionalModelRequestFields.tools (Converse)
	builtins []json.RawMessage
	// freeform holds the ids of the freeform calls, which have no block, nor have their results
	freeform map[string]bool
}

// blocks renders parts as a content list; a part's Cache adds a cachePoint after it.
func (e *encoder) blocks(path string, ps []neutral.Part) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	for i, p := range ps {
		b, err := e.block(fmt.Sprintf("%s[%d]", path, i), p)
		if err != nil {
			return nil, err
		}
		if b == nil {
			continue
		}
		out = append(out, b)
		if p.Cache != nil {
			out = append(out, encodeCachePoint(p.Cache))
		}
	}
	return out, nil
}

func one(kind string, v any) json.RawMessage {
	return runtime.MustJSON(map[string]any{kind: v})
}

func (e *encoder) block(path string, p neutral.Part) (json.RawMessage, error) {
	mine := p.Origin == ConverseName
	switch p.Type {
	case neutral.PartText:
		if mine && len(p.Citations) > 0 {
			return encodeCitations(p), nil
		}
		return one("text", p.Text), nil
	case neutral.PartRefusal:
		return one("text", p.Text), nil
	case neutral.PartImage, neutral.PartDocument, neutral.PartVideo, neutral.PartAudio:
		return e.media(path, p)
	case neutral.PartReasoning:
		r := p.Reasoning
		if r == nil {
			return nil, nil
		}
		if !mine && (p.Origin != "" || r.Encrypted != "" || p.Signature != "") {
			return nil, nil
		}
		if r.Encrypted != "" {
			return one("reasoningContent", map[string]string{"redactedContent": r.Encrypted}), nil
		}
		var t wirejson.Builder
		t.Set("text", r.Text)
		if p.Signature != "" {
			t.Set("signature", p.Signature)
		}
		return one("reasoningContent", map[string]json.RawMessage{"reasoningText": json.RawMessage(t.Bytes())}), nil
	case neutral.PartToolCall:
		c := p.ToolCall
		if c == nil || c.Freeform {
			return nil, nil
		}
		args := c.Arguments
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		var b wirejson.Builder
		b.Set("toolUseId", c.ID)
		b.Set("name", c.Name)
		b.Set("input", args)
		return one("toolUse", json.RawMessage(b.Bytes())), nil
	case neutral.PartToolResult:
		if p.ToolResult == nil {
			return nil, nil
		}
		return e.toolResult(path, p)
	case neutral.PartOpaque:
		if mine {
			return p.Raw, nil
		}
		return nil, nil
	default:
		return nil, nil
	}
}

func (e *encoder) media(path string, p neutral.Part) (json.RawMessage, error) {
	kind := mediaKind[p.Type]
	m := p.Media
	if m == nil {
		return nil, fmt.Errorf("%s: a %s part without media", path, p.Type)
	}
	f, ok := formatOf(kind, m.MIMEType)
	if raw, kept := p.Extra.Of(ConverseName)["@format"]; kept {
		var k string
		if json.Unmarshal(raw, &k) == nil {
			if mime, _ := mimeOf(kind, k); strings.EqualFold(mime, m.MIMEType) {
				f = k
			}
		}
	}
	if !ok {
		return nil, nil
	}
	var src wirejson.Builder
	switch {
	case m.Data != nil:
		src.Set("bytes", base64.StdEncoding.EncodeToString(m.Data))
	case strings.HasPrefix(m.URL, "s3://"):
		var loc wirejson.Builder
		loc.Set("uri", m.URL)
		if owner, ok := p.Extra.Of(ConverseName)["bucketOwner"]; ok {
			loc.Set("bucketOwner", owner)
		}
		src.Set("s3Location", json.RawMessage(loc.Bytes()))
	default:
		return nil, nil
	}
	var b wirejson.Builder
	b.Set("format", f)
	if kind == "document" {
		name := m.Title
		if name == "" {
			name = m.Filename
		}
		if name == "" {
			name = "document"
		}
		b.Set("name", name)
		if m.Context != "" {
			b.Set("context", m.Context)
		}
		if m.Citations {
			b.Set("citations", map[string]bool{"enabled": true})
		}
	}
	b.Set("source", json.RawMessage(src.Bytes()))
	return one(kind, json.RawMessage(b.Bytes())), nil
}

func (e *encoder) toolResult(path string, p neutral.Part) (json.RawMessage, error) {
	r := p.ToolResult
	content := []json.RawMessage{}
	if e.freeform[r.CallID] {
		return nil, nil
	}
	for i, c := range r.Content {
		cp := fmt.Sprintf("%s.tool_result.content[%d]", path, i)
		if c.Type == neutral.PartText && c.Extra.Of(ConverseName)["@json"] != nil && json.Valid([]byte(c.Text)) {
			content = append(content, one("json", json.RawMessage(c.Text)))
			continue
		}
		if c.Type == neutral.PartText { // a tool result's content has no citationsContent block
			content = append(content, one("text", c.Text))
			continue
		}
		b, err := e.block(cp, c)
		if err != nil {
			return nil, err
		}
		if b != nil {
			content = append(content, b)
		}
	}
	var b wirejson.Builder
	b.Set("toolUseId", r.CallID)
	b.Set("content", content)
	if r.IsError {
		b.Set("status", "error")
	} else if st, ok := p.Extra.Of(ConverseName)["@status"]; ok {
		b.Set("status", st)
	}
	return one("toolResult", json.RawMessage(b.Bytes())), nil
}
