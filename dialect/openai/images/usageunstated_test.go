package images

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnstated: a usage that does not state a member the API's schema requires (requiredUsage) is
// refused with usage_unstated, and written without it where the caller allows the loss, never with a 0;
// a completed event without usage (required there) is refused alike by the stream encoder.
func TestUsageUnstated(t *testing.T) {
	r := &neutral.ImageResponse{Created: 1, Origin: "other", Usage: &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens,
		Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"2"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}}}
	_, _, err := Generations.EncodeResponse(http.Header{}, r)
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
	if want := "usage.output_tokens,usage.total_tokens,usage.input_tokens_details"; strings.Join(got, ",") != want {
		t.Errorf("refused %v, want %s", got, want)
	}
	b, _, err := Generations.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated))
	if err != nil || !strings.Contains(string(b), `"usage":{"input_tokens":5}`) {
		t.Errorf("allowed: %s, %v", b, err)
	}
	// the dialect's own answer, without usage or with every member: nothing reported
	for _, body := range []string{`{"created":1,"data":[]}`, `{"created":1,"data":[],"usage":null}`,
		`{"created":1,"data":[],"usage":{"total_tokens":100,"input_tokens":50,"output_tokens":50,"input_tokens_details":{"text_tokens":10,"image_tokens":40}}}`,
		// a compatible answer that leaves members out: they stay out
		`{"created":1,"data":[],"usage":{"input_tokens":50,"input_tokens_details":{"text_tokens":10}}}`,
		`{"created":1,"data":[],"usage":{"input_tokens":null,"output_tokens":"x"}}`} {
		r, err := Generations.DecodeResponse(http.Header{}, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if out, _, err := Generations.EncodeResponse(http.Header{}, r); err != nil || !wire.JSONEqual(out, []byte(body)) {
			t.Errorf("%s: %s, %v", body, out, err)
		}
	}
	// stream: a completed event without usage, of another dialect
	ev := neutral.ImageEvent{Type: neutral.ImageCompleted, Created: 1}
	var buf bytes.Buffer
	if err := (codec{}).NewEventEncoder(&buf, wire.ResponseOptions{Diag: &wire.Diagnosis{}}, wire.Events).Write(ev); err == nil || buf.Len() != 0 {
		t.Errorf("completed event without usage written: %v %s", err, buf.Bytes())
	}
	ev.Usage = &neutral.Usage{InputTokens: 5, Reported: neutral.UsageInputTokens}
	if err := (codec{}).NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events).Write(ev); err == nil || buf.Len() != 0 {
		t.Errorf("completed event without output written: %v %s", err, buf.Bytes())
	}
	if err := (codec{}).NewEventEncoder(&buf, wire.ResponseOptions{AllowLoss: []string{wire.LossUsageUnstated}}, wire.Events).Write(ev); err != nil ||
		!strings.Contains(buf.String(), `"usage":{"input_tokens":5}`) {
		t.Errorf("allowed: %v %s", err, buf.Bytes())
	}
	// the dialect's own completed event without usage: written as it came
	d := codec{}.NewEventDecoder(strings.NewReader("event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"\",\"created_at\":1}\n\n"), wire.StreamContext{})
	own, err := d.Next()
	if err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := (codec{}).NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events).Write(own); err != nil {
		t.Errorf("own event: %v", err)
	}
}
