package dschat

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher): the generation response (output, usage, request_id) and its stream events,
// each a whole response so far (https://help.aliyun.com/zh/model-studio/qwen-api-reference, checked
// 2026-11-19). The response names no model.

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"input_tokens": patch.Leaf, "output_tokens": patch.Leaf, "total_tokens": patch.Leaf, "cached_tokens": patch.Leaf,
	"prompt_tokens_details": patch.Leaf, "input_tokens_details": patch.Leaf, "output_tokens_details": patch.Leaf,
	"image_tokens": patch.Leaf, "video_tokens": patch.Leaf, "audio_tokens": patch.Leaf, "plugins": patch.Leaf,
	"output_image_count": patch.Leaf, "image_count": patch.Leaf, "input_image_count": patch.Leaf,
}}

var callShape = &patch.Shape{Open: true, Members: map[string]*patch.Shape{"id": {Role: patch.ID}}}

var choiceShape = patch.Obj(patch.KindChoice, []string{"finish_reason", "index", "logprobs"}, map[string]*patch.Shape{
	"message": patch.Obj(patch.KindMessage, []string{"role", "content", "reasoning_content", "name", "partial"},
		map[string]*patch.Shape{"tool_calls": patch.List(callShape)}),
})

var responseShape = patch.Obj(patch.KindResponse, []string{"request_id", "status_code", "code", "message"}, map[string]*patch.Shape{
	"output": patch.Obj("", []string{"text", "finish_reason", "search_info"}, map[string]*patch.Shape{"choices": patch.List(choiceShape)}),
	"usage":  usageShape,
})

// eventNames are the event names of DashScope streams.
var eventNames = sse.NewNames("result", dsapi.ErrorEvent)

func (c *Codec) buildSpec() *patch.Spec {
	return &patch.Spec{
		Body:    responseShape,
		Event:   func(wire.RawEvent) *patch.Shape { return responseShape },
		UsageAt: "usage",
		// output, which every DashScope answer carries ({request_id, output, usage}); an error body has none
		Identity:    []patch.Ident{patch.Is("output")},
		Reasoning:   []patch.Mark{{Path: []string{"output", "choices", "[]", "message"}, Members: []string{"reasoning_content"}}},
		DecodeUsage: func(raw []byte) (*neutral.Usage, error) { return c.decodeUsage(raw) },
		BodyStop:    bodyStop,
	}
}

// bodyStop reads a body's stop as the decoder does: its first choice's finish_reason, or, where its
// output has no choices but a text, the output's own.
func bodyStop(body []byte) (neutral.StopReason, wire.Span) {
	if cs, ok := jsonscan.Path(body, "output", "choices"); ok {
		if c, ok := patch.FirstElement(cs); ok {
			return atStop(body, c, "finish_reason")
		}
	}
	if t, ok := jsonscan.Path(body, "output", "text"); ok && !jsonscan.IsNull(bytes.TrimSpace(t)) {
		out, _ := jsonscan.Find(body, "output")
		return atStop(body, out, "finish_reason")
	}
	return "", wire.Span{}
}

// atStop reads the finish_reason member name of obj (in body).
func atStop(body, obj []byte, name string) (neutral.StopReason, wire.Span) {
	v, ok := jsonscan.Find(obj, name)
	v = bytes.TrimSpace(v)
	at := patch.At(body, v)
	sp := wire.StringSpan(body, at, at+len(v))
	if !ok || sp.End == 0 {
		return "", wire.Span{}
	}
	if r := stopReason(string(wire.Unquoted(body, sp))); r != "" {
		return r, sp
	}
	return "", wire.Span{} // "null": still generating
}

func (c *Codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return c.spec.PatchBody(dst, body, p, add)
}

func (c *Codec) ScanBody(body []byte) (wire.BodyScan, error) {
	return c.spec.ScanBody(body)
}

func (c *Codec) ReportsModel() bool { return c.spec.ReportsModel() }

func (c *Codec) BodyReasoning(body []byte) (bool, error) { return c.spec.BodyReasoning(body) }

func (c *Codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	if ev.Name == dsapi.ErrorEvent {
		return wire.Patched{}, nil
	}
	return c.spec.PatchEvent(dst, ev, p, add, spans)
}

// finishedRaw reports whether a finish reason value other than null and DashScope's "null" is set.
func finishedRaw(v []byte) bool {
	return len(v) > 2 && v[0] == '"' && string(v) != `"null"`
}

// ScanEvent tells what an event is, in one pass over it: each carries the usage so far, read only on the
// one with a finish reason, which ends the output and carries the final usage. The text of the output's
// text and of the choices' content, reasoning and tool call arguments is spanned.
func (c *Codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	switch {
	case ev.Comment:
		info.Heartbeat = true
		return nil
	case ev.Name == dsapi.ErrorEvent:
		info.Failed, info.Terminal = true, true
		return nil
	}
	d := ev.Data
	var usageRaw []byte
	var top jsonscan.Cursor
	top.Reset(d, 0)
	for {
		k, at, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.Is(k, "usage"):
			usageRaw = d[at:top.Skip()]
		case jsonscan.Is(k, "output"):
			// of an output named twice the last holds, as a decoder reads it
			info.Complete = false
			info.ResetStop()
			if d[at] != '{' {
				top.Skip()
				break
			}
			end, err := scanOutput(d, at, info)
			if err != nil {
				return err
			}
			top.Past(end)
		default:
			top.Skip()
		}
	}
	if err := top.Err(); err != nil {
		return err
	}
	if info.Complete && !jsonscan.IsNull(usageRaw) {
		u, err := c.scanUsage(usageRaw)
		info.TakeUsage(d, usageRaw, u, err) // unreadable, it is the event's UsageErr
		info.FinalUsage = true
	}
	return nil
}

// scanOutput reads the output object at d[at] of an event ScanEvent scans: its finish reason, its text
// and its choices' messages. It returns where the object ends. It is a function of its own so that its
// cursors are not in ScanEvent's frame, which the usage's reading goes through.
func scanOutput(d []byte, at int, info *wire.Scan) (int, error) {
	var out, choices, choice, msg jsonscan.Cursor
	// the stop is the first choice's finish_reason, or where the output has no choices but a text, its
	// own (as the decoder reads it); a tool call is the first choice's
	var outStop, choiceStop [2]int
	text, nc := false, 0
	// of a member named twice the last holds: the output's own finish, the choices list's
	outDone, choicesDone := false, false
	out.Reset(d, at)
	for {
		field, os, ok := out.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.Is(field, "finish_reason"):
			end := out.Skip()
			outDone = finishedRaw(d[os:end])
			outStop = [2]int{os, end}
		case jsonscan.Is(field, "text"):
			end := out.Skip()
			text = true // the decoder takes the member, null too (TakeRaw), and reads the output's stop
			if patch.Text(info, d, os, end, false) {
				info.Content, info.Answer = true, true
			}
		case jsonscan.Is(field, "choices") && d[os] != '[':
			nc, choiceStop, choicesDone = 0, [2]int{}, false
			out.Skip()
		case jsonscan.Is(field, "choices"):
			nc, choiceStop, choicesDone = 0, [2]int{}, false
			choices.Reset(d, os)
			for {
				_, cs, ok := choices.Next()
				if !ok {
					break
				}
				nc++
				if d[cs] != '{' {
					choices.Skip()
					continue
				}
				choice.Reset(d, cs)
				choiceDone := false
				for {
					ck, vs, ok := choice.Next()
					if !ok {
						break
					}
					switch {
					case jsonscan.Is(ck, "finish_reason"):
						end := choice.Skip()
						choiceDone = finishedRaw(d[vs:end]) // of one named twice, the last
						if nc == 1 {
							choiceStop = [2]int{vs, end}
						}
					case jsonscan.Is(ck, "message") && d[vs] == '{':
						msg.Reset(d, vs)
						for {
							mk, ms, ok := msg.Next()
							if !ok {
								break
							}
							end := msg.Skip()
							switch {
							case jsonscan.Is(mk, "content"), jsonscan.Is(mk, "reasoning_content"):
								reasoning := jsonscan.Is(mk, "reasoning_content")
								whole := d[ms] != '"' && patch.Filled(d[ms:end]) // multimodal content, as a list
								f := patch.Text(info, d, ms, end, reasoning) || whole
								info.Content = info.Content || f
								info.Answer = info.Answer || f && !reasoning
								info.Shows = info.Shows || whole
							case jsonscan.Is(mk, "tool_calls"):
								// as Chat Completions': a call's name is seen, its arguments by their text
								f := patch.Filled(d[ms:end])
								if d[ms] == '[' {
									_, named, shown, err := patch.ToolArguments(info, d, ms)
									if err != nil {
										return 0, err
									}
									info.ToolCall, info.Shows = info.ToolCall || named && nc == 1, info.Shows || shown || named && nc > 1
								} else {
									info.Shows = info.Shows || f
								}
								info.Content, info.Answer = info.Content || f, info.Answer || f
							}
						}
						if err := msg.Err(); err != nil {
							return 0, err
						}
						choice.Past(msg.End())
					default:
						choice.Skip()
					}
				}
				if err := choice.Err(); err != nil {
					return 0, err
				}
				choicesDone = choicesDone || choiceDone
				choices.Past(choice.End())
			}
			if err := choices.Err(); err != nil {
				return 0, err
			}
			out.Past(choices.End())
		default:
			out.Skip()
		}
	}
	if err := out.Err(); err != nil {
		return 0, err
	}
	info.Complete = outDone || choicesDone
	switch {
	case nc > 0 && choiceStop[1] > 0:
		info.SetStop(d, choiceStop[0], choiceStop[1], stopWord)
	case nc == 0 && text && outStop[1] > 0:
		info.SetStop(d, outStop[0], outStop[1], stopWord)
	}
	return out.End(), nil
}

func (*Codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, eventNames)
}

// NewRawWriter writes events as DashScope frames them: id, event, the HTTP status comment, data.
func (*Codec) NewRawWriter(w io.Writer) wire.Writer { return &rawWriter{w: w} }

type rawWriter struct {
	w   io.Writer
	buf []byte
}

func (r *rawWriter) Write(ev wire.RawEvent) error {
	if ev.Frame != nil {
		_, err := r.w.Write(ev.Frame)
		return err
	}
	b := r.buf[:0]
	if ev.Comment {
		b = append(append(append(b, ':'), ev.Data...), "\n\n"...)
	} else {
		if ev.ID != nil {
			b = append(append(append(b, "id:"...), ev.ID...), '\n')
		}
		if ev.Name != "" {
			b = append(append(append(b, "event:"...), ev.Name...), '\n')
		}
		status := 200
		if ev.Name == dsapi.ErrorEvent {
			status = dsapi.StreamError("", ev.Data).Status
		}
		if status != 0 {
			b = append(strconv.AppendInt(append(b, ":HTTP_STATUS/"...), int64(status), 10), '\n')
		}
		data := ev.Data
		for {
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				b = append(append(append(b, "data:"...), data...), '\n')
				break
			}
			b = append(append(append(b, "data:"...), data[:i]...), '\n')
			data = data[i+1:]
		}
		b = append(b, '\n')
	}
	r.buf = b
	_, err := r.w.Write(b)
	return err
}

// scanUsage reads a usage object's counts as decodeUsage reads them, in one pass over it and without the
// members decodeUsage keeps for writing the object back: the usage of a passthrough. A count that is not
// one, or a details object that is not an object, is left out and named in Unread as decodeUsage has it,
// never a count of 0.
func (c *Codec) scanUsage(raw []byte) (*neutral.Usage, error) {
	// the members with members of their own are read by functions of their own, so that their iterators
	// are not in this frame: a stream's Scan reads its usage at its deepest
	u := &neutral.Usage{}
	var s usageScan
	it := jsonscan.Open(raw)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		v := raw[m.Start:m.End]
		var err error
		switch {
		case m.Is("input_tokens"):
			readCount(u, "input_tokens", v, &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
		case m.Is("output_tokens"):
			readCount(u, "output_tokens", v, &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
		case m.Is("cached_tokens"):
			s.cr.top, s.cr.hasTop = readCount(u, "cached_tokens", v, &s.cr.topN, cacheReadCount)
		case m.Is("prompt_tokens_details"):
			err = s.promptDetails(u, v)
		case m.Is("input_tokens_details"):
			err = tokenDetails(u, v, 0)
		case m.Is("output_tokens_details"):
			err = tokenDetails(u, v, 1)
		case m.Is("plugins"):
			searchCount(u, v)
		default:
			s.image(m, v)
		}
		if err != nil {
			return nil, c.usageErr(err)
		}
	}
	if err := it.Err(); err != nil {
		return nil, c.usageErr(err)
	}
	s.finish(u)
	return u, nil
}

// usageScan is what scanUsage reads beyond the counts it sets as it goes: the cache counts, which are
// read together once all are, and the image counts' values.
type usageScan struct {
	cr     cacheRead
	cw     cacheWrites
	images [len(imageFields)][]byte
}

// usageErr is the error of a usage object that cannot be read.
//
//go:noinline
func (c *Codec) usageErr(err error) error {
	return fmt.Errorf("%s usage: %w", c.name, err)
}

// detailsObject reads a details member's value: false where it is null, or no object (unread, standing
// for no count apart).
func detailsObject(u *neutral.Usage, name string, v []byte) bool {
	switch {
	case jsonscan.IsNull(v):
		return false
	case v[0] != '{':
		u.AddUnread(name, v, neutral.UsageCount{})
		return false
	}
	return true
}

// promptDetails reads prompt_tokens_details: the cache counts, the last of a member named twice.
func (s *usageScan) promptDetails(u *neutral.Usage, v []byte) error {
	// the last of the object named twice
	s.cr.detN, s.cr.det, s.cr.hasDet, s.cw = 0, false, false, cacheWrites{}
	forget(u, "prompt_tokens_details")
	if !detailsObject(u, "prompt_tokens_details", v) {
		return nil
	}
	pt := jsonscan.Open(v)
	for {
		pm, ok := pt.Next()
		if !ok {
			break
		}
		pv := v[pm.Start:pm.End]
		switch {
		case pm.Is("cached_tokens"):
			s.cr.det, s.cr.hasDet = readCount(u, "prompt_tokens_details.cached_tokens", pv, &s.cr.detN, cacheReadCount)
		case pm.Is("cache_creation_input_tokens"):
			s.cw.hasCreated, _ = readCount(u, "prompt_tokens_details.cache_creation_input_tokens", pv, &s.cw.created, createdCount)
		case pm.Is("cache_creation"):
			s.cw.has5m, s.cw.came5m = false, false
			if detailsObject(u, "prompt_tokens_details.cache_creation", pv) {
				if x, ok := last(pv, "ephemeral_5m_input_tokens"); ok {
					s.cw.has5m, s.cw.came5m = readCount(u, "prompt_tokens_details.cache_creation.ephemeral_5m_input_tokens", x, &s.cw.by5m, fiveCount)
				}
			}
		}
	}
	return pt.Err()
}

// forget drops the unread counts of the details object name and the object itself, read again (an
// object named twice: the last is read).
func forget(u *neutral.Usage, name string) {
	for i := 0; i < len(u.Unread); i++ {
		if n := u.Unread[i].Name; strings.HasPrefix(n, name) && (len(n) == len(name) || n[len(name)] == '.') {
			wire.Forget(u, n)
			i--
		}
	}
}

// last is the value of the last member of the object b named name (as encoding/json reads one named
// twice), or ok false.
func last(b []byte, name string) (v []byte, ok bool) {
	it := jsonscan.Open(b)
	for {
		m, more := it.Next()
		if !more {
			return v, ok
		}
		if m.Is(name) {
			v, ok = b[m.Start:m.End], true
		}
	}
}

// tokenDetails reads input_tokens_details (side 0) or output_tokens_details (side 1): the counts by
// modality, and on the output side reasoning_tokens, the last of a member named twice.
func tokenDetails(u *neutral.Usage, v []byte, side int) error {
	names := &detailNames[side]
	forget(u, names[0])
	if !detailsObject(u, names[0], v) {
		return nil
	}
	by := &u.InputByModality
	if side == 1 {
		by = &u.OutputByModality
		u.ReasoningTokens = 0
		u.Reported &^= neutral.UsageReasoningTokens
	}
	*by = nil // the last of the object named twice
	dt := jsonscan.Open(v)
	for {
		dm, ok := dt.Next()
		if !ok {
			break
		}
		dv := v[dm.Start:dm.End]
		if side == 1 && dm.Is("reasoning_tokens") {
			readCount(u, "output_tokens_details.reasoning_tokens", dv, &u.ReasoningTokens, neutral.CountOf(neutral.UsageReasoningTokens))
			continue
		}
		for i, mo := range detailModalities {
			if len(dm.Key) != len(mo)+len("_tokens") || string(dm.Key[:len(mo)]) != mo || string(dm.Key[len(mo):]) != "_tokens" {
				continue
			}
			var n int
			if read, _ := readCount(u, names[1+i], dv, &n, neutral.CountIn(sideMaps[side], mo)); !read {
				delete(*by, mo) // the last of a member named twice
				continue
			}
			if *by == nil {
				*by = map[string]int{}
			}
			(*by)[mo] = n
		}
	}
	if len(*by) == 0 {
		*by = nil
	}
	return dt.Err()
}

// searchCount reads plugins: the search plugin's count, web searches, whatever its other members.
func searchCount(u *neutral.Usage, v []byte) {
	u.ToolUses = nil // the last of plugins named twice
	if !detailsObject(u, "plugins", v) {
		return
	}
	sr, ok := last(v, "search")
	if !ok || !detailsObject(u, "plugins.search", sr) {
		return
	}
	count, ok := last(sr, "count")
	var n int
	if ok {
		if read, _ := readCount(u, "plugins.search.count", count, &n, neutral.CountIn(neutral.UsageToolUses, "web_search")); read {
			u.ToolUses = map[string]int{"web_search": n}
		}
	}
}

// image keeps member m's value where it is an image count.
func (s *usageScan) image(m jsonscan.Member, v []byte) {
	for i, field := range imageFields {
		if m.Is(field) {
			s.images[i] = v
		}
	}
}

// finish sets the cache counts and the image counts read.
func (s *usageScan) finish(u *neutral.Usage) {
	s.cw.set(u)
	s.cr.set(u)
	imageUnits(u, &s.images)
}

// stopWord reads a stop reason's text as stopReason does, allocating nothing.
func stopWord(b []byte) neutral.StopReason { return stopReason(string(b)) }
