package chat

import (
	"bytes"
	"errors"

	"github.com/Bowl42/modelwire/internal/jsonasm"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
)

// Assembling a stream into the chat completion object a call that does not stream answers with
// (wire.Assemblers), from the chunk objects (https://platform.openai.com/docs/api-reference/chat-streaming,
// https://platform.openai.com/docs/api-reference/chat/object, checked 2026-11-20) and the members this
// codec reads from compatible APIs:
//
//   - the chunks' members, in the order they first came, each the last value a chunk gave it (a later
//     null, or an empty string, does not replace a value): id, created, model, system_fingerprint,
//     service_tier, usage (the usage chunk's) and any other; object is "chat.completion" (added last
//     where no chunk has one); obfuscation,
//     a padding of streamed chunks only, is left out;
//   - choices by their index, each with its members so (finish_reason, ...), its delta becoming its
//     message and its logprobs' arrays (content, refusal) joined;
//   - in a message: content, refusal, reasoning_content and reasoning joined, as escaped text; tool_calls
//     by their index (the stream's addressing, not written in the message), each function's (or custom
//     tool's) arguments (input) joined; reasoning_details by their index (else id, else the last of
//     their type), their text and summary joined; audio's data (base64) and transcript joined;
//     annotations and images appended; other members as the chunks'.

// NewAssembler starts assembling a stream into a chat completion (wire.Assemblers).
func (codec) NewAssembler() wire.Assembler { return &assembler{t: jsonasm.New()} }

type assembler struct {
	t       *jsonasm.Tree
	started bool
	// the last reasoning detail keyed by neither index nor id, of a message, and its type
	details []lastDetail
}

type lastDetail struct {
	msg, el jsonasm.Node
	typ     []byte
}

var (
	keyChoices   = []byte("choices")
	keyObject    = []byte("object")
	keyMessage   = []byte("message")
	keyLogprobs  = []byte("logprobs")
	keyToolCalls = []byte("tool_calls")
	keyDetails   = []byte(fieldDetails)
	keyAudio     = []byte("audio")
	keyData      = []byte("data")
	completion   = []byte(`"chat.completion"`)
)

// Add reads a chunk in one pass: its members, its choices and their deltas, each value's bytes read once
// (cursors descend into the objects the chunk is merged by).
func (a *assembler) Add(ev wire.RawEvent) error {
	if ev.Comment {
		return nil
	}
	d := ev.Data
	if i := jsonscan.SkipSpace(d, 0); i >= len(d) || d[i] != '{' {
		return nil // [DONE]
	}
	a.started = true
	var top, arr jsonscan.Cursor
	top.Reset(d, 0)
	for {
		k, vs, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.IsName(k, "choices") && d[vs] == '[':
			choices, err := a.t.Array(jsonasm.Root, keyChoices)
			if err != nil {
				return err
			}
			arr.Reset(d, vs)
			for {
				_, cs, ok := arr.Next()
				if !ok {
					break
				}
				if d[cs] != '{' {
					arr.Skip()
					continue
				}
				end, err := a.choice(choices, d, cs)
				if err != nil {
					return err
				}
				arr.Past(end)
			}
			if err := arr.Err(); err != nil {
				return err
			}
			top.Past(arr.End())
		case jsonscan.IsName(k, "obfuscation"):
			top.Skip()
		case jsonscan.IsName(k, "object"):
			top.Skip()
			a.t.Set(jsonasm.Root, k, completion)
		default:
			a.t.Set(jsonasm.Root, k, d[vs:top.Skip()])
		}
	}
	return top.Err()
}

// index is an element's index member; 0 where it has none (as the stream decoder reads it). The index
// comes first in the chunks of the APIs read here, where it is found without reading the rest.
func index(v []byte) int64 {
	if x, ok := jsonscan.Find(v, "index"); ok {
		if n, ok := jsonscan.Int(x); ok {
			return int64(n)
		}
	}
	return 0
}

func isObject(v []byte) bool { return len(v) > 0 && v[0] == '{' }
func isArray(v []byte) bool  { return len(v) > 0 && v[0] == '[' }

// choice merges the choice at d[at] into its element of choices, and returns where it ends.
func (a *assembler) choice(choices jsonasm.Node, d []byte, at int) (int, error) {
	el, _ := a.t.Elem(choices, index(d[at:]))
	var ch, dl jsonscan.Cursor
	ch.Reset(d, at)
	for {
		k, vs, ok := ch.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.IsName(k, "delta") && d[vs] == '{':
			msg, err := a.t.Object(el, keyMessage)
			if err != nil {
				return 0, err
			}
			dl.Reset(d, vs)
			for {
				dk, dvs, ok := dl.Next()
				if !ok {
					break
				}
				if err := a.delta(msg, dk, d[dvs:dl.Skip()]); err != nil {
					return 0, err
				}
			}
			if err := dl.Err(); err != nil {
				return 0, err
			}
			ch.Past(dl.End())
		case jsonscan.IsName(k, "logprobs") && d[vs] == '{':
			end := ch.Skip()
			lp, err := a.t.Object(el, keyLogprobs)
			if err == nil {
				err = a.appendArrays(lp, d[vs:end])
			}
			if err != nil {
				return 0, err
			}
		default:
			a.t.Set(el, k, d[vs:ch.Skip()])
		}
	}
	return ch.End(), ch.Err()
}

// appendArrays sets an object's members from v's, an array's elements appended to those it has.
func (a *assembler) appendArrays(obj jsonasm.Node, v []byte) error {
	var err error
	_, serr := jsonscan.Each(v, 0, func(m jsonscan.Member) bool {
		mv := v[m.Start:m.End]
		if isArray(mv) {
			err = a.appendElems(obj, m.Key, mv)
		} else {
			a.t.Set(obj, m.Key, mv)
		}
		return err == nil
	})
	if serr != nil {
		return serr
	}
	return err
}

func (a *assembler) appendElems(obj jsonasm.Node, key, arr []byte) error {
	n, err := a.t.Array(obj, key)
	if err != nil {
		return err
	}
	_, err = jsonscan.Elements(arr, 0, func(s, e int) bool {
		a.t.Append(n, arr[s:e])
		return true
	})
	return err
}

// delta merges one member of a delta into the message.
func (a *assembler) delta(msg jsonasm.Node, k, v []byte) error {
	switch {
	case jsonscan.IsName(k, "content"), jsonscan.IsName(k, "refusal"), jsonscan.IsName(k, fieldReasoningContent), jsonscan.IsName(k, fieldReasoning):
		a.t.AppendText(msg, k, v)
	case jsonscan.IsName(k, "tool_calls") && isArray(v):
		return a.each(msg, keyToolCalls, v, a.toolCall)
	case jsonscan.IsName(k, "function_call") && isObject(v):
		return a.function(msg, k, v) // the legacy single call: its name first, its arguments in pieces
	case jsonscan.IsName(k, fieldDetails) && isArray(v):
		return a.each(msg, keyDetails, v, func(arr jsonasm.Node, e []byte) error { return a.detail(msg, arr, e) })
	case jsonscan.IsName(k, "audio") && isObject(v):
		au, err := a.t.Object(msg, keyAudio)
		if err != nil {
			return err
		}
		_, err = jsonscan.Each(v, 0, func(am jsonscan.Member) bool {
			av := v[am.Start:am.End]
			switch {
			case am.Is("data"):
				a.t.AppendBase64(au, keyData, av)
			case am.Is("transcript"):
				a.t.AppendText(au, am.Key, av)
			default:
				a.t.Set(au, am.Key, av)
			}
			return true
		})
		return err
	case (jsonscan.IsName(k, "annotations") || jsonscan.IsName(k, "images")) && isArray(v):
		return a.appendElems(msg, k, v)
	default:
		a.t.Set(msg, k, v)
	}
	return nil
}

// each merges the elements of an array member into the member's elements.
func (a *assembler) each(obj jsonasm.Node, key, v []byte, merge func(arr jsonasm.Node, e []byte) error) error {
	arr, err := a.t.Array(obj, key)
	if err != nil {
		return err
	}
	_, serr := jsonscan.Elements(v, 0, func(s, e int) bool {
		if isObject(v[s:e]) {
			err = merge(arr, v[s:e])
		}
		return err == nil
	})
	if serr != nil {
		return serr
	}
	return err
}

func (a *assembler) toolCall(arr jsonasm.Node, c []byte) error {
	el, _ := a.t.Elem(arr, index(c))
	var err error
	_, serr := jsonscan.Each(c, 0, func(m jsonscan.Member) bool {
		v := c[m.Start:m.End]
		if m.Is("index") {
			return true // where the call is in the stream: a whole message's calls are in their order
		}
		if (m.Is("function") || m.Is("custom")) && isObject(v) {
			err = a.function(el, m.Key, v)
		} else {
			a.t.Set(el, m.Key, v)
		}
		return err == nil
	})
	if serr != nil {
		return serr
	}
	return err
}

// function merges a call's function (or custom tool) object into the one it continues: its arguments (or
// input) appended as text, its other members set.
func (a *assembler) function(parent jsonasm.Node, key, v []byte) error {
	fn, err := a.t.Object(parent, key)
	if err != nil {
		return err
	}
	_, err = jsonscan.Each(v, 0, func(fm jsonscan.Member) bool {
		if fm.Is("arguments") || fm.Is("input") {
			a.t.AppendText(fn, fm.Key, v[fm.Start:fm.End])
		} else {
			a.t.Set(fn, fm.Key, v[fm.Start:fm.End])
		}
		return true
	})
	return err
}

// detail merges a reasoning_details block into the one it continues: the one of its index, else of its
// id, else the last of its type (as the stream decoder reads them).
func (a *assembler) detail(msg, arr jsonasm.Node, d []byte) error {
	var idx, id, typ []byte
	if _, err := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		switch v := d[m.Start:m.End]; {
		case m.Is("index") && !jsonscan.IsNull(v):
			idx = v
		case m.Is("id") && len(v) > 2 && v[0] == '"':
			id = v
		case m.Is("type"):
			typ = v
		}
		return true
	}); err != nil {
		return err
	}
	var el jsonasm.Node
	last := a.last(msg)
	switch n, isInt := jsonscan.Int(idx); {
	case isInt:
		el, _ = a.t.Elem(arr, int64(n))
		last.typ = last.typ[:0]
	case idx != nil:
		el, _ = a.t.ElemKey(arr, idx)
		last.typ = last.typ[:0]
	case id != nil:
		el, _ = a.t.ElemKey(arr, id)
		last.typ = last.typ[:0]
	case len(last.typ) > 0 && bytes.Equal(last.typ, typ):
		el = last.el
	default:
		el = a.t.NewElem(arr)
		last.el, last.typ = el, append(last.typ[:0], typ...)
	}
	_, err := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		v := d[m.Start:m.End]
		if m.Is("text") || m.Is("summary") {
			a.t.AppendText(el, m.Key, v)
		} else {
			a.t.Set(el, m.Key, v)
		}
		return true
	})
	return err
}

// last is a message's last reasoning detail keyed by neither index nor id.
func (a *assembler) last(msg jsonasm.Node) *lastDetail {
	for i := range a.details {
		if a.details[i].msg == msg {
			return &a.details[i]
		}
	}
	a.details = append(a.details, lastDetail{msg: msg})
	return &a.details[len(a.details)-1]
}

func (a *assembler) Body() ([]byte, error) {
	if !a.started {
		return nil, errors.New("the stream has no chunk")
	}
	if _, ok := a.t.Member(jsonasm.Root, keyObject); !ok {
		a.t.Set(jsonasm.Root, keyObject, completion) // chunks without one (some compatible APIs) still assemble into the object
	}
	return a.t.AppendTo(make([]byte, 0, a.t.Size()))
}
