package embeddings

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnstated: an answer whose usage does not state a member the API's schema requires
// (requiredUsage), or that has no usage, is refused with usage_unstated, and written without it where the
// caller allows the loss; never with a 0 for it.
func TestUsageUnstated(t *testing.T) {
	vectors := []neutral.Vector{{Type: neutral.VectorFloat, Float: []float32{0.5}}}
	for _, c := range []struct {
		name  string
		usage *neutral.Usage
		paths []string
	}{
		{"nothing stated", &neutral.Usage{}, []string{"usage.prompt_tokens", "usage.total_tokens"}},
		{"input unread", &neutral.Usage{OutputTokens: 2, Reported: neutral.UsageOutputTokens,
			Unread: []neutral.UnreadCount{{Name: "promptTokenCount", Value: []byte(`"9"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}},
			[]string{"usage.prompt_tokens", "usage.total_tokens"}},
		{"no usage", nil, []string{"usage"}},
	} {
		r := &neutral.EmbeddingResponse{Model: "m", Vectors: vectors, Usage: c.usage, Origin: "other"}
		_, _, err := Embeddings.EncodeResponse(http.Header{}, r)
		var ie *dialect.IssueError
		if !errors.As(err, &ie) {
			t.Fatalf("%s: %v, want an IssueError", c.name, err)
		}
		var got []string
		for _, is := range ie.Issues {
			if is.Code == "usage_unstated" {
				got = append(got, is.Path)
			}
		}
		if strings.Join(got, ",") != strings.Join(c.paths, ",") {
			t.Errorf("%s: refused %v, want %v", c.name, got, c.paths)
		}
		b, _, err := Embeddings.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss("usage_unstated"))
		if err != nil {
			t.Fatalf("%s: allowed: %v", c.name, err)
		}
		if strings.Contains(string(b), `"prompt_tokens"`) || strings.Contains(string(b), `"total_tokens"`) || strings.Contains(string(b), `_tokens":0`) {
			t.Errorf("%s: wrote %s", c.name, b)
		}
	}
}

// TestSamplesStateUsage: the dialect's own answers are written again without a usage_unstated loss (a
// member they leave out stays out).
func TestSamplesStateUsage(t *testing.T) {
	files, _ := filepath.Glob("testdata/response_*.json")
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Embeddings.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if _, _, err := Embeddings.EncodeResponse(http.Header{}, r); err != nil {
			t.Errorf("%s: %v", f, err)
		}
		// without usage, and with a null one
		for _, usage := range []string{"", `,"usage":null`} {
			b := []byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.5]}],"model":"m"` + usage + `}`)
			r, err := Embeddings.DecodeResponse(http.Header{}, b)
			if err != nil {
				t.Fatal(err)
			}
			if out, _, err := Embeddings.EncodeResponse(http.Header{}, r); err != nil || strings.Contains(string(out), `"usage"`) != (usage != "") {
				t.Errorf("usage %q: %s, %v", usage, out, err)
			}
		}
	}
}
