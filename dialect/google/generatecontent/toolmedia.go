package generatecontent

import (
	"fmt"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A functionResponse carries media in its parts (the encoder writes them so), which only some models
// read: Gemini 3 series models, as https://aistudio.google.com/docs/function-calling.md?generate-content=true
// (Multimodal function responses) says; the catalog states it as tools.result_images (images) and
// tools.result_media (audio, video, documents). Checking against a model, the media of a tool result
// whose fact is not true make, per turn (a run of consecutive messages holding tool results), one
// issue: Unsupported where the catalog says the model rejects them, else Undecided (the catalog is
// silent). Its actions:
//
//   - move_to_user, the conservative form: the media go, in order, into one user message inserted after
//     the turn's last tool-result message, so the turn's function responses stay together before them
//     (as models before Gemini 3 need). Each media part takes its caption along: the text parts right
//     before it in its result (back to the previous media or other non-text part). Before the first media
//     part of each result goes a text naming the result's call ("From the result of <name> (call <id>):"),
//     so parallel results' media stay told apart. The function response keeps its other text; where none
//     is left its response is an empty object, which the API takes, so no text is put in its place.
//   - remove: the media parts are removed (their captions stay).
//
// One action covers the turn, so the user message is made once whatever order actions are applied in.
func toolMedia(d *wire.Diagnosis, ms []neutral.Message, opt wire.EncodeOptions, freeform map[string]bool) {
	m := opt.Model
	if m == nil {
		return
	}
	// fact is the catalog's fact of whether a function response takes a media part, and its path
	fact := func(p *neutral.Part) (string, *bool) {
		switch {
		case p.Type == neutral.PartImage && m.Tools != nil:
			return "tools.result_images", m.Tools.ResultImages
		case p.Type == neutral.PartImage:
			return "tools.result_images", nil
		case m.Tools != nil:
			return "tools.result_media", m.Tools.ResultMedia
		}
		return "tools.result_media", nil
	}
	moves := func(p *neutral.Part) bool {
		switch p.Type {
		case neutral.PartImage, neutral.PartAudio, neutral.PartVideo, neutral.PartDocument, neutral.PartFile:
			_, takes := fact(p)
			return p.Media != nil && (takes == nil || !*takes)
		}
		return false
	}
	foreign := func(p *neutral.Part) bool {
		return wire.ForeignPart(*p, Name, opt.Dialect) || p.ToolResult != nil && freeform[p.ToolResult.CallID]
	}
	for _, t := range wire.MediaTurns(ms, foreign, moves) {
		is := wire.Issue{Code: "tool_result_media", Kind: wire.Undecided, Scope: wire.ScopeModel, Path: t.Media[0],
			Message: fmt.Sprintf("the catalog does not say whether %s reads media in function responses (Gemini 3 series models do); %d media part(s) of this turn's tool results can go in a user message after them", m.ID, len(t.Media)),
			Actions: []wire.Action{t.Move, t.Remove()}}
		f, _ := fact(t.Parts[0])
		is.Source = wire.Source{Model: m.ID, Fact: f}
		for _, p := range t.Parts {
			if f, takes := fact(p); takes != nil && !*takes {
				is.Kind = wire.Unsupported
				is.Source = wire.FactSource(m, f, m.Tools.Sources)
				is.Message = fmt.Sprintf("%s does not read media in function responses; %d media part(s) of this turn's tool results can go in a user message after them", m.ID, len(t.Media))
				break
			}
		}
		d.Add(is)
	}
}
