package bedrock

import (
	"bytes"
	"errors"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TokenUsage requires inputTokens, outputTokens and totalTokens: another dialect's usage that does not
// state one is refused (usage_unstated), and written without it where the caller allows the loss, never
// as 0; ConverseStream's metadata requires the usage itself. Converse's own answers, the samples and one
// that left a member out, are written again with no such loss.
func TestUsageUnstated(t *testing.T) {
	r := &neutral.Response{Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}, StopReason: neutral.StopEnd,
		Usage: &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens,
			Unread: []neutral.UnreadCount{{Name: "completion_tokens", Value: []byte(`"8"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}}}
	_, _, err := Converse.EncodeResponse(http.Header{}, r)
	var ie *dialect.IssueError
	if !errors.As(err, &ie) || !hasUnstatedAt(ie.Issues, "usage.outputTokens") || !hasUnstatedAt(ie.Issues, "usage.totalTokens") || hasUnstatedAt(ie.Issues, "usage.inputTokens") {
		t.Fatalf("refused with %v", err)
	}
	out, _, err := Converse.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated, "usage_unread"))
	if err != nil || !bytes.Contains(out, []byte(`"usage":{"inputTokens":5}`)) {
		t.Errorf("%s %v", out, err)
	}
	// stated as 0: written, no loss
	r.Usage = &neutral.Usage{Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}
	if out, _, err := Converse.EncodeResponse(http.Header{}, r); err != nil || !bytes.Contains(out, []byte(`"usage":{"inputTokens":0,"outputTokens":0,"totalTokens":0}`)) {
		t.Errorf("%s %v", out, err)
	}
	// a whole answer without usage: Converse's response does not say it requires one
	r.Usage = nil
	if out, _, err := Converse.EncodeResponse(http.Header{}, r); err != nil || bytes.Contains(out, []byte(`"usage"`)) {
		t.Errorf("%s %v", out, err)
	}
	// a stream without usage: its metadata requires one
	d := &wire.Diagnosis{}
	enc := converse{}.NewEventEncoder(&bytes.Buffer{}, wire.ResponseOptions{Diag: d}, wire.Events)
	_ = enc.Write(neutral.Event{Type: neutral.EventStart, Response: &neutral.Response{}})
	var refused *wire.Refused
	if err := enc.Write(neutral.Event{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: neutral.StopEnd}}); !errors.As(err, &refused) || !hasUnstatedAt(refused.Issues, "usage.inputTokens") {
		t.Errorf("stream without usage: %v", err)
	}

	// Converse's own answers
	for _, body := range [][]byte{dialecttest.Read(t, "testdata/converse_response_simple.json"), dialecttest.Read(t, "testdata/converse_response_tools.json"),
		dialecttest.Read(t, "testdata/converse_response_citations.json"),
		[]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"Hi"}]}},"stopReason":"end_turn","usage":{"inputTokens":3}}`),
		[]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"Hi"}]}},"stopReason":"end_turn","usage":{"inputTokens":"3","outputTokens":1,"totalTokens":4}}`)} {
		got, err := Converse.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatal(err)
		}
		if out, issues, err := Converse.EncodeResponse(http.Header{}, got, dialect.WithResponseLoss("usage_unread")); err != nil || hasUnstatedAt(issues, "") {
			t.Errorf("%s: %s %v %v", body, out, issues, err)
		}
	}
}

// hasUnstatedAt reports whether issues hold usage_unstated at path ("" for any).
func hasUnstatedAt(is []dialect.Issue, path string) bool {
	for _, x := range is {
		if x.Code == wire.LossUsageUnstated && (path == "" || x.Path == path) {
			return true
		}
	}
	return false
}
