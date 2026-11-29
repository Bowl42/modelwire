package wire

import "github.com/Bowl42/modelwire/neutral"

// The kinds of endpoints beyond generation: token counters, the stored resources (files, batch jobs),
// whose one request type carries every operation, and model listings (one model, or a page of them).
type (
	CountTokensCodec = Endpoint[neutral.CountTokensRequest, neutral.CountTokensResponse]
	FileCodec        = Endpoint[neutral.FileRequest, neutral.FileResponse]
	BatchCodec       = Endpoint[neutral.BatchRequest, neutral.BatchResponse]
	ModelsCodec      = Endpoint[neutral.ModelsRequest, neutral.ModelList]
)

// The kinds of audio and embedding endpoints, and their streams.
type (
	SpeechCodec          = Endpoint[neutral.SpeechRequest, neutral.SpeechResponse]
	TranscriptionCodec   = Endpoint[neutral.TranscriptionRequest, neutral.TranscriptionResponse]
	EmbeddingCodec       = Endpoint[neutral.EmbeddingRequest, neutral.EmbeddingResponse]
	SpeechStreams        = Streams[neutral.SpeechEvent]
	TranscriptionStreams = Streams[neutral.TranscriptionEvent]
)
