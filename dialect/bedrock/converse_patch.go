package bedrock

import (
	"bytes"
	"io"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher) of Converse: the response and the ConverseStream events (Converse and
// ConverseStream API references, checked 2026-11-19). The response names no model; content blocks are
// kept whole but for tool use ids.

var converseUsage = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"inputTokens": patch.Leaf, "outputTokens": patch.Leaf, "totalTokens": patch.Leaf,
	"cacheReadInputTokens": patch.Leaf, "cacheWriteInputTokens": patch.Leaf, "cacheDetails": patch.Leaf,
}}

var toolUseID = &patch.Shape{Open: true, Members: map[string]*patch.Shape{"toolUseId": {Role: patch.ID}}}

var converseBlock = &patch.Shape{Open: true, Members: map[string]*patch.Shape{"toolUse": toolUseID, "toolResult": toolUseID}}

// converseBody is the shape of a Converse response.
var converseBody = patch.Obj(patch.KindResponse, []string{"stopReason", "metrics", "additionalModelResponseFields",
	"trace", "performanceConfig", "serviceTier"}, map[string]*patch.Shape{
	"output": patch.Obj("", nil, map[string]*patch.Shape{
		"message": patch.Obj(patch.KindMessage, []string{"role"}, map[string]*patch.Shape{"content": patch.List(converseBlock)}),
	}),
	"usage": converseUsage,
})

// converseEvents are the shapes of the ConverseStream events' payloads, by event type.
var converseEvents = map[string]*patch.Shape{
	"messageStart":      patch.Obj("", []string{"role", "p"}, nil),
	"contentBlockStart": patch.Obj("", []string{"contentBlockIndex", "p"}, map[string]*patch.Shape{"start": converseBlock}),
	"contentBlockDelta": patch.Obj("", []string{"contentBlockIndex", "delta", "p"}, nil),
	"contentBlockStop":  patch.Obj("", []string{"contentBlockIndex", "p"}, nil),
	"messageStop":       patch.Obj("", []string{"stopReason", "additionalModelResponseFields", "p"}, nil),
	"metadata": patch.Obj(patch.KindResponse, []string{"metrics", "trace", "performanceConfig", "serviceTier", "p"},
		map[string]*patch.Shape{"usage": converseUsage}),
}

var converseSpec = &patch.Spec{
	Body:    converseBody,
	Event:   func(ev wire.RawEvent) *patch.Shape { return converseEvents[ev.Name] },
	UsageAt: "usage",
	// output and stopReason, which every Converse answer carries
	// (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_Converse.html, response syntax)
	Identity:    []patch.Ident{patch.Is("output"), patch.Is("stopReason")},
	Reasoning:   converseReasoning,
	DecodeUsage: func(raw []byte) (*neutral.Usage, error) { return decodeUsage(raw) },
	BodyStop:    converseStop,
}

// converseStop reads a Converse body's stopReason as the decoder does.
var converseStop = patch.BodyStopAt(stopWord, "stopReason")

// converseEvent is the event type a ConverseStream payload's name says, without allocating; "" when it
// names none.
func converseEvent(name []byte) string {
	switch string(name) {
	case "messageStart":
		return "messageStart"
	case "contentBlockStart":
		return "contentBlockStart"
	case "contentBlockDelta":
		return "contentBlockDelta"
	case "contentBlockStop":
		return "contentBlockStop"
	case "messageStop":
		return "messageStop"
	case "metadata":
		return "metadata"
	}
	return ""
}

// startShown reports whether a block's start shows a client something besides a tool call's name: a whole block, text
// or reasoning it already carries that is seen (a signature is not); an empty text or reasoning block is
// seen from its first delta that is.
func startShown(start []byte) bool {
	var c, r jsonscan.Cursor
	c.Reset(start, 0)
	for {
		k, vs, ok := c.Next()
		if !ok {
			return false
		}
		if jsonscan.Is(k, "reasoningContent") && start[vs] == '{' {
			r.Reset(start, vs)
			for {
				rk, rs, ok := r.Next()
				if !ok {
					break
				}
				if end := r.Skip(); !jsonscan.Is(rk, "signature") && patch.Shown(start[rs:end]) {
					return true
				}
			}
			c.Past(r.End())
			continue
		}
		v := start[vs:c.Skip()]
		if jsonscan.Is(k, "toolUse") {
			continue // a tool call: its name is Scan.ToolCall, its input comes in deltas
		}
		if jsonscan.Is(k, "text") && patch.Shown(v) || !jsonscan.Is(k, "text") && patch.Filled(v) {
			return true
		}
	}
}

// scanConverse tells what a ConverseStream event (by type and payload) is: deltas with data and tool use
// starts are content (their text, reasoning text and tool input spanned), messageStop and metadata may end
// the stream, metadata carries the final usage.
func scanConverse(typ string, data []byte, info *wire.Scan) error {
	switch typ {
	case "contentBlockStart":
		info.Content = true
		info.Answer = patch.Has(data, "start", "toolUse")
		info.ToolCall = info.Answer
		start, _ := jsonscan.Find(data, "start")
		info.Shows = startShown(start)
	case "contentBlockDelta":
		// the delta: text, reasoning (reasoningContent's text, or its signature), a tool's input
		var top, delta, inner jsonscan.Cursor
		top.Reset(data, 0)
		for {
			k, at, ok := top.Next()
			if !ok {
				break
			}
			if jsonscan.Is(k, "p") {
				// Bedrock pads events with a string of random length
				if end := top.Skip(); end-at >= 2 && data[at] == '"' {
					info.AddNoise(at+1, end-1)
				}
				continue
			}
			if !jsonscan.Is(k, "delta") || data[at] != '{' {
				top.Skip()
				continue
			}
			delta.Reset(data, at)
			for {
				dk, vs, ok := delta.Next()
				if !ok {
					break
				}
				switch {
				case jsonscan.Is(dk, "text"):
					if patch.Text(info, data, vs, delta.Skip(), false) {
						info.Content, info.Answer = true, true
					}
				case (jsonscan.Is(dk, "reasoningContent") || jsonscan.Is(dk, "toolUse")) && data[vs] == '{':
					reasoning := jsonscan.Is(dk, "reasoningContent")
					inner.Reset(data, vs)
					for {
						ik, is, ok := inner.Next()
						if !ok {
							break
						}
						end := inner.Skip()
						f := false
						if jsonscan.Is(ik, "text") || jsonscan.Is(ik, "input") {
							f = patch.Text(info, data, is, end, reasoning)
						} else {
							f = patch.Filled(data[is:end])
							// redacted reasoning is seen, a signature is not
							info.Shows = info.Shows || f && !jsonscan.Is(ik, "signature")
						}
						info.Content = info.Content || f
						info.Answer = info.Answer || f && !reasoning
					}
					if err := inner.Err(); err != nil {
						return err
					}
					delta.Past(inner.End())
				default:
					f := patch.Filled(data[vs:delta.Skip()])
					info.Content = info.Content || f
					info.Shows = info.Shows || f && !jsonscan.Is(dk, "citation") // media, a tool's result
				}
			}
			if err := delta.Err(); err != nil {
				return err
			}
			top.Past(delta.End())
		}
		return top.Err()
	case "messageStop":
		info.Complete = true
		patch.StopAt(info, data, stopWord, "stopReason")
	case "metadata":
		info.Complete = true
		if raw, ok := jsonscan.Find(data, "usage"); ok && !jsonscan.IsNull(bytes.TrimSpace(raw)) {
			u, err := decodeUsage(raw)
			info.TakeUsage(data, raw, u, err) // unreadable, it is the event's UsageErr
			info.FinalUsage = true
		}
	default:
		if runtime.IsException(typ) {
			info.Failed, info.Terminal = true, true
		}
	}
	return nil
}

func (converse) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return converseSpec.PatchBody(dst, body, p, add)
}

func (converse) ScanBody(body []byte) (wire.BodyScan, error) {
	return converseSpec.ScanBody(body)
}

func (converse) ReportsModel() bool { return converseSpec.ReportsModel() }

func (converse) BodyReasoning(body []byte) (bool, error) { return converseSpec.BodyReasoning(body) }

func (converse) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	return converseSpec.PatchEvent(dst, ev, p, add, spans)
}

func (converse) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	return scanConverse(ev.Name, ev.Data, info)
}

func (converse) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return runtime.NewRawEvents(r, buf)
}

func (converse) NewRawWriter(w io.Writer) wire.Writer { return &runtime.RawWriter{W: w} }

// The parts of Converse's patching that Nova on InvokeModel shares: its response body is Converse's, and
// each of its stream chunks holds one ConverseStream event.

// converseReasoning marks a Converse body's reasoning: a content block of the output message that is a
// reasoningContent block (https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_ContentBlock.html,
// checked 2026-11-19).
var converseReasoning = []patch.Mark{{Path: []string{"output", "message", "content", "[]"}, Members: []string{"reasoningContent"}}}

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder), also for
// the bodies of Converse's shape. Converse states no service mode in its usage.
func (converse) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

// ConverseReasoning is where a Converse body carries reasoning, for bodies of its shape.
func (converse) ConverseReasoning() []patch.Mark { return converseReasoning }

// ConverseStop reads why a Converse body's answer stopped, for bodies of its shape.
func (converse) ConverseStop(body []byte) (neutral.StopReason, wire.Span) { return converseStop(body) }

func (converse) ConverseBody() *patch.Shape              { return converseBody }
func (converse) ConverseEvents() map[string]*patch.Shape { return converseEvents }
func (converse) ConverseEvent(name []byte) string        { return converseEvent(name) }
func (converse) ScanConverse(typ string, data []byte, info *wire.Scan) error {
	return scanConverse(typ, data, info)
}

// stopWord reads a stop reason's text as stopReason does, allocating nothing.
func stopWord(b []byte) neutral.StopReason { return stopReason(string(b)) }
