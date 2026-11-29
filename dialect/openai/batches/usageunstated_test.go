package batches

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnstated: a batch's usage that does not state the members the schema requires (requiredUsage)
// is refused with usage_unstated, and written without them where the caller allows the loss, never with
// a 0; the dialect's own batches are written again with none.
func TestUsageUnstated(t *testing.T) {
	var bt neutral.Batch
	bt.ID = "batch_1"
	bt.Usage = &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens,
		Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"1"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}}
	r := &neutral.BatchResponse{Batches: []neutral.Batch{bt}}
	_, _, err := Batches.EncodeResponse(http.Header{}, r)
	var ie *dialect.IssueError
	if !errors.As(err, &ie) {
		t.Fatalf("%v, want an IssueError", err)
	}
	var got []string
	for _, is := range ie.Issues {
		if is.Code == wire.LossUsageUnstated {
			got = append(got, is.Path)
		}
	}
	if want := "usage.input_tokens_details,usage.output_tokens,usage.output_tokens_details,usage.total_tokens"; strings.Join(got, ",") != want {
		t.Errorf("refused %v, want %s", got, want)
	}
	b, _, err := Batches.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated))
	if err != nil || !strings.Contains(string(b), `"usage":{"input_tokens":5}`) {
		t.Errorf("allowed: %s, %v", b, err)
	}
	files, _ := filepath.Glob("testdata/*.json")
	for _, f := range files {
		if strings.Contains(f, "request") {
			continue
		}
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Batches.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if _, _, err := Batches.EncodeResponse(http.Header{}, r); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	// a usage of the dialect that leaves members out, its counts changed since: they stay out
	r, err = Batches.DecodeResponse(http.Header{}, []byte(`{"id":"batch_1","object":"batch","usage":{"input_tokens":5,"output_tokens":2}}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Batches[0].Usage.OutputTokens = 3
	if b, _, err := Batches.EncodeResponse(http.Header{}, r); err != nil || !strings.Contains(string(b), `"usage":{"input_tokens":5,"output_tokens":3,"total_tokens":8}`) {
		t.Errorf("own usage: %s, %v", b, err)
	}
}
