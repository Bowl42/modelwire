package patch_test

import (
	"testing"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/patch"
)

// chat.IncludeUsage asks a forwarded stream for its usage, keeping what the client sent of stream_options.
func TestIncludeUsage(t *testing.T) {
	p := patch.New(chat.IncludeUsage())
	for _, c := range []struct{ name, body, want, changes string }{
		{"none", `{"model":"m","stream":true}`, `{"model":"m","stream":true,"stream_options":{"include_usage":true}}`,
			`add stream_options >{"include_usage":true}`},
		{"other member", `{"stream":true,"stream_options":{"include_obfuscation":false}}`,
			`{"stream":true,"stream_options":{"include_obfuscation":false,"include_usage":true}}`,
			`add stream_options.include_usage >true`},
		{"client's own", `{"stream":true,"stream_options":{"include_usage":false}}`,
			`{"stream":true,"stream_options":{"include_usage":false}}`, ``},
		{"null", `{"stream":true,"stream_options":null}`, `{"stream":true,"stream_options":null}`, `skipped stream_options null>`},
		{"client's null", `{"stream":true,"stream_options":{"include_usage":null}}`, `{"stream":true,"stream_options":{"include_usage":null}}`, ``},
		// it reads no stream member: the caller applies it to streamed requests only
		{"not streamed", `{"model":"m"}`, `{"model":"m","stream_options":{"include_usage":true}}`, `add stream_options >{"include_usage":true}`},
	} {
		got, ch := both(t, p, c.body)
		if got != c.want || changes(ch) != c.changes {
			t.Errorf("%s:\n got %s  %s\nwant %s  %s", c.name, got, changes(ch), c.want, c.changes)
		}
	}
	// Set at the same place, given later, holds over the client's own value
	force := patch.New(chat.IncludeUsage(), patch.Set(patch.Request, "include_usage", []byte("true")).In("stream_options"))
	if got, _ := both(t, force, `{"stream":true,"stream_options":{"include_usage":false}}`); got != `{"stream":true,"stream_options":{"include_usage":true}}` {
		t.Errorf("forced: %s", got)
	}
}
