package responses

import (
	"bytes"
	"io"
	"maps"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	wpatch "github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher): the members of the response object, its usage and the streaming events
// (https://platform.openai.com/docs/api-reference/responses/object,
// https://platform.openai.com/docs/api-reference/responses-streaming, checked 2026-11-19), with the
// cost this codec reads from compatible APIs. Output items are kept whole but for their ids.

var idShape = &wpatch.Shape{Role: wpatch.ID}

var usageShape = &wpatch.Shape{Role: wpatch.Usage, Members: map[string]*wpatch.Shape{
	"input_tokens": wpatch.Leaf, "input_tokens_details": wpatch.Leaf, "output_tokens": wpatch.Leaf,
	"output_tokens_details": wpatch.Leaf, "total_tokens": wpatch.Leaf, "cost": wpatch.Leaf,
}}

var itemShape = &wpatch.Shape{Open: true, Members: map[string]*wpatch.Shape{"id": idShape, "call_id": idShape}}

var responseShape = wpatch.Obj(wpatch.KindResponse, []string{
	"object", "created_at", "completed_at", "status", "error", "incomplete_details", "instructions",
	"max_output_tokens", "max_tool_calls", "parallel_tool_calls", "previous_response_id", "conversation",
	"reasoning", "store", "temperature", "text", "tool_choice", "tools", "top_p", "top_logprobs", "truncation",
	"user", "metadata", "background", "prompt", "prompt_cache_key", "prompt_cache_retention",
	"safety_identifier", "service_tier", "output_text",
}, map[string]*wpatch.Shape{"id": idShape, "model": {Role: wpatch.Model}, "output": wpatch.List(itemShape), "usage": usageShape})

// eventMembers are the members any streaming event has, beside the response, item and item_id.
var eventMembers = []string{
	"type", "sequence_number", "output_index", "content_index", "summary_index", "annotation_index", "delta",
	"text", "part", "annotation", "arguments", "input", "name", "code", "message", "param", "logprobs",
	"obfuscation", "partial_image_b64", "partial_image_index", "output_format", "size", "quality",
	"background", "outputs", "error",
}

// The events that carry the response (response.created, ...), and the others, which carry items and
// item ids: a patch of the model or the usage then passes the others by without scanning them.
var (
	responseEvent = wpatch.Obj("", eventMembers, map[string]*wpatch.Shape{"response": responseShape, "item": itemShape, "item_id": idShape})
	itemEvent     = wpatch.Obj("", eventMembers, map[string]*wpatch.Shape{"item": itemShape, "item_id": idShape})
)

// eventNames are the event names of Responses streams.
var eventNames = sse.NewNames("response.created", "response.queued", "response.in_progress", "response.completed",
	"response.failed", "response.incomplete", "response.output_item.added", "response.output_item.done",
	"response.content_part.added", "response.content_part.done", "response.output_text.delta",
	"response.output_text.done", "response.output_text.annotation.added", "response.refusal.delta",
	"response.refusal.done", "response.function_call_arguments.delta", "response.function_call_arguments.done",
	"response.custom_tool_call_input.delta", "response.custom_tool_call_input.done",
	"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
	"response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_text.delta",
	"response.reasoning_text.done", "error")

func eventShape(ev wire.RawEvent) *wpatch.Shape {
	// the server-sent event's name is its type (the reference names every event so); without a name, the
	// type member. response.<one word> carries the response.
	if name := ev.Name; name != "" {
		if rest, ok := strings.CutPrefix(name, "response."); ok && strings.IndexByte(rest, '.') < 0 {
			return responseEvent
		}
		return itemEvent
	}
	if rest, ok := bytes.CutPrefix(wpatch.Word(ev.Data, "type"), []byte("response.")); ok && bytes.IndexByte(rest, '.') < 0 {
		return responseEvent
	}
	return itemEvent
}

var spec = &wpatch.Spec{
	Body:    responseShape,
	Event:   eventShape,
	UsageAt: "usage",
	// every answer is a Response object, "object": "response"
	// (https://developers.openai.com/api/reference/resources/responses/methods/create, the response)
	Identity:    []wpatch.Ident{wpatch.Is("object", `"response"`)},
	Reasoning:   []wpatch.Mark{{Path: []string{"output", "[]"}, Members: []string{"type"}, Values: []string{`"reasoning"`}}},
	DecodeUsage: func(raw []byte) (*neutral.Usage, error) { return decodeUsage(raw) },
	BodyStop:    func(body []byte) (neutral.StopReason, wire.Span) { return responseStop(body, body) },
}

func (codec) PatchBody(dst, body []byte, p *wpatch.Patch, add []wpatch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) {
	bs, err := spec.ScanBody(body)
	if err != nil || bs.UsageErr != nil {
		return bs, err // an unreadable usage is not completed by the tool calls
	}
	bs.Usage = scanToolUses(bs.Usage, body)
	return bs, nil
}

// scanToolUses adds to the usage of a response object (the body, or a terminal event's response) the
// tool calls the decoder counts from its other members (withToolUses), read without decoding them: the
// output items' types and tool_usage.web_search.num_requests. The usage given is not changed. A
// num_requests that is no count (a string, a fraction, a negative number) is unread, as the decoder's:
// the web searches are not counted (never their item count), the usage's other counts stay, and a
// response without usage gets one holding only it.
func scanToolUses(u *neutral.Usage, resp []byte) *neutral.Usage {
	web, file := 0, 0
	if out, ok := jsonscan.Find(resp, "output"); ok && len(out) > 0 && out[0] == '[' {
		_, _ = jsonscan.Elements(out, 0, func(s, e int) bool {
			switch string(wpatch.Word(out[s:e], "type")) {
			case "web_search_call":
				web++
			case "file_search_call":
				file++
			}
			return true
		})
	}
	toolUsage, has, bad := 0, false, []byte(nil)
	if v, ok := jsonscan.Path(resp, "tool_usage", "web_search", "num_requests"); ok {
		v = bytes.TrimSpace(v)
		n, stated, ok := jsonscan.Count(v)
		if !ok {
			bad = v
		}
		toolUsage, has = n, stated
	}
	if web == 0 && file == 0 && !has && bad == nil {
		return u
	}
	if u != nil {
		c := *u
		c.ToolUses = maps.Clone(u.ToolUses)
		u = &c
	}
	if bad != nil {
		if u == nil {
			u = &neutral.Usage{}
		}
		unreadSearches(u, bad)
	}
	u, _ = withToolUses(u, toolUsage, has, web, file)
	return u
}

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *wpatch.Patch, add []wpatch.Member, spans []wire.Span) (wire.Patched, error) {
	return spec.PatchEvent(dst, ev, p, add, spans)
}

func (codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	return scanEvent(ev, usage, nil, info)
}

// NewStreamScanner scans one stream's events, keeping the ids of the items it announced
// (wire.StreamScanners).
func (codec) NewStreamScanner() wire.StreamScanner {
	s := &streamScanner{}
	s.ids = s.buf[:0]
	return s
}

// streamScanner scans the events of one stream. The reference says an item's life is marked by
// response.output_item.added and response.output_item.done, and its deltas name it by item_id; an
// empty delta naming an item the stream never announced belongs to no item: it is what relays send
// to keep a connection alive, a heartbeat. An empty delta of an announced item is part of the item,
// carrying nothing; a delta with text is content whatever item it names.
type streamScanner struct {
	ids  []byte // the announced item ids, each followed by a zero byte; in buf while they fit
	buf  [512]byte
	mark int // len(ids) before the last event, for Unscan
}

func (s *streamScanner) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	s.mark = len(s.ids)
	return scanEvent(ev, usage, s, info)
}

// Unscan forgets the item the last event announced.
func (s *streamScanner) Unscan() { s.ids = s.ids[:s.mark] }

func (s *streamScanner) announce(id []byte) {
	if len(id) > 0 && !s.announced(id) {
		s.ids = append(append(s.ids, id...), 0)
	}
}

func (s *streamScanner) announced(id []byte) bool {
	for rest := s.ids; len(rest) > 0; {
		i := bytes.IndexByte(rest, 0)
		if bytes.Equal(rest[:i], id) {
			return true
		}
		rest = rest[i+1:]
	}
	return false
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, eventNames)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }

// scanEvent tells what a streaming event is by its type: a delta with text is content, an output item
// other than a message or reasoning is content, response.completed, response.incomplete and
// response.failed end the stream with the final usage.
// With a stream scanner s, an empty delta of an item the stream never announced is a heartbeat; without
// one (an event scanned alone) nothing says so, and it is only not content.
func scanEvent(ev wire.RawEvent, usage *neutral.Usage, s *streamScanner, info *wire.Scan) error {
	if ev.Comment {
		info.Heartbeat = true
		return nil
	}
	typ := wpatch.Word(ev.Data, "type")
	switch {
	case string(typ) == "response.created":
		// the model the response is made by, named once at its start (response.in_progress and
		// response.queued repeat it) and again at its end
		wpatch.ModelAt(info, ev.Data, "response", "model")
	case string(typ) == "response.completed", string(typ) == "response.incomplete", string(typ) == "response.failed":
		wpatch.ModelAt(info, ev.Data, "response", "model")
		info.Terminal = true
		info.Failed = string(typ) == "response.failed"
		scanStop(info, ev.Data)
		if raw, ok := jsonscan.Path(ev.Data, "response", "usage"); ok && !jsonscan.IsNull(bytes.TrimSpace(raw)) {
			u, err := decodeUsage(raw)
			info.TakeUsage(ev.Data, raw, u, err) // unreadable, it is the event's UsageErr
			info.FinalUsage = true
		}
		if r, ok := jsonscan.Find(ev.Data, "response"); ok && info.UsageErr == nil {
			// the tool calls the decoder counts from the final response's items
			if u := scanToolUses(info.Usage, r); u != info.Usage {
				// the event's own usage (it alone carries one): its unread counts are the event's
				info.Usage, info.FinalUsage = u, true
				info.UsageCountErr = u.UnreadErr()
			}
		}
	case string(typ) == "error":
		info.Failed, info.Terminal = true, true
	case bytes.HasSuffix(typ, []byte(".delta")):
		dv, ok := jsonscan.Find(ev.Data, "delta")
		dv = bytes.TrimSpace(dv)
		switch {
		case !ok || jsonscan.IsNull(dv), string(dv) == `""`:
			// a delta of nothing: a heartbeat when it names an item never announced (streamScanner)
			if s != nil {
				id := wpatch.Word(ev.Data, "item_id")
				info.Heartbeat = id != nil && !s.announced(id)
				info.Stateful = true
			}
		case dv[0] == '"':
			at := wpatch.At(ev.Data, dv)
			info.Content = wpatch.Text(info, ev.Data, at, at+len(dv), bytes.Contains(typ, []byte("reasoning")))
		default:
			info.Content = wpatch.Filled(dv)
			info.Shows = info.Content
		}
		info.Answer = info.Content && !bytes.Contains(typ, []byte("reasoning"))
		if ob, ok := jsonscan.Find(ev.Data, "obfuscation"); ok && len(ob) >= 2 && ob[0] == '"' {
			at := wpatch.At(ev.Data, ob)
			info.AddNoise(at+1, at+len(ob)-1) // OpenAI pads deltas with a random string of random length
		}
	case string(typ) == "response.output_item.added":
		id, typ := itemIDType(ev.Data)
		if s != nil {
			s.announce(id)
			info.Stateful = true
		}
		switch it := string(typ); it {
		case "message":
		case "reasoning":
			info.ReasoningStart, info.Shows = true, reasoningShown(ev.Data)
		case "function_call", "custom_tool_call", "computer_call":
			// a call for the caller to run: its name seen, its input by its deltas or where the item
			// carries it
			info.Content, info.ToolCall = true, true
			info.Answer = it != "computer_call"
			info.Shows = itemInput(ev.Data)
		default:
			info.Content, info.Shows = true, true // a server tool's call, a whole item
		}
	}
	return nil
}

// scanStop reads the final response's stop as stopOf does from the decoded response: its status, its
// incomplete reason, and its items (a tool call for the caller to run, a refusal), the detail the
// incomplete reason or else the status.
//
//go:noinline
func scanStop(info *wire.Scan, d []byte) {
	r, ok := jsonscan.Find(d, "response")
	if !ok || len(r) == 0 || r[0] != '{' {
		return
	}
	stop, sp := responseStop(d, r)
	if sp.End == 0 {
		info.StopAs(nil, 0, 0, stop) // no detail
		return
	}
	info.StopAs(d, sp.Start-1, sp.End+1, stop)
}

// responseStop reads the stop of the response object r (in d) as stopOf does from the decoded response,
// and spans its detail in d (the text of its string).
func responseStop(d, r []byte) (neutral.StopReason, wire.Span) {
	st, rs := wpatch.Word(r, "status"), wpatch.Word(r, "incomplete_details", "reason")
	detail, _ := jsonscan.Find(r, "status")
	if string(st) == "incomplete" && len(rs) > 0 {
		detail, _ = jsonscan.Path(r, "incomplete_details", "reason")
	}
	call, refusal := false, false
	if string(st) == "completed" {
		call, refusal = finalItems(r)
	}
	stop, _ := stopOfItems(string(st), string(rs), call, refusal)
	detail = bytes.TrimSpace(detail)
	at := wpatch.At(d, detail)
	return stop, wire.StringSpan(d, at, at+len(detail))
}

// finalItems reports whether a final response's items have what its stop depends on: a tool call for
// the caller to run, a refusal (stopOf).
func finalItems(r []byte) (call, refusal bool) {
	out, ok := jsonscan.Find(r, "output")
	if !ok {
		return false, false
	}
	var items jsonscan.Cursor
	items.Reset(out, 0)
	for {
		_, is, ok := items.Next()
		if !ok {
			break
		}
		item := out[is:items.Skip()]
		switch t := string(wpatch.Word(item, "type")); {
		case t == "function_call", t == "custom_tool_call", t == "computer_call":
			return true, refusal
		case t == "message", t == "" && wpatch.Raw(item, "role") != nil:
			// a message, or an item without a type that has a role, which the decoder reads as one
			refusal = refusal || refuses(item)
		}
	}
	return false, refusal
}

// itemInput reports whether the tool call an event adds carries its input already (arguments or input
// seen, a computer call's action or actions).
func itemInput(d []byte) bool {
	item, _ := jsonscan.Find(d, "item")
	for _, k := range []string{"arguments", "input", "action", "actions"} {
		if v, ok := jsonscan.Find(item, k); ok && wpatch.Shown(v) {
			return true
		}
	}
	return false
}

// refuses reports whether a message item has a refusal among its content parts.
func refuses(item []byte) bool {
	c, ok := jsonscan.Find(item, "content")
	if !ok || len(c) == 0 || c[0] != '[' {
		return false
	}
	found := false
	_, _ = jsonscan.Elements(c, 0, func(s, e int) bool {
		found = string(wpatch.Word(c[s:e], "type")) == "refusal"
		return !found
	})
	return found
}

// reasoningShown reports whether the reasoning item an event adds shows a client something itself: its
// encrypted content, or summary or reasoning text seen; else what is seen of it starts with its deltas.
func reasoningShown(d []byte) bool {
	item, _ := jsonscan.Find(d, "item")
	var c jsonscan.Cursor
	c.Reset(item, 0)
	for {
		k, vs, ok := c.Next()
		if !ok {
			return false
		}
		v := item[vs:c.Skip()]
		switch {
		case jsonscan.Is(k, "encrypted_content"):
			if wpatch.Shown(v) {
				return true
			}
		case jsonscan.Is(k, "summary"), jsonscan.Is(k, "content"):
			if wpatch.BlocksShown(v) {
				return true
			}
		}
	}
}

// itemIDType reads the id and the type of an event's item in one pass, reading the item no further than
// both; nil where absent or not plain strings.
func itemIDType(d []byte) (id, typ []byte) {
	var top, item jsonscan.Cursor
	top.Reset(d, 0)
	for {
		k, at, ok := top.Next()
		if !ok {
			return id, typ
		}
		if !jsonscan.Is(k, "item") || d[at] != '{' {
			top.Skip()
			continue
		}
		item.Reset(d, at)
		for id == nil || typ == nil {
			ik, vs, ok := item.Next()
			if !ok {
				break
			}
			end := item.Skip()
			switch {
			case jsonscan.Is(ik, "id"):
				id = plainString(d[vs:end])
			case jsonscan.Is(ik, "type"):
				typ = plainString(d[vs:end])
			}
		}
		return id, typ
	}
}

// plainString is a JSON string's text without its quotes; nil when v is not a string or has escapes.
func plainString(v []byte) []byte {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' || bytes.IndexByte(v, '\\') >= 0 {
		return nil
	}
	return v[1 : len(v)-1]
}
