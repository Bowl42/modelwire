package generatecontent

import (
	"bytes"
	"io"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
)

// Patching (wire.Patcher): the members of GenerateContentResponse, its candidates and usageMetadata
// (https://ai.google.dev/api/generate-content#generatecontentresponse, checked 2026-11-19). Parts are kept
// whole but for function call ids.

var idShape = &patch.Shape{Role: patch.ID}

var usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
	"promptTokenCount": patch.Leaf, "cachedContentTokenCount": patch.Leaf, "candidatesTokenCount": patch.Leaf,
	"toolUsePromptTokenCount": patch.Leaf, "thoughtsTokenCount": patch.Leaf, "totalTokenCount": patch.Leaf,
	"promptTokensDetails": patch.Leaf, "cacheTokensDetails": patch.Leaf, "candidatesTokensDetails": patch.Leaf,
	"toolUsePromptTokensDetails": patch.Leaf, "serviceTier": patch.Leaf,
}}

var partShape = &patch.Shape{Open: true, Members: map[string]*patch.Shape{
	"functionCall": {Open: true, Members: map[string]*patch.Shape{"id": idShape}},
}}

var candidateShape = patch.Obj("", []string{"finishReason", "finishMessage", "safetyRatings", "citationMetadata",
	"tokenCount", "groundingAttributions", "groundingMetadata", "avgLogprobs", "logprobsResult",
	"urlContextMetadata", "index"}, map[string]*patch.Shape{
	"content": {Open: true, Members: map[string]*patch.Shape{"parts": patch.List(partShape)}},
})

var responseShape = patch.Obj(patch.KindResponse, []string{"promptFeedback", "modelStatus", "error"},
	map[string]*patch.Shape{"candidates": patch.List(candidateShape), "usageMetadata": usageShape,
		"modelVersion": {Role: patch.Model}, "responseId": idShape})

var spec = &patch.Spec{
	Body:    responseShape,
	Event:   func(wire.RawEvent) *patch.Shape { return responseShape },
	UsageAt: "usageMetadata",
	// a GenerateContentResponse: its candidates, or, for a blocked prompt, only promptFeedback
	// (https://aistudio.google.com/api-reference/generate-content/generate-content.md, checked 2026-11-20)
	Identity: []patch.Ident{patch.AnyOf("candidates", "promptFeedback")},
	// a part with thought true (https://ai.google.dev/api/caching#Part, checked 2026-11-19)
	Reasoning: []patch.Mark{{Path: []string{"candidates", "[]", "content", "parts", "[]"}, Members: []string{"thought"}, Values: []string{"true"}}},
	BodyStop:  bodyStop,
	DecodeUsage: func(raw []byte) (*neutral.Usage, error) {
		u, _, err := decodeUsage(raw)
		return u, err
	},
}

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) {
	bs, err := spec.ScanBody(body)
	if err != nil || bs.Usage == nil {
		return bs, err
	}
	// the billed grounding the decoder counts from the first candidate's groundingMetadata
	if cs, ok := jsonscan.Find(body, "candidates"); ok && len(cs) > 0 && cs[0] == '[' {
		_, _ = jsonscan.Elements(cs, 0, func(s, e int) bool {
			if g, ok := jsonscan.Find(cs[s:e], "groundingMetadata"); ok {
				bs.Usage.ToolUses = groundingUses(g, nil)
			}
			return false // the first candidate only
		})
	}
	return bs, nil
}

func (codec) ReportsModel() bool { return spec.ReportsModel() }

func (codec) BodyReasoning(body []byte) (bool, error) { return spec.BodyReasoning(body) }

func (codec) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	return spec.PatchEvent(dst, ev, p, add, spans)
}

func (codec) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	return scanEvent(ev, usage, info)
}

// NewRawReader reads either framing (see gc.Frames); NewRawWriter writes server-sent events.
func (codec) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return gc.RawFrames{F: gc.NewRawFrames(r, buf)}
}

func (codec) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }

// scanEvent tells what a chunk is, in one pass over it: an error chunk; a chunk whose candidate has a
// finish reason, or whose prompt was blocked (promptFeedback.blockReason), may be the last (Complete), and
// its usage is the final usage (where it carries none, that of the first chunk of usage alone after it);
// a chunk of usage alone (no candidate, or an empty list) before the finish is the usage so far, never
// final; a part with any data is content. The usageMetadata of the
// chunks with candidates before the finish is not read: Gemini states it on every chunk, and reading
// each would cost every chunk a decode and the replay of its shape.
func scanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	return scanChunk(ev, nil, info)
}

// streamScanner scans the chunks of one stream, counting its grounding (queries and sources) across
// them for the final usage, as the decoder counts it.
type streamScanner struct {
	queries   map[string]bool
	web, maps bool
	// finished: a chunk finished the stream; final: a chunk carried its final usage (FinalUsage)
	finished, final bool
	// calls: the answer (the first candidate) has a function call; reasoned: it gave a finishReason,
	// which a blocked prompt's blockReason after it does not change (the decoder's stop)
	calls, reasoned bool
	// ended: the last finishReason read as StopEnd, which a call after it makes a stop for tool results
	ended bool
	// what the last event added, for Unscan: its new queries, and the flags as they were before it
	added                                                                   []string
	wasWeb, wasMaps, wasFinished, wasFinal, wasCalls, wasReasoned, wasEnded bool
}

// NewStreamScanner scans one stream's chunks (wire.StreamScanners).
func (codec) NewStreamScanner() wire.StreamScanner { return &streamScanner{} }

func (g *streamScanner) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	g.added, g.wasWeb, g.wasMaps, g.wasFinished, g.wasFinal = g.added[:0], g.web, g.maps, g.finished, g.final
	g.wasCalls, g.wasReasoned, g.wasEnded = g.calls, g.reasoned, g.ended
	return scanChunk(ev, g, info)
}

// Unscan forgets the grounding the last chunk added.
func (g *streamScanner) Unscan() {
	for _, q := range g.added {
		delete(g.queries, q)
	}
	g.added, g.web, g.maps, g.finished, g.final = g.added[:0], g.wasWeb, g.wasMaps, g.wasFinished, g.wasFinal
	g.calls, g.reasoned, g.ended = g.wasCalls, g.wasReasoned, g.wasEnded
}

// add counts a candidate's groundingMetadata.
func (g *streamScanner) add(gm []byte) {
	if q, ok := jsonscan.Find(gm, "webSearchQueries"); ok && len(q) > 0 && q[0] == '[' {
		_, _ = jsonscan.Elements(q, 0, func(s, e int) bool {
			if v, ok := jsonscan.String(q[s:e]); ok && v != "" {
				if g.queries == nil {
					g.queries = map[string]bool{}
				}
				if !g.queries[v] {
					g.queries[v] = true
					g.added = append(g.added, v)
				}
			}
			return true
		})
	}
	if c, ok := jsonscan.Find(gm, "groundingChunks"); ok && len(c) > 0 && c[0] == '[' {
		_, _ = jsonscan.Elements(c, 0, func(s, e int) bool {
			it := jsonscan.Open(c[s:e])
			for {
				m, ok := it.Next()
				if !ok {
					break
				}
				g.web = g.web || m.Is("web") || m.Is("image")
				g.maps = g.maps || m.Is("maps")
			}
			return true
		})
	}
}

// scanChunk scans a chunk; g, when set, counts the stream's grounding into its final usage.
func scanChunk(ev wire.RawEvent, g *streamScanner, info *wire.Scan) error {
	if ev.Comment {
		info.Heartbeat = true
		return nil
	}
	// the chunk's members, then its usage, each in a function of its own: the usage is read on a small
	// frame, not on the cursors' of the scan
	usageRaw, finish, n, err := chunkFacts(ev.Data, g, info)
	if err != nil || info.Failed {
		return err
	}
	if finish && g != nil {
		g.finished = true
		info.Stateful = true // a finish without usage changes what the chunks after it are
	}
	if usageRaw != nil && (finish || n == 0) && !jsonscan.IsNull(bytes.TrimSpace(usageRaw)) {
		if err := chunkUsage(ev.Data, usageRaw, g, info, finish); err != nil {
			return err
		}
	}
	info.Complete = finish
	return nil
}

// chunkUsage reads a chunk's usage, with the grounding the stream counted. In a stream (g): the final
// usage (FinalUsage) is that of the chunk that finishes it, or, where that one carries none, of the first
// chunk of usage alone after it; a chunk of usage alone before the finish is the usage so far, never
// final; one after the final usage (another candidate's finish too) restates it, final at a clean end
// (UsageAtEnd), so that the final usage is carried by one event. A chunk scanned alone
// (no g) is final where it finishes, else final at a clean end.
//
//go:noinline
func chunkUsage(d, usageRaw []byte, g *streamScanner, info *wire.Scan, finish bool) error {
	u, _, err := decodeUsage(usageRaw)
	if err == nil && g != nil && (g.web || g.maps || len(g.queries) > 0) {
		u.ToolUses = groundingCount(g.web, g.maps, len(g.queries))
	}
	info.TakeUsage(d, usageRaw, u, err) // unreadable, it is the event's UsageErr
	switch {
	case g == nil:
		info.FinalUsage, info.UsageAtEnd = finish, !finish
	case !g.final && (finish || g.finished):
		info.FinalUsage, g.final = true, true
		info.Stateful = true
	default:
		info.UsageAtEnd = g.finished
	}
	return nil
}

// chunkFacts scans a chunk's members: its content, its grounding, its model, whether it finishes, its
// usage object and its number of candidates.
//
//go:noinline
func chunkFacts(d []byte, g *streamScanner, info *wire.Scan) (usageRaw []byte, finish bool, n int, err error) {
	var top, cands, cand, content, parts, part jsonscan.Cursor
	// of a member named twice the last holds, as a decoder reads it: the block and the candidates' finish
	// are the last promptFeedback's and candidates list's
	var fed, ended bool
	top.Reset(d, 0)
	for {
		key, at, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.Is(key, "error"):
			failed := !jsonscan.IsNull(d[at:top.Skip()])
			info.Failed, info.Terminal = failed, failed
		case jsonscan.Is(key, "promptFeedback"):
			end := top.Skip()
			fed = blocked(info, d, at, end, g)
		case jsonscan.Is(key, "usageMetadata"):
			usageRaw = d[at:top.Skip()]
		case jsonscan.Is(key, "modelVersion"):
			info.SetModel(d, at, top.Skip())
		case jsonscan.Is(key, "candidates") && d[at] != '[':
			if n > 0 {
				info.ResetStop() // a candidates named again: no list, no stop of one
			}
			ended, n = false, 0
			top.Skip()
		case jsonscan.Is(key, "candidates"):
			ended = false
			if n > 0 {
				info.ResetStop() // a candidates list named again: its stop is the last list's
			}
			n = 0
			cands.Reset(d, at)
			for {
				_, cs, ok := cands.Next()
				if !ok {
					break
				}
				n++
				if d[cs] != '{' {
					cands.Skip()
					continue
				}
				cand.Reset(d, cs)
				candEnded, candReasoned := false, false
				for {
					k, vs, ok := cand.Next()
					if !ok {
						break
					}
					switch {
					case jsonscan.Is(k, "finishReason"):
						end := cand.Skip()
						if n == 1 {
							if candReasoned {
								info.ResetStop() // of a finishReason named twice the last holds: null gives none
							}
							finishAt(info, d, vs, end, g)
						}
						candEnded, candReasoned = !jsonscan.IsNull(d[vs:end]), true // of one named twice, the last
					case jsonscan.Is(k, "groundingMetadata") && g != nil && n == 1:
						g.add(d[vs:cand.Skip()])
						info.Stateful = true
					case jsonscan.Is(k, "content") && d[vs] == '{' && !info.Content:
						content.Reset(d, vs)
						for {
							ck, ps, ok := content.Next()
							if !ok {
								break
							}
							if !jsonscan.Is(ck, "parts") || d[ps] != '[' {
								content.Skip()
								continue
							}
							parts.Reset(d, ps)
							for {
								_, pp, ok := parts.Next()
								if !ok {
									break
								}
								if d[pp] != '{' {
									parts.Skip()
									continue
								}
								part.Reset(d, pp)
								text, thought, other, call := false, false, false, false
								span, datas := -1, uint16(0) // datas: the part's members of the data union, by dataKeys index
								for {
									pk, pv, ok := part.Next()
									if !ok {
										break
									}
									end := part.Skip()
									switch {
									case jsonscan.Is(pk, "text"):
										datas |= 1
										before := info.Texts
										text = patch.Text(info, d, pv, end, false)
										if info.Texts > before {
											span = before
										}
									case jsonscan.Is(pk, "thought"):
										thought = string(d[pv:end]) == "true"
									case jsonscan.Is(pk, "thoughtSignature"):
									case jsonscan.Is(pk, "functionCall") && n == 1:
										// a call of the answer for the caller to run: its name seen, its args
										// where any (another candidate's is no call of the answer: shown)
										call, datas = true, datas|1<<callKey
										info.Shows = info.Shows || argsShown(d[pv:end])
									default:
										other = true
										if k := dataKey(pk); k >= 0 {
											datas |= 1 << k
										}
									}
								}
								if call && datas != 1<<callKey {
									// two data members: an opaque part to the decoder, no call (seen)
									call, other = false, true
								}
								if thought && span >= 0 {
									info.Text[span].Reasoning = true
								}
								info.Content = info.Content || text || other || call
								info.Shows = info.Shows || other // media, code: text is seen or not by itself
								if call {
									answerCall(info, g)
								}
								info.Answer = info.Answer || !thought && (text || other || call)
								parts.Past(part.End())
							}
							content.Past(parts.End())
						}
						cand.Past(content.End())
					default:
						cand.Skip()
					}
				}
				ended = ended || candEnded
				cands.Past(cand.End())
			}
			top.Past(cands.End())
		default:
			top.Skip()
		}
	}
	for _, c := range []*jsonscan.Cursor{&top, &cands, &cand, &content, &parts, &part} {
		if err := c.Err(); err != nil {
			return nil, false, 0, err
		}
	}
	return usageRaw, fed || ended, n, nil
}

// finishAt records the stop the answer's finishReason d[start:end] gives, as the decoder reads it: the
// last one of the stream, a stop for tool results where the answer has a call (in a stream, one it
// made so far); it is the stop whatever blockReason came before it.
//
//go:noinline
func finishAt(info *wire.Scan, d []byte, start, end int, g *streamScanner) {
	sp := wire.StringSpan(d, start, end)
	if sp.End == 0 {
		return
	}
	r := stopReason(string(wire.Unquoted(d, sp)), info.ToolCall || g != nil && g.calls)
	if r == "" {
		return
	}
	info.Stop, info.StopAt = r, sp
	if g != nil {
		g.reasoned, g.ended = true, r == neutral.StopEnd
	}
}

// answerCall records a function call of the answer: a tool call (Scan.ToolCall), which makes the
// answer's stop one for tool results (its STOP so far, and after it); in a stream, one the chunks after it
// depend on.
//
//go:noinline
func answerCall(info *wire.Scan, g *streamScanner) {
	info.ToolCall = true
	switch {
	case info.Stop == neutral.StopEnd:
		info.Stop = neutral.StopToolCall
	case info.Stop == "" && g != nil && g.ended:
		// a call after the STOP that finished the answer: its stop, as the decoder reads it at the end,
		// is for tool results (no detail of its own in this chunk)
		info.Stop = neutral.StopToolCall
	}
	if g != nil {
		g.calls, info.Stateful = true, true
		g.ended = g.ended && info.Stop != neutral.StopToolCall
	}
}

// blocked reports whether a chunk's promptFeedback (d[at:end]) says the prompt was blocked: a stop for
// a filter, whatever its blockReason, as the decoder reads it, unless the answer gave a finishReason
// (in this chunk or before it).
//
//go:noinline
func blocked(info *wire.Scan, d []byte, at, end int, g *streamScanner) bool {
	r, ok := jsonscan.Find(d[at:end], "blockReason")
	if !ok {
		return false
	}
	if info.Stop == "" && (g == nil || !g.reasoned) {
		r = bytes.TrimSpace(r)
		i := patch.At(d, r)
		info.StopAs(d, i, i+len(r), neutral.StopContentFilter)
	}
	return true
}

// argsShown reports whether a functionCall part's value carries arguments.
//
//go:noinline
func argsShown(v []byte) bool {
	a, ok := jsonscan.Find(v, "args")
	return ok && patch.Filled(bytes.TrimSpace(a))
}

// bodyStop reads a body's stop as the decoder does: the first candidate's finishReason, a stop for tool
// results where its parts have a functionCall; a blocked prompt's blockReason where it has none.
func bodyStop(body []byte) (neutral.StopReason, wire.Span) {
	if cs, ok := jsonscan.Find(body, "candidates"); ok {
		if c, ok := patch.FirstElement(cs); ok {
			fr, ok := jsonscan.Find(c, "finishReason")
			fr = bytes.TrimSpace(fr)
			at := patch.At(body, fr)
			if sp := wire.StringSpan(body, at, at+len(fr)); ok && sp.End > 0 {
				parts, _ := jsonscan.Path(c, "content", "parts")
				calls := false
				_, _ = jsonscan.Elements(parts, 0, func(s, e int) bool {
					calls = callPart(parts[s:e])
					return !calls
				})
				if r := stopReason(string(wire.Unquoted(body, sp)), calls); r != "" {
					return r, sp
				}
			}
		}
	}
	if br, ok := jsonscan.Path(body, "promptFeedback", "blockReason"); ok {
		br = bytes.TrimSpace(br)
		at := patch.At(body, br)
		if sp := wire.StringSpan(body, at, at+len(br)); sp.End > 0 {
			return neutral.StopContentFilter, sp
		}
	}
	return "", wire.Span{}
}

// callKey is functionCall's index in dataKeys.
const callKey = 3

// dataKey is the index in dataKeys of a part's member of the Part data union; -1 for another member.
func dataKey(k []byte) int {
	for i, d := range dataKeys {
		if jsonscan.Is(k, d) {
			return i
		}
	}
	return -1
}

// callPart reports whether a part is a function call to the decoder: functionCall its one member of the
// data union (one of two is an opaque part).
func callPart(p []byte) bool {
	datas := uint16(0) // the data members, by dataKeys index: one named twice is one, as a decoder's map has it
	var c jsonscan.Cursor
	c.Reset(p, 0)
	for {
		k, _, ok := c.Next()
		if !ok {
			break
		}
		c.Skip()
		if i := dataKey(k); i >= 0 {
			datas |= 1 << i
		}
	}
	return datas == 1<<callKey
}
