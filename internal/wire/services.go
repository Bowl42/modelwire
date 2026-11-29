package wire

import "github.com/Bowl42/modelwire/neutral"

// More kinds of endpoints: asynchronous chat and prompt enhancement; Endpoint instantiated per kind of
// request.
type (
	// AsyncChatCodec is a chat endpoint that answers with a job to poll (Jobs) instead of streaming.
	AsyncChatCodec   = Endpoint[neutral.Request, neutral.Response]
	ImagePromptCodec = Endpoint[neutral.ImageRequest, neutral.PromptRevision]
)
