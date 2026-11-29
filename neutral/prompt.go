package neutral

// PromptRevision is a generation prompt rewritten by the API's prompt enhancement, run on its own
// without generating anything: the answer of an endpoint that takes an image or video request and
// returns the prompt the API would generate from.
type PromptRevision struct {
	// Created is the Unix time the API answered.
	Created int64 `json:"created,omitempty"`
	// Prompt is the enhanced prompt.
	Prompt string `json:"prompt"`
	// AspectRatio (W:H) is the ratio the enhancement chose, when it chose one.
	AspectRatio string `json:"aspect_ratio,omitempty"`
	Usage       *Usage `json:"usage,omitempty"`
	Origin      string `json:"origin,omitempty"`
	Extra       Extra  `json:"extra,omitempty"`
}
