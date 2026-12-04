package dialect_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
)

const (
	tailChunk = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}` + "\n\n"
	openChunk = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}` + "\n\n"
	tailUsage = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":{"prompt_tokens":17,"completion_tokens":9,"total_tokens":26}}`
)

// WithEOFTail reads the last line a clean end of the body cuts as the end of its event: the usage chunk
// and [DONE] an upstream sends with no line end after them.
func TestEOFTail(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		on         bool
		events     int
		out        int
		err        error
	}{
		// a finish reason read, the end of the body ends the stream well: the usage is lost
		{"usage cut, off", tailChunk + tailUsage, false, 1, 0, nil},
		{"usage cut, on", tailChunk + tailUsage, true, 2, 9, nil},
		{"done cut, off", tailChunk + tailUsage + "\n\ndata: [DONE]", false, 2, 9, nil},
		// none read: cut short
		{"no finish, off", openChunk + "data: [DONE]", false, 1, 0, dialect.ErrTruncated},
		{"no finish, on", openChunk + "data: [DONE]", true, 2, 0, nil},
		{"done cut, on", tailChunk + tailUsage + "\n\ndata: [DONE]", true, 3, 9, nil},
		{"whole, on", tailChunk + tailUsage + "\n\ndata: [DONE]\n\n", true, 3, 9, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opts []dialect.ReadOption
			if tc.on {
				opts = append(opts, dialect.WithEOFTail())
			}
			raw := chat.Completions.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader(tc.body))}, opts...)
			defer raw.Close()
			n := 0
			for raw.Next() {
				n++
			}
			err := raw.Err()
			if n != tc.events || raw.Usage().OutputTokens != tc.out || (tc.err == nil) != (err == nil) || tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("%d events, usage %d, %v", n, raw.Usage().OutputTokens, err)
			}
		})
	}
}

// A body whose read fails gives no cut event, the option or not.
func TestEOFTailNotOnFailure(t *testing.T) {
	boom := errors.New("boom")
	body := io.MultiReader(strings.NewReader(tailChunk+tailUsage), iotest.ErrReader(boom))
	raw := chat.Completions.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(body)}, dialect.WithEOFTail())
	defer raw.Close()
	n := 0
	for raw.Next() {
		n++
	}
	if n != 1 || raw.Usage().OutputTokens != 0 || !errors.Is(raw.Err(), boom) {
		t.Fatalf("%d events, usage %d, %v", n, raw.Usage().OutputTokens, raw.Err())
	}
}
