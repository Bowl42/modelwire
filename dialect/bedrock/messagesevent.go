package bedrock

import (
	"bytes"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/jsonscan"
)

// Forwarding a Claude stream from InvokeModelWithResponseStream to a caller of the Messages API:
// AnthropicMessages.ReadRaw reads the event stream as it came. Each chunk event is a RawEvent named chunk
// whose Data is the one Messages API stream event the chunk carries, decoded from its base64, patched
// (WithPatch, the Messages API's shapes) and scanned for its facts (usage, the end of the stream) as
// anthropic.Messages scans its own events. MessagesEvent names it as the Messages API's own stream does,
// for anthropic.Messages.NewRawWriter to write as a server-sent event. An exception message (Bedrock's
// modelStreamErrorException, throttlingException, ...) is an error event: Facts().Error is the error it
// reports, classified as Bedrock's documented exceptions are, and Err reports it at the end. (An event
// stream's generic error message, :message-type error, which Bedrock's API reference does not list for
// this operation, carries no JSON: it is read as a malformed event, and the stream ends as cut short.)
// Bedrock adds its invocation metrics to message_stop (amazon-bedrock-invocationMetrics); a patch deletes
// them (patch.Delete(patch.Event, ...)) where the caller is not to see them.

// MessagesEvent is the Messages API stream event a chunk event of an AnthropicMessages stream carries:
// its Data, without the Bedrock frame, named by its type as the Messages API names its server-sent
// events (message_start, content_block_delta, ...). ok is false for an event that is not a chunk (an
// exception, whose error Facts().Error is) or whose data has no type that is a plain string (no escapes,
// which the Messages API does not write in its types). The event shares ev's Data: usage added to the
// event (RawStream.AddUsage) is added before MessagesEvent is called. A known type is named without
// allocating; another (a type the API adds later) allocates its name.
func MessagesEvent(ev *dialect.RawEvent) (dialect.RawEvent, bool) {
	if ev.Name != "chunk" {
		return dialect.RawEvent{}, false
	}
	t, ok := jsonscan.Find(ev.Data, "type")
	t = bytes.TrimSpace(t)
	if !ok || len(t) < 3 || t[0] != '"' || t[len(t)-1] != '"' || bytes.IndexByte(t, '\\') >= 0 {
		return dialect.RawEvent{}, false
	}
	return dialect.RawEvent{Name: messagesEventName(t[1 : len(t)-1]), Data: ev.Data}, true
}

// messagesEventNames are the Messages API's stream event types, named without allocating.
var messagesEventNames = [...]string{
	"message_start", "content_block_start", "content_block_delta", "content_block_stop",
	"message_delta", "message_stop", "ping", "error",
}

func messagesEventName(t []byte) string {
	for _, n := range messagesEventNames {
		if string(t) == n {
			return n
		}
	}
	return string(t)
}
