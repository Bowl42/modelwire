package anthropic

import (
	"bytes"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A stop the Messages API has no word for is written as the nearest one and reported lost, never changed
// silently: a content filter (Gemini's blocked prompt, its blockReason SAFETY the stop detail) is written
// "refusal", which reads back as a refusal; the stop detail of another dialect is lost too. A refusal, and
// the API's own stop words, are written with no loss.
func TestStopReasonLost(t *testing.T) {
	usage := &neutral.Usage{InputTokens: 9, OutputTokens: 0, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}
	for _, c := range []struct {
		name   string
		stop   neutral.StopReason
		detail string
		origin string
		word   string
		lost   []string
	}{
		{"content filter", neutral.StopContentFilter, "SAFETY", "google.generate_content", `"stop_reason":"refusal"`, []string{"stop_reason", "stop_detail"}},
		{"refusal", neutral.StopRefusal, "", "", `"stop_reason":"refusal"`, nil},
		{"own refusal", neutral.StopRefusal, "refusal", Name, `"stop_reason":"refusal"`, nil},
		{"end", neutral.StopEnd, "", "", `"stop_reason":"end_turn"`, nil},
		{"other", neutral.StopOther, "", "", `"stop_reason":"end_turn"`, []string{"stop_reason"}},
	} {
		d := &wire.Diagnosis{}
		w, err := codec{}.EncodeResponse(&neutral.Response{ID: "r", Model: "m", Parts: []neutral.Part{}, StopReason: c.stop,
			StopDetail: c.detail, Origin: c.origin, Usage: usage}, wire.ResponseOptions{Diag: d})
		if err != nil {
			t.Fatal(err)
		}
		var codes []string
		for _, is := range d.Issues {
			if is.Code == "stop_reason" || is.Code == "stop_detail" {
				codes = append(codes, is.Code)
			} else if is.Path == "stop_reason" {
				t.Errorf("%s: stop_reason also lost as %s", c.name, is.Code) // the lossy word is one loss, not two
			}
		}
		if !bytes.Contains(w.Body, []byte(c.word)) || len(codes) != len(c.lost) {
			t.Errorf("%s: %s, lost %v, want %v", c.name, w.Body, codes, c.lost)
		}
		for i := range codes {
			if codes[i] != c.lost[i] {
				t.Errorf("%s: lost %v, want %v", c.name, codes, c.lost)
			}
		}
	}
}
