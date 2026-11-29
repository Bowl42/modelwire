package interactions

import (
	"bytes"
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher): the Interaction resource, its usage and the streaming events
// (https://ai.google.dev/api/interactions-api, checked 2026-11-19); the resource echoes the request's
// settings. Steps are kept whole but for their ids.

var idShape = &patch.Shape{Role: patch.ID}

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"total_input_tokens": patch.Leaf, "input_tokens_by_modality": patch.Leaf, "total_cached_tokens": patch.Leaf,
	"cached_tokens_by_modality": patch.Leaf, "total_output_tokens": patch.Leaf, "output_tokens_by_modality": patch.Leaf,
	"total_tool_use_tokens": patch.Leaf, "tool_use_tokens_by_modality": patch.Leaf, "total_thought_tokens": patch.Leaf,
	"total_tokens": patch.Leaf, "grounding_tool_count": patch.Leaf,
}}

var stepShape = &patch.Shape{Open: true, Members: map[string]*patch.Shape{"id": idShape, "call_id": idShape}}

var interactionShape = patch.Obj(patch.KindResponse, []string{
	"object", "agent", "status", "created", "updated", "role", "errors", "error", "service_tier",
	"previous_interaction_id", "input", "system_instruction", "tools", "tool_choice", "generation_config",
	"agent_config", "response_format", "response_mime_type", "response_modalities", "background", "store",
}, map[string]*patch.Shape{"id": idShape, "model": {Role: patch.Model}, "steps": patch.List(stepShape), "usage": usageShape})

var eventShape = patch.Obj("", []string{"event_type", "event_id", "index", "delta", "status", "error"},
	map[string]*patch.Shape{"interaction": interactionShape, "interaction_id": idShape, "step": stepShape, "usage": usageShape})

// stepEventShape is the shape of the events a step's life is told in (step.start, step.delta,
// step.stop), which the reference gives no interaction or usage: a patch of the model or the usage
// passes them by without walking them.
var stepEventShape = patch.Obj("", []string{"event_type", "event_id", "index", "delta", "status", "error"},
	map[string]*patch.Shape{"interaction_id": idShape, "step": stepShape})

// shapeOf is an event's shape by its server-sent event name; an event without a name of a step's life
// has every member an event may have.
func shapeOf(ev wire.RawEvent) *patch.Shape {
	switch ev.Name {
	case "step.start", "step.delta", "step.stop":
		return stepEventShape
	}
	return eventShape
}

var spec = &patch.Spec{
	Body:    interactionShape,
	Event:   shapeOf,
	UsageAt: "usage",
	// an Interaction resource: status, and steps or updated, among the members the reference marks
	// required (https://aistudio.google.com/api-reference/interactions-api.md, checked 2026-11-20); steps
	// and updated set it apart from a Responses body, which has a status too
	Identity:    []patch.Ident{patch.Is("status"), patch.AnyOf("steps", "updated")},
	Reasoning:   []patch.Mark{{Path: []string{"steps", "[]"}, Members: []string{"type"}, Values: []string{`"thought"`}}},
	DecodeUsage: func(raw []byte) (*neutral.Usage, error) { return decodeUsage(raw) },
	BodyStop:    bodyStop,
}

// bodyStop reads an interaction's stop as the decoder does: by its status, and its errors where it
// failed; the status is its detail.
func bodyStop(body []byte) (neutral.StopReason, wire.Span) {
	errs, _ := jsonscan.Find(body, "errors")
	st, ok := jsonscan.Find(body, "status")
	if !ok {
		return stopReason("", errs), wire.Span{} // StopOther, as the decoder reads a body without one
	}
	st = bytes.TrimSpace(st)
	at := patch.At(body, st)
	word, _ := jsonscan.String(st) // the last status, whose span it is
	return stopReason(word, errs), wire.StringSpan(body, at, at+len(st))
}

// eventNames are the event names of Interactions streams.
var eventNames = sse.NewNames("interaction.created", "interaction.status_update", "interaction.completed",
	"step.start", "step.delta", "step.stop", "error", "done")

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	return spec.PatchEvent(dst, ev, p, add, spans)
}

func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, eventNames)
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }

// ScanEvent tells what a streaming event is by its event_type: a step delta with data is content, a
// step other than a model output or thought is content, interaction.completed carries the final usage
// (and may end the input), the done event ends the stream.
func (codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	if ev.Comment {
		info.Heartbeat = true
		return nil
	}
	if string(bytes.TrimSpace(ev.Data)) == "[DONE]" {
		info.Terminal = true
		return nil
	}
	switch string(patch.Word(ev.Data, "event_type")) {
	case "interaction.created":
		patch.ModelAt(info, ev.Data, "interaction", "model")
	case "interaction.completed":
		patch.ModelAt(info, ev.Data, "interaction", "model")
		info.Complete, info.FinalUsage = true, true
		scanUsage(ev.Data, info, "interaction", "usage")
		scanStop(ev.Data, info)
	case "interaction.status_update", "step.stop":
		scanUsage(ev.Data, info, "usage")
	case "step.start":
		scanStepStart(ev.Data, info)
	case "step.delta":
		return scanStepDelta(ev.Data, info)
	case "error":
		info.Failed, info.Terminal = true, true
	}
	return nil
}

// The events' parts are scanned by functions of their own, so that ScanEvent's frame holds none of
// their locals: the usage's path, the deepest a stream's Scan takes, goes through it.

// scanUsage reads the usage at path in event d, if any and not null; unreadable, it is the event's
// UsageErr.
func scanUsage(d []byte, info *wire.Scan, path ...string) {
	raw, ok := jsonscan.Path(d, path...)
	if !ok || jsonscan.IsNull(bytes.TrimSpace(raw)) {
		return
	}
	u, err := decodeUsage(raw)
	info.TakeUsage(d, raw, u, err)
}

// scanStepStart tells what a step.start event d starts.
func scanStepStart(d []byte, info *wire.Scan) {
	switch st := string(patch.Word(d, "step", "type")); st {
	case "model_output":
	case "thought":
		// seen when it starts with a summary seen; else from the first delta whose text is
		sum, _ := jsonscan.Path(d, "step", "summary")
		info.ReasoningStart, info.Shows = true, patch.BlocksShown(sum)
	case "function_call":
		// a call for the caller to run: its name seen, its arguments where the start carries them
		info.Content, info.Answer, info.ToolCall = true, true, true
		args, ok := jsonscan.Path(d, "step", "arguments")
		info.Shows = ok && patch.Shown(args)
	default:
		info.Content, info.Shows = true, true // a server tool's call, a whole step
	}
}

// scanStop reads the stop an interaction.completed event d gives, as the decoder reads it: by the
// interaction's status, and its errors where it failed; the status is its detail.
func scanStop(d []byte, info *wire.Scan) {
	errs, _ := jsonscan.Path(d, "interaction", "errors")
	r := stopReason(string(patch.Word(d, "interaction", "status")), errs)
	st, ok := jsonscan.Path(d, "interaction", "status")
	if !ok {
		info.StopAs(nil, 0, 0, r) // no status: StopOther, as the decoder reads it, with no detail
		return
	}
	st = bytes.TrimSpace(st)
	at := patch.At(d, st)
	info.StopAs(d, at, at+len(st), r)
}

// scanStepDelta tells what a step.delta event d is, in one pass over its delta: its type, and the members
// with data (a text, a thought summary's content, arguments, a result).
func scanStepDelta(d []byte, info *wire.Scan) error {
	var top, delta, inner jsonscan.Cursor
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
			switch {
			case jsonscan.Is(dk, "type"):
				typ = patch.Word(d[vs:delta.Skip()])
			case jsonscan.Is(dk, "text"):
				info.Content = patch.Text(info, d, vs, delta.Skip(), false) || info.Content
			case jsonscan.Is(dk, "content") && d[vs] == '{':
				inner.Reset(d, vs)
				for {
					ik, is, ok := inner.Next()
					if !ok {
						break
					}
					end := inner.Skip()
					if jsonscan.Is(ik, "text") {
						info.Content = patch.Text(info, d, is, end, false) || info.Content
					} else if !jsonscan.Is(ik, "type") {
						info.Content = info.Content || patch.Filled(d[is:end])
						info.Shows = info.Shows || patch.Shown(d[is:end])
					}
				}
				if err := inner.Err(); err != nil {
					return err
				}
				delta.Past(inner.End())
			default:
				v := d[vs:delta.Skip()]
				info.Content = info.Content || patch.Filled(v)
				// a call's arguments, media, a tool's result; a signature or a citation is not seen
				info.Shows = info.Shows || !jsonscan.Is(dk, "signature") && !jsonscan.Is(dk, "annotations") && patch.Shown(v)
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
	thought := bytes.HasPrefix(typ, []byte("thought"))
	for i := range info.Texts {
		info.Text[i].Reasoning = thought
	}
	info.Answer = info.Content && !thought
	return nil
}
