package titanembed

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread pins how inputTextTokenCount, the body's one count, is read: one that is no count (a
// string, a fraction, a negative number) is left out, never 0, and named in Unread, alike through the
// body reader and ScanBody: the answer is read all the same, its usage partial; written back, it is
// written as it came. Members the body does not model never make it unread.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, tokens string
		unread       bool
	}{
		{"a count", `9`, false},
		{"a string", `"800"`, true},
		{"a fraction", `1.5`, true},
		{"negative", `-1`, true},
	} {
		body := []byte(`{"embedding":[0.5,0.25],"inputTextTokenCount":` + c.tokens + `,"foo":"bar","baz":{"x":"y"}}`)
		vs, r, err := readAll(textCodec{}.NewEmbeddingBodyReader(bytes.NewReader(body), wire.BodyLimits{}))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		s, err := textCodec{}.ScanBody(body)
		if err != nil || s.UsageErr != nil {
			t.Fatalf("%s: ScanBody %v %v", c.name, err, s.UsageErr)
		}
		for path, u := range map[string]*neutral.Usage{"reader": r.Usage, "ScanBody": s.Usage} {
			switch {
			case u == nil:
				t.Errorf("%s: %s no usage", c.name, path)
			case c.unread && (u.InputTokens != 0 || u.Reported != 0 || len(u.Unread) != 1 || u.Unread[0].Name != memberTokens || string(u.Unread[0].Value) != c.tokens):
				t.Errorf("%s: %s usage %+v, want inputTextTokenCount unread", c.name, path, u)
			case !c.unread && (u.InputTokens != 9 || u.Reported != neutral.UsageInputTokens || len(u.Unread) != 0):
				t.Errorf("%s: %s usage %+v", c.name, path, u)
			}
		}
		r.Vectors = vs
		out, err := textCodec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out.Body), `"inputTextTokenCount":`+c.tokens) {
			t.Errorf("%s: encoded %s", c.name, out.Body)
		}
	}
}

// TestEncodeUnstated pins that inputTextTokenCount is written only where the usage states it: a usage of
// another dialect at 0 not reported, or naming the count unread under its own name, writes none.
func TestEncodeUnstated(t *testing.T) {
	v := []neutral.Vector{{Type: neutral.VectorFloat, Dimensions: 1, Float: []float32{0.5}}}
	for _, u := range []*neutral.Usage{{}, {InputTokens: 0, Unread: []neutral.UnreadCount{{Name: "prompt_tokens", Value: []byte(`"9"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}}} {
		out, err := textCodec{}.EncodeResponse(&neutral.EmbeddingResponse{Vectors: v, Usage: u}, wire.ResponseOptions{})
		if err != nil || strings.Contains(string(out.Body), memberTokens) {
			t.Errorf("%s %v", out.Body, err)
		}
	}
}
