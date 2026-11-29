// Package openaicompat holds what is the Gemini API's own in its OpenAI compatibility layer
// (https://generativelanguage.googleapis.com/v1beta/openai/, the openai.chat_completions dialect): the
// request patch that asks a Gemini thinking model for its thought summaries.
package openaicompat

import "github.com/Bowl42/modelwire/patch"

// IncludeThoughts is the request patch option (patch.Patch.Request) that asks for a Gemini thinking
// model's thought summaries: include_thoughts true in extra_body.google.thinking_config, as the REST
// example of https://aistudio.google.com/docs/openai writes it (read 2026-11-25). Without it the layer
// answers with the answer only.
//
// It is SetIfAbsent at that place: the objects of the path that are absent are made, and it is merged
// into an extra_body, google or thinking_config the client sent (its other members kept); an
// include_thoughts the client sent is kept as it came, and a value on the path that is not an object
// (null) is left as it is (patch.Change skipped). To add it only where the client sent no extra_body at
// all, leaving one it sent untouched, use SetIfAbsent of the whole member at the top level instead:
//
//	patch.SetIfAbsent(patch.Request, "extra_body", []byte(`{"google":{"thinking_config":{"include_thoughts":true}}}`))
//
// The page says reasoning_effort and the thinking parameters "can't be used at the same time"; whether to
// send this with a request that sets reasoning_effort, and for which models, is the caller's choice.
func IncludeThoughts() patch.Option { return includeThoughts }

var includeThoughts = patch.SetIfAbsent(patch.Request, "include_thoughts", []byte("true")).
	In("extra_body", "google", "thinking_config")
