package embed

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// EmbeddingUsage requires input_tokens and truncated: another dialect's usage that states no entry of
// input_tokens is refused (usage_unstated) for both, and written without them where the caller allows
// the loss, never as 0; one stating entries is refused for truncated alone. An answer of the dialect
// that left either out, and every sample answer, is written again with no such loss.
func TestUsageUnstated(t *testing.T) {
	r, err := Embeddings.DecodeResponse(http.Header{}, usageBody(`{"input_tokens":{"text":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Usage = &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens}
	_, _, err = Embeddings.EncodeResponse(http.Header{}, r)
	var ie *dialect.IssueError
	if !errors.As(err, &ie) || len(ie.Issues) < 2 || ie.Issues[0].Code != wire.LossUsageUnstated || ie.Issues[0].Path != "usage.input_tokens" ||
		ie.Issues[1].Code != wire.LossUsageUnstated || ie.Issues[1].Path != "usage.truncated" {
		t.Fatalf("refused with %v", err)
	}
	out, _, err := Embeddings.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated, "not_read_back"))
	if err != nil || bytes.Contains(out, []byte("input_tokens")) || bytes.Contains(out, []byte("truncated")) {
		t.Errorf("%s %v", out, err)
	}
	// written for a usage stating input_tokens: truncated alone is unstated
	r.Usage = &neutral.Usage{InputByModality: map[string]int{"text": 0}}
	_, _, err = Embeddings.EncodeResponse(http.Header{}, r)
	if !errors.As(err, &ie) || len(ie.Issues) != 1 || ie.Issues[0].Path != "usage.truncated" {
		t.Errorf("refused with %v", err)
	}
	if out, _, err := Embeddings.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated)); err != nil ||
		!bytes.Contains(out, []byte(`"usage":{"input_tokens":{"text":0}}`)) {
		t.Errorf("%s %v", out, err)
	}
	// the dialect's own answers: left out, null, or stated, written again with no usage_unstated
	for _, u := range []string{`{"truncated":false}`, `{"input_tokens":null,"truncated":false}`, `{"input_tokens":{"text":1}}`,
		`{"input_tokens":{"text":1},"truncated":null}`, `{"input_tokens":{"text":1},"truncated":true,"truncation_reason":"x"}`, `{}`} {
		got, err := Embeddings.DecodeResponse(http.Header{}, usageBody(u))
		if err != nil {
			t.Fatal(err)
		}
		if _, issues, err := Embeddings.EncodeResponse(http.Header{}, got, dialect.WithResponseLoss("not_read_back")); err != nil || hasUnstated(issues) {
			t.Errorf("%s: %v %v", u, issues, err)
		}
	}
	files, _ := filepath.Glob("testdata/*.response.json")
	for _, f := range files {
		body, _ := os.ReadFile(f)
		got, err := Embeddings.DecodeResponse(http.Header{}, body)
		if err != nil {
			continue // an error answer, or one another test reads
		}
		if _, issues, err := Embeddings.EncodeResponse(http.Header{}, got, dialect.WithResponseLoss("not_read_back")); hasUnstated(issues) || err != nil && hasUnstatedErr(err) {
			t.Errorf("%s: %v %v", f, issues, err)
		}
	}
}

func hasUnstated(is []dialect.Issue) bool {
	for _, x := range is {
		if x.Code == wire.LossUsageUnstated {
			return true
		}
	}
	return false
}

func hasUnstatedErr(err error) bool {
	var ie *dialect.IssueError
	return errors.As(err, &ie) && hasUnstated(ie.Issues)
}
