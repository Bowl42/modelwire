package anthropic

import (
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher): the members the Messages API reference documents for the message, its
// usage and the stream events (https://docs.anthropic.com/en/api/messages,
// https://docs.anthropic.com/en/docs/build-with-claude/streaming, checked 2026-11-19); content blocks are
// kept whole but for their ids.

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"input_tokens": patch.Leaf, "output_tokens": patch.Leaf, "cache_creation_input_tokens": patch.Leaf,
	"cache_read_input_tokens": patch.Leaf, "cache_creation": patch.Leaf, "server_tool_use": patch.Leaf,
	"service_tier": patch.Leaf, "inference_geo": patch.Leaf,
}}

var idShape = &patch.Shape{Role: patch.ID}

// blockShape maps the ids of the blocks that carry one; other blocks are not walked.
var blockShape = &patch.Shape{Types: map[string]*patch.Shape{
	"tool_use":        {Open: true, Members: map[string]*patch.Shape{"id": idShape}},
	"server_tool_use": {Open: true, Members: map[string]*patch.Shape{"id": idShape}},
	"mcp_tool_use":    {Open: true, Members: map[string]*patch.Shape{"id": idShape}},
}}

// eventNames are the event names of the Messages API's streams.
var eventNames = sse.NewNames("message_start", "content_block_start", "content_block_delta", "content_block_stop",
	"message_delta", "message_stop", "ping", "error")

func init() {
	for _, t := range []string{"web_search_tool_result", "web_fetch_tool_result", "code_execution_tool_result",
		"bash_code_execution_tool_result", "text_editor_code_execution_tool_result", "mcp_tool_result",
		"tool_search_tool_result"} {
		blockShape.Types[t] = &patch.Shape{Open: true, Members: map[string]*patch.Shape{"tool_use_id": idShape}}
	}
}

var messageShape = patch.Obj(patch.KindResponse,
	[]string{"type", "role", "stop_reason", "stop_sequence", "stop_details", "container", "context_management"},
	map[string]*patch.Shape{"id": idShape, "model": {Role: patch.Model}, "content": patch.List(blockShape), "usage": usageShape})

func eventShapes(stop []string) map[string]*patch.Shape {
	return map[string]*patch.Shape{
		"message_start":       patch.Obj("", []string{"type"}, map[string]*patch.Shape{"message": messageShape}),
		"content_block_start": patch.Obj("", []string{"type", "index"}, map[string]*patch.Shape{"content_block": blockShape}),
		"content_block_delta": patch.Obj("", []string{"type", "index", "delta"}, nil),
		"content_block_stop":  patch.Obj("", []string{"type", "index"}, nil),
		"message_stop":        patch.Obj("", append([]string{"type"}, stop...), nil),
		"ping":                patch.Obj("", []string{"type"}, nil),
		"error":               patch.Obj("", []string{"type", "error", "request_id"}, nil),
		"message_delta": patch.Obj(patch.KindResponse, []string{"type", "context_management"}, map[string]*patch.Shape{
			"delta": patch.Obj("", []string{"stop_reason", "stop_sequence", "stop_details", "container"}, nil), "usage": usageShape}),
	}
}

// newSpec is the patch spec of Messages API responses whose message_stop event may carry more members
// (Bedrock's invocation metrics).
func newSpec(stopMembers ...string) *patch.Spec {
	shapes := eventShapes(stopMembers)
	return &patch.Spec{
		Body:    messageShape,
		Event:   func(ev wire.RawEvent) *patch.Shape { return shapes[string(patch.Word(ev.Data, "type"))] },
		UsageAt: "usage",
		// every answer is a Message object, "type": "message"
		// (https://docs.anthropic.com/en/api/messages, the response)
		Identity:  []patch.Ident{patch.Is("type", `"message"`)},
		BodyStop:  patch.BodyStopAt(stopWord, "stop_reason"),
		Reasoning: []patch.Mark{{Path: []string{"content", "[]"}, Members: []string{"type"}, Values: []string{`"thinking"`, `"redacted_thinking"`}}},
		DecodeUsage: func(raw []byte) (*neutral.Usage, error) {
			u, _, err := decodeUsage(raw)
			return u, err
		},
	}
}

var spec = newSpec()

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	return spec.PatchEvent(dst, ev, p, add, spans)
}

func (codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	return scanEvent(ev, usage, info)
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, eventNames)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }

// scanEvent tells what a Messages API stream event is, from its type and, for the events that carry
// them, its delta's or block's content and its usage. The text of text, thinking and tool input deltas
// is spanned (Facts.Text).
func scanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	if ev.Comment {
		info.Heartbeat = true
		return nil
	}
	d := ev.Data
	switch string(patch.Word(d, "type")) {
	case "ping":
		info.Heartbeat = true
	case "message_start":
		// the message's model and usage in one pass over it (each as jsonscan.Path finds it)
		var model, raw []byte
		var hasModel, ok bool
		if m, found := jsonscan.Find(d, "message"); found {
			model, hasModel, raw, ok = jsonscan.Find2(m, "model", "usage")
		}
		patch.ModelIn(info, d, model, hasModel)
		if ok && !jsonscan.IsNull(raw) {
			u, _, err := decodeUsage(raw)
			takeUsage(info, d, raw, usage, u, err) // unreadable, it is the event's UsageErr
		}
	case "content_block_start":
		b, _ := jsonscan.Find(d, "content_block")
		switch typ := string(patch.Word(b, "type")); typ {
		case "text":
			info.Content = patch.Str(b, "text") != ""
			info.Answer = info.Content
			t, _ := jsonscan.Find(b, "text")
			info.Shows = info.Content && patch.Shown(t)
		case "thinking":
			// seen when it starts with text seen; else from the first delta whose text is
			info.Content = patch.Str(b, "thinking") != ""
			t, _ := jsonscan.Find(b, "thinking")
			info.ReasoningStart, info.Shows = true, info.Content && patch.Shown(t)
		case "redacted_thinking":
			// seen when it carries the redacted reasoning
			info.Content, info.ReasoningStart = true, true
			r, _ := jsonscan.Find(b, "data")
			info.Shows = patch.Shown(r)
		case "tool_use":
			// its name seen; its input by its deltas, or where the start carries it whole
			info.Content, info.Answer, info.ToolCall = true, true, true
			in, ok := jsonscan.Find(b, "input")
			info.Shows = ok && patch.Filled(in)
		default:
			info.Content, info.Shows = true, true // a server tool's call, a whole block
		}
	case "content_block_delta":
		var top, delta jsonscan.Cursor
		var typ []byte
		top.Reset(d, 0)
		for {
			k, at, ok := top.Next()
			if !ok {
				break
			}
			if !jsonscan.Is(k, "delta") || d[at] != '{' {
				top.Skip()
				continue
			}
			delta.Reset(d, at)
			for {
				dk, vs, ok := delta.Next()
				if !ok {
					break
				}
				end := delta.Skip()
				switch {
				case jsonscan.Is(dk, "type"):
					typ = patch.Word(d[vs:end])
				case jsonscan.Is(dk, "index"):
				case jsonscan.Is(dk, "text"), jsonscan.Is(dk, "partial_json"):
					info.Content = patch.Text(info, d, vs, end, false) || info.Content
				case jsonscan.Is(dk, "thinking"):
					info.Content = patch.Text(info, d, vs, end, true) || info.Content
				default: // a signature, a citation
					v := d[vs:end]
					info.Content = info.Content || !(len(v) == 2 && v[0] == '"') && !jsonscan.IsNull(v)
				}
			}
			if err := delta.Err(); err != nil {
				return err
			}
			top.Past(delta.End())
		}
		if err := top.Err(); err != nil {
			return err
		}
		if info.Content {
			switch string(typ) {
			case "text_delta", "input_json_delta":
				info.Answer = true
			}
		}
	case "message_delta":
		// its usage and delta in one pass over it (each as jsonscan.Find finds it)
		raw, ok, delta, hasDelta := jsonscan.Find2(d, "usage", "delta")
		if ok && !jsonscan.IsNull(raw) {
			// the event's own counts, merged into the stream's usage (streamUsage, as the decoder
			// merges them); unreadable, they are the event's UsageErr
			u, _, err := decodeUsage(raw)
			takeUsage(info, d, raw, usage, u, err)
			info.FinalUsage = true
		}
		var stop []byte
		if hasDelta {
			stop, hasDelta = jsonscan.Find(delta, "stop_reason")
		}
		patch.StopIn(info, d, stopWord, stop, hasDelta)
	case "message_stop":
		info.Terminal = true
	case "error":
		info.Failed, info.Terminal = true, true
	}
	return nil
}

// takeUsage records an event's own usage u (read from raw, or why not: err; Scan.TakeUsage, its own
// unread counts the event's UsageCountErr), then makes it the stream's so far (streamUsage).
func takeUsage(info *wire.Scan, d, raw []byte, so, u *neutral.Usage, err error) {
	info.TakeUsage(d, raw, u, err)
	if info.Usage != nil {
		info.Usage = streamUsage(so, u, raw)
	}
}

// streamUsage is the stream's usage after an event's own counts u (read from raw; nil where they could
// not be read), so the usage so far: message_delta's counts are cumulative and a count it leaves out is
// unchanged (https://platform.claude.com/docs/en/build-with-claude/streaming), so they are merged into
// it (neutral.Merge, as the decoder merges them, a count unread before and read again no longer unread).
// Its Raw is nil: an event's object is its Facts.RawUsage.
func streamUsage(so, u *neutral.Usage, raw []byte) *neutral.Usage {
	if u == nil || so == nil {
		return u
	}
	u.Raw = raw
	m := *so // merged on the stack, into u: the event's usage is its own
	m.MergeFrom(u)
	m.Raw = nil
	*u = m
	return u
}

// NewSpec is newSpec, for Claude on Bedrock, whose message_stop event carries its invocation metrics.
func (codec) NewSpec(stopMembers ...string) *patch.Spec { return newSpec(stopMembers...) }

// stopWord reads a stop reason's text as stopReason does, allocating nothing.
func stopWord(b []byte) neutral.StopReason { return stopReason(string(b)) }
