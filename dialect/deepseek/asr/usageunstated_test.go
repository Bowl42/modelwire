package asr

import (
	"bytes"
	"errors"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The answer's schema requires duration_ms: another dialect's answer that states no length (or whose
// billed duration is unread: never made from Seconds then) is refused (usage_unstated), and written
// without it where the caller allows the loss, never as 0. The dialect's own answers, with duration_ms
// stated, left out, null or written as no count, are written again with no such loss.
func TestUsageUnstated(t *testing.T) {
	sec := neutral.Decimal("3.2")
	unread := &neutral.Usage{}
	unread.AddUnread("x", []byte(`"3200"`), neutral.CountIn(neutral.UsageUnits, "audio_in_duration"))
	for _, c := range []struct {
		name string
		r    *neutral.TranscriptionResponse
	}{
		{"no length", &neutral.TranscriptionResponse{Text: "hi"}},
		{"duration unread", &neutral.TranscriptionResponse{Text: "hi", Seconds: &sec, Usage: unread}},
	} {
		_, _, err := ASR.EncodeResponse(http.Header{}, c.r)
		var ie *dialect.IssueError
		if !errors.As(err, &ie) || !hasUnstated(ie.Issues) {
			t.Errorf("%s: refused with %v", c.name, err)
		}
		out, _, err := ASR.EncodeResponse(http.Header{}, c.r, dialect.WithResponseLoss(wire.LossUsageUnstated, "not_read_back", "usage_unread"))
		if err != nil || bytes.Contains(out, []byte("duration_ms")) {
			t.Errorf("%s: %s %v", c.name, out, err)
		}
	}
	for _, body := range []string{
		`{"request_id":"r","text":"hi","duration_ms":3200}`,
		`{"request_id":"r","text":"hi"}`,
		`{"request_id":"r","text":"hi","duration_ms":null}`,
		`{"request_id":"r","text":"hi","duration_ms":"3200"}`,
	} {
		r, err := ASR.DecodeResponse(http.Header{}, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		out, issues, err := ASR.EncodeResponse(http.Header{}, r)
		if err != nil || hasUnstated(issues) || !bytes.Equal(out, []byte(body)) {
			t.Errorf("%s: %s %v %v", body, out, issues, err)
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
