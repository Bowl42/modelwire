package wire

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Bowl42/modelwire/neutral"
)

// ToolIDRules are what a dialect's API holds tool call IDs to (ToolIDs).
type ToolIDRules struct {
	// Names: a result names the call it answers.
	Names bool
	// IDChar, where not nil, is the characters the API takes in an ID.
	IDChar func(byte) bool
	// FreeformRemoved: another issue removes the conversation's freeform tool calls and their results
	// (the API has no freeform tools); they are left as they are here.
	FreeformRemoved bool
}

// ToolIDs reports, for dialects that require them, tool calls without an ID and tool results without the
// ID of their call (a request from a dialect that has none: Gemini may omit them), as one issue of the
// dialect's scope (Required) whose one action gives them all at once, every reference with them: a call
// without an ID gets one made from its position; a result without one takes the earliest unanswered call
// of the same name, and (Names) its name where it has none.
//
// IDs with characters other than IDChar's (another API made them, with dots or colons) are one issue
// more (tool_call_id_invalid, Invalid) whose one action conforms them, every reference alike: each other
// character becomes _, and an ID that would then be another's (one there, one made, one conformed) takes
// _1, _2, ... The two actions share their IDs: a result without an ID paired with a call whose ID is
// conformed takes the conformed ID in either action (pair_ids with the call's own edit), so both together
// agree and each holds alone, but for a conversation that names such a call in another result too, which
// only the conforming rewrites. It changes nothing.
func ToolIDs(r *neutral.Request, d *Diagnosis, rules ToolIDRules) {
	if d == nil {
		return
	}
	names, idChar := rules.Names, rules.IDChar
	bad := func(id string) bool {
		if idChar == nil || id == "" {
			return false
		}
		for i := 0; i < len(id); i++ {
			if !idChar(id[i]) {
				return true
			}
		}
		return false
	}
	if !missingToolIDs(r, names) && !anyID(r, bad) {
		return // a check that finds nothing allocates nothing
	}
	used := map[string]bool{} // every id there, made or conformed: none is given twice
	freeform := map[string]bool{}
	for _, m := range r.Messages {
		for _, p := range m.Parts {
			if c := p.ToolCall; c != nil && c.ID != "" {
				used[c.ID] = true
				if c.Freeform && rules.FreeformRemoved {
					freeform[c.ID] = true
				}
			}
			if p.ToolResult != nil && p.ToolResult.CallID != "" {
				used[p.ToolResult.CallID] = true // a made id must not claim an explicit reference
			}
		}
	}
	conformed := map[string]string{}
	conform := func(id string) string {
		if to, ok := conformed[id]; ok {
			return to
		}
		b := []byte(id)
		for i, c := range b {
			if !idChar(c) {
				b[i] = '_'
			}
		}
		to := string(b)
		for n := 1; used[to]; n++ {
			to = fmt.Sprintf("%s_%d", b, n)
		}
		used[to], conformed[id] = true, to
		return to
	}
	type open struct {
		raw, id, name string // the call's id as it is, as it will be
		at            string // where the call's id is conformed; empty where it is not
	}
	var pending []open
	var pair, fix []Edit
	edit := func(edits *[]Edit, path, v string) {
		raw, _ := json.Marshal(v)
		*edits = append(*edits, Edit{Path: path, Op: OpSet, After: raw})
	}
	for i := range r.Messages {
		for j := range r.Messages[i].Parts {
			p := &r.Messages[i].Parts[j]
			switch {
			case p.ToolCall != nil && p.ToolCall.Freeform && rules.FreeformRemoved:
				// another issue removes it, and its results
			case p.ToolCall != nil:
				c := open{raw: p.ToolCall.ID, id: p.ToolCall.ID, name: p.ToolCall.Name}
				path := fmt.Sprintf("messages[%d].parts[%d].tool_call.id", i, j)
				switch {
				case c.id == "":
					c.id = fmt.Sprintf("call_%d_%d", i, j)
					for n := 1; used[c.id]; n++ {
						c.id = fmt.Sprintf("call_%d_%d_%d", i, j, n)
					}
					used[c.id] = true
					edit(&pair, path, c.id)
				case bad(c.id):
					c.id, c.at = conform(c.id), path
					edit(&fix, path, c.id)
				}
				pending = append(pending, c)
			case p.ToolResult != nil:
				res := p.ToolResult
				path := fmt.Sprintf("messages[%d].parts[%d].tool_result.", i, j)
				if bad(res.CallID) && !freeform[res.CallID] {
					edit(&fix, path+"call_id", conform(res.CallID))
				}
				k := -1
				for x, c := range pending {
					if res.CallID != "" && c.raw == res.CallID || res.CallID == "" && (c.name == res.Name || res.Name == "") {
						k = x
						break
					}
				}
				if k < 0 {
					continue
				}
				c := pending[k]
				if res.CallID == "" {
					edit(&pair, path+"call_id", c.id)
					if c.at != "" { // the call's conformed id: in both actions, each whole alone
						edit(&pair, c.at, c.id)
						edit(&fix, path+"call_id", c.id)
					}
				}
				if res.Name == "" && names {
					edit(&pair, path+"name", c.name)
				}
				pending = append(pending[:k], pending[k+1:]...)
			}
		}
	}
	if len(pair) > 0 {
		d.Add(Issue{Code: "tool_call_id_required", Kind: Required, Scope: ScopeDialect, Path: pair[0].Path,
			Message: "the API pairs tool calls and results by id; some have none",
			Actions: []Action{{Key: "pair_ids", Impact: ImpactChangesToolIdentity, Edits: pair,
				Reason: "each call without an id gets one made from its position, and each result the id and name of the earliest unanswered call of its name"}}})
	}
	if len(fix) > 0 {
		from := SortedKeys(conformed)
		for i := range from {
			from[i] = strconv.Quote(from[i])
		}
		d.Add(Issue{Code: "tool_call_id_invalid", Kind: Invalid, Scope: ScopeDialect, Path: fix[0].Path,
			Message: "tool call ids " + strings.Join(from, ", ") + " have characters the API does not take in an id",
			Actions: []Action{{Key: "conform_ids", Impact: ImpactChangesToolIdentity, Edits: fix,
				Reason: "each character the API does not take becomes _, the same id the same everywhere, a clash numbered _1, _2, ..."}}})
	}
}

// anyID reports whether f holds for a tool call's or result's id.
func anyID(r *neutral.Request, f func(string) bool) bool {
	for _, m := range r.Messages {
		for _, p := range m.Parts {
			if p.ToolCall != nil && f(p.ToolCall.ID) || p.ToolResult != nil && f(p.ToolResult.CallID) {
				return true
			}
		}
	}
	return false
}

// missingToolIDs reports whether a call has no ID, or a result no call ID (or, names, no name).
func missingToolIDs(r *neutral.Request, names bool) bool {
	for _, m := range r.Messages {
		for _, p := range m.Parts {
			if p.ToolCall != nil && p.ToolCall.ID == "" || p.ToolResult != nil && (p.ToolResult.CallID == "" || names && p.ToolResult.Name == "") {
				return true
			}
		}
	}
	return false
}

// Publisher is the publisher part of a dialect name (openai of openai.responses).
func Publisher(dialect string) string {
	p, _, _ := strings.Cut(dialect, ".")
	return p
}

// ForeignFile reports whether a part refers to a file by an id another publisher's API issued: a file id
// is valid only on the API that stored the file. Decoders set Part.Origin on parts with a file id; a
// part without an Origin is the caller's, who knows where the id belongs.
func ForeignFile(p neutral.Part, dialect string) bool {
	return p.Media != nil && p.Media.FileID != "" && p.Origin != "" && Publisher(p.Origin) != Publisher(dialect)
}

// configRequired are built-in tools that cannot run without their settings (an MCP server's address, a
// file store's ids).
var configRequired = map[string]bool{"mcp": true, "file_search": true}
