package chat

import (
	"fmt"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A Chat Completions tool message takes text only, so the images, audio and files of tool results have
// no place there: one issue per turn, with the actions of wire.MediaTurns (move_to_user, remove). A tool
// message left with no text goes with empty content, which the API takes.

// movable reports whether a part of a tool result is media a user message takes: an image, audio, or a
// file read as a document (text documents go as text in the tool message).
func movable(p *neutral.Part) bool {
	switch p.Type {
	case neutral.PartImage, neutral.PartAudio, neutral.PartFile:
		return p.Media != nil
	case neutral.PartDocument:
		return p.Media != nil && !textDocument(p.Media)
	}
	return false
}

// toolMedia reports, per turn, the media of tool results a tool message cannot carry.
func (c *checker) toolMedia(ms []neutral.Message) {
	for _, t := range wire.MediaTurns(ms, c.foreign, movable) {
		c.d.Add(wire.Issue{Code: "tool_result_media", Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: t.Media[0],
			Message: fmt.Sprintf("a Chat Completions tool message takes text only; %d media part(s) of this turn's tool results can go in a user message after them", len(t.Media)),
			Actions: []wire.Action{t.Move, t.Remove()}})
	}
}
