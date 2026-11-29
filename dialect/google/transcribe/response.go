package transcribe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/dialect/google/internal/gc"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patch"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Private markers in a response's Extra[Name] and a word's.
const (
	markStep    = "@step"    // the model_output step's other members (its id)
	markContent = "@content" // the text content's other members
	markUntimed = "@untimed" // a word_info without offsets (diarization without timestamps)
)

// ---------------------------------------------------------------- decode

// DecodeResponse reads an Interaction (see the package doc for the answer's shape).
func (c codec) DecodeResponse(w *wire.Response) (*neutral.TranscriptionResponse, error) {
	if w.Status >= 400 {
		return nil, c.DecodeError(w)
	}
	top, err := members(w.Body)
	if err != nil {
		return nil, fmt.Errorf("%s response: %w", Name, err)
	}
	r := &neutral.TranscriptionResponse{Origin: Name}
	for _, m := range top {
		var err error
		switch m.name {
		case "model":
			r.Model, err = str(m.raw)
		case "steps":
			err = decodeSteps(m.raw, r)
		case "usage":
			if !jsonscan.IsNull(bytes.TrimSpace(m.raw)) {
				r.Usage, err = decodeUsage(m.raw)
			}
		default:
			r.Extra.Set(Name, m.name, m.raw)
		}
		if err != nil {
			return nil, fmt.Errorf("%s response: %s: %w", Name, m.name, err)
		}
	}
	return r, nil
}

// decodeSteps reads the transcript. The documented shape, one model_output step holding one text
// content whose annotations are word_info, is read whole; any other keeps steps as they came, with Text
// the texts of the model_output steps' text contents in order and Words their word_info annotations.
func decodeSteps(raw json.RawMessage, r *neutral.TranscriptionResponse) error {
	var steps []json.RawMessage
	if err := json.Unmarshal(raw, &steps); err != nil {
		return errors.New("not an array")
	}
	if len(steps) == 1 {
		if ok, err := canonicalStep(steps[0], r); ok || err != nil {
			return err
		}
	}
	r.Extra.Set(Name, "steps", raw)
	r.Text, r.Words = "", nil
	var text strings.Builder
	for _, s := range steps {
		st, err := objectMap(s)
		if err != nil {
			return err
		}
		if t, _ := str(st["type"]); t != "model_output" {
			continue
		}
		var cs []json.RawMessage
		if c, ok := st["content"]; ok {
			if err := json.Unmarshal(c, &cs); err != nil {
				return errors.New("content: not an array")
			}
		}
		for _, c := range cs {
			co, err := objectMap(c)
			if err != nil {
				return err
			}
			if t, _ := str(co["type"]); t != "text" {
				continue
			}
			s, err := str(co["text"])
			if err != nil {
				return fmt.Errorf("text: %w", err)
			}
			text.WriteString(s)
			if a, ok := co["annotations"]; ok {
				ws, _, err := words(a, true)
				if err != nil {
					return err
				}
				r.Words = append(r.Words, ws...)
			}
		}
	}
	r.Text = text.String()
	return nil
}

// canonicalStep reads a step of the documented shape; ok is false for another.
func canonicalStep(raw json.RawMessage, r *neutral.TranscriptionResponse) (bool, error) {
	st, err := objectMap(raw)
	if err != nil {
		return false, err
	}
	if t, _ := str(st["type"]); t != "model_output" {
		return false, nil
	}
	var cs []json.RawMessage
	if json.Unmarshal(st["content"], &cs) != nil || len(cs) != 1 {
		return false, nil
	}
	co, err := objectMap(cs[0])
	if err != nil {
		return false, err
	}
	if t, _ := str(co["type"]); t != "text" {
		return false, nil
	}
	text, err := str(co["text"])
	if err != nil {
		return false, nil
	}
	var ws []neutral.Word
	if a, ok := co["annotations"]; ok {
		var all bool
		if ws, all, err = words(a, false); err != nil || !all {
			return false, err
		}
	}
	r.Text, r.Words = text, ws
	delete(st, "type")
	delete(st, "content")
	if o := objectOf(st); o != nil {
		r.Extra.Set(Name, markStep, o)
	}
	delete(co, "type")
	delete(co, "text")
	delete(co, "annotations")
	if o := objectOf(co); o != nil {
		r.Extra.Set(Name, markContent, o)
	}
	return true, nil
}

// words reads the word_info annotations of a list; all is false where the list holds another
// annotation (passed over when skip is set).
func words(raw json.RawMessage, skip bool) ([]neutral.Word, bool, error) {
	var as []json.RawMessage
	if err := json.Unmarshal(raw, &as); err != nil {
		return nil, false, errors.New("annotations: not an array")
	}
	ws := make([]neutral.Word, 0, len(as))
	for _, a := range as {
		ms, err := members(a)
		if err != nil {
			return nil, false, err
		}
		var w neutral.Word
		typ, times := "", 0
		for _, m := range ms {
			var err error
			switch m.name {
			case "type":
				typ, err = str(m.raw)
			case "text":
				w.Text, err = str(m.raw)
			case "speaker":
				w.Speaker, err = str(m.raw)
			case "start_offset", "end_offset":
				var s string
				if s, err = str(m.raw); err != nil {
					break
				}
				v, ok := parseOffset(s)
				if !ok {
					err = fmt.Errorf("%s: not a duration: %q", m.name, s)
					break
				}
				if m.name == "start_offset" {
					w.Start = v
				} else {
					w.End = v
				}
				times++
				if formatOffset(v) != s {
					w.Extra.Set(Name, m.name, m.raw)
				}
			default:
				w.Extra.Set(Name, m.name, m.raw)
			}
			if err != nil {
				return nil, false, fmt.Errorf("annotations: %w", err)
			}
		}
		if typ != "word_info" {
			if skip {
				continue
			}
			return nil, false, nil
		}
		if times != 2 {
			if times == 1 {
				return nil, false, nil // one offset alone: kept as it came
			}
			w.Extra.Set(Name, markUntimed, json.RawMessage("true"))
		}
		ws = append(ws, w)
	}
	return ws, true, nil
}

// parseOffset reads a duration as the API writes offsets ("0.100s", a protobuf Duration in JSON).
func parseOffset(s string) (float64, bool) {
	n, ok := strings.CutSuffix(s, "s")
	if !ok || n == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(n, 64)
	return v, err == nil && v >= 0
}

func formatOffset(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) + "s" }

// ---------------------------------------------------------------- encode

// EncodeResponse writes an Interaction holding the transcript as one model_output step. What its own
// decoder does not read back from it (languages, a duration, segments, a result file, a job, a word's
// segment, other dialects' members) is reported lost (wire.Unread, not_read_back).
func (codec) EncodeResponse(r *neutral.TranscriptionResponse, opt wire.ResponseOptions) (*wire.Response, error) {
	ex := map[string]json.RawMessage(nil)
	if r.Origin == Name || r.Origin == "" {
		ex = r.Extra.Of(Name)
	}
	out := map[string]json.RawMessage{}
	for k, v := range ex {
		if !strings.HasPrefix(k, "@") {
			out[k] = v
		}
	}
	if r.Model != "" {
		out["model"] = quote(r.Model)
	}
	if _, kept := out["steps"]; !kept {
		step, err := encodeStep(r, ex)
		if err != nil {
			return nil, err
		}
		out["steps"] = append(append([]byte{'['}, step...), ']')
	}
	if r.Usage != nil {
		u, err := encodeUsage(r.Usage)
		if err != nil {
			return nil, err
		}
		out["usage"] = u
	}
	w := wire.JSONResponse(objectOf(out))
	wire.Unread(Name, r, w, codec{}.DecodeResponse, opt)
	return w, nil
}

func encodeStep(r *neutral.TranscriptionResponse, ex map[string]json.RawMessage) (json.RawMessage, error) {
	content := map[string]json.RawMessage{"type": json.RawMessage(`"text"`), "text": quote(r.Text)}
	if err := mergeKept(content, ex[markContent]); err != nil {
		return nil, err
	}
	if len(r.Words) > 0 {
		as := []byte{'['}
		for i := range r.Words {
			w := &r.Words[i]
			if i > 0 {
				as = append(as, ',')
			}
			wo := map[string]json.RawMessage{"type": json.RawMessage(`"word_info"`), "text": quote(w.Text)}
			if w.Speaker != "" {
				wo["speaker"] = quote(w.Speaker)
			}
			kept := w.Extra.Of(Name)
			if kept[markUntimed] == nil {
				wo["start_offset"] = offset(w.Start, kept["start_offset"])
				wo["end_offset"] = offset(w.End, kept["end_offset"])
			}
			for k, v := range kept {
				if _, set := wo[k]; !set && !strings.HasPrefix(k, "@") && k != "start_offset" && k != "end_offset" {
					wo[k] = v
				}
			}
			as = append(as, objectOf(wo)...)
		}
		content["annotations"] = append(as, ']')
	}
	step := map[string]json.RawMessage{"type": json.RawMessage(`"model_output"`),
		"content": append(append([]byte{'['}, objectOf(content)...), ']')}
	if err := mergeKept(step, ex[markStep]); err != nil {
		return nil, err
	}
	return objectOf(step), nil
}

// offset is a word's offset as written: the kept text where it reads as the same value, else v.
func offset(v float64, kept json.RawMessage) json.RawMessage {
	if kept != nil {
		if s, err := str(kept); err == nil {
			if k, ok := parseOffset(s); ok && k == v {
				return kept
			}
		}
	}
	return quote(formatOffset(v))
}

func mergeKept(dst map[string]json.RawMessage, kept json.RawMessage) error {
	if len(kept) == 0 {
		return nil
	}
	m, err := objectMap(kept)
	if err != nil {
		return err
	}
	for k, v := range m {
		if _, set := dst[k]; !set {
			dst[k] = v
		}
	}
	return nil
}

func quote(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// ---------------------------------------------------------------- usage

// usageCounts are the Usage members read as counts, with the bit each reports and the count each stands
// for where unread (the sum it is a part of: InputTokens is total_input_tokens + total_tool_use_tokens,
// OutputTokens total_output_tokens + total_thought_tokens).
var usageCounts = []struct {
	name  string
	bit   neutral.UsageFields
	count neutral.UsageCount
}{
	{"total_input_tokens", neutral.UsageInputTokens, neutral.CountOf(neutral.UsageInputTokens)},
	{"total_output_tokens", neutral.UsageOutputTokens, neutral.CountOf(neutral.UsageOutputTokens)},
	{"total_thought_tokens", neutral.UsageReasoningTokens, neutral.CountOf(neutral.UsageOutputTokens)},
	{"total_cached_tokens", neutral.UsageCacheReadTokens, neutral.CountOf(neutral.UsageCacheReadTokens)},
	{"total_tool_use_tokens", neutral.UsageToolInputTokens, neutral.CountOf(neutral.UsageInputTokens)},
}

// DecodeUsage reads a usage object as the response and stream decoders do (wire.UsageDecoder).
func (codec) DecodeUsage(raw []byte) (*neutral.Usage, string, error) {
	u, err := decodeUsage(raw)
	return u, "", err
}

// decodeUsage reads the Interaction's Usage: InputTokens is total_input_tokens plus total_tool_use_tokens
// (tool-use prompts are input counted apart), OutputTokens total_output_tokens plus total_thought_tokens;
// each count present (even zero) is Reported; input_tokens_by_modality (with tool_use_tokens_by_modality)
// is InputByModality, output_tokens_by_modality OutputByModality, cached_tokens_by_modality
// CacheReadByModality. The other members (total_tokens, initial_input_tokens, grounding_tool_count, the
// tool-use breakdown) stay in Extra. Raw is the object.
//
// A count that is no count (a string, a fraction, a negative number), the object's own or a modality
// list entry's, is left out, recorded in Usage.Unread ("total_output_tokens",
// "input_tokens_by_modality.1.tokens") standing for the count it is part of (InputTokens or
// OutputTokens, then not stated, the other part of the sum kept in Extra as it came; CacheReadTokens;
// its modality's key), and kept in Extra as it came, as is a modality list not read as it came. An
// error is only for an object that cannot be read.
func decodeUsage(raw json.RawMessage) (*neutral.Usage, error) {
	ms, err := members(raw)
	if err != nil {
		return nil, err
	}
	u := &neutral.Usage{Raw: raw}
	var counts [5]int
	var vals [5]json.RawMessage
	var bad uint8 // the counts unread, by bit (1 << index)
	var in, tool, out, cache map[string]int
	lists := true // both input lists, where present, are lists
	for _, m := range ms {
		if i := countIndex(m.name); i >= 0 {
			v := bytes.TrimSpace(m.raw)
			switch x, stated, ok := jsonscan.Count(v); {
			case !ok:
				u.AddUnread(m.name, v, usageCounts[i].count)
				u.Extra.Set(Name, m.name, m.raw) // as it came
				bad |= 1 << i
			case stated:
				counts[i], vals[i], u.Reported = x, m.raw, u.Reported|usageCounts[i].bit
			}
			continue
		}
		var exact bool
		switch m.name {
		case "input_tokens_by_modality":
			in, exact = modalities(u, m.name, m.raw, neutral.UsageInputByModality)
			lists = lists && in != nil
		case "output_tokens_by_modality":
			out, exact = modalities(u, m.name, m.raw, neutral.UsageOutputByModality)
			out = known(out)
		case "cached_tokens_by_modality":
			cache, exact = modalities(u, m.name, m.raw, neutral.UsageCacheReadByModality)
			cache = known(cache)
		case "tool_use_tokens_by_modality":
			tool, _ = modalities(u, m.name, m.raw, neutral.UsageInputByModality)
			lists = lists && tool != nil
		}
		if !exact {
			u.Extra.Set(Name, m.name, m.raw)
		}
	}
	u.InputTokens, u.OutputTokens = counts[0]+counts[4], counts[1]+counts[2]
	u.ReasoningTokens, u.CacheReadTokens, u.ToolInputTokens = counts[2], counts[3], counts[4]
	// a sum with a part unread is not stated, its other part kept as it came
	for _, s := range [...]struct {
		a, b int
		f    neutral.UsageFields
		n    *int
	}{{0, 4, neutral.UsageInputTokens, &u.InputTokens}, {1, 2, neutral.UsageOutputTokens, &u.OutputTokens}} {
		if bad&(1<<s.a|1<<s.b) == 0 {
			continue
		}
		*s.n, u.Reported = 0, u.Reported&^s.f
		for _, i := range [...]int{s.a, s.b} {
			if vals[i] != nil {
				u.Extra.Set(Name, usageCounts[i].name, vals[i])
			}
		}
	}
	u.InputByModality = addModalities(in, tool, lists)
	u.OutputByModality, u.CacheReadByModality = out, cache
	return u, nil
}

// countIndex is the index of a count member in usageCounts; -1 for another member.
func countIndex(name string) int {
	for i, c := range usageCounts {
		if name == c.name {
			return i
		}
	}
	return -1
}

// addModalities is InputByModality of the input and tool-use lists (modalities): their sum, a modality
// either does not know left out; nil where neither came, or where one is no list.
func addModalities(in, tool map[string]int, lists bool) map[string]int {
	if !lists || in == nil && tool == nil {
		return nil
	}
	sum := map[string]int{}
	for _, l := range [...]map[string]int{in, tool} {
		for k, n := range l {
			if p := sum[k]; n < 0 || p < 0 {
				sum[k] = -1
			} else {
				sum[k] = p + n
			}
		}
	}
	return known(sum)
}

// modalities reads a ModalityTokens list ([{modality, tokens}]), the usage member named name, each entry
// on its own: one whose tokens is no count (a string, a fraction, a negative number) is recorded in
// u.Unread (u nil: not recorded) as name.i.tokens, standing for its modality's key of the count map cm
// (for none apart where it names no modality), and its modality's count is not known (-1), as is one
// stating tokens as null or leaving it out, and a modality named twice; members other than modality and
// tokens are not read. The map is nil for a value that is not a list, recorded unread as
// name. exact is false where the list is not read as it came.
func modalities(u *neutral.Usage, name string, raw json.RawMessage, cm neutral.UsageMap) (map[string]int, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		if u != nil {
			u.AddUnread(name, raw, neutral.UsageCount{})
		}
		return nil, false
	}
	m := map[string]int{}
	exact := true
	i := -1
	_, err := jsonscan.Elements(raw, 0, func(s, e int) bool {
		i++
		el := raw[s:e]
		var mod string
		var v []byte
		var vn string
		named := false
		it := jsonscan.Open(el)
		for {
			mb, ok := it.Next()
			if !ok {
				break
			}
			switch {
			case mb.Is("modality"):
				mod, named = jsonscan.String(el[mb.Start:mb.End])
			case mb.Is("tokens"):
				v, vn = el[mb.Start:mb.End], mb.Name()
			default:
				exact = false
			}
		}
		n, stated, ok := jsonscan.Count(v)
		if !ok && u != nil {
			var c neutral.UsageCount
			if named && it.Err() == nil {
				c = neutral.CountIn(cm, mod)
			}
			u.AddUnread(name+"."+strconv.Itoa(i)+"."+vn, v, c)
		}
		switch {
		case it.Err() != nil || !named:
			exact = false
		case !ok || !stated:
			exact, m[mod] = false, -1
		default:
			if _, dup := m[mod]; dup {
				exact, n = false, -1
			}
			m[mod] = n
		}
		return true
	})
	if err != nil {
		if u != nil {
			u.AddUnread(name, raw, neutral.UsageCount{})
		}
		return nil, false
	}
	return m, exact
}

// modalityLists are the modality lists of a usage object.
var modalityLists = [...]gc.CountList{
	{Name: "input_tokens_by_modality", Key: "modality", Count: "tokens", Map: neutral.UsageInputByModality, Of: modalityKey},
	{Name: "tool_use_tokens_by_modality", Key: "modality", Count: "tokens", Map: neutral.UsageInputByModality, Of: modalityKey},
	{Name: "output_tokens_by_modality", Key: "modality", Count: "tokens", Map: neutral.UsageOutputByModality, Of: modalityKey},
	{Name: "cached_tokens_by_modality", Key: "modality", Count: "tokens", Map: neutral.UsageCacheReadByModality, Of: modalityKey},
}

// modalityKey is a modality as decodeUsage keys it: as it came.
func modalityKey(b []byte) string { return string(b) }

// nonNegative is counts less any below 0, a count no encoder writes (a copy only where there is one).
func nonNegative(counts map[string]int) map[string]int {
	for k, n := range counts {
		if n < 0 {
			out := maps.Clone(counts)
			delete(out, k)
			return nonNegative(out)
		}
	}
	return counts
}

// known is counts less the modalities whose count is not known (-1).
func known(counts map[string]int) map[string]int {
	for k, n := range counts {
		if n < 0 {
			delete(counts, k)
		}
	}
	return counts
}

var modalityOrder = []string{"text", "image", "audio", "video", "document"}

func modalityList(m map[string]int) json.RawMessage {
	b := []byte{'['}
	add := func(k string, n int) {
		if len(b) > 1 {
			b = append(b, ',')
		}
		b = append(b, `{"modality":`...)
		b = append(b, quote(k)...)
		b = append(b, `,"tokens":`...)
		b = strconv.AppendInt(b, int64(n), 10)
		b = append(b, '}')
	}
	for _, k := range modalityOrder {
		if n, ok := m[k]; ok {
			add(k, n)
		}
	}
	var other []string
	for k := range m {
		if !contains(modalityOrder, k) {
			other = append(other, k)
		}
	}
	sort.Strings(other)
	for _, k := range other {
		add(k, m[k])
	}
	return append(b, ']')
}

// encodeUsage writes Usage: each count stated or not zero, the breakdowns, the kept members. A count
// kept (one decodeUsage could not read) is written as it came, never as 0, and so is a modality list kept
// where its counts are the usage's or the usage has counts that could not be read.
func encodeUsage(u *neutral.Usage) (json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	// a kept list holds no readable count u names unread (gc.UnstatedLists)
	kept := gc.UnstatedLists(u, u.Extra.Of(Name), modalityLists[:]...)
	for k, v := range kept {
		out[k] = v
	}
	// each count u states (neutral.Usage.States), never below 0; one kept is written as it came.
	// total_input_tokens and total_output_tokens are differences: left out where a part is not stated (a
	// subtrahend of 0 not named unread takes nothing away). The Interaction's Usage marks no member
	// required, nor the Interaction its usage (https://aistudio.google.com/api-reference/interactions-api,
	// checked 2026-11-22): a count not stated is left out, no loss.
	stated := func(_ int, f neutral.UsageFields) bool { return u.States(neutral.CountOf(f)) }
	part := func(v int, f neutral.UsageFields) bool {
		return stated(v, f) || v == 0 && !u.Unstated(neutral.CountOf(f))
	}
	vals := [5]int{u.InputTokens - u.ToolInputTokens, u.OutputTokens - u.ReasoningTokens, u.ReasoningTokens, u.CacheReadTokens, u.ToolInputTokens}
	ok := [5]bool{stated(u.InputTokens, neutral.UsageInputTokens) && part(u.ToolInputTokens, neutral.UsageToolInputTokens),
		stated(u.OutputTokens, neutral.UsageOutputTokens) && part(u.ReasoningTokens, neutral.UsageReasoningTokens),
		// a part of a sum decodeUsage forms only where the sum is stated (gc.PartsLeftOut)
		stated(u.ReasoningTokens, neutral.UsageReasoningTokens) && stated(u.OutputTokens, neutral.UsageOutputTokens),
		stated(u.CacheReadTokens, neutral.UsageCacheReadTokens),
		stated(u.ToolInputTokens, neutral.UsageToolInputTokens) && stated(u.InputTokens, neutral.UsageInputTokens)}
	for i, c := range usageCounts {
		if _, kept := kept[c.name]; !kept && ok[i] && vals[i] >= 0 {
			out[c.name] = json.RawMessage(strconv.Itoa(vals[i]))
		}
	}
	var in map[string]int
	if len(u.InputByModality) > 0 {
		var tool map[string]int
		if t, ok := out["tool_use_tokens_by_modality"]; ok {
			tool, _ = modalities(nil, "", t, "")
		}
		in = map[string]int{}
		for k, n := range u.InputByModality {
			if v := n - tool[k]; v > 0 || v == 0 && tool[k] == 0 {
				in[k] = v
			}
		}
	}
	for _, l := range [...]struct {
		name   string
		counts map[string]int
	}{{"input_tokens_by_modality", in}, {"output_tokens_by_modality", u.OutputByModality}, {"cached_tokens_by_modality", u.CacheReadByModality}} {
		if raw, ok := kept[l.name]; ok {
			if m, _ := modalities(nil, "", raw, ""); len(u.Unread) > 0 || maps.Equal(known(m), l.counts) {
				continue // as it came
			}
			delete(out, l.name)
		}
		if c := nonNegative(l.counts); len(c) > 0 {
			out[l.name] = modalityList(c)
		}
	}
	if len(out) == 0 {
		return json.RawMessage("{}"), nil
	}
	return objectOf(out), nil
}

// ---------------------------------------------------------------- errors

// Error codes as https://aistudio.google.com/docs/api-errors.md lists them (read 2026-11-20): the
// standard codes with their statuses, the generation blocked codes (moderation), payment_required and
// quota_exceeded.
var errorKinds = map[string]neutral.ErrorKind{
	"payment_required": neutral.ErrPayment, "invalid_request": neutral.ErrInvalidRequest, "failed_precondition": neutral.ErrInvalidRequest,
	"out_of_range": neutral.ErrInvalidRequest, "parameter_unknown": neutral.ErrInvalidRequest,
	"unimplemented": neutral.ErrInvalidRequest, "authentication": neutral.ErrAuthentication,
	"permission_denied": neutral.ErrPermission, "not_found": neutral.ErrNotFound,
	"model_not_found": neutral.ErrNotFound, "rate_limit_exceeded": neutral.ErrRateLimit,
	"quota_exceeded": neutral.ErrRateLimit, "too_many_requests": neutral.ErrRateLimit,
	"api_error": neutral.ErrServer, "service_unavailable": neutral.ErrOverloaded,
	"deadline_exceeded": neutral.ErrTimeout,
}

// errorCodes are the code and status an error of another API is written with.
var errorCodes = map[neutral.ErrorKind]struct {
	code   string
	status int
}{
	neutral.ErrInvalidRequest: {"invalid_request", 400}, neutral.ErrAuthentication: {"authentication", 401},
	neutral.ErrPayment: {"payment_required", 402}, neutral.ErrPermission: {"permission_denied", 403},
	neutral.ErrNotFound: {"not_found", 404}, neutral.ErrTooLarge: {"invalid_request", 400},
	neutral.ErrRateLimit: {"rate_limit_exceeded", 429}, neutral.ErrServer: {"api_error", 500},
	neutral.ErrOverloaded: {"service_unavailable", 503}, neutral.ErrTimeout: {"deadline_exceeded", 504},
	neutral.ErrOther: {"api_error", 500},
}

// blockedCodes are the generation blocked codes.
var blockedCodes = map[string]bool{
	"safety": true, "recitation": true, "language": true, "prohibited_content": true, "spii": true,
	"blocklist": true, "image_safety": true, "image_prohibited_content": true, "image_recitation": true,
	"image_other": true, "content_blocked": true,
}

// DecodeError reads {"error": {"code", "message"}}; the error object's other members, and the body's,
// are kept.
func (codec) DecodeError(w *wire.Response) *neutral.Error {
	e := &neutral.Error{Status: w.Status, Origin: Name}
	obj, ok := jsonscan.Find(w.Body, "error")
	if obj = bytes.TrimSpace(obj); !ok || len(obj) == 0 || obj[0] != '{' {
		e.Message = string(w.Body)
		e.Kind = wire.KindOfStatus(w.Status)
		return e
	}
	var x struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Status  string          `json:"status"`
	}
	_ = json.Unmarshal(obj, &x)
	e.Message = x.Message
	known := []string{"message"}
	if s, err := str(x.Code); err == nil {
		e.Code = s
		known = append(known, "code")
	} else {
		e.Code = strings.ToLower(x.Status) // the older Google body: a numeric code and a status name
	}
	wire.KeepMembers(e, obj, "", known...)
	wire.KeepMembers(e, w.Body, wire.BodyMember, "error")
	e.Kind = errorKinds[e.Code]
	switch {
	case e.Code == "payment_required":
		e.Reason = neutral.ReasonInsufficientBalance
	case e.Code == "quota_exceeded":
		e.Reason = neutral.ReasonQuotaExhausted
	case blockedCodes[e.Code]:
		e.Reason, e.Category = neutral.ReasonModeration, e.Code
	}
	if e.Kind == "" {
		e.Kind = wire.KindOfStatus(w.Status)
	}
	return e
}

func (codec) EncodeError(e *neutral.Error) *wire.Response {
	c, ok := errorCodes[e.Kind]
	if !ok {
		c = errorCodes[neutral.ErrOther]
	}
	code, status := c.code, c.status
	if e.Origin == Name {
		if e.Code != "" {
			code = e.Code
		}
		if e.Status != 0 {
			status = e.Status
		}
	}
	obj := map[string]any{"code": code, "message": e.Message}
	body := wire.Merge(map[string]any{"error": wire.Merge(obj, wire.KeptMembers(e, Name, ""))}, wire.KeptMembers(e, Name, wire.BodyMember))
	b, _ := json.Marshal(body)
	return wire.JSONError(status, b)
}

// ---------------------------------------------------------------- passthrough

// Patching (wire.BodyPatcher): the Interaction resource, its model and its usage; steps are kept whole
// but for their ids.
var (
	idShape    = &patch.Shape{Role: patch.ID}
	usageShape = &patch.Shape{Role: patch.Usage, Members: map[string]*patch.Shape{
		"total_input_tokens": patch.Leaf, "initial_input_tokens": patch.Leaf, "input_tokens_by_modality": patch.Leaf,
		"total_cached_tokens": patch.Leaf, "cached_tokens_by_modality": patch.Leaf, "total_output_tokens": patch.Leaf,
		"output_tokens_by_modality": patch.Leaf, "total_tool_use_tokens": patch.Leaf, "tool_use_tokens_by_modality": patch.Leaf,
		"total_thought_tokens": patch.Leaf, "total_tokens": patch.Leaf, "grounding_tool_count": patch.Leaf,
	}}
	stepShape        = &patch.Shape{Open: true, Members: map[string]*patch.Shape{"id": idShape}}
	interactionShape = patch.Obj(patch.KindResponse, []string{
		"object", "status", "created", "updated", "role", "error", "errors", "service_tier", "input",
		"generation_config", "store", "background", "previous_interaction_id", "environment_id",
	}, map[string]*patch.Shape{"id": idShape, "model": {Role: patch.Model}, "steps": patch.List(stepShape), "usage": usageShape})
	spec = &patch.Spec{
		Body:        interactionShape,
		UsageAt:     "usage",
		DecodeUsage: func(raw []byte) (*neutral.Usage, error) { return decodeUsage(raw) },
		// an Interaction resource, as google.interactions identifies it: status, and steps or updated
		// (the reference marks them required; transcribe.md's example has no updated)
		Identity: []patch.Ident{patch.Is("status"), patch.AnyOf("steps", "updated")},
	}
)

func (codec) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return spec.PatchBody(dst, body, p, add)
}

func (codec) ScanBody(body []byte) (wire.BodyScan, error) { return spec.ScanBody(body) }

func (codec) ReportsModel() bool { return spec.ReportsModel() }

// BodyReasoning: a transcription's answer carries no reasoning.
func (codec) BodyReasoning(body []byte) (bool, error) { return false, nil }
