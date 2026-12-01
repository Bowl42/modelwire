package chat

import "github.com/Bowl42/modelwire/patch"

// IncludeUsage is the request patch option (patch.Patch.Request) that asks a stream for its usage:
// include_usage true in stream_options, which the create reference describes as "an additional chunk
// will be streamed before the data: [DONE] message", whose usage "shows the token usage statistics for
// the entire request" and whose choices are empty (read 2026-11-27): for a body forwarded as it came.
// Unlike the encoder's stream usage (dialect.WithStreamUsage), which writes stream_options only on a
// streamed request and leaves one the client sent whole, it reads no stream member and merges into the
// client's stream_options.
//
// It is SetIfAbsent at that place: stream_options is made where absent, and include_usage merged into
// one the client sent (its other members, include_obfuscation, kept); an include_usage the client sent is
// kept as it came, and a stream_options that is not an object (null) is left as it is (patch.Change
// skipped). To ask for usage over the client's own include_usage, use Set at the same place:
//
//	patch.Set(patch.Request, "include_usage", []byte("true")).In("stream_options")
//
// To leave a stream_options the client sent as it is, adding one only where it sent none, use
// SetIfAbsent of the whole member at the top level instead:
//
//	patch.SetIfAbsent(patch.Request, "stream_options", []byte(`{"include_usage":true}`))
//
// The reference says of stream_options "Only set this when you set stream: true", and the patch adds it
// to any body: the caller applies it to streamed requests only; whether a compatible API takes the member
// is the caller's to know (the catalog's request fields, Check's stream_usage_unsupported).
func IncludeUsage() patch.Option { return includeUsage }

var includeUsage = patch.SetIfAbsent(patch.Request, "include_usage", []byte("true")).In("stream_options")
