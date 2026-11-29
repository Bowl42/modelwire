package gc

import (
	"encoding/json"
	"fmt"
	"maps"
	"strconv"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
)

// UsageMetadata (https://aistudio.google.com/api-reference/generate-content/generate-content.md, checked
// 2026-11-20) counts tool-use prompts apart from the prompt: totalTokenCount is "prompt + tool-use prompt
// + thoughts + response candidates", toolUsePromptTokenCount is the "Number of tokens present in tool-use
// prompt(s)" and toolUsePromptTokensDetails the "List of modalities that were processed for tool-use
// request inputs" beside promptTokensDetails for the request input. InputTokens is promptTokenCount +
// toolUsePromptTokenCount, so InputByModality, which splits InputTokens, adds the two modality lists; the
// tool-use list stays in Extra (it only splits ToolInputTokens) so that the writer can split them again.
// Thoughts are output.

// ReadUsage reads a usageMetadata object as the dialect named origin keeps it: the counts, with Reported
// set for each count whose member is present (the API leaves zero counts out, so an absent member is not
// stated); the members it does not model (and totalTokenCount where it is not the sum of the counts, the
// tool-use modality list, serviceTier) in Extra under origin. mode is serviceTier when it is flex or
// priority. Member names are read in either spelling (promptTokenCount, prompt_token_count).
//
// A count that is no count (a string, a fraction, a negative number), the object's own or a modality
// list entry's, is left out and recorded in Usage.Unread by the name it came with
// ("candidatesTokenCount", "promptTokensDetails.1.tokenCount"), standing for the count it is part of:
// promptTokenCount and toolUsePromptTokenCount for InputTokens (their sum, then not stated, and
// ToolInputTokens with it where it is the one unread), candidatesTokenCount and thoughtsTokenCount for
// OutputTokens likewise (ReasoningTokens), cachedContentTokenCount for CacheReadTokens, an entry for its
// modality's key. The unread value is kept in Extra as it came, as are the other part of a sum that
// cannot be formed, a modality list not read as it came and, where any count is unread,
// totalTokenCount, so that AppendUsage writes them again. An error is only for an object that cannot
// be read: not an object, or one naming a member twice.
func ReadUsage(origin string, raw []byte) (u *neutral.Usage, mode string, err error) {
	// in steps of their own, so that reading a chunk's usage takes little of a stream's stack
	var r usageMeta
	if err := r.members(raw); err != nil {
		return nil, "", err
	}
	return r.usage(origin), r.mode, nil
}

// The counts of a usageMetadata object ReadUsage reads, by their index in usageMeta.n.
const (
	promptN = iota
	cachedN
	candN
	thoughtsN
	toolUseN
)

// countMembers are the count members by their index, with the count each stands for where unread and
// the Reported field each sets where read.
var countMembers = [...]struct {
	name  string
	count neutral.UsageCount
	f     neutral.UsageFields
}{
	promptN:   {"promptTokenCount", neutral.CountOf(neutral.UsageInputTokens), neutral.UsageInputTokens},
	cachedN:   {"cachedContentTokenCount", neutral.CountOf(neutral.UsageCacheReadTokens), neutral.UsageCacheReadTokens},
	candN:     {"candidatesTokenCount", neutral.CountOf(neutral.UsageOutputTokens), neutral.UsageOutputTokens},
	thoughtsN: {"thoughtsTokenCount", neutral.CountOf(neutral.UsageOutputTokens), neutral.UsageReasoningTokens},
	toolUseN:  {"toolUsePromptTokenCount", neutral.CountOf(neutral.UsageInputTokens), neutral.UsageToolInputTokens},
}

// usageMeta is what ReadUsage reads of a usageMetadata object.
type usageMeta struct {
	n                             [5]int    // the counts, by index
	v                             [5][]byte // their values as they came
	bad                           uint8     // the counts unread, by bit (1 << index)
	reported                      neutral.UsageFields
	total                         []byte
	promptD, candD, cacheD, toolD []byte
	promptN, candN, cacheN, toolN string // the lists' names as they came
	mode                          string
	kept                          map[string]json.RawMessage
	unread                        []neutral.UnreadCount
	seen                          uint16 // the members read, by their bit (memberBit)
}

// keep keeps a member as it came, in Extra.
func (r *usageMeta) keep(name string, v []byte) {
	if r.kept == nil {
		r.kept = map[string]json.RawMessage{}
	}
	r.kept[name] = append(json.RawMessage(nil), v...)
}

// count reads the count member i (named name) of value v; one that is no count is recorded unread,
// standing for the count it is part of, and kept as it came.
func (r *usageMeta) count(i int, name string, v []byte) {
	r.v[i] = v
	x, stated, ok := jsonscan.Count(v)
	switch {
	case !ok:
		// a member is named once (twice), so recorded once
		c := &countMembers[i]
		r.unread = append(r.unread, neutral.UnreadCount{Name: name, Value: append(json.RawMessage(nil), v...), Count: c.count})
		r.bad |= 1 << i
		r.keep(c.name, v)
	case stated:
		r.n[i], r.reported = x, r.reported|countMembers[i].f
	}
}

// twice reports whether a member was named before (one read by its bit, one kept by kept).
func (r *usageMeta) twice(c string, bit uint16) bool {
	if bit == 0 {
		_, dup := r.kept[c]
		return dup
	}
	dup := r.seen&bit != 0
	r.seen |= bit
	return dup
}

// members reads the object's members.
//
//go:noinline
func (r *usageMeta) members(raw []byte) error {
	it := jsonscan.Open(raw)
	for {
		m, ok := it.Next()
		if !ok {
			break
		}
		name := m.Name()
		c := Camel(name)
		if r.twice(c, memberBit(c)) {
			return fmt.Errorf("usageMetadata names %s twice", c)
		}
		v := raw[m.Start:m.End]
		switch c {
		case "promptTokenCount":
			r.count(promptN, name, v)
		case "cachedContentTokenCount":
			r.count(cachedN, name, v)
		case "candidatesTokenCount":
			r.count(candN, name, v)
		case "thoughtsTokenCount":
			r.count(thoughtsN, name, v)
		case "toolUsePromptTokenCount":
			r.count(toolUseN, name, v)
		case "totalTokenCount":
			r.total = v
		case "promptTokensDetails":
			r.promptD, r.promptN = v, name
		case "candidatesTokensDetails":
			r.candD, r.candN = v, name
		case "cacheTokensDetails":
			r.cacheD, r.cacheN = v, name
		case "toolUsePromptTokensDetails":
			r.toolD, r.toolN = v, name
			r.keep(c, v)
		case "serviceTier":
			if s, ok := jsonscan.String(v); ok && (s == "flex" || s == "priority") {
				r.mode = s
			}
			r.keep(c, v)
		default:
			r.keep(c, v)
		}
	}
	if err := it.Err(); err != nil {
		return fmt.Errorf("usageMetadata: %w", err)
	}
	return nil
}

// sum is the sum of the counts a and b, a count f of the usage: where either is unread the sum is not
// stated (0, f not Reported) and the other, read, is kept as it came so that the writer can write it
// again.
func (r *usageMeta) sum(a, b int, f neutral.UsageFields) int {
	if r.bad&(1<<a|1<<b) == 0 {
		return r.n[a] + r.n[b]
	}
	r.reported &^= f
	for _, i := range [...]int{a, b} {
		if r.bad&(1<<i) == 0 && r.v[i] != nil && !jsonscan.IsNull(r.v[i]) {
			r.keep(countMembers[i].name, r.v[i])
		}
	}
	return 0
}

// usage is the usage read, its members not modelled kept under origin.
//
//go:noinline
func (r *usageMeta) usage(origin string) *neutral.Usage {
	input := r.sum(promptN, toolUseN, neutral.UsageInputTokens)
	output := r.sum(candN, thoughtsN, neutral.UsageOutputTokens)
	u := &neutral.Usage{InputTokens: input, CacheReadTokens: r.n[cachedN], OutputTokens: output,
		ReasoningTokens: r.n[thoughtsN], ToolInputTokens: r.n[toolUseN], Reported: r.reported, Unread: r.unread}
	// InputByModality adds the tool-use list to the prompt's; a modality either does not know is left
	// out, every one where either is no list. The tool-use list is read all the same, for its unread
	// counts.
	var in map[string]int
	lists := true
	if r.promptD != nil {
		m, exact := modalityCounts(u, r.promptN, r.promptD, neutral.UsageInputByModality)
		if !exact {
			r.keep("promptTokensDetails", r.promptD)
		}
		in, lists = m, m != nil
	}
	if r.toolD != nil {
		m, exact := modalityCounts(u, r.toolN, r.toolD, neutral.UsageInputByModality)
		if !exact && r.promptD != nil {
			r.keep("promptTokensDetails", r.promptD) // its modalities the tool-use list does not know
		}
		lists = lists && m != nil
		if len(m) > 0 && in == nil {
			in = map[string]int{}
		}
		for k, n := range m {
			if p := in[k]; n < 0 || p < 0 {
				in[k] = -1
			} else {
				in[k] = p + n
			}
		}
	}
	if lists {
		u.InputByModality = known(in)
	}
	if r.candD != nil {
		m, exact := modalityCounts(u, r.candN, r.candD, neutral.UsageOutputByModality)
		if !exact {
			r.keep("candidatesTokensDetails", r.candD)
		}
		u.OutputByModality = known(m)
	}
	if r.cacheD != nil {
		m, exact := modalityCounts(u, r.cacheN, r.cacheD, neutral.UsageCacheReadByModality)
		if !exact {
			r.keep("cacheTokensDetails", r.cacheD)
		}
		u.CacheReadByModality = known(m)
	}
	// the total, as it came unless the writer computes it again: where no count is unread, both its
	// summands are stated (AppendUsage computes none else) and it is their sum
	if r.total != nil {
		both := u.Reported.Has(neutral.UsageInputTokens | neutral.UsageOutputTokens)
		if n, ok := jsonscan.Int(r.total); !ok || n != u.InputTokens+u.OutputTokens || len(u.Unread) > 0 || !both {
			r.keep("totalTokenCount", r.total)
		}
	}
	if r.kept != nil {
		u.Extra = neutral.Extra{origin: r.kept}
	}
	return u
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

// memberBit is the bit of a usageMetadata member ReadUsage reads (seen), 0 for one it keeps.
func memberBit(c string) uint16 {
	for i, n := range [...]string{"promptTokenCount", "cachedContentTokenCount", "candidatesTokenCount", "thoughtsTokenCount",
		"toolUsePromptTokenCount", "totalTokenCount", "promptTokensDetails", "candidatesTokensDetails", "cacheTokensDetails"} {
		if c == n {
			return 1 << i
		}
	}
	return 0
}

// AppendUsage appends a usageMetadata object for u (nil: no counts) as the dialect named origin writes
// it, ReadUsage's inverse: the counts u states, the modality lists, serviceTier for mode flex or
// priority, then the members kept in Extra under origin. A count u does not state, or names unread
// (neutral.Usage.Unstated), is never written as a number: one kept there (one ReadUsage could not read,
// or the other part of a sum it could not form) is written as it came, and so is a modality list kept
// there where its counts are u's or u has counts it could not read. A count it would write by a
// difference (promptTokenCount, candidatesTokenCount) is left out where a part is not stated or the
// difference is below 0; totalTokenCount is written as kept, else only where u has no unread counts
// and states both its summands.
//
// UsageMetadata marks no member required, nor the response its usageMetadata (all output only,
// https://aistudio.google.com/api-reference/generate-content/generate-content.md, checked 2026-11-22):
// a count u does not state is left out, no loss.
func AppendUsage(dst []byte, origin string, u *neutral.Usage, mode string) []byte {
	if u == nil {
		u = &neutral.Usage{}
	}
	ex := UnstatedLists(u, u.Extra.Of(origin), modalityLists[:]...)
	w := WriterOn(dst)
	w.S("{")
	built := make([]string, 0, 10)
	num := func(name string, n int) {
		if _, ok := ex[name]; ok {
			return // as it came, by Merge
		}
		w.Key(name)
		w.Int(n)
		built = append(built, name)
	}
	list := func(name string, counts map[string]int) {
		if r, ok := ex[name]; ok {
			if len(u.Unread) > 0 {
				return // as it came, by Merge
			}
			if m, _ := ModalityCounts(nil, name, r, ""); maps.Equal(m, counts) {
				return
			}
			built = append(built, name) // not as it came
		}
		if len(counts) == 0 {
			return
		}
		b, _ := json.Marshal(ModalityList(counts))
		w.Key(name)
		w.B(b)
		built = append(built, name)
	}
	// stated: a count u states (neutral.Usage.States); a subtrahend of a difference is stated, or 0 and
	// not named unread (it takes nothing away)
	stated := func(_ int, f neutral.UsageFields) bool { return u.States(neutral.CountOf(f)) }
	part := func(n int, f neutral.UsageFields) bool {
		return stated(n, f) || n == 0 && !u.Unstated(neutral.CountOf(f))
	}
	in, tool := stated(u.InputTokens, neutral.UsageInputTokens), stated(u.ToolInputTokens, neutral.UsageToolInputTokens)
	out, rsn := stated(u.OutputTokens, neutral.UsageOutputTokens), stated(u.ReasoningTokens, neutral.UsageReasoningTokens)
	if n := u.InputTokens - u.ToolInputTokens; in && part(u.ToolInputTokens, neutral.UsageToolInputTokens) && n >= 0 {
		num("promptTokenCount", n)
	}
	if n := u.OutputTokens - u.ReasoningTokens; out && part(u.ReasoningTokens, neutral.UsageReasoningTokens) && n >= 0 {
		num("candidatesTokenCount", n)
	}
	if stated(u.CacheReadTokens, neutral.UsageCacheReadTokens) && u.CacheReadTokens >= 0 {
		num("cachedContentTokenCount", u.CacheReadTokens)
	}
	// a part of a sum ReadUsage forms only where the sum is stated (UsagePartsLeftOut)
	if tool && in && u.ToolInputTokens >= 0 {
		num("toolUsePromptTokenCount", u.ToolInputTokens)
	}
	if rsn && out && u.ReasoningTokens >= 0 {
		num("thoughtsTokenCount", u.ReasoningTokens)
	}
	if len(u.Unread) == 0 && in && out && u.InputTokens+u.OutputTokens >= 0 {
		num("totalTokenCount", u.InputTokens+u.OutputTokens)
	}
	// promptTokensDetails is InputByModality less the tool-use prompt modalities kept in Extra (a
	// modality whose difference is below 0 left out)
	var prompt map[string]int
	if len(u.InputByModality) > 0 {
		var tool map[string]int
		if r, ok := ex["toolUsePromptTokensDetails"]; ok {
			tool, _ = ModalityCounts(nil, "toolUsePromptTokensDetails", r, "")
		}
		prompt = map[string]int{}
		for k, n := range u.InputByModality {
			// a modality only the tool-use list holds is none of the prompt's
			if t, inTool := tool[k]; n-t > 0 || n-t == 0 && !inTool {
				prompt[k] = n - t
			}
		}
	}
	list("promptTokensDetails", NonNegative(prompt))
	list("cacheTokensDetails", NonNegative(u.CacheReadByModality))
	list("candidatesTokensDetails", NonNegative(u.OutputByModality))
	if _, ok := ex["serviceTier"]; !ok && (mode == "flex" || mode == "priority") {
		w.Key("serviceTier")
		w.B(strconv.AppendQuote(nil, mode))
		built = append(built, "serviceTier")
	}
	w.Merge(ex, built...)
	w.S("}")
	return w.Bytes()
}

// UsagePartsLeftOut are the usage counts (JSON names, "usage.<name>") AppendUsage leaves out of u, which
// the dialect named origin writes, as parts of a sum it cannot write: ReadUsage reads an absent member as
// 0 in a sum (InputTokens is promptTokenCount + toolUsePromptTokenCount, OutputTokens
// candidatesTokenCount + thoughtsTokenCount), so a part written alone would state the sum. They are
// ToolInputTokens where u does not state InputTokens, ReasoningTokens where it does not state
// OutputTokens; none kept as it came (written again by AppendUsage). The encoder reports them lost.
func UsagePartsLeftOut(u *neutral.Usage, origin string) []string {
	if u == nil {
		return nil
	}
	return PartsLeftOut(u, u.Extra.Of(origin), "toolUsePromptTokenCount", "thoughtsTokenCount")
}

// PartsLeftOut is UsagePartsLeftOut for a usage object whose tool-use and thoughts members are named
// tool and thoughts, kept the members kept as they came.
func PartsLeftOut(u *neutral.Usage, kept map[string]json.RawMessage, tool, thoughts string) []string {
	var out []string
	for _, p := range [...]struct {
		part, sum neutral.UsageFields
		member    string
		name      string
	}{{neutral.UsageToolInputTokens, neutral.UsageInputTokens, tool, "usage.tool_input_tokens"},
		{neutral.UsageReasoningTokens, neutral.UsageOutputTokens, thoughts, "usage.reasoning_tokens"}} {
		_, raw := kept[p.member]
		if !raw && u.States(neutral.CountOf(p.part)) && !u.States(neutral.CountOf(p.sum)) {
			out = append(out, p.name)
		}
	}
	return out
}

// modalityLists are the modality lists of a usageMetadata object.
var modalityLists = [...]CountList{
	{"promptTokensDetails", "modality", "tokenCount", neutral.UsageInputByModality, ModalityKey},
	{"toolUsePromptTokensDetails", "modality", "tokenCount", neutral.UsageInputByModality, ModalityKey},
	{"candidatesTokensDetails", "modality", "tokenCount", neutral.UsageOutputByModality, ModalityKey},
	{"cacheTokensDetails", "modality", "tokenCount", neutral.UsageCacheReadByModality, ModalityKey},
}

// NonNegative is counts less any below 0, a count no encoder writes (a copy only where there is one).
func NonNegative(counts map[string]int) map[string]int {
	for k, n := range counts {
		if n < 0 {
			out := maps.Clone(counts)
			delete(out, k)
			return NonNegative(out)
		}
	}
	return counts
}
