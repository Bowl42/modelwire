// Package crosstest checks that the codecs translate between dialects without silent loss: whatever a
// decode in one dialect yields either survives an encode into another dialect and a decode back from it,
// or an issue names the field: the check of the request (whose first actions were taken before encoding),
// or the response encoder's report of what its dialect could not carry.
//
// The checker is generic: wire.Differences walks the neutral values by reflection and compares every
// value that is set, so a field added to the neutral types is covered without a list to keep. It leaves
// out the fields that say where data came from or how the wire grouped it rather than carry data
// (wire.Ignored), and codecs' private Extra markers ("@...", "$..."), which never go on the wire. This
// package adds what a translation may change without losing anything: messages split and merged
// (conversations are compared part by part, in order, by the role they were said in), tool calls paired by
// other ids, media inputs carried by role rather than in order.
package crosstest

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/neutral"
)

// Covered reports whether an issue names the path or a field or element that holds it: by its own path,
// or by the path of an edit of an action it offers (joining texts edits the first one's text).
func Covered(path string, ws []wire.Issue) bool {
	under := func(p string) bool {
		return p == path || strings.HasPrefix(path, p+".") || strings.HasPrefix(path, p+"[")
	}
	for _, w := range ws {
		if under(w.Path) {
			return true
		}
		for _, a := range w.Actions {
			for _, e := range a.Edits {
				if under(e.Path) {
					return true
				}
			}
		}
	}
	return false
}

// Uncovered returns the losses no issue names.
func Uncovered(ls []wire.Difference, ws []wire.Issue) []wire.Difference {
	var out []wire.Difference
	for _, l := range ls {
		if !Covered(l.Path, ws) {
			out = append(out, l)
		}
	}
	return out
}

// ---------------------------------------------------------------- chat

// unit is one part of a conversation, flattened: dialects split and merge messages differently (tool
// results in user messages or messages of their own), so parts are compared in order, by the role
// they were said in.
type unit struct {
	path string // the part's path in its request or response
	role string
	msg  int // the message it is in, -1 for system and response parts
	part neutral.Part
}

func role(m neutral.Role, p neutral.Part) string {
	if p.Type == neutral.PartToolResult || m == neutral.RoleTool {
		return "tool"
	}
	return string(m)
}

func flatten(ms []neutral.Message) []unit {
	var out []unit
	for i, m := range ms {
		for j, p := range m.Parts {
			out = append(out, unit{fmt.Sprintf("messages[%d].parts[%d]", i, j), role(m.Role, p), i, p})
		}
	}
	return out
}

func partsOf(path string, ps []neutral.Part) []unit {
	out := make([]unit, 0, len(ps))
	for i, p := range ps {
		out = append(out, unit{fmt.Sprintf("%s[%d]", path, i), "assistant", -1, p})
	}
	return out
}

// align pairs units of a with units of b of the same role and part type, in order, as many as it can and
// unchanged ones first (a longest common subsequence, weighted to prefer equal parts); units of a left
// without one are lost whole.
func align(a, b []unit) (pairs map[int]int, lost []int) {
	key := func(u unit) string { return u.role + "/" + string(u.part.Type) }
	weight := func(i, j int) int {
		if key(a[i]) != key(b[j]) {
			return 0
		}
		if len(wire.Differences("", a[i].part, b[j].part)) == 0 {
			return 3
		}
		return 2
	}
	n, m := len(a), len(b)
	l := make([][]int, n+1)
	for i := range l {
		l[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			best := max(l[i+1][j], l[i][j+1])
			if w := weight(i, j); w > 0 {
				best = max(best, l[i+1][j+1]+w)
			}
			l[i][j] = best
		}
	}
	pairs = map[int]int{}
	for i, j := 0, 0; i < n; {
		switch {
		case j < m && weight(i, j) > 0 && l[i][j] == l[i+1][j+1]+weight(i, j):
			pairs[i] = j
			i, j = i+1, j+1
		case j < m && l[i][j] == l[i][j+1]:
			j++
		default:
			lost = append(lost, i)
			i++
		}
	}
	return pairs, lost
}

// compareUnits compares parts in order; parts an issue names whole (removed) are left out first, so they
// do not pair with a part of the same kind further on.
func compareUnits(a, b []unit, ws []wire.Issue) []wire.Difference {
	a, b = carrying(a, ws), carrying(b, nil)
	pairs, lost := align(a, b)
	var out []wire.Difference
	for _, i := range lost {
		out = append(out, wire.Difference{Path: a[i].path, Want: string(a[i].part.Type) + " part (" + a[i].role + ")"})
	}
	idx := make([]int, 0, len(pairs))
	for i := range pairs {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		out = append(out, wire.Differences(a[i].path, a[i].part, b[pairs[i]].part)...)
	}
	out = append(out, pairing(a, b, pairs)...)
	return out
}

// pairing checks that every tool result answers, on the other side, the call its counterpart answers.
func pairing(a, b []unit, pairs map[int]int) []wire.Difference {
	calls := func(us []unit) map[int]int {
		out := map[int]int{} // result unit -> call unit
		open := map[string]int{}
		for i, u := range us {
			switch {
			case u.part.ToolCall != nil:
				open[u.part.ToolCall.ID] = i
			case u.part.ToolResult != nil:
				if c, ok := open[u.part.ToolResult.CallID]; ok {
					out[i] = c
				}
			}
		}
		return out
	}
	ca, cb := calls(a), calls(b)
	var out []wire.Difference
	for r, c := range ca {
		br, ok1 := pairs[r]
		bc, ok2 := pairs[c]
		if !ok1 || !ok2 {
			continue // a lost part is reported as such
		}
		if cb[br] != bc {
			out = append(out, wire.Difference{Path: a[r].path + ".tool_result.call_id", Want: "answers " + a[c].path, Got: "answers another call"})
		}
	}
	return out
}

// carrying leaves out the parts an issue names whole (removed), and the parts that carry nothing but
// their type (an empty text some dialects write beside tool calls).
func carrying(us []unit, ws []wire.Issue) []unit {
	var out []unit
	for _, u := range us {
		if Covered(u.path, ws) || len(wire.Leaves(u.part)) <= 1 {
			continue
		}
		out = append(out, u)
	}
	return out
}

// RequestLosses compares a request with what came back from another dialect (its fields, the
// conversation part by part, and the tools by name) and returns the losses no issue names.
func RequestLosses(a, b *neutral.Request, ws []wire.Issue) []wire.Difference {
	a, b = normalized(a), normalized(b)
	ta, tb := *a, *b
	ta.System, ta.Messages, ta.Tools = nil, nil, nil
	tb.System, tb.Messages, tb.Tools = nil, nil, nil
	out := wire.Differences("", ta, tb)
	out = append(out, compareUnits(partsOf("system", a.System), partsOf("system", b.System), ws)...)
	ua, ub := flatten(a.Messages), flatten(b.Messages)
	out = append(out, compareUnits(ua, ub, ws)...)
	// message fields (Extra) against the message the first part went to
	ua, ub = carrying(ua, ws), carrying(ub, nil)
	pairs, _ := align(ua, ub)
	first := map[int]int{}
	for i, u := range ua {
		if _, ok := first[u.msg]; !ok {
			if k, ok := pairs[i]; ok {
				first[u.msg] = ub[k].msg
			}
		}
	}
	for i, m := range a.Messages {
		var other neutral.Message
		if k, ok := first[i]; ok {
			other = b.Messages[k]
		}
		m.Parts, other.Parts, other.Role = nil, nil, m.Role
		out = append(out, wire.Differences(fmt.Sprintf("messages[%d]", i), m, other)...)
	}
	out = append(out, compareTools(a.Tools, b.Tools)...)
	return Uncovered(out, ws)
}

// toolKey names a tool for alignment. Client is left out: a built-in tool the model has only on the
// client's side runs there either way.
func toolKey(t neutral.Tool) string {
	return fmt.Sprintf("%s/%s/%v", t.Builtin, t.Name, t.Freeform)
}

func compareTools(a, b []neutral.Tool) []wire.Difference {
	byKey := map[string]neutral.Tool{}
	for _, t := range b {
		byKey[toolKey(t)] = t
	}
	var out []wire.Difference
	for i, t := range a {
		path := fmt.Sprintf("tools[%d]", i)
		o, ok := byKey[toolKey(t)]
		if !ok {
			out = append(out, wire.Difference{Path: path, Want: "tool " + toolKey(t)})
			continue
		}
		out = append(out, wire.Differences(path, t, o)...)
	}
	return out
}

// normalized is a copy of a request with what one side derives from the other filled in on both: tool
// call ids and the names of tool results (the action of wire.ToolIDs), so they compare by how they pair; and
// without the media types of files fetched by URL or file id, which the API reads from the file.
func normalized(r *neutral.Request) *neutral.Request {
	d := &wire.Diagnosis{}
	wire.ToolIDs(r, d, wire.ToolIDRules{Names: true})
	if len(d.Issues) > 0 {
		r, _ = wire.ApplyEdits(r, d.Issues[0].Actions[0].Edits)
	}
	c, err := wire.Clone(r)
	if err != nil {
		return &neutral.Request{}
	}
	fetchedTypes(c.System)
	for i := range c.Messages {
		fetchedTypes(c.Messages[i].Parts)
	}
	return c
}

// fetchedTypes clears the media type of parts whose media the API fetches (by URL or file id).
func fetchedTypes(ps []neutral.Part) {
	for i := range ps {
		if m := ps[i].Media; m != nil && m.Data == nil {
			c := *m
			c.MIMEType = ""
			ps[i].Media = &c
		}
		if tr := ps[i].ToolResult; tr != nil {
			c := *tr
			c.Content = append([]neutral.Part(nil), c.Content...)
			fetchedTypes(c.Content)
			ps[i].ToolResult = &c
		}
	}
}

// ResponseLosses compares a response with what came back from another dialect (its fields, and its
// parts in order) and returns the losses no issue names.
func ResponseLosses(a, b *neutral.Response, ws []wire.Issue) []wire.Difference {
	pa := append([]neutral.Part(nil), a.Parts...)
	pb := append([]neutral.Part(nil), b.Parts...)
	fetchedTypes(pa)
	fetchedTypes(pb)
	ta, tb := *a, *b
	ta.Parts, tb.Parts = nil, nil
	out := wire.Differences("", ta, tb)
	out = append(out, compareUnits(partsOf("parts", pa), partsOf("parts", pb), ws)...)
	return Uncovered(out, ws)
}

// ---------------------------------------------------------------- media

// compareInputs compares media inputs, which a request carries by role rather than in order: each input
// of a is matched with an unmatched one of b that is equal, else holds the same media, else is of its role
// and kind, else of its kind;
// inputs an issue names whole are left out, and an input without a match is lost whole.
func compareInputs(a, b []neutral.MediaInput, ws []wire.Issue) []wire.Difference {
	used := make([]bool, len(b))
	match := func(ok func(x, y neutral.MediaInput) bool, x neutral.MediaInput) int {
		for j, y := range b {
			if !used[j] && ok(x, y) {
				return j
			}
		}
		return -1
	}
	equal := func(x, y neutral.MediaInput) bool { return len(wire.Differences("", x, y)) == 0 }
	sameRole := func(x, y neutral.MediaInput) bool { return x.Role == y.Role && x.Kind == y.Kind }
	sameKind := func(x, y neutral.MediaInput) bool { return x.Kind == y.Kind }
	var out []wire.Difference
	pass := func(ok func(x, y neutral.MediaInput) bool, done map[int]int) {
		for i, x := range a {
			if _, matched := done[i]; matched || Covered(fmt.Sprintf("inputs[%d]", i), ws) {
				continue
			}
			if j := match(ok, x); j >= 0 {
				used[j], done[i] = true, j
			}
		}
	}
	sameMedia := func(x, y neutral.MediaInput) bool {
		return x.Kind == y.Kind && voiceID(x.Voice) == voiceID(y.Voice) && len(wire.Differences("", x.Media, y.Media)) == 0
	}
	done := map[int]int{}
	pass(equal, done)
	pass(sameMedia, done)
	pass(sameRole, done)
	pass(sameKind, done)
	for i, x := range a {
		path := fmt.Sprintf("inputs[%d]", i)
		if Covered(path, ws) {
			continue
		}
		j, ok := done[i]
		if !ok {
			out = append(out, wire.Difference{Path: path, Want: x.Kind + " input"})
			continue
		}
		out = append(out, wire.Differences(path, x, b[j])...)
	}
	return out
}

// ImageRequestLosses compares an image request with what came back from another dialect, its inputs in
// order, and returns the losses no issue names.
func ImageRequestLosses(a, b *neutral.ImageRequest, ws []wire.Issue) []wire.Difference {
	a, b = wire.WithoutFetchedTypes(a), wire.WithoutFetchedTypes(b)
	ta, tb := *a, *b
	ta.Inputs, tb.Inputs = nil, nil
	out := append(wire.Differences("", ta, tb), compareInputs(a.Inputs, b.Inputs, ws)...)
	return Uncovered(out, ws)
}

// VideoRequestLosses compares a video request with what came back from another dialect, its inputs in
// order, and returns the losses no issue names.
func VideoRequestLosses(a, b *neutral.VideoRequest, ws []wire.Issue) []wire.Difference {
	a, b = wire.WithoutFetchedTypes(a), wire.WithoutFetchedTypes(b)
	for _, r := range []*neutral.VideoRequest{a, b} {
		if r.Operation == neutral.VideoGenerate {
			r.Operation = "" // generate is the operation of a request that names none
		}
	}
	ta, tb := *a, *b
	ta.Inputs, tb.Inputs = nil, nil
	out := append(wire.Differences("", ta, tb), compareInputs(a.Inputs, b.Inputs, ws)...)
	return Uncovered(out, ws)
}

// MediaLosses compares a media response (images, a video job) with what came back from another dialect
// and returns the losses no issue names.
func MediaLosses[T any](a, b *T, ws []wire.Issue) []wire.Difference {
	return Uncovered(wire.Differences("", wire.WithoutFetchedTypes(a), wire.WithoutFetchedTypes(b)), ws)
}

// voiceID is a voice's id, "" for none: a voice crosses dialects by its id, its provenance being where it
// was read.
func voiceID(v *neutral.VoiceRef) string {
	if v == nil {
		return ""
	}
	return v.ID
}
