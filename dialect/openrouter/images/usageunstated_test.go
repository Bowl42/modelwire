package images

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The image usage requires prompt_tokens, completion_tokens and total_tokens (orusage.ImageRequired):
// another dialect's usage that does not state one is refused (usage_unstated), and written without it
// (never as 0) where the loss is allowed; the stream's completed event refuses alike. OpenRouter's own
// answers, whatever members they leave out, raise none.
func TestUsageUnstated(t *testing.T) {
	sample, err := os.ReadFile("testdata/response.json")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := Images.DecodeResponse(http.Header{}, sample)
	if err != nil {
		t.Fatal(err)
	}
	foreign.Usage = &neutral.Usage{InputTokens: 12, Reported: neutral.UsageInputTokens}
	_, _, err = Images.EncodeResponse(http.Header{}, foreign)
	var ie *dialect.IssueError
	if !errors.As(err, &ie) || len(ie.Issues) != 2 || ie.Issues[0].Code != wire.LossUsageUnstated {
		t.Fatalf("refusal: %v", err)
	}
	for _, is := range ie.Issues {
		if is.Path != "usage.completion_tokens" && is.Path != "usage.total_tokens" {
			t.Errorf("issue %+v", is)
		}
	}
	out, issues, err := Images.EncodeResponse(http.Header{}, foreign, dialect.WithResponseLoss(wire.LossUsageUnstated))
	if err != nil || len(issues) != 2 || !bytes.Contains(out, []byte(`"usage":{"prompt_tokens":12}`)) {
		t.Errorf("allowed: %s %v %v", out, issues, err)
	}
	// the stream's completed event, its encoder not wrapped by the loss backstop, returns the refusal
	var w bytes.Buffer
	enc := codec{}.NewEventEncoder(&w, wire.ResponseOptions{Diag: &wire.Diagnosis{}}, wire.Events)
	if err := enc.Write(neutral.ImageEvent{Type: neutral.ImageCompleted, Usage: foreign.Usage}); err == nil {
		t.Errorf("stream: no refusal: %s", w.Bytes())
	}
	// OpenRouter's own answers: the samples, and answers leaving members out or null
	for _, body := range [][]byte{sample,
		[]byte(`{"created":1,"data":[{"b64_json":"iVBORw0KGgo="}],"usage":{"cost":0.04}}`),
		[]byte(`{"created":1,"data":[{"b64_json":"iVBORw0KGgo="}],"usage":{"prompt_tokens":null,"completion_tokens":5,"total_tokens":null}}`),
		[]byte(`{"created":1,"data":[{"b64_json":"iVBORw0KGgo="}],"usage":{"prompt_tokens":"x","completion_tokens":5,"total_tokens":5}}`),
	} {
		r, err := Images.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatal(err)
		}
		out, issues, err := Images.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss("not_read_back", "usage_unread"))
		for _, is := range issues {
			if is.Code == wire.LossUsageUnstated {
				t.Errorf("%s: %+v", body, is)
			}
		}
		if err != nil || bytes.Contains(out, []byte(`_tokens":0`)) && !strings.Contains(strings.ReplaceAll(string(body), " ", ""), `_tokens":0`) {
			t.Errorf("%s: %s %v", body, out, err)
		}
	}
}
