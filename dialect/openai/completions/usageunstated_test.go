package completions

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnstated: the Chat Completions codec's usage_unstated losses (CompletionUsage's required
// members) reach the caller of this dialect: a usage not stating them is refused, written without them
// where allowed (never a 0), and the dialect's own answers and streams are written again with none.
func TestUsageUnstated(t *testing.T) {
	r := &neutral.Response{ID: "c1", Model: "m", StopReason: neutral.StopEnd, Origin: "other",
		Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}},
		Usage: &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens,
			Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"1"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}}}
	_, _, err := Completions.EncodeResponse(http.Header{}, r)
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
	if want := "usage.completion_tokens,usage.total_tokens"; strings.Join(got, ",") != want {
		t.Errorf("refused %v, want %s", got, want)
	}
	b, _, err := Completions.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated))
	if err != nil || strings.Contains(string(b), "completion_tokens") || strings.Contains(string(b), "total_tokens") {
		t.Errorf("allowed: %s, %v", b, err)
	}
	for _, f := range []string{"response_deepseek.json", "response_openai.json", "response_reference.json"} {
		body, err := os.ReadFile("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Completions.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if _, _, err := Completions.EncodeResponse(http.Header{}, r); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	for _, f := range []string{"stream_deepseek.sse", "stream_openai.sse"} {
		body, err := os.ReadFile("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		d := codec{}.NewEventDecoder(bytes.NewReader(body), wire.StreamContext{})
		diag := &wire.Diagnosis{}
		enc := codec{}.NewEventEncoder(io.Discard, wire.ResponseOptions{Diag: diag}, wire.Events)
		for {
			e, err := d.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			if err := enc.Write(e); err != nil {
				t.Errorf("%s: %v", f, err)
			}
		}
		for _, is := range diag.Issues {
			if is.Code == wire.LossUsageUnstated {
				t.Errorf("%s: %+v", f, is)
			}
		}
	}
}
