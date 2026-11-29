package wire

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/neutral"
)

// Some dialects' tool results cannot carry media (a Chat Completions tool message, a functionResponse of a
// model that reads none). A codec reports their media per turn (a run of consecutive messages holding tool
// results) with two actions, which MediaTurns makes:
//
//   - move_to_user: the media go, in order, into one user message inserted after the turn's last
//     tool-result message, so every result of the turn stays before it. Each media part takes its
//     caption along: the text parts right before it in its result (back to the previous media or other
//     non-text part). Before the first media part of each result goes a text naming the result by its
//     place among the turn's results ("From tool result 2 of this turn:"), so parallel results' media stay
//     told apart. The place, not the call's id or name: another action may give a call an id or a result
//     a name (wire.ToolIDs), and the text must not name what the request no longer says. The result keeps
//     its other text; none is put in place of what goes.
//   - remove: the media parts are removed (their captions stay).
//
// One action covers the turn, so the user message is made once whatever order actions are applied in.

// MediaTurn is the media of one turn's tool results that leave them, and the action moving them into a
// user message after the turn.
type MediaTurn struct {
	Media []string        // the paths of the media parts, in order
	Parts []*neutral.Part // the media parts
	Move  Action
}

// Remove is the action removing the turn's media parts.
func (t MediaTurn) Remove() Action {
	a := Action{Key: "remove", Impact: ImpactRemovesInput}
	for _, p := range t.Media {
		a.Edits = append(a.Edits, Edit{Path: p, Op: OpRemove})
	}
	return a
}

// MediaTurns finds the turns whose tool results hold media that move (moves), each with its move action;
// parts and results foreign says go otherwise (wire.Foreign or another issue removes them) stay.
func MediaTurns(ms []neutral.Message, foreign, moves func(*neutral.Part) bool) []MediaTurn {
	var out []MediaTurn
	for i := 0; i < len(ms); i++ {
		if !holdsResults(&ms[i]) {
			continue
		}
		end := i
		for end+1 < len(ms) && holdsResults(&ms[end+1]) {
			end++
		}
		var t MediaTurn
		var parts []neutral.Part
		result := 0 // the place of a result among the turn's
		for x := i; x <= end; x++ {
			for j := range ms[x].Parts {
				p := &ms[x].Parts[j]
				if p.Type != neutral.PartToolResult || p.ToolResult == nil {
					continue
				}
				result++
				if foreign(p) {
					continue
				}
				cs := p.ToolResult.Content
				labelled := false
				from := 0 // the first part that may be a caption
				for k := range cs {
					c := &cs[k]
					if c.Type == neutral.PartText && !foreign(c) {
						continue
					}
					if foreign(c) || !moves(c) {
						from = k + 1
						continue
					}
					first := k
					for first > from && cs[first-1].Type == neutral.PartText && !foreign(&cs[first-1]) {
						first--
					}
					if !labelled {
						parts = append(parts, neutral.Part{Type: neutral.PartText, Text: "From tool result " + strconv.Itoa(result) + " of this turn:"})
						labelled = true
					}
					for y := first; y <= k; y++ {
						parts = append(parts, cs[y])
						t.Move.Edits = append(t.Move.Edits, Edit{Path: fmt.Sprintf("messages[%d].parts[%d].tool_result.content[%d]", x, j, y), Op: OpRemove})
					}
					t.Media = append(t.Media, fmt.Sprintf("messages[%d].parts[%d].tool_result.content[%d]", x, j, k))
					t.Parts = append(t.Parts, c)
					from = k + 1
				}
			}
		}
		if len(t.Media) > 0 {
			raw, _ := json.Marshal(neutral.Message{Role: neutral.RoleUser, Parts: parts})
			t.Move.Key, t.Move.Impact = "move_to_user", ImpactChangesRepresentation
			t.Move.Reason = "the media go, with their captions, into a user message after the turn's tool results"
			t.Move.Edits = append(t.Move.Edits, Edit{Path: fmt.Sprintf("messages[%d]", end+1), Op: OpInsert, After: raw})
			out = append(out, t)
		}
		i = end
	}
	return out
}

// holdsResults reports whether a user or tool message holds a tool result.
func holdsResults(m *neutral.Message) bool {
	if m.Role != neutral.RoleUser && m.Role != neutral.RoleTool {
		return false
	}
	for j := range m.Parts {
		if m.Parts[j].Type == neutral.PartToolResult {
			return true
		}
	}
	return false
}
