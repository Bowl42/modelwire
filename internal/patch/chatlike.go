package patch

import (
	"bytes"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
)

// The Chat Completions shapes (https://platform.openai.com/docs/api-reference/chat/object,
// https://platform.openai.com/docs/api-reference/chat-streaming, checked 2026-11-19), shared by the
// dialects whose bodies are Chat Completions bodies with members of their own.

// ChatUsageMembers are the usage members the Chat Completions codec reads.
var ChatUsageMembers = []string{"prompt_tokens", "completion_tokens", "total_tokens", "prompt_tokens_details",
	"completion_tokens_details", "prompt_cache_hit_tokens", "prompt_cache_miss_tokens", "cost"}

// ChatMessageMembers are the message (and delta) members the Chat Completions codec reads.
var ChatMessageMembers = []string{"role", "content", "refusal", "annotations", "audio", "function_call",
	"reasoning_content", "reasoning", "reasoning_details"}

// ChatLike is the spec of a Chat Completions body with more members: on the response, its choices and its
// usage. decode decodes a usage object; nil for a dialect whose bodies carry none (its usage member,
// should a body have one, is a member like any other the spec does not know).
func ChatLike(response, choice, usage []string, decode func(raw []byte) (*neutral.Usage, error)) *Spec {
	u := Obj("", append(append([]string(nil), ChatUsageMembers...), usage...), nil)
	u.Role = Usage
	usageAt := "usage"
	if decode == nil {
		u, usageAt = nil, ""
	}
	call := &Shape{Members: map[string]*Shape{"index": Leaf, "id": {Role: ID}, "type": Leaf, "function": Leaf, "custom": Leaf}}
	msg := func() *Shape {
		m := Obj(KindMessage, ChatMessageMembers, map[string]*Shape{"tool_calls": List(call)})
		m.Mirror = true
		return m
	}
	resp := func(member string) *Shape {
		c := Obj(KindChoice, append([]string{"index", "logprobs", "finish_reason"}, choice...),
			map[string]*Shape{member: msg()})
		r := Obj(KindResponse, append([]string{"object", "created", "system_fingerprint", "service_tier", "error"}, response...),
			map[string]*Shape{"id": {Role: ID}, "model": {Role: Model}, "choices": List(c)})
		if u != nil {
			r.Members["usage"] = u
		}
		return r
	}
	chunk := resp("delta")
	return &Spec{
		Body:        resp("message"),
		Event:       func(wire.RawEvent) *Shape { return chunk },
		UsageAt:     usageAt,
		DecodeUsage: decode,
		// every answer carries its choices (an OpenAI-compatible API may omit object, id or model)
		Identity: []Ident{Is("choices")},
		// a choice's message with reasoning in one of the members compatible APIs put it in
		Reasoning: []Mark{{Path: []string{"choices", "[]", "message"}, Members: []string{"reasoning_content", "reasoning", "reasoning_details"}}},
	}
}

// ScanChat tells what a Chat Completions-shaped chunk is: [DONE] ends the stream; a chunk with a finish
// reason may be the last; its usage, when not null, is the final usage once no choice is left open (a
// chunk with no choices, or with a finish reason), and else where the stream ends cleanly after it
// without usage again (wire.Scan.UsageAtEnd: an upstream may send its last usage on a chunk whose
// choice is still open, then [DONE]). Content is a member of a choice's object named in (the
// delta; "" for the choice itself) whose name content accepts, with a value other than null, "" or [];
// the text of its strings (content, refusal, reasoning, a tool call's arguments) is spanned. The chunk is
// scanned in one pass.
func ScanChat(ev wire.RawEvent, decode func([]byte) (*neutral.Usage, error), stop func([]byte) neutral.StopReason, in string, content func(key []byte) bool, info *wire.Scan) error {
	if ev.Comment {
		info.Heartbeat = true
		return nil
	}
	d := ev.Data
	if i := jsonscan.SkipSpace(d, 0); i < len(d) && d[i] != '{' {
		if string(bytes.TrimSpace(d)) == "[DONE]" {
			info.Terminal = true
			return nil
		}
	}
	finish, choices := false, 0
	var top jsonscan.Cursor
	top.Reset(d, 0)
	for {
		key, at, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.Is(key, "obfuscation"):
			// OpenAI pads chunks with a random string of random length
			if end := top.Skip(); end-at >= 2 && d[at] == '"' {
				info.AddNoise(at+1, end-1)
			}
		case jsonscan.Is(key, "model"):
			info.SetModel(d, at, top.Skip())
		case jsonscan.Is(key, "error"):
			end := top.Skip()
			info.Failed = !jsonscan.IsNull(d[at:end])
		case jsonscan.Is(key, "usage"):
			end := top.Skip()
			if v := d[at:end]; !jsonscan.IsNull(v) {
				u, err := decode(v)
				info.TakeUsage(d, v, u, err) // unreadable, it is the event's UsageErr: the chunk is whole
			} else {
				info.DropUsage() // a usage named again with null: the chunk carries none
			}
		case jsonscan.Is(key, "choices"):
			// of choices named twice the last holds, as a decoder reads it: what an earlier list said of
			// the answer's end is forgotten
			finish, choices = false, 0
			info.ResetStop()
			if at < len(d) && d[at] == '[' {
				end, f, n, err := scanChoices(d, at, in, content, stop, info)
				if err != nil {
					return err
				}
				finish, choices = f, n
				top.Past(end)
			} else {
				top.Skip()
			}
		default:
			top.Skip()
		}
	}
	if err := top.Err(); err != nil {
		return err
	}
	info.Complete = finish
	carries := info.Usage != nil || info.UsageErr != nil
	info.FinalUsage = carries && (finish || choices == 0)
	// a compatible API may send its last usage on a chunk whose choice is still open, then [DONE]: the
	// last usage is final once the stream ends cleanly
	info.UsageAtEnd = carries
	return nil
}

// scanChoices reads the choices list at d[at] of a chunk ScanChat scans, in one pass: each choice, and the
// object content is in, are read where they are. It returns where the list ends, whether a choice has a
// finish reason and how many choices there are. It is a function of its own so that its cursors are not
// in ScanChat's frame, which the usage's decoding goes through.
func scanChoices(d []byte, at int, in string, content func(key []byte) bool, stop func([]byte) neutral.StopReason, info *wire.Scan) (end int, finish bool, choices int, err error) {
	var arr, ch, dl jsonscan.Cursor
	// calls: the choice names a tool call; first: it is the answer's (index 0), whose stop and calls the
	// decoder reads, the others' content being content all the same
	var calls, first bool
	var stopAt [2]int
	// member reads one member of the object content is in
	member := func(k []byte, vs, end int) error {
		if !content(k) {
			return nil
		}
		v := d[vs:end]
		reasoning := reasoningMember(k)
		var f bool
		switch {
		case jsonscan.Is(k, "tool_calls") && len(v) > 0 && v[0] == '[':
			n, named, shown, err := ToolArguments(info, d, vs)
			if err != nil {
				return err
			}
			f = n > 0 || filled(v)
			calls, info.Shows = calls || named, info.Shows || shown
		case len(v) > 0 && v[0] == '"':
			f = Text(info, d, vs, end, reasoning) // seen or not by its text
		case jsonscan.Is(k, "reasoning_details"):
			f = filled(v)
			info.Shows = info.Shows || f && detailsShown(v)
		default:
			f = filled(v)
			info.Shows = info.Shows || f && Shown(v)
		}
		info.Content = f || info.Content
		info.Answer = f && !reasoning || info.Answer
		return nil
	}
	arr.Reset(d, at)
	for {
		_, cs, ok := arr.Next()
		if !ok {
			break
		}
		choices++
		if d[cs] != '{' {
			arr.Skip()
			continue
		}
		ch.Reset(d, cs)
		calls, first, stopAt = false, true, [2]int{}
		ended := false
		for {
			k, vs, ok := ch.Next()
			if !ok {
				break
			}
			switch {
			case jsonscan.Is(k, "index"):
				end := ch.Skip()
				v := bytes.TrimSpace(d[vs:end])
				first = string(v) == "0"
				if choices == 1 {
					// what the chunk says depends on it: no chunk of another index is taken for this one
					at := At(d, v)
					info.Fixed = wire.Span{Start: at, End: at + len(v)}
				}
			case jsonscan.Is(k, "finish_reason"):
				end := ch.Skip()
				ended = !jsonscan.IsNull(d[vs:end]) // of one named twice, the last
				stopAt = [2]int{vs, end}
			case in == "":
				if err := member(k, vs, ch.Skip()); err != nil {
					return 0, false, 0, err
				}
			case jsonscan.Is(k, in) && d[vs] == '{':
				dl.Reset(d, vs)
				for {
					dk, ds, ok := dl.Next()
					if !ok {
						break
					}
					if err := member(dk, ds, dl.Skip()); err != nil {
						return 0, false, 0, err
					}
				}
				if err := dl.Err(); err != nil {
					return 0, false, 0, err
				}
				ch.Past(dl.End())
			default:
				ch.Skip()
			}
		}
		if err := ch.Err(); err != nil {
			return 0, false, 0, err
		}
		finish = finish || ended
		if !first || choices > 1 {
			info.Stateful = true // a chunk of another choice, or of several: scanned every time
		}
		if first {
			info.ToolCall = info.ToolCall || calls
			if stopAt[1] > 0 {
				info.SetStop(d, stopAt[0], stopAt[1], stop)
			}
		} else {
			info.Shows = info.Shows || calls // another choice's call: seen, no call of the answer
		}
		arr.Past(ch.End())
	}
	if err := arr.Err(); err != nil {
		return 0, false, 0, err
	}
	return arr.End(), finish, choices, nil
}

// ToolArguments spans the arguments of the tool calls of the list at d[i], returning how many are
// non-empty strings, whether a call names its tool (Scan.ToolCall), and whether one carries a custom
// tool's input that is seen.
func ToolArguments(f *wire.Scan, d []byte, i int) (n int, named, shown bool, err error) {
	var calls, call, fn jsonscan.Cursor
	calls.Reset(d, i)
	for {
		_, cs, ok := calls.Next()
		if !ok {
			break
		}
		if d[cs] != '{' {
			calls.Skip()
			continue
		}
		call.Reset(d, cs)
		for {
			k, vs, ok := call.Next()
			if !ok {
				break
			}
			if !jsonscan.Is(k, "function") && !jsonscan.Is(k, "custom") || d[vs] != '{' {
				call.Skip()
				continue
			}
			custom := jsonscan.Is(k, "custom")
			fn.Reset(d, vs)
			for {
				fk, fs, ok := fn.Next()
				if !ok {
					break
				}
				end := fn.Skip()
				switch {
				case jsonscan.Is(fk, "name"):
					named = named || end-fs > 2 && d[fs] == '"'
				case custom:
					shown = shown || jsonscan.Is(fk, "input") && Shown(d[fs:end])
				case jsonscan.Is(fk, "arguments") && Text(f, d, fs, end, false):
					n++
				}
			}
			if err := fn.Err(); err != nil {
				return n, named, shown, err
			}
			call.Past(fn.End())
		}
		if err := call.Err(); err != nil {
			return n, named, shown, err
		}
		calls.Past(call.End())
	}
	return n, named, shown, calls.Err()
}

// detailsShown reports whether a reasoning_details list shows a client something: a reasoning.text or
// reasoning.summary block whose text is seen, an encrypted block with data, a block of a type not known.
func detailsShown(v []byte) bool {
	shown := false
	_, _ = jsonscan.Elements(v, 0, func(s, e int) bool {
		el := v[s:e]
		switch t, _ := jsonscan.Find(el, "type"); string(Word(t)) {
		case "reasoning.text":
			x, _ := jsonscan.Find(el, "text")
			shown = Shown(x)
		case "reasoning.summary":
			x, _ := jsonscan.Find(el, "summary")
			shown = Shown(x)
		case "reasoning.encrypted":
			x, _ := jsonscan.Find(el, "data")
			shown = Shown(x)
		default: // what is not known
			shown = true
		}
		return !shown
	})
	return shown
}

// BlocksShown reports whether a list of blocks (a reasoning item's summary) shows a client something
// (wire.Facts.Visible): a block whose text is seen (wire.VisibleText), or one without text that carries
// something besides its type (media).
func BlocksShown(v []byte) bool {
	var list, blk jsonscan.Cursor
	list.Reset(v, 0)
	for {
		_, bs, ok := list.Next()
		if !ok {
			return false
		}
		if v[bs] != '{' {
			if Shown(v[bs:list.Skip()]) {
				return true
			}
			continue
		}
		blk.Reset(v, bs)
		hasText, text, other := false, false, false
		for {
			k, ks, ok := blk.Next()
			if !ok {
				break
			}
			end := blk.Skip()
			switch {
			case jsonscan.Is(k, "text"):
				hasText, text = true, Shown(v[ks:end])
			case !jsonscan.Is(k, "type"):
				other = other || Filled(v[ks:end])
			}
		}
		if text || !hasText && other {
			return true
		}
		list.Past(blk.End())
	}
}

// reasoningMember reports whether a choice's member carries reasoning rather than the answer.
func reasoningMember(k []byte) bool {
	switch string(k) {
	case "reasoning_content", "reasoning", "reasoning_details":
		return true
	}
	return false
}

// filled reports whether a value is other than null, "" and [].
func filled(v []byte) bool {
	return !jsonscan.IsNull(v) && string(v) != `""` && string(v) != "[]"
}

// NonEmpty reports whether a member of an object is there with a value other than null, "", [] or {}.
func NonEmpty(obj []byte, name string) bool {
	x, ok := jsonscan.Find(obj, name)
	x = bytes.TrimSpace(x)
	return ok && !jsonscan.IsNull(x) && string(x) != `""` && string(x) != "[]" && string(x) != "{}"
}

// Raw is the value of a member of an object, nil when it is absent or null.
func Raw(obj []byte, name string) []byte {
	v, ok := jsonscan.Find(obj, name)
	if v = bytes.TrimSpace(v); !ok || jsonscan.IsNull(v) {
		return nil
	}
	return v
}

// Word is a short string member (an event type, an item's type) at a path, without its quotes: the
// value's own bytes, without allocating, where it has no escapes; unescaped, in bytes of its own, where
// it has ("web\u005fsearch\u005fcall" is web_search_call, as a decoder reads it); nil when absent or not
// a string.
func Word(v []byte, path ...string) []byte {
	if len(path) == 1 {
		// most events name their type first: {"type":"...", read from there (of a name given twice where
		// it is first, the first: an event read whole for a second costs a quarter to a half more on long
		// streams)
		name := path[0]
		i := jsonscan.SkipSpace(v, 0)
		if i < len(v) && v[i] == '{' {
			i = jsonscan.SkipSpace(v, i+1)
			if j := i + len(name) + 2; j < len(v) && v[i] == '"' && v[j-1] == '"' && string(v[i+1:j-1]) == name {
				if k := jsonscan.SkipSpace(v, j); k < len(v) && v[k] == ':' {
					k = jsonscan.SkipSpace(v, k+1)
					if k < len(v) && v[k] == '"' {
						if e := bytes.IndexByte(v[k+1:], '"'); e >= 0 && bytes.IndexByte(v[k+1:k+1+e], '\\') < 0 {
							return v[k+1 : k+1+e]
						}
						return escapedWord(v, k) // a string with escapes, read whole
					}
					return nil
				}
			}
		}
	}
	u, ok := jsonscan.Path(v, path...)
	u = bytes.TrimSpace(u)
	switch {
	case !ok || len(u) < 2 || u[0] != '"' || u[len(u)-1] != '"':
		return nil
	case bytes.IndexByte(u, '\\') >= 0:
		return escapedWord(u, 0)
	}
	return u[1 : len(u)-1]
}

// escapedWord is the string that starts at v[k], unescaped into bytes of its own; nil where it is not one.
func escapedWord(v []byte, k int) []byte {
	end, err := jsonscan.Skip(v, k)
	if err != nil {
		return nil
	}
	s, ok := jsonscan.String(v[k:end])
	if !ok {
		return nil
	}
	return []byte(s)
}

// At is where inner, a subslice of outer, begins in it.
func At(outer, inner []byte) int { return cap(outer) - cap(inner) }

// Text adds the text of the JSON string value d[start:end] to the facts' text spans when it is a string
// other than "", reporting whether it is.
func Text(f *wire.Scan, d []byte, start, end int, reasoning bool) bool {
	if end-start > 2 && d[start] == '"' {
		f.AddText(start+1, end-1, reasoning)
		return true
	}
	return false
}

// Filled reports whether a value is other than null, "", [] and {}.
func Filled(v []byte) bool {
	return !jsonscan.IsNull(v) && string(v) != `""` && string(v) != "[]" && string(v) != "{}"
}

// Shown reports whether a JSON value shows a client something (wire.Facts.Visible): a string whose text
// is seen (wire.VisibleText), or a value other than null, [] and {} (a whole part, as written).
func Shown(v []byte) bool {
	v = bytes.TrimSpace(v)
	if len(v) >= 2 && v[0] == '"' {
		return wire.VisibleText(v[1 : len(v)-1])
	}
	return Filled(v)
}

// BodyStopAt is a Spec.BodyStop reading the string at a path of member names ("[0]" for an array's
// first element) as read reads it: "choices", "[0]", "finish_reason" for a Chat Completions body.
func BodyStopAt(read func([]byte) neutral.StopReason, path ...string) func([]byte) (neutral.StopReason, wire.Span) {
	return func(body []byte) (neutral.StopReason, wire.Span) {
		v := body
		for _, n := range path {
			if n == "[0]" {
				first, ok := FirstElement(v)
				if !ok {
					return "", wire.Span{}
				}
				v = first
				continue
			}
			var ok bool
			if v, ok = jsonscan.Find(v, n); !ok {
				return "", wire.Span{}
			}
		}
		v = bytes.TrimSpace(v)
		at := At(body, v)
		sp := wire.StringSpan(body, at, at+len(v))
		if sp.End == 0 {
			return "", wire.Span{}
		}
		if r := read(wire.Unquoted(body, sp)); r != "" {
			return r, sp
		}
		return "", wire.Span{}
	}
}

// FirstElement is the first element of the array v; ok false where v is no array or an empty one.
func FirstElement(v []byte) ([]byte, bool) {
	var first []byte
	_, err := jsonscan.Elements(v, 0, func(s, e int) bool {
		first = v[s:e]
		return false
	})
	return first, err == nil && first != nil
}

// WithStop sets the spec's BodyStop, returning it.
func (s *Spec) WithStop(f func([]byte) (neutral.StopReason, wire.Span)) *Spec {
	s.BodyStop = f
	return s
}

// StopAt spans in f the stop reason a string member at path gives in d (wire.Facts.Stop), where it is
// one.
//
//go:noinline
func StopAt(f *wire.Scan, d []byte, read func([]byte) neutral.StopReason, path ...string) {
	v, ok := jsonscan.Path(d, path...)
	StopIn(f, d, read, v, ok)
}

// StopIn is StopAt of a value v of d found already (ok), as jsonscan.Path finds it.
func StopIn(f *wire.Scan, d []byte, read func([]byte) neutral.StopReason, v []byte, ok bool) {
	if ok {
		v = bytes.TrimSpace(v)
		at := At(d, v)
		f.SetStop(d, at, at+len(v), read)
	}
}

// ModelAt spans in f the model a string member at path names in d (wire.Facts.Model), where it is one.
func ModelAt(f *wire.Scan, d []byte, path ...string) {
	v, ok := jsonscan.Path(d, path...)
	ModelIn(f, d, v, ok)
}

// ModelIn is ModelAt of a value v of d found already (ok), as jsonscan.Path finds it.
func ModelIn(f *wire.Scan, d []byte, v []byte, ok bool) {
	if ok {
		v = bytes.TrimSpace(v)
		at := At(d, v)
		f.SetModel(d, at, at+len(v))
	}
}
