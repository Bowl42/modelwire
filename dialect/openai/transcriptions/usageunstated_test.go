package transcriptions

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnstated: a usage whose kind's required members (requiredUsage) it does not state is refused
// with usage_unstated, in the answer and in the done event, and written without them where the caller
// allows the loss, never with a 0; the dialect's own answers and streams are written again with none.
func TestUsageUnstated(t *testing.T) {
	for _, c := range []struct {
		name  string
		usage *neutral.Usage
		paths string
	}{
		{"input only", &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens}, "usage.output_tokens,usage.total_tokens"},
		{"output unread", &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens,
			Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"1"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}}, "usage.output_tokens,usage.total_tokens"},
		{"nothing stated", &neutral.Usage{}, "usage.type"},
	} {
		r := &neutral.TranscriptionResponse{Text: "hi", Usage: c.usage, Origin: "other"}
		_, _, err := Transcriptions.EncodeResponse(http.Header{}, r)
		var ie *dialect.IssueError
		if !errors.As(err, &ie) {
			t.Fatalf("%s: %v, want an IssueError", c.name, err)
		}
		var got []string
		for _, is := range ie.Issues {
			if is.Code == wire.LossUsageUnstated {
				got = append(got, is.Path)
			}
		}
		if strings.Join(got, ",") != c.paths {
			t.Errorf("%s: refused %v, want %s", c.name, got, c.paths)
		}
		b, _, err := Transcriptions.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated))
		if err != nil || strings.Contains(string(b), `_tokens":0`) || strings.Contains(string(b), "total_tokens") {
			t.Errorf("%s: allowed: %s, %v", c.name, b, err)
		}
	}
	// the done event: refused, nothing written
	var out bytes.Buffer
	enc := transcriber{}.NewEventEncoder(&out, wire.ResponseOptions{}, wire.Events)
	if err := enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, TextSource: neutral.TextFromText}); err != nil {
		t.Fatal(err)
	}
	n := out.Len()
	err := enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Usage: &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens},
		Response: &neutral.TranscriptionResponse{Text: "hi"}})
	if err == nil || strings.Contains(out.String()[n:], "transcript.text.done") {
		t.Errorf("done event: %v %s", err, out.String()[n:])
	}
}

// TestSamplesStateUsage: the dialect's answers and stream are written again without a usage_unstated
// loss: a member a usage leaves out stays out.
func TestSamplesStateUsage(t *testing.T) {
	files, _ := filepath.Glob("testdata/*response*.json")
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Transcriptions.DecodeResponse(http.Header{"Content-Type": {"application/json"}}, body)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if _, _, err := Transcriptions.EncodeResponse(http.Header{}, r); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	for _, usage := range []string{`{"type":"tokens","input_tokens":5,"output_tokens":null}`, `{"type":"duration"}`, `{"type":"tokens","input_tokens":5}`} {
		r, err := Transcriptions.DecodeResponse(http.Header{"Content-Type": {"application/json"}}, []byte(`{"text":"hi","usage":`+usage+`}`))
		if err != nil {
			t.Fatal(err)
		}
		if b, _, err := Transcriptions.EncodeResponse(http.Header{}, r); err != nil || !strings.Contains(string(b), usage) {
			t.Errorf("%s: %s, %v", usage, b, err)
		}
	}
	for _, f := range []string{"testdata/stream_openai.sse", "testdata/zhipu_stream.sse"} {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		d := transcriber{}.NewEventDecoder(bytes.NewReader(body), wire.StreamContext{})
		var out bytes.Buffer
		enc := transcriber{}.NewEventEncoder(&out, wire.ResponseOptions{}, wire.Events)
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
	}
}
