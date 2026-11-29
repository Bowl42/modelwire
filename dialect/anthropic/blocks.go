package anthropic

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

// decodeContent reads a message's content: a string or an array of blocks.
func decodeContent(raw json.RawMessage) ([]neutral.Part, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []neutral.Part{{Type: neutral.PartText, Text: s}}, nil
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, fmt.Errorf("content: %w", err)
	}
	out := make([]neutral.Part, 0, len(blocks))
	for i, b := range blocks {
		p, err := decodeBlock(b)
		if err != nil {
			return nil, fmt.Errorf("content[%d]: %w", i, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func decodeBlock(raw json.RawMessage) (neutral.Part, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return neutral.Part{}, err
	}
	typ := o.String("type")
	p := neutral.Part{}
	var cc *cacheControl
	if ok, err := o.Take("cache_control", &cc); err != nil {
		return p, err
	} else if ok {
		p.Cache = cc.neutral()
	}
	switch typ {
	case "text":
		p.Type, p.Text = neutral.PartText, o.String("text")
		if raw, ok := o.TakeRaw("citations"); ok && string(raw) != "null" {
			cs, err := decodeCitations(raw)
			if err != nil {
				return p, err
			}
			p.Citations, p.Origin = cs, Name
		}
	case "image", "document":
		p.Type = neutral.PartImage
		if typ == "document" {
			p.Type = neutral.PartDocument
		}
		m, err := decodeSource(o)
		if err != nil {
			return p, err
		}
		if typ == "document" {
			m.Title, m.Context = o.String("title"), o.String("context")
			var c struct {
				Enabled bool `json:"enabled"`
			}
			if ok, _ := o.Take("citations", &c); ok {
				m.Citations = c.Enabled
				if !c.Enabled {
					o["citations"] = json.RawMessage(`{"enabled":false}`)
				}
			}
		}
		p.Media = m
		if m.FileID != "" {
			p.Origin = Name
		}
	case "tool_use":
		p.Type = neutral.PartToolCall
		tc := &neutral.ToolCall{ID: o.String("id"), Name: o.String("name")}
		tc.Arguments, _ = o.TakeRaw("input")
		p.ToolCall = tc
	case "tool_result":
		p.Type = neutral.PartToolResult
		tr := &neutral.ToolResult{CallID: o.String("tool_use_id")}
		if raw, ok := o.TakeRaw("content"); ok {
			c, err := decodeContent(raw)
			if err != nil {
				return p, err
			}
			tr.Content = c
		}
		_, _ = o.Take("is_error", &tr.IsError)
		p.ToolResult = tr
	case "thinking":
		p.Type, p.Origin = neutral.PartReasoning, Name
		p.Reasoning = &neutral.Reasoning{Text: o.String("thinking")}
		p.Signature = o.String("signature")
	case "redacted_thinking":
		p.Type, p.Origin = neutral.PartReasoning, Name
		p.Reasoning = &neutral.Reasoning{Encrypted: o.String("data")}
	case "server_tool_use":
		p.Type, p.Origin = neutral.PartServerToolCall, Name
		sc := &neutral.ServerToolCall{ID: o.String("id"), Name: o.String("name")}
		sc.Input, _ = o.TakeRaw("input")
		p.ServerToolCall = sc
	default:
		if strings.HasSuffix(typ, "_tool_result") && o["tool_use_id"] != nil {
			p.Type, p.Origin = neutral.PartServerToolResult, Name
			sr := &neutral.ServerToolResult{CallID: o.String("tool_use_id"), Type: typ,
				Name: strings.TrimSuffix(typ, "_tool_result")}
			sr.Content, _ = o.TakeRaw("content")
			p.ServerToolResult = sr
		} else {
			return neutral.Part{Type: neutral.PartOpaque, Origin: Name, Raw: append(json.RawMessage(nil), raw...)}, nil
		}
	}
	if rest := o.Rest(); rest != nil {
		p.Extra = neutral.Extra{Name: rest}
	}
	return p, nil
}

type source struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
	FileID    string `json:"file_id,omitempty"`
}

func decodeSource(o wirejson.Object) (*neutral.Media, error) {
	var s source
	if _, err := o.Take("source", &s); err != nil {
		return nil, err
	}
	m := &neutral.Media{MIMEType: s.MediaType}
	switch s.Type {
	case "base64":
		b, err := base64.StdEncoding.DecodeString(s.Data)
		if err != nil {
			return nil, fmt.Errorf("source data: %w", err)
		}
		m.Data = b
	case "text":
		m.Data = []byte(s.Data)
		if m.MIMEType == "" {
			m.MIMEType = "text/plain"
		}
	case "url":
		m.URL = s.URL
	case "file":
		m.FileID = s.FileID
	default:
		return nil, fmt.Errorf("source type %q", s.Type)
	}
	return m, nil
}

type cacheControl struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

func (c *cacheControl) neutral() *neutral.Cache {
	if c == nil {
		return nil
	}
	return &neutral.Cache{TTL: c.TTL}
}

func encodeCache(c *neutral.Cache) *cacheControl {
	if c == nil {
		return nil
	}
	return &cacheControl{Type: "ephemeral", TTL: c.TTL}
}

func decodeCitations(raw json.RawMessage) ([]neutral.Citation, error) {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	out := make([]neutral.Citation, 0, len(list))
	for _, r := range list {
		out = append(out, decodeCitation(r))
	}
	return out, nil
}

func decodeCitation(r json.RawMessage) neutral.Citation {
	var c struct {
		Type          string `json:"type"`
		CitedText     string `json:"cited_text"`
		URL           string `json:"url"`
		Title         string `json:"title"`
		DocumentTitle string `json:"document_title"`
		DocumentIndex *int   `json:"document_index"`
		Start         *int   `json:"start_char_index"`
		End           *int   `json:"end_char_index"`
		StartPage     *int   `json:"start_page_number"`
		EndPage       *int   `json:"end_page_number"`
		StartBlock    *int   `json:"start_block_index"`
		EndBlock      *int   `json:"end_block_index"`
		Source        string `json:"source"`
	}
	_ = json.Unmarshal(r, &c)
	n := neutral.Citation{CitedText: c.CitedText, Raw: append(json.RawMessage(nil), r...)}
	switch c.Type {
	case "web_search_result_location":
		n.Type, n.URL, n.Title = "url", c.URL, c.Title
	case "search_result_location":
		n.Type, n.URL, n.Title, n.Start, n.End = "search_result", c.Source, c.Title, c.StartBlock, c.EndBlock
	default:
		n.Type, n.Title, n.Document = "document", c.DocumentTitle, c.DocumentIndex
		n.Start, n.End = c.Start, c.End
		if c.StartPage != nil {
			n.Start, n.End = c.StartPage, c.EndPage
		} else if c.StartBlock != nil {
			n.Start, n.End = c.StartBlock, c.EndBlock
		}
	}
	return n
}

// ---------------------------------------------------------------- encode

// encoder renders parts as blocks. What a block cannot carry checkParts reports (a request's check, a
// response's losses); the encoder leaves it out.
type encoder struct {
	// freeform holds the ids of the freeform calls, which have no block, nor have their results
	freeform map[string]bool
}

// indexed names the parts of a list by their index.
func indexed(path string) func(int) string {
	return func(i int) string { return fmt.Sprintf("%s[%d]", path, i) }
}

// content renders parts, as a string when they are one plain text part (the short form); path names
// part i.
func (e *encoder) content(path func(int) string, ps []neutral.Part, short bool) (json.RawMessage, error) {
	if short && len(ps) == 1 && ps[0].Type == neutral.PartText && plain(ps[0]) {
		return json.Marshal(ps[0].Text)
	}
	blocks := []json.RawMessage{}
	for i, p := range ps {
		b, err := e.block(path(i), p)
		if err != nil {
			return nil, err
		}
		if b != nil {
			blocks = append(blocks, b)
		}
	}
	return json.Marshal(blocks)
}

func plain(p neutral.Part) bool {
	return len(p.Citations) == 0 && p.Cache == nil && p.Extra.Of(Name) == nil
}

// block renders one part; nil: the part has no block (checkParts reports it).
func (e *encoder) block(path string, p neutral.Part) (json.RawMessage, error) {
	mine := p.Origin == Name
	var b wirejson.Builder
	switch p.Type {
	case neutral.PartText, neutral.PartRefusal:
		b.Set("type", "text")
		b.Set("text", p.Text)
		if mine && len(p.Citations) > 0 {
			raws := make([]json.RawMessage, 0, len(p.Citations))
			for _, c := range p.Citations {
				if c.Raw != nil {
					raws = append(raws, c.Raw)
				}
			}
			b.Set("citations", raws)
		}
	case neutral.PartImage, neutral.PartDocument:
		typ := "image"
		if p.Type == neutral.PartDocument {
			typ = "document"
		}
		if p.Media == nil {
			return nil, fmt.Errorf("%s: %s part without media", path, typ)
		}
		if wire.ForeignFile(p, Name) {
			return nil, nil
		}
		b.Set("type", typ)
		src, err := encodeSource(p.Media, typ)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		b.Set("source", src)
		if typ == "document" {
			if p.Media.Title != "" {
				b.Set("title", p.Media.Title)
			}
			if p.Media.Context != "" {
				b.Set("context", p.Media.Context)
			}
			if p.Media.Citations {
				b.Set("citations", map[string]bool{"enabled": true})
			}
		}
	case neutral.PartAudio, neutral.PartVideo, neutral.PartFile:
		return nil, nil
	case neutral.PartReasoning:
		if !mine || p.Reasoning == nil {
			return nil, nil
		}
		if p.Reasoning.Encrypted != "" {
			b.Set("type", "redacted_thinking")
			b.Set("data", p.Reasoning.Encrypted)
		} else {
			b.Set("type", "thinking")
			b.Set("thinking", p.Reasoning.Text)
			b.Set("signature", p.Signature)
		}
	case neutral.PartToolCall:
		tc := p.ToolCall
		if tc.Freeform {
			return nil, nil
		}
		b.Set("type", "tool_use")
		b.Set("id", tc.ID)
		b.Set("name", tc.Name)
		args := tc.Arguments
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		if !json.Valid(args) {
			return nil, fmt.Errorf("%s: tool call arguments are not JSON", path)
		}
		b.Set("input", args)
	case neutral.PartToolResult:
		tr := p.ToolResult
		if e.freeform[tr.CallID] {
			return nil, nil
		}
		b.Set("type", "tool_result")
		b.Set("tool_use_id", tr.CallID)
		if len(tr.Content) > 0 {
			c, err := e.content(indexed(path+".tool_result.content"), tr.Content, true)
			if err != nil {
				return nil, err
			}
			b.Set("content", c)
		}
		if tr.IsError {
			b.Set("is_error", true)
		}
	case neutral.PartServerToolCall:
		if !mine {
			return nil, nil
		}
		b.Set("type", "server_tool_use")
		b.Set("id", p.ServerToolCall.ID)
		b.Set("name", p.ServerToolCall.Name)
		in := p.ServerToolCall.Input
		if len(in) == 0 {
			in = json.RawMessage(`{}`)
		}
		b.Set("input", in)
	case neutral.PartServerToolResult:
		if !mine {
			return nil, nil
		}
		b.Set("type", p.ServerToolResult.Type)
		b.Set("tool_use_id", p.ServerToolResult.CallID)
		if p.ServerToolResult.Content != nil {
			b.Set("content", p.ServerToolResult.Content)
		}
	case neutral.PartOpaque:
		if !mine {
			return nil, nil
		}
		return p.Raw, nil
	default:
		return nil, fmt.Errorf("%s: unknown part type %q", path, p.Type)
	}
	if c := encodeCache(p.Cache); c != nil {
		b.Set("cache_control", c)
	}
	b.Merge(p.Extra.Of(Name))
	return b.Bytes(), nil
}

// checkSource reports what keeps media from being a block's source, as encodeSource would.
func checkSource(m *neutral.Media, typ string) error {
	switch {
	case m.Data != nil:
		if m.MIMEType == "" {
			return fmt.Errorf("inline %s without a media type", typ)
		}
		return nil
	case m.URL != "", m.FileID != "":
		return nil
	}
	return fmt.Errorf("%s without data, URL or file id", typ)
}

func encodeSource(m *neutral.Media, typ string) (source, error) {
	switch {
	case m.Data != nil:
		if typ == "document" && strings.HasPrefix(m.MIMEType, "text/") {
			return source{Type: "text", MediaType: m.MIMEType, Data: string(m.Data)}, nil
		}
		if m.MIMEType == "" {
			return source{}, fmt.Errorf("inline %s without a media type", typ)
		}
		return source{Type: "base64", MediaType: m.MIMEType, Data: base64.StdEncoding.EncodeToString(m.Data)}, nil
	case m.URL != "":
		return source{Type: "url", URL: m.URL}, nil
	case m.FileID != "":
		return source{Type: "file", FileID: m.FileID}, nil
	}
	return source{}, fmt.Errorf("%s without data, URL or file id", typ)
}
