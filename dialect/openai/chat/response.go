package chat

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

var stopReasons = map[string]neutral.StopReason{
	"stop": neutral.StopEnd, "length": neutral.StopMaxTokens, "tool_calls": neutral.StopToolCall,
	"content_filter": neutral.StopContentFilter, "function_call": neutral.StopToolCall,
}

// StopReason reads a Chat Completions finish_reason (the text of its string, as written) as the decoder
// does: "" for none, StopOther for one the API does not document. For the dialects whose answers are Chat
// Completions' (MiniMax's, Bedrock's OpenAI models); it allocates nothing.
func StopReason(finishReason []byte) neutral.StopReason { return stopReason(string(finishReason)) }

func stopReason(s string) neutral.StopReason {
	if r, ok := stopReasons[s]; ok {
		return r
	}
	if s == "" {
		return ""
	}
	return neutral.StopOther
}

// wireStop is the finish_reason for a neutral stop reason: the dialect's own when it maps back to the
// same reason. "stop" covers a stop sequence and a refusal too, as the API reports them.
func wireStop(r neutral.StopReason, detail string) string {
	if detail != "" && stopReason(detail) == r {
		return detail
	}
	switch r {
	case neutral.StopMaxTokens, neutral.StopContextFull:
		return "length"
	case neutral.StopToolCall:
		return "tool_calls"
	case neutral.StopContentFilter:
		return "content_filter"
	}
	return "stop"
}

// StopWrites are the fields of a response its finish_reason carries (Unwritten's writes), for the
// dialects that write Chat Completions' responses: stop_reason where the finish_reason written reads back
// as the stop reason (a stop sequence and a refusal are written as stop, which reads back as the end of
// the turn; no stop reason is written as null, which reads back as none), and stop_detail where it is the
// response's own word (StopDetail).
func (codec) StopWrites(resp *neutral.Response) []string {
	if resp.StopReason == "" {
		return []string{"stop_reason"}
	}
	fr := wireStop(resp.StopReason, resp.StopDetail)
	writes := wire.StopDetailWrites(resp, fr)
	if stopReason(fr) == resp.StopReason {
		writes = append(writes, "stop_reason")
	}
	return writes
}

func (codec) DecodeResponse(wr *wire.Response) (*neutral.Response, error) {
	body := wr.Body
	o, err := wirejson.Parse(body)
	if err != nil {
		return nil, err
	}
	if _, ok := o["error"]; ok && o["choices"] == nil {
		return nil, fmt.Errorf("the body is an error: %s", body)
	}
	r := &neutral.Response{ID: o.String("id"), Model: o.String("model"), Origin: Name, Parts: []neutral.Part{}}
	if raw, ok := o["object"]; ok && string(raw) == `"chat.completion"` {
		delete(o, "object")
	}
	var choices []json.RawMessage
	if _, err := o.Take("choices", &choices); err != nil {
		return nil, fmt.Errorf("choices: %w", err)
	}
	if len(choices) > 0 {
		if err := decodeChoice(r, choices[0]); err != nil {
			return nil, fmt.Errorf("choices[0]: %w", err)
		}
		if len(choices) > 1 {
			// only the first choice is modeled; the others travel whole
			r.Extra.Set(Name, "@choices", mustJSON(choices[1:]))
		}
	}
	if raw, ok := o.TakeRaw("usage"); ok && string(raw) != "null" {
		if r.Usage, err = decodeUsage(raw); err != nil {
			return nil, fmt.Errorf("usage: %w", err)
		}
		r.Usage.Raw = raw
	}
	if raw, ok := o.TakeRaw("service_tier"); ok {
		var s string
		_ = json.Unmarshal(raw, &s)
		r.ServiceMode = modeOfTier(s)
		if tierOfMode(r.ServiceMode, true) != s {
			o["service_tier"] = raw
		}
	}
	for k, v := range o.Rest() {
		r.Extra.Set(Name, k, v)
	}
	return r, nil
}

func decodeChoice(r *neutral.Response, raw json.RawMessage) error {
	c, err := wirejson.Parse(raw)
	if err != nil {
		return err
	}
	if idx, ok := c["index"]; ok && string(idx) == "0" {
		delete(c, "index")
	}
	fr := c.String("finish_reason")
	r.StopReason, r.StopDetail = stopReason(fr), fr
	mr, _ := c.TakeRaw("message")
	if rest := c.Rest(); rest != nil {
		r.Extra.Set(Name, "@choice", mustJSON(rest))
	}
	if mr == nil || string(mr) == "null" {
		return nil
	}
	m, err := wirejson.Parse(mr)
	if err != nil {
		return err
	}
	if role, ok := m["role"]; ok && string(role) == `"assistant"` {
		delete(m, "role")
	}
	rs, err := takeReasoning(m)
	if err != nil {
		return err
	}
	r.Parts = append(r.Parts, rs...)
	if content, ok := m.TakeRaw("content"); ok && string(content) != "null" {
		var s string
		if err := json.Unmarshal(content, &s); err != nil {
			return fmt.Errorf("content: %w", err)
		}
		p := neutral.Part{Type: neutral.PartText, Text: s}
		if ar, ok := m["annotations"]; ok {
			if cs, ok := decodeAnnotations(ar); ok {
				delete(m, "annotations")
				if len(cs) > 0 {
					p.Citations, p.Origin = cs, Name
				}
			}
		}
		r.Parts = append(r.Parts, p)
	}
	if ar, ok := m["annotations"]; ok && string(ar) == "[]" {
		delete(m, "annotations")
	}
	if refusal := m.String("refusal"); refusal != "" {
		r.Parts = append(r.Parts, neutral.Part{Type: neutral.PartRefusal, Text: refusal})
	}
	if raw, ok := m.TakeRaw("audio"); ok && string(raw) != "null" {
		p, err := decodeAudioOut(raw)
		if err != nil {
			return err
		}
		r.Parts = append(r.Parts, p)
	}
	if tr, ok := m.TakeRaw("tool_calls"); ok && string(tr) != "null" {
		calls, err := decodeToolCalls(tr)
		if err != nil {
			return err
		}
		r.Parts = append(r.Parts, calls...)
	}
	if rest := m.Rest(); rest != nil {
		r.Extra.Set(Name, "@message", mustJSON(rest))
	}
	return nil
}

// decodeAnnotations reads url_citation annotations as citations; ok is false when one has a shape this
// package does not model, and the annotations are then kept whole.
func decodeAnnotations(raw json.RawMessage) ([]neutral.Citation, bool) {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil, false
	}
	out := []neutral.Citation{}
	for _, a := range list {
		var w struct {
			Type        string `json:"type"`
			URLCitation *struct {
				URL   string `json:"url"`
				Title string `json:"title"`
				Start *int   `json:"start_index"`
				End   *int   `json:"end_index"`
			} `json:"url_citation"`
		}
		if json.Unmarshal(a, &w) != nil || w.Type != "url_citation" || w.URLCitation == nil {
			return nil, false
		}
		u := w.URLCitation
		out = append(out, neutral.Citation{Type: "url", URL: u.URL, Title: u.Title, Start: u.Start, End: u.End,
			Raw: append(json.RawMessage(nil), a...)})
	}
	return out, true
}

func (codec) EncodeResponse(resp *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	extra := ownExtra(resp.Extra)
	var b wirejson.Builder
	b.Set("id", resp.ID)
	b.Set("object", "chat.completion")
	if _, ok := extra["created"]; !ok && opt.Created != 0 {
		b.Set("created", opt.Created) // the caller's clock (WithCreated); the encoder reads none
	}
	b.Set("model", resp.Model)
	force, err := forcedField(opt.ReasoningField)
	if err != nil {
		return nil, err
	}
	choice, err := encodeChoice(resp, replayField(opt.Model), force, opt)
	if err != nil {
		return nil, err
	}
	choices := []json.RawMessage{choice}
	if raw := mark(resp.Extra, "@choices"); raw != nil {
		var more []json.RawMessage
		if err := json.Unmarshal(raw, &more); err != nil {
			return nil, fmt.Errorf("@choices: %w", err)
		}
		choices = append(choices, more...)
	}
	b.Set("choices", choices)
	if resp.Usage != nil {
		u, _ := encodeUsage(resp.Usage, opt) // a loss refused is read from opt.Diag
		b.Set("usage", u)
	}
	if tier, ok := responseTier(resp.ServiceMode, extra); ok {
		b.Set("service_tier", tier)
	}
	b.Merge(extra)
	writes := []string{"id", "model", "usage.input_tokens", "usage.output_tokens", "parts.citations",
		"usage.cache_read_tokens", "usage.cache_write_tokens", "usage.reasoning_tokens", "usage.input_by_modality"}
	stop := (codec{}).StopWrites(resp)
	writes = append(writes, stop...)
	if !slices.Contains(stop, "stop_reason") {
		opt.Lost("stop_reason", "stop_reason", "Chat Completions has no finish_reason for stop reason %s; it reads as %s", resp.StopReason, stopReason(wireStop(resp.StopReason, resp.StopDetail)))
	}
	if tierOfMode(resp.ServiceMode, true) != "" {
		writes = append(writes, "service_mode")
	}
	if c := resp.Usage; c != nil && c.Cost != nil && c.Cost.Currency == "credits" && number(json.RawMessage(c.Cost.Amount)) {
		writes = append(writes, "usage.cost")
	}
	writes = append(writes, "parts.audio.transcript", "parts.audio.expires_at") // the message's audio
	wire.Unwritten([]string{Name}, resp, opt, writes...)
	wire.SummedCacheWrites(resp.Usage, opt, "Chat Completions")
	return wire.JSONResponse(b.Bytes()), nil
}

// responseTier is serviceTier for a response: a kept value that selects the same mode wins.
func responseTier(mode string, extra map[string]json.RawMessage) (string, bool) {
	var kept string
	if raw, ok := extra["service_tier"]; ok {
		_ = json.Unmarshal(raw, &kept)
		delete(extra, "service_tier")
	}
	if kept != "" && modeOfTier(kept) == mode {
		return kept, true
	}
	t := tierOfMode(mode, true)
	return t, t != ""
}

// encodeChoice renders the parts as the first choice's message: text parts joined as content, refusal
// parts as refusal, tool calls, reasoning in the field it came in (another API's reasoning in field, the
// field the model carries it in, if any; every part in force when set); other APIs' built-in tool parts
// have no place here.
func encodeChoice(resp *neutral.Response, field, force string, opt wire.ResponseOptions) (json.RawMessage, error) {
	var text strings.Builder
	hasText := false
	var refusal []string
	var calls []json.RawMessage
	var audio json.RawMessage
	var reasoning reasoningOut
	annotations := []json.RawMessage{}
	firstText, firstRefusal := "", ""
	joined := func(first *string, path, what string) {
		if *first == "" {
			*first = path
			return
		}
		opt.Lost("text_joined", path, "the message has one %s; the part reads back joined to %s", what, *first)
		opt.Lost("text_joined", *first+".text", "the message has one %s; %s reads back joined to it", what, path)
	}
	for j, p := range resp.Parts {
		path := fmt.Sprintf("parts[%d]", j)
		switch p.Type {
		case neutral.PartText:
			joined(&firstText, path, "content text")
			offset := text.Len()
			text.WriteString(p.Text)
			hasText = true
			for k, c := range p.Citations {
				cp := fmt.Sprintf("%s.citations[%d]", path, k)
				a := annotation(c, p.Origin == Name, offset)
				switch {
				case a == nil:
					opt.Lost("citations", cp, "Chat Completions annotates text with URL citations at a place in it only; this is a %s citation", c.Type)
				case p.Origin != Name || c.Raw == nil || offset != 0:
					annotations = append(annotations, a)
					for _, f := range []struct {
						set  bool
						name string
					}{{c.CitedText != "", "cited_text"}, {c.Document != nil, "document"}, {c.FileID != "", "file_id"}} {
						if f.set {
							opt.Lost("citations", cp+"."+f.name, "a url_citation annotation has no %s", f.name)
						}
					}
				default:
					annotations = append(annotations, a)
				}
			}
		case neutral.PartRefusal:
			joined(&firstRefusal, path, "refusal")
			refusal = append(refusal, p.Text)
		case neutral.PartAudio:
			if audio != nil {
				opt.Lost("part_audio", path, "a chat completion's message carries one audio")
				continue
			}
			audio = encodeAudioOut(path, p, opt)
		case neutral.PartReasoning:
			reasoning.add(p, field, force)
		case neutral.PartToolCall:
			raw, err := toolCall(path, p)
			if err != nil {
				return nil, err
			}
			calls = append(calls, raw)
		case neutral.PartOpaque:
			var head struct {
				ID string `json:"id"`
			}
			if p.Origin == Name && json.Unmarshal(p.Raw, &head) == nil && head.ID != "" {
				calls = append(calls, p.Raw) // a tool call of a kind this package does not model
			} else {
				opt.Lost("part_opaque", path, "a content block of %s has no place in a chat completion", p.Origin)
			}
		default:
			opt.Lost("part_"+string(p.Type), path, "a chat completion's message has no %s part", p.Type)
		}
	}
	if opt.Diag != nil {
		lost := &wire.Diagnosis{}
		checkReasoning(lost, func(j int) string { return fmt.Sprintf("parts[%d]", j) }, resp.Parts, field, force, false, Name)
		opt.LostAll(lost)
	}
	var m wirejson.Builder
	m.Set("role", "assistant")
	if hasText {
		m.Set("content", text.String())
	} else {
		m.Set("content", nil)
	}
	if len(refusal) > 0 {
		m.Set("refusal", strings.Join(refusal, ""))
	} else {
		m.Set("refusal", nil)
	}
	var rest map[string]json.RawMessage
	if raw := mark(resp.Extra, "@message"); raw != nil {
		if err := json.Unmarshal(raw, &rest); err != nil {
			return nil, fmt.Errorf("@message: %w", err)
		}
	}
	if _, kept := rest["annotations"]; !kept || len(annotations) > 0 {
		m.Set("annotations", annotations)
	}
	if len(calls) > 0 {
		m.Set("tool_calls", calls)
	}
	if audio != nil {
		m.Set("audio", audio)
	}
	reasoning.set(&m)
	m.Merge(rest)
	var c wirejson.Builder
	c.Set("index", 0)
	c.Set("message", &m)
	if raw := mark(resp.Extra, "@choice"); raw != nil {
		var rest map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rest); err != nil {
			return nil, fmt.Errorf("@choice: %w", err)
		}
		c.Merge(rest)
	}
	if !c.Has("logprobs") {
		c.Set("logprobs", nil)
	}
	if resp.StopReason != "" {
		c.Set("finish_reason", wireStop(resp.StopReason, resp.StopDetail))
	} else {
		c.Set("finish_reason", nil)
	}
	return c.Bytes(), nil
}

// annotation renders a url citation; this dialect's own is sent as it came unless the text moved.
func annotation(c neutral.Citation, mine bool, offset int) json.RawMessage {
	if mine && c.Raw != nil && offset == 0 {
		return c.Raw
	}
	if c.Type != "url" || c.URL == "" || c.Start == nil || c.End == nil {
		return nil
	}
	return mustJSON(map[string]any{"type": "url_citation", "url_citation": map[string]any{
		"url": c.URL, "title": c.Title, "start_index": *c.Start + offset, "end_index": *c.End + offset}})
}

// ---------------------------------------------------------------- usage

// decodeUsage normalizes usage: prompt_tokens already counts cached and cache-written tokens, and
// completion_tokens counts reasoning. The details objects are kept whole in Extra (they hold counts
// the neutral form does not model, such as accepted prediction tokens) and updated on encode. Only the
// counts the neutral form holds are read as counts: other members, in the details objects or at the
// top, are kept as they came, whatever their values. A known count that is not one (a string, a
// fraction, a negative number) is left out and named in Unread, kept as it came, the others read; only
// an object that cannot be read at all is an error.
func decodeUsage(raw []byte) (*neutral.Usage, error) {
	// The parts run one after the other from this small frame, so that the stack the decoding needs is
	// the deepest part's, not their sum: a stream's Scan decodes its usage at its deepest.
	var ms usageMembers
	if err := ms.read(raw); err != nil {
		return nil, err
	}
	u := &neutral.Usage{}
	ms.counts(u)
	if ms.pdet != nil && !jsonscan.IsNull(ms.pdet) {
		promptDetails(u, ms.pdet)
	}
	if ms.cdet != nil && !jsonscan.IsNull(ms.cdet) {
		completionDetails(u, ms.cdet)
	}
	ms.rest(u)
	return u, nil
}

// usageMembers are the members of a usage object as decodeUsage reads them: the counts the neutral
// form holds as they came, the members kept as they came (kept), and the DeepSeek cache counts read.
type usageMembers struct {
	prompt, completion, total, pdet, cdet, hitRaw, missRaw, cost json.RawMessage
	kept                                                         map[string]json.RawMessage
	hit, miss                                                    int
	hasHit, hasMiss                                              bool
}

// read reads the object in one pass; the members read away are counts the neutral form holds, the rest
// is kept.
func (ms *usageMembers) read(raw []byte) error {
	it := jsonscan.Open(raw)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		v := json.RawMessage(raw[m.Start:m.End:m.End])
		switch {
		case m.Is("prompt_tokens"):
			ms.prompt = v
		case m.Is("completion_tokens"):
			ms.completion = v
		case m.Is("total_tokens"):
			ms.total = v
		case m.Is("prompt_tokens_details"):
			ms.pdet = v
			keepRaw(&ms.kept, m.Name(), v)
		case m.Is("completion_tokens_details"):
			ms.cdet = v
			keepRaw(&ms.kept, m.Name(), v)
		case m.Is("prompt_cache_hit_tokens"):
			ms.hitRaw = v
		case m.Is("prompt_cache_miss_tokens"):
			ms.missRaw = v
		case m.Is("cost"):
			ms.cost = v
		default:
			keepRaw(&ms.kept, m.Name(), v)
		}
	}
	if err := it.Err(); err != nil {
		return syntaxError(raw, err)
	}
	return nil
}

// syntaxError is the error of a usage object that cannot be read: the decoder's own words for it.
//
//go:noinline
func syntaxError(raw []byte, err error) error {
	var probe map[string]json.RawMessage
	if jerr := json.Unmarshal(raw, &probe); jerr != nil {
		return jerr
	}
	return err
}

// counts reads the top-level counts. Reported: each count whose member is present and not null
// (prompt_tokens, completion_tokens, prompt_tokens_details.cached_tokens,
// completion_tokens_details.reasoning_tokens); a count that is not one is unread, never a count of 0.
func (ms *usageMembers) counts(u *neutral.Usage) {
	// DeepSeek's hit count is the cache read it states (read in rest, where it is confirmed): read here
	// into ms.hit alone, never Reported, so that Reported's cache read bit is cached_tokens' own; the miss
	// count stands for no count of the usage apart
	ms.hasHit = ms.hitRaw != nil && wire.ReadCount(u, "prompt_cache_hit_tokens", ms.hitRaw, &ms.hit, neutral.CountOf(neutral.UsageCacheReadTokens))
	u.Reported &^= neutral.UsageCacheReadTokens
	ms.hasMiss = ms.missRaw != nil && wire.ReadCount(u, "prompt_cache_miss_tokens", ms.missRaw, &ms.miss, neutral.UsageCount{})
	// a count a compatible API leaves out, or sends as null or as no count, is not written again as 0 (a
	// count it did not state is not a count of 0): left out, it is marked; otherwise kept as it came
	for _, c := range [...]struct {
		name string
		v    json.RawMessage
		n    *int
		f    neutral.UsageFields
		no   uint32
	}{{"prompt_tokens", ms.prompt, &u.InputTokens, neutral.UsageInputTokens, UsageNoPromptTokens},
		{"completion_tokens", ms.completion, &u.OutputTokens, neutral.UsageOutputTokens, UsageNoCompletionTokens}} {
		switch {
		case c.v == nil:
			u.Marks.Set(Name, c.no)
		case !wire.ReadCount(u, c.name, c.v, c.n, neutral.CountOf(c.f)):
			keepRaw(&ms.kept, c.name, c.v)
		}
	}
	if ms.total == nil {
		u.Marks.Set(Name, UsageNoTotalTokens)
	} else if t, ok := intValue(ms.total); !ok || t != u.InputTokens+u.OutputTokens {
		keepRaw(&ms.kept, "total_tokens", ms.total)
	}
}

// completionDetails reads the count of completion_tokens_details the neutral form holds:
// reasoning_tokens.
func completionDetails(u *neutral.Usage, cdet []byte) {
	eachCount(u, "completion_tokens_details", cdet, func(k []byte) (string, *int, neutral.UsageCount) {
		if string(k) == "reasoning_tokens" {
			return "completion_tokens_details.reasoning_tokens", &u.ReasoningTokens, neutral.CountOf(neutral.UsageReasoningTokens)
		}
		return "", nil, neutral.UsageCount{}
	})
}

// rest reads what is left once the counts are: the DeepSeek cache counts, the marks of the details
// objects left out, OpenRouter's cost, and the members kept as they came (u.Extra).
func (ms *usageMembers) rest(u *neutral.Usage) {
	// DeepSeek: prompt_tokens is prompt_cache_hit_tokens + prompt_cache_miss_tokens, the hit count being
	// the cache read. Hit and miss counts checked so are the cache read, and are written again from the
	// neutral counts; others stay as they came. Where prompt_tokens_details.cached_tokens states the cache
	// read too, the two are read only where both are counts, the hit count is checked and they are equal:
	// otherwise neither is (ms.unconfirmed), never one taken over the other.
	if ms.cacheRead(u) {
		u.Marks.Set(Name, UsagePromptCache)
	} else {
		if ms.hitRaw != nil {
			keepRaw(&ms.kept, "prompt_cache_hit_tokens", ms.hitRaw)
		}
		if ms.missRaw != nil {
			keepRaw(&ms.kept, "prompt_cache_miss_tokens", ms.missRaw)
		}
	}
	// compatible APIs may leave the details objects out: they are left out again while they would be empty
	if ms.pdet == nil {
		u.Marks.Set(Name, UsageNoPromptTokensDetails)
	}
	if ms.cdet == nil {
		u.Marks.Set(Name, UsageNoCompletionTokensDetails)
	}
	switch cost := ms.cost; {
	case cost == nil:
	case number(cost):
		// OpenRouter adds the charge to usage, in credits
		u.Cost = &neutral.Cost{Amount: string(cost), Currency: "credits"}
	case string(cost) == "null":
		keepRaw(&ms.kept, "cost", cost)
	default:
		u.AddUnread("cost", cost, neutral.CountIn(neutral.UsageCost, "")) // a charge written otherwise is none
		keepRaw(&ms.kept, "cost", cost)
	}
	if ms.kept != nil {
		u.Extra = neutral.Extra{Name: ms.kept}
	}
}

// cacheRead reads the cache read from the hit count where it is checked and stated once, or equal to
// cached_tokens read; it reports whether it did. A cache read stated twice and not confirmed so is left
// out (unconfirmed). It is a frame of its own, apart from rest's: rest's map writes are a Scan's deepest.
//
//go:noinline
func (ms *usageMembers) cacheRead(u *neutral.Usage) bool {
	checked := ms.hasHit && ms.hasMiss && u.Reported.Has(neutral.UsageInputTokens) && ms.hit+ms.miss == u.InputTokens
	cached := u.Reported.Has(neutral.UsageCacheReadTokens) // cached_tokens read
	other := cached || unread(u, "prompt_tokens_details.cached_tokens") || unread(u, "prompt_tokens_details")
	if checked && (!other || cached && u.CacheReadTokens == ms.hit) {
		u.CacheReadTokens = ms.hit
		u.Reported |= neutral.UsageCacheReadTokens
		return true
	}
	if other && (ms.hasHit || unread(u, "prompt_cache_hit_tokens")) {
		ms.unconfirmed(u, cached)
	}
	return false
}

// unconfirmed leaves out a cache read stated both by DeepSeek's hit count and in prompt_tokens_details
// where the two cannot be confirmed to agree: the count is not Reported, and the last unread count that
// stands for it is cached_tokens as it came (what an encoder writes back in its place): where it was read
// (cached), marked unconfirmed by the hit count; where it is no count, as unread as before. Where the
// details object is no object, the hit count is the one named, unconfirmed by the details.
//
//go:noinline
func (ms *usageMembers) unconfirmed(u *neutral.Usage, cached bool) {
	const name = "prompt_tokens_details.cached_tokens"
	c := neutral.CountOf(neutral.UsageCacheReadTokens)
	v, by := lastMember(ms.pdet, "cached_tokens"), "prompt_cache_hit_tokens"
	if unread(u, "prompt_tokens_details") {
		if !ms.hasHit {
			return // the hit count is unread itself, standing for the cache read
		}
		v, by = ms.hitRaw, "prompt_tokens_details"
	}
	u.Reported &^= neutral.UsageCacheReadTokens
	u.CacheReadTokens = 0
	at := name
	if by == "prompt_tokens_details" {
		at = "prompt_cache_hit_tokens"
	}
	wire.Forget(u, at)
	u.AddUnread(at, v, c) // appended to a list of its own: its last element is this usage's to set
	if cached || at != name {
		u.Unread[len(u.Unread)-1].Unconfirmed = by
	}
}

// lastMember is the value of the last member of the object b named name (the one encoding/json reads).
func lastMember(b []byte, name string) []byte {
	var v []byte
	it := jsonscan.Open(b)
	for {
		m, ok := it.Next()
		if !ok {
			return v
		}
		if m.Is(name) {
			v = b[m.Start:m.End]
		}
	}
}

// promptDetails reads the counts of prompt_tokens_details the neutral form holds: cached_tokens,
// cache_write_tokens and the modalities' tokens.
func promptDetails(u *neutral.Usage, pdet []byte) {
	var cached, write, text, image, audio int
	var wrote bool
	eachCount(u, "prompt_tokens_details", pdet, func(k []byte) (string, *int, neutral.UsageCount) {
		switch string(k) {
		case "cached_tokens":
			return "prompt_tokens_details.cached_tokens", &cached, neutral.CountOf(neutral.UsageCacheReadTokens)
		case "cache_write_tokens":
			return "prompt_tokens_details.cache_write_tokens", &write, neutral.CountIn(neutral.UsageCacheWrites, "")
		case "text_tokens":
			return "prompt_tokens_details.text_tokens", &text, neutral.CountIn(neutral.UsageInputByModality, "text")
		case "image_tokens":
			return "prompt_tokens_details.image_tokens", &image, neutral.CountIn(neutral.UsageInputByModality, "image")
		case "audio_tokens":
			return "prompt_tokens_details.audio_tokens", &audio, neutral.CountIn(neutral.UsageInputByModality, "audio")
		}
		return "", nil, neutral.UsageCount{}
	}, func(name string) {
		if name == "prompt_tokens_details.cache_write_tokens" {
			wrote = true
		}
	})
	// the last of a member named twice is the one read: a count unread after it was read is none
	if u.Reported.Has(neutral.UsageCacheReadTokens) {
		u.CacheReadTokens = cached
	}
	if wrote && !unread(u, "prompt_tokens_details.cache_write_tokens") {
		// Chat Completions does not say which lifetime the writes took; a count of 0 is a report. The map
		// is made here, not in the walk: an allocation is the deepest a Scan of a usage goes.
		u.CacheWriteTokens = map[string]int{"": write}
	}
	for _, m := range [...]struct {
		k string
		n int
	}{{"text", text}, {"image", image}, {"audio", audio}} {
		if m.n > 0 && !unread(u, "prompt_tokens_details."+m.k+"_tokens") {
			if u.InputByModality == nil {
				u.InputByModality = map[string]int{}
			}
			u.InputByModality[m.k] = m.n
		}
	}
}

// eachCount reads the members of a details object (named obj) that are counts the neutral form holds:
// known says, of a member's key, where it is (its name), where its count goes and its Reported field;
// "" for a member that is no count of the neutral form, which is left as it came whatever its value.
// read, where given, is called with the name of each count read. A count that is not one is unread
// (wire.ReadCount); a details object that is not an object holds no count that can be read: it is
// unread itself. A member named twice is read as encoding/json reads it: the last.
func eachCount(u *neutral.Usage, obj string, v []byte, known func(k []byte) (string, *int, neutral.UsageCount), read ...func(name string)) {
	if v[0] != '{' {
		u.AddUnread(obj, v, neutral.UsageCount{}) // the counts it holds stand apart
		return
	}
	it := jsonscan.Open(v)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		key := m.Key
		if !m.Plain() {
			key = []byte(m.Name())
		}
		name, n, f := known(key)
		if n == nil {
			continue
		}
		if wire.ReadCount(u, name, v[m.Start:m.End], n, f) {
			for _, r := range read {
				r(name)
			}
		}
	}
	if it.Err() != nil {
		u.AddUnread(obj, v, neutral.UsageCount{})
	}
}

// intValue reads an integer as encoding/json reads one into an int; ok false when it cannot.
func intValue(v []byte) (int, bool) {
	if jsonscan.IsNull(v) {
		return 0, false // a count stated as null is no count of 0
	}
	if x, ok := jsonscan.Int(v); ok {
		return x, true
	}
	var n int
	return n, json.Unmarshal(v, &n) == nil
}

// keepRaw keeps a member in rest.
func keepRaw(rest *map[string]json.RawMessage, k string, v json.RawMessage) {
	if *rest == nil {
		*rest = map[string]json.RawMessage{}
	}
	(*rest)[k] = v
}

// number reports whether a JSON value is a number.
func number(raw json.RawMessage) bool {
	var n json.Number
	return len(raw) > 0 && raw[0] != '"' && json.Unmarshal(raw, &n) == nil && n != ""
}

// requiredUsage are the members of CompletionUsage the API's schema requires
// (https://github.com/openai/openai-openapi, components.schemas.CompletionUsage.required, checked
// 2026-11-22): prompt_tokens, completion_tokens and total_tokens, integers.
var requiredUsage = [...]string{"prompt_tokens", "completion_tokens", "total_tokens"}

// requiredUsageNo are the marks of requiredUsage's members left out.
var requiredUsageNo = [...]uint32{UsageNoPromptTokens, UsageNoCompletionTokens, UsageNoTotalTokens}

// The marks of a usage this dialect read (neutral.Usage.Marks, of Name): what the upstream left out of
// it, written again so, and DeepSeek's cache counts that came and agree.
const (
	// UsageNoPromptTokens, UsageNoCompletionTokens, UsageNoTotalTokens: a compatible API left the count
	// out (a count it did not state is not written again as 0).
	UsageNoPromptTokens uint32 = 1 << iota
	UsageNoCompletionTokens
	UsageNoTotalTokens
	// UsageNoPromptTokensDetails, UsageNoCompletionTokensDetails: the details object did not come (no
	// details reported, which is not a report of 0).
	UsageNoPromptTokensDetails
	UsageNoCompletionTokensDetails
	// UsagePromptCache: DeepSeek's prompt_cache_hit_tokens and prompt_cache_miss_tokens came and agree with
	// the neutral counts, written again from them.
	UsagePromptCache
)

// encodeUsage writes the usage object. A count is written where the usage states it
// (neutral.Usage.States): one it does not state is no count of 0. One that came as no count, or as null,
// is written as it came (kept in Extra); one the upstream left out stays out (its UsageNo mark).
// total_tokens is the sum where both are stated (whatever other count was unread: it holds none of
// them); else as it came, or left out.
// A required member the usage does not state, and that its own answer did not leave out or carry raw,
// is left out and reported (wire.UsageUnstated): the error a stream encoder returns where the caller
// does not allow it.
func encodeUsage(u *neutral.Usage, opt wire.ResponseOptions) (json.RawMessage, error) {
	extra := ownExtra(u.Extra)
	var b wirejson.Builder
	in, out := u.States(neutral.CountOf(neutral.UsageInputTokens)), u.States(neutral.CountOf(neutral.UsageOutputTokens))
	if in {
		b.Set("prompt_tokens", u.InputTokens)
	}
	if out {
		b.Set("completion_tokens", u.OutputTokens)
	}
	if _, ok := extra["total_tokens"]; !ok && !u.Marks.Has(Name, UsageNoTotalTokens) && in && out {
		b.Set("total_tokens", u.InputTokens+u.OutputTokens)
	}
	var lost error
	for i, m := range requiredUsage {
		_, kept := extra[m]
		if !b.Has(m) && !kept && !u.Marks.Has(Name, requiredUsageNo[i]) {
			if err := wire.UsageUnstated(opt, "usage."+m); err != nil && lost == nil {
				lost = err
			}
		}
	}
	cw := 0
	for _, v := range u.CacheWriteTokens {
		cw += v
	}
	if string(extra["prompt_tokens_details"]) == "null" && u.CacheReadTokens == 0 && cw == 0 && len(u.InputByModality) == 0 {
		delete(extra, "prompt_tokens_details")
		b.Set("prompt_tokens_details", nil) // as it came
	}
	if string(extra["completion_tokens_details"]) == "null" && u.ReasoningTokens == 0 {
		delete(extra, "completion_tokens_details")
		b.Set("completion_tokens_details", nil)
	}
	// a details object that came as no object, and a count of it that came as no count (Unread), are
	// written again as they came while the usage has no count for them: never as a count of 0
	if raw := extra["prompt_tokens_details"]; unread(u, "prompt_tokens_details") && u.CacheReadTokens == 0 && cw == 0 && len(u.InputByModality) == 0 {
		delete(extra, "prompt_tokens_details")
		b.Set("prompt_tokens_details", raw)
	}
	if raw := extra["completion_tokens_details"]; unread(u, "completion_tokens_details") && u.ReasoningTokens == 0 {
		delete(extra, "completion_tokens_details")
		b.Set("completion_tokens_details", raw)
	}
	pd, fresh := details(extra, "prompt_tokens_details")
	if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) {
		pd["cached_tokens"] = mustJSON(u.CacheReadTokens)
	}
	// a member kept that stands for a count the usage could not read is written as that count came
	// (never a count read before it: a later report did not state it so)
	unreadAs(u, pd, "prompt_tokens_details", "cached_tokens", neutral.CountOf(neutral.UsageCacheReadTokens))
	unreadAs(u, pd, "prompt_tokens_details", "cache_write_tokens", neutral.CountIn(neutral.UsageCacheWrites, ""))
	for _, mo := range [...]string{"text", "image", "audio"} {
		unreadAs(u, pd, "prompt_tokens_details", mo+"_tokens", neutral.CountIn(neutral.UsageInputByModality, mo))
	}
	// the writes' total, where none of them could not be read (an unread lifetime leaves no total)
	if len(u.CacheWriteTokens) > 0 && !cacheWriteUnstated(u) { // stated, as 0 too
		pd["cache_write_tokens"] = mustJSON(cw)
	}
	for mo, v := range u.InputByModality {
		pd[mo+"_tokens"] = mustJSON(v)
	}
	if !b.Has("prompt_tokens_details") && (!fresh || len(pd) > 0 && !u.Marks.Has(Name, UsageNoPromptTokensDetails) || len(pd) > 1) {
		b.Set("prompt_tokens_details", same(pd, extra["prompt_tokens_details"]))
	}
	cd, fresh := details(extra, "completion_tokens_details")
	if u.States(neutral.CountOf(neutral.UsageReasoningTokens)) {
		cd["reasoning_tokens"] = mustJSON(u.ReasoningTokens)
	}
	unreadAs(u, cd, "completion_tokens_details", "reasoning_tokens", neutral.CountOf(neutral.UsageReasoningTokens))
	if !b.Has("completion_tokens_details") && (!fresh || len(cd) > 0 && !u.Marks.Has(Name, UsageNoCompletionTokensDetails)) {
		b.Set("completion_tokens_details", same(cd, extra["completion_tokens_details"]))
	}
	delete(extra, "prompt_tokens_details")
	delete(extra, "completion_tokens_details")
	if u.Marks.Has(Name, UsagePromptCache) && in && u.InputTokens >= u.CacheReadTokens &&
		u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) {
		b.Set("prompt_cache_hit_tokens", u.CacheReadTokens)
		b.Set("prompt_cache_miss_tokens", u.InputTokens-u.CacheReadTokens) // never a negative count
	}
	if c := u.Cost; c != nil && c.Currency == "credits" && number(json.RawMessage(c.Amount)) {
		b.Set("cost", json.RawMessage(c.Amount))
	}
	b.Merge(extra)
	return b.Bytes(), lost
}

// cacheWriteUnstated reports whether a cache write the usage holds no count for could not be read.
func cacheWriteUnstated(u *neutral.Usage) bool {
	for _, c := range u.Unread {
		if c.Count.Map == neutral.UsageCacheWrites && !u.States(c.Count) {
			return true
		}
	}
	return false
}

// unreadAs writes a details object's member (obj.member) kept for the count c as the count came there
// where the usage could not read it: the last unread count of that name standing for c, never a value
// read before it nor one another member stated (a merged usage's unread counts for c may name several);
// a member of a count the usage states, or no unread count of its name stands for, is left as it is.
func unreadAs(u *neutral.Usage, d map[string]json.RawMessage, obj, member string, c neutral.UsageCount) {
	if _, kept := d[member]; !kept || !u.Unstated(c) {
		return
	}
	for i := len(u.Unread) - 1; i >= 0; i-- {
		if x := &u.Unread[i]; x.Count == c && len(x.Name) == len(obj)+1+len(member) &&
			strings.HasPrefix(x.Name, obj) && x.Name[len(obj)] == '.' && strings.HasSuffix(x.Name, member) {
			d[member] = x.Value
			return
		}
	}
}

// unread reports whether the usage names a count it could not read (neutral.Usage.Unread).
func unread(u *neutral.Usage, name string) bool {
	for _, c := range u.Unread {
		if c.Name == name {
			return true
		}
	}
	return false
}

// same returns the kept details object as it was when nothing changed, so its field order stays.
func same(d map[string]json.RawMessage, kept json.RawMessage) json.RawMessage {
	b := mustJSON(d)
	if kept != nil && wirejson.Equal(b, kept) {
		return kept
	}
	return b
}

// details returns a usage details object kept in Extra, or a new one (fresh).
func details(extra map[string]json.RawMessage, name string) (map[string]json.RawMessage, bool) {
	var d map[string]json.RawMessage
	if raw, ok := extra[name]; ok {
		if json.Unmarshal(raw, &d) == nil && d != nil {
			return d, false
		}
	}
	return map[string]json.RawMessage{}, true
}
