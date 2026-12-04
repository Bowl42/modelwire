package dschat

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/mediawire"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

var stopReasons = map[string]neutral.StopReason{"stop": neutral.StopEnd, "length": neutral.StopMaxTokens,
	"tool_calls": neutral.StopToolCall, "content_filter": neutral.StopContentFilter}

// finished reports whether a finish_reason ends the answer: the stream sends null, or the string "null",
// while it is still generating.
func finished(s string) bool { return s != "" && s != "null" }

func stopReason(s string) neutral.StopReason {
	if r, ok := stopReasons[s]; ok {
		return r
	}
	if !finished(s) {
		return ""
	}
	return neutral.StopOther
}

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

// DecodeResponse reads {request_id, output, usage}: the first choice's message (or output.text, with
// result_format text) becomes the parts; the request id is the response's ID.
func (c *Codec) DecodeResponse(w *wire.Response) (*neutral.Response, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	o, err := wirejson.Parse(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", c.name, err)
	}
	if o["code"] != nil && o["output"] == nil {
		return nil, c.DecodeError(&wire.Response{Status: 400, Body: w.Body})
	}
	r := &neutral.Response{ID: o.String("request_id"), Origin: c.name, Parts: []neutral.Part{}}
	if raw, ok := o.TakeRaw("output"); ok {
		if err := c.decodeOutput(r, raw); err != nil {
			return nil, err
		}
	}
	if raw, ok := o.TakeRaw("usage"); ok && string(raw) != "null" {
		if r.Usage, err = c.decodeUsage(raw); err != nil {
			return nil, err
		}
		r.Usage.Raw = raw
	}
	mediawire.Keep(&r.Extra, c.name, o.Rest())
	return r, nil
}

func (c *Codec) decodeOutput(r *neutral.Response, raw json.RawMessage) error {
	out, err := wirejson.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s output: %w", c.name, err)
	}
	var choices []json.RawMessage
	if _, err := out.Take("choices", &choices); err != nil {
		return fmt.Errorf("%s choices: %w", c.name, err)
	}
	if len(choices) > 0 {
		ch, err := wirejson.Parse(choices[0])
		if err != nil {
			return err
		}
		finish := ch.String("finish_reason")
		r.StopReason, r.StopDetail = stopReason(finish), finish
		if !finished(finish) {
			r.StopDetail = ""
		}
		mraw, _ := ch.TakeRaw("message")
		mo, err := wirejson.Parse(mraw)
		if err != nil {
			return fmt.Errorf("%s message: %w", c.name, err)
		}
		delete(mo, "role")
		content, has := mo.TakeRaw("content")
		m, err := c.decodeAssistant(mo, content, has)
		if err != nil {
			return err
		}
		r.Parts = m.Parts
		for k, v := range m.Extra.Of(c.name) {
			r.Extra.Set(c.name, "@message."+k, v)
		}
		if rest := ch.Rest(); rest != nil {
			r.Extra.Set(c.name, "@choice", mediawire.JSON(rest))
		}
		if len(choices) > 1 {
			r.Extra.Set(c.name, "@choices", mediawire.JSON(choices[1:]))
		}
	} else if t, ok := out.TakeRaw("text"); ok && string(t) != "null" {
		var s string
		if err := json.Unmarshal(t, &s); err != nil {
			return fmt.Errorf("%s output.text: %w", c.name, err)
		}
		r.Parts = append(r.Parts, neutral.Part{Type: neutral.PartText, Text: s})
		finish := out.String("finish_reason")
		r.StopReason, r.StopDetail = stopReason(finish), finish
		c.setMark(&r.Extra, "text_format", "1")
	}
	if rest := out.Rest(); rest != nil {
		r.Extra.Set(c.name, "@output", mediawire.JSON(rest))
	}
	return nil
}

// EncodeResponse writes {request_id, output: {choices: [...]}, usage}.
func (c *Codec) EncodeResponse(r *neutral.Response, opt wire.ResponseOptions) (*wire.Response, error) {
	own := r.Origin == c.name
	x := neutral.Extra{}
	if own {
		x = r.Extra
	}
	out := c.outputObject(r, x, false)
	if opt.Diag != nil {
		lost := &wire.Diagnosis{}
		k := checker{c: c, d: lost}
		if c.mark(x, "text_format") != "" {
			k.textFormat(r.Parts)
		} else {
			k.assistant(func(j int) string { return fmt.Sprintf("parts[%d]", j) }, r.Parts)
		}
		opt.LostAll(lost)
	}
	var b wirejson.Builder
	b.Set("output", json.RawMessage(out))
	if r.Usage != nil {
		b.Set("usage", c.encodeUsage(r.Usage))
	}
	if r.ID != "" {
		b.Set("request_id", r.ID)
	}
	b.Merge(mediawire.Wire(x, c.name))
	c.reportUnwritten(r, opt)
	return wire.JSONResponse(b.Bytes()), nil
}

// reportUnwritten reports what a DashScope answer has no field for: the model, a stop reason
// finish_reason does not tell apart, and the usage counts it does not have.
func (c *Codec) reportUnwritten(r *neutral.Response, opt wire.ResponseOptions) {
	writes := []string{"id", "usage.input_tokens", "usage.output_tokens", "usage.reasoning_tokens", "usage.cache_read_tokens",
		"usage.cache_write_tokens", "usage.tool_uses[web_search]",
		"usage.units[images_out]", "usage.units[images_in]"}
	for _, m := range detailModalities {
		writes = append(writes, "usage.input_by_modality["+m+"]", "usage.output_by_modality["+m+"]")
	}
	finish := wireStop(r.StopReason, r.StopDetail)
	writes = append(writes, wire.StopDetailWrites(r, finish)...)
	if stopReason(finish) == r.StopReason {
		writes = append(writes, "stop_reason")
	} else {
		opt.Lost("stop_reason", "stop_reason", "DashScope has no finish_reason for stop reason %s", r.StopReason)
	}
	wire.SummedCacheWrites(r.Usage, opt, "DashScope", "5m")
	wire.Unwritten([]string{c.name}, r, opt, writes...)
}

// outputObject writes output: the first choice from the parts (finish_reason "null" while streaming), or
// output.text for the text format.
func (c *Codec) outputObject(r *neutral.Response, x neutral.Extra, streaming bool) []byte {
	var out wirejson.Builder
	finish := any(nil)
	if r.StopReason != "" {
		finish = wireStop(r.StopReason, r.StopDetail)
	} else if streaming {
		finish = "null"
	}
	if c.mark(x, "text_format") != "" {
		var sb strings.Builder
		for _, p := range r.Parts {
			if p.Type == neutral.PartText {
				sb.WriteString(p.Text)
			}
		}
		out.Set("text", sb.String())
		out.Set("finish_reason", finish)
	} else {
		m := neutral.Message{Role: neutral.RoleAssistant, Parts: r.Parts}
		for k, v := range x.Of(c.name) {
			if name, ok := strings.CutPrefix(k, "@message."); ok {
				m.Extra.Set(c.name, name, v)
			}
		}
		e := &encoder{c: c}
		msg := e.assistant(m, "")
		var ch wirejson.Builder
		ch.Set("finish_reason", finish)
		ch.Set("message", json.RawMessage(msg))
		if raw := x.Of(c.name)["@choice"]; raw != nil {
			var rest map[string]json.RawMessage
			_ = json.Unmarshal(raw, &rest)
			ch.Merge(rest)
		}
		choices := []json.RawMessage{ch.Bytes()}
		if raw := x.Of(c.name)["@choices"]; raw != nil {
			var more []json.RawMessage
			_ = json.Unmarshal(raw, &more)
			choices = append(choices, more...)
		}
		out.Set("choices", choices)
	}
	if raw := x.Of(c.name)["@output"]; raw != nil {
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(raw, &rest)
		out.Merge(rest)
	}
	return out.Bytes()
}

// ---------------------------------------------------------------- usage

// modalities of the token details; *_tokens names a modality.
var detailModalities = []string{"text", "image", "video", "audio"}

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder).
func (c *Codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := c.decodeUsage(raw)
	return u, "", err
}

// decodeUsage reads usage: input_tokens and output_tokens; prompt_tokens_details.cached_tokens (cache
// reads) and cache_creation (ephemeral_5m_input_tokens: 5-minute cache writes, the rest of
// cache_creation_input_tokens of no stated lifetime); input_tokens_details and output_tokens_details
// by modality, with reasoning_tokens; plugins.search.count (web searches); the image models'
// output_image_count or image_count (images_out) and input_image_count (images_in). Only these are read
// as counts: other members, at the top or in the details objects, are kept as they came, whatever their
// values. A count that is not one (a string, a fraction, a negative number), or a details object that is
// not an object, is left out and named in Unread, kept as it came, the others read; only a usage that is
// not an object is an error.
func (c *Codec) decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	o, err := wirejson.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s usage: %w", c.name, err)
	}
	u := &neutral.Usage{}
	var present []string
	take := func(obj wirejson.Object, name string, v *int, c neutral.UsageCount) bool {
		ok := dsapi.ReadCount(u, obj, name, v, c)
		if ok {
			present = append(present, name)
		}
		return ok
	}
	// sub reads a details member of obj: an object is taken out of it to be read; null, or no object
	// (unread), it stays as it came
	sub := func(obj wirejson.Object, name string) wirejson.Object {
		key := name[strings.LastIndexByte(name, '.')+1:]
		raw, ok := obj[key]
		if !ok || jsonscan.IsNull(raw) {
			return nil
		}
		so, err := wirejson.Parse(raw)
		if err != nil {
			u.AddUnread(name, raw, neutral.UsageCount{}) // a details object that is none: no count apart
			return nil
		}
		delete(obj, key)
		present = append(present, name)
		return so
	}
	// Reported: each count whose member is present and not null (cached_tokens at the top or under
	// prompt_tokens_details, reasoning_tokens under output_tokens_details)
	take(o, "input_tokens", &u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	take(o, "output_tokens", &u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	total, hasTotal := o.TakeRaw("total_tokens")
	if !hasTotal {
		u.Marks.Set(c.name, UsageNoTotalTokens)
	}
	// cache reads: under prompt_tokens_details, or at the top where a region reports them there; the
	// details' count, read or not, over the top's
	var cr cacheRead
	cr.top, cr.hasTop = readCount(u, "cached_tokens", o["cached_tokens"], &cr.topN, cacheReadCount)
	if po := sub(o, "prompt_tokens_details"); po != nil {
		cr.det, cr.hasDet = readCount(u, "prompt_tokens_details.cached_tokens", po["cached_tokens"], &cr.detN, cacheReadCount)
		if cr.det {
			delete(po, "cached_tokens")
			present = append(present, "prompt_tokens_details.cached_tokens")
		}
		var cw cacheWrites
		if co := sub(po, "prompt_tokens_details.cache_creation"); co != nil {
			cw.has5m, cw.came5m = readCount(u, "prompt_tokens_details.cache_creation.ephemeral_5m_input_tokens", co["ephemeral_5m_input_tokens"], &cw.by5m, fiveCount)
			if cw.has5m {
				delete(co, "ephemeral_5m_input_tokens")
				present = append(present, "prompt_tokens_details.cache_creation.ephemeral_5m_input_tokens")
			}
			if rest := co.Rest(); rest != nil {
				u.Extra.Set(c.name, "@cache_creation", mediawire.JSON(rest))
			}
		}
		cw.hasCreated, _ = readCount(u, "prompt_tokens_details.cache_creation_input_tokens", po["cache_creation_input_tokens"], &cw.created, createdCount)
		if cw.set(u) {
			delete(po, "cache_creation_input_tokens")
			present = append(present, "prompt_tokens_details.cache_creation_input_tokens")
		}
		if rest := po.Rest(); rest != nil {
			u.Extra.Set(c.name, "@prompt_tokens_details", mediawire.JSON(rest))
		}
	}
	if cr.set(u) == cacheTop {
		delete(o, "cached_tokens")
		present = append(present, "cached_tokens")
	}
	for side, names := range detailNames {
		do := sub(o, names[0])
		if do == nil {
			continue
		}
		by := map[string]int{}
		for i, m := range detailModalities {
			var n int
			if take(do, names[1+i], &n, neutral.CountIn(sideMaps[side], m)) {
				by[m] = n
			}
		}
		if side == 1 {
			take(do, "output_tokens_details.reasoning_tokens", &u.ReasoningTokens, neutral.CountOf(neutral.UsageReasoningTokens))
			if len(by) > 0 {
				u.OutputByModality = by
			}
		} else if len(by) > 0 {
			u.InputByModality = by
		}
		if rest := do.Rest(); rest != nil {
			u.Extra.Set(c.name, "@"+names[0], mediawire.JSON(rest))
		}
	}
	if pr, ok := o["plugins"]; ok && !jsonscan.IsNull(pr) {
		if po, err := wirejson.Parse(pr); err != nil {
			u.AddUnread("plugins", pr, neutral.UsageCount{})
		} else {
			delete(o, "plugins")
			// the search plugin's count: web searches; its other members are kept as they came
			if sr, ok := po["search"]; ok && !jsonscan.IsNull(sr) {
				var n int
				switch so, err := wirejson.Parse(sr); {
				case err != nil:
					u.AddUnread("plugins.search", sr, neutral.UsageCount{})
				case dsapi.ReadCount(u, so, "plugins.search.count", &n, neutral.CountIn(neutral.UsageToolUses, "web_search")):
					u.ToolUses = map[string]int{"web_search": n}
					if len(so) == 0 {
						delete(po, "search")
					} else {
						po["search"] = mediawire.JSON(so.Rest())
					}
				}
			}
			u.Extra.Set(c.name, "@plugins", mediawire.JSON(po))
		}
	}
	var images [len(imageFields)][]byte
	for i, field := range imageFields {
		images[i] = o[field]
	}
	for i, used := range imageUnits(u, &images) {
		if used {
			delete(o, imageFields[i])
			present = append(present, imageFields[i])
		}
	}
	// total_tokens is no count of its own: dropped where it is the sum of the counts stated and the usage
	// has no count unread, else kept as it came
	if n, ok := jsonscan.Int(total); hasTotal && (!ok || n != u.InputTokens+u.OutputTokens || len(u.Unread) > 0 ||
		!u.Reported.Has(neutral.UsageInputTokens|neutral.UsageOutputTokens)) {
		u.Extra.Set(c.name, "total_tokens", total)
	}
	if present != nil {
		sort.Strings(present)
		u.Extra.Set(c.name, "@present", mediawire.JSON(present))
	}
	mediawire.Keep(&u.Extra, c.name, o.Rest())
	return u, nil
}

// detailNames are, for input_tokens_details and output_tokens_details, the details object's name and
// its modalities' counts' (detailModalities).
var detailNames = func() (n [2][5]string) {
	for i, side := range []string{"input", "output"} {
		n[i][0] = side + "_tokens_details"
		for j, m := range detailModalities {
			n[i][1+j] = n[i][0] + "." + m + "_tokens"
		}
	}
	return n
}()

// imageMeters are the image counts of the image models' usage, by catalog meter; imageFields their
// members in the order read, output_image_count over image_count where an object states both.
var (
	imageMeters = map[string]string{"output_image_count": "images_out", "image_count": "images_out",
		"input_image_count": "images_in"}
	imageFields = [...]string{"image_count", "output_image_count", "input_image_count"}
)

// sideMaps are the count maps of input_tokens_details and output_tokens_details by modality.
var sideMaps = [2]neutral.UsageMap{neutral.UsageInputByModality, neutral.UsageOutputByModality}

// The counts of the usage the cache members stand for.
var (
	cacheReadCount = neutral.CountOf(neutral.UsageCacheReadTokens)
	fiveCount      = neutral.CountIn(neutral.UsageCacheWrites, "5m")
	createdCount   = neutral.CountIn(neutral.UsageCacheWrites, "") // the writes of no stated lifetime
)

// readCount reads the value v of the count member name into n, the count c of the usage (wire.ReadCount),
// a member named twice read as the last: null (or none) states none, and forgets one read or unread
// before. It reports whether a count was read, and whether one came (read, or unread).
func readCount(u *neutral.Usage, name string, v []byte, n *int, c neutral.UsageCount) (read, came bool) {
	if v == nil || jsonscan.IsNull(v) {
		*n = 0
		u.Reported &^= c.Field
		if len(u.Unread) > 0 {
			wire.Forget(u, name)
		}
		return false, false
	}
	return wire.ReadCount(u, name, v, n, c), true
}

// cacheRead is the cache reads a usage states: cached_tokens at the top (top, read; hasTop, came) and
// under prompt_tokens_details (det, hasDet).
type cacheRead struct {
	topN, detN               int
	top, hasTop, det, hasDet bool
}

// Where the cache reads were taken from (cacheRead.set).
const (
	cacheNone = iota
	cacheTop
	cacheDetails
)

// set sets the cache reads: the details' count where it came, read or not (an unread one leaves them out),
// else the top's. A top count that came unread beside a details count read is no count of the usage's
// left out: it is forgotten (kept as it came).
func (c *cacheRead) set(u *neutral.Usage) int {
	u.CacheReadTokens = 0
	u.Reported &^= neutral.UsageCacheReadTokens
	switch {
	case c.det:
		u.CacheReadTokens = c.detN
		u.Reported |= neutral.UsageCacheReadTokens
		if c.hasTop && !c.top {
			wire.Forget(u, "cached_tokens")
		}
		return cacheDetails
	case c.hasDet:
		return cacheNone
	case c.top:
		u.CacheReadTokens = c.topN
		u.Reported |= neutral.UsageCacheReadTokens
		return cacheTop
	}
	return cacheNone
}

// cacheWrites is the cache writes a usage states: the 5-minute ones (has5m, read; came5m, came) and
// cache_creation_input_tokens, all of them (created, hasCreated).
type cacheWrites struct {
	by5m, created             int
	has5m, came5m, hasCreated bool
}

// set sets the cache writes: the 5-minute ones, and the rest of created, of no stated lifetime (a count
// of 0 is a report). Where the 5-minute writes came unread, or exceed created, the rest is not known: it
// is left out, created kept as it came. It reports whether created was read into the usage.
func (w *cacheWrites) set(u *neutral.Usage) bool {
	if w.has5m {
		u.CacheWriteTokens = map[string]int{"5m": w.by5m}
	}
	if !w.hasCreated || w.came5m && !w.has5m || w.created < w.by5m {
		return false
	}
	if w.created != w.by5m || !w.has5m {
		if u.CacheWriteTokens == nil {
			u.CacheWriteTokens = map[string]int{}
		}
		u.CacheWriteTokens[""] = w.created - w.by5m
	}
	return true
}

// imageUnits reads the image counts (imageFields: raw, the values of image_count, output_image_count and
// input_image_count, nil where absent) into Units: output_image_count over image_count where it came,
// read or not. The image models' docs type them as integers
// (https://help.aliyun.com/zh/model-studio/qwen-image-api, usage.image_count): a fraction is no count. It
// reports which were read into the usage.
func imageUnits(u *neutral.Usage, raw *[len(imageFields)][]byte) (used [len(imageFields)]bool) {
	var n [len(imageFields)]int
	var read, came [len(imageFields)]bool
	for i, f := range imageFields {
		if raw[i] != nil {
			read[i], came[i] = readCount(u, f, raw[i], &n[i], neutral.CountIn(neutral.UsageUnits, imageMeters[f]))
		}
	}
	out := 0
	if came[1] {
		out = 1
		if read[1] && came[0] && !read[0] {
			wire.Forget(u, "image_count") // no count of the usage's left out
		}
	}
	for _, i := range [...]int{out, 2} {
		if read[i] {
			if u.Units == nil {
				u.Units = map[string]neutral.Decimal{}
			}
			u.Units[imageMeters[imageFields[i]]] = neutral.Decimal(strconv.Itoa(n[i]))
			used[i] = true
		}
	}
	return used
}

func (c *Codec) encodeUsage(u *neutral.Usage) json.RawMessage {
	x := u.Extra
	var present []string
	_ = json.Unmarshal(x.Of(c.name)["@present"], &present)
	has := map[string]bool{}
	for _, p := range present {
		has[p] = true
	}
	kept := func(key string) map[string]json.RawMessage {
		raw := x.Of(c.name)[key]
		if raw == nil {
			return nil
		}
		var m map[string]json.RawMessage
		_ = json.Unmarshal(raw, &m)
		return m
	}
	// a count is written where the usage states it (neutral.Usage.States), never as a negative number; a
	// count it does not state is left out (one that came as null or as no count is written again as it
	// came, from Extra). The reference marks no usage member required
	// (https://help.aliyun.com/zh/model-studio/qwen-api-via-dashscope, checked 2026-11-22: input_tokens_details,
	// output_tokens_details and their members "可选", total_tokens only for text input, the others
	// unmarked): none is reported missing.
	setN := func(b *wirejson.Builder, name string, n int, c neutral.UsageCount) {
		if n >= 0 && u.States(c) {
			b.Set(name, n)
		}
	}
	var b wirejson.Builder
	setN(&b, "input_tokens", u.InputTokens, neutral.CountOf(neutral.UsageInputTokens))
	setN(&b, "output_tokens", u.OutputTokens, neutral.CountOf(neutral.UsageOutputTokens))
	if !u.Marks.Has(c.name, UsageNoTotalTokens) {
		// their sum, where both are stated and the usage has no count unread; else as it came, if it did
		if raw := x.Of(c.name)["total_tokens"]; raw != nil {
			b.Set("total_tokens", raw)
		} else if b.Has("input_tokens") && b.Has("output_tokens") && len(u.Unread) == 0 {
			b.Set("total_tokens", u.InputTokens+u.OutputTokens)
		}
	}
	for side, by := range [2]map[string]int{u.InputByModality, u.OutputByModality} {
		key := detailNames[side][0]
		var d wirejson.Builder
		for _, m := range detailModalities {
			setN(&d, m+"_tokens", by[m], neutral.CountIn(sideMaps[side], m))
		}
		if side == 1 {
			setN(&d, "reasoning_tokens", u.ReasoningTokens, neutral.CountOf(neutral.UsageReasoningTokens))
		}
		d.Merge(kept("@" + key))
		if db := d.Bytes(); string(db) != "{}" || has[key] {
			b.Set(key, json.RawMessage(db))
		}
	}
	{
		var p wirejson.Builder
		if has["cached_tokens"] {
			setN(&b, "cached_tokens", u.CacheReadTokens, cacheReadCount)
		} else {
			setN(&p, "cached_tokens", u.CacheReadTokens, cacheReadCount)
		}
		var cc wirejson.Builder
		setN(&cc, "ephemeral_5m_input_tokens", u.CacheWriteTokens["5m"], fiveCount)
		cc.Merge(kept("@cache_creation"))
		if cb := cc.Bytes(); string(cb) != "{}" || has["prompt_tokens_details.cache_creation"] {
			p.Set("cache_creation", json.RawMessage(cb))
		}
		// all the writes: their sum, where none of them is unread and the count did not come unread
		total, neg := 0, false
		for _, n := range u.CacheWriteTokens {
			total += n
			neg = neg || n < 0
		}
		pd := kept("@prompt_tokens_details")
		if u.CacheWriteTokens != nil && !neg && pd["cache_creation_input_tokens"] == nil &&
			!u.Unstated(fiveCount) && !u.Unstated(createdCount) {
			p.Set("cache_creation_input_tokens", total) // the sum of the writes stated, each a key present
		}
		p.Merge(pd)
		if pb := p.Bytes(); string(pb) != "{}" || has["prompt_tokens_details"] {
			b.Set("prompt_tokens_details", json.RawMessage(pb))
		}
	}
	if n, ok := u.ToolUses["web_search"]; ok && n >= 0 || kept("@plugins") != nil {
		pl := kept("@plugins")
		var p wirejson.Builder
		if ok && n >= 0 {
			var s wirejson.Builder
			s.Set("count", n)
			if so, err := wirejson.Parse(pl["search"]); err == nil {
				s.Merge(so) // the search plugin's other members, as they came
			}
			p.Set("search", json.RawMessage(s.Bytes()))
		}
		p.Merge(pl)
		b.Set("plugins", json.RawMessage(p.Bytes()))
	}
	anyImage := has["output_image_count"] || has["image_count"] || has["input_image_count"]
	for _, field := range []string{"output_image_count", "image_count", "input_image_count"} {
		n, ok := u.Units[imageMeters[field]]
		if ok && n.Sign() >= 0 && (has[field] || !anyImage && field != "image_count") {
			b.Set(field, n)
		}
	}
	b.Merge(mediawire.Wire(x, c.name))
	return b.Bytes()
}
