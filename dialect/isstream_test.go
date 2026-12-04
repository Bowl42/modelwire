package dialect_test

import (
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect/bedrock"
	"github.com/Bowl42/modelwire/dialect/google/generatecontent"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openai/embeddings"
)

// IsStream is the framing of the dialect's own streams, not of any dialect's: Chat Completions streams
// server-sent events, Bedrock's Converse the AWS event stream; application/json is a whole answer's.
func TestIsStream(t *testing.T) {
	h := func(ct string) http.Header { return http.Header{"Content-Type": {ct}} }
	for _, tc := range []struct {
		name string
		is   func(http.Header) bool
		ct   string
		want bool
	}{
		{"chat sse", chat.Completions.IsStream, "text/event-stream", true},
		{"chat sse with charset", chat.Completions.IsStream, " Text/Event-Stream ; charset=utf-8", true},
		{"chat event stream", chat.Completions.IsStream, "application/vnd.amazon.eventstream", false},
		{"chat json", chat.Completions.IsStream, "application/json", false},
		{"chat none", chat.Completions.IsStream, "", false},
		{"converse event stream", bedrock.Converse.IsStream, "application/vnd.amazon.eventstream", true},
		{"converse sse", bedrock.Converse.IsStream, "text/event-stream", false},
		{"gemini sse", generatecontent.GenerateContent.IsStream, "text/event-stream", true},
		{"gemini json array", generatecontent.GenerateContent.IsStream, "application/json", false},
		{"embeddings never stream", embeddings.Embeddings.IsStream, "text/event-stream", false},
	} {
		if got := tc.is(h(tc.ct)); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
