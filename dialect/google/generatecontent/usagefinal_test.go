package generatecontent

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// The final usage of a stream is the usage of the chunk that finishes it (a finish reason, or a blocked
// prompt), or, where that one carries none, of the first chunk of usage alone after it. A chunk of usage
// alone before the finish is the usage so far, never final; one after the final usage restates it, final
// at a clean end.
func TestStreamFinalUsage(t *testing.T) {
	const (
		text     = `{"candidates":[{"content":{"parts":[{"text":"Hi"}],"role":"model"},"index":0}],"usageMetadata":{"promptTokenCount":5,"totalTokenCount":5}}`
		finished = `{"candidates":[{"content":{"parts":[{"text":"!"}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3,"totalTokenCount":8}}`
		stopOnly = `{"candidates":[{"content":{"parts":[{"text":"!"}],"role":"model"},"finishReason":"STOP","index":0}]}`
		empty    = `{"candidates":[],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":1,"totalTokenCount":6}}`
		none     = `{"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":4,"totalTokenCount":9}}`
		blocked  = `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":5,"totalTokenCount":5}}`
		nullStop = `{"candidates":[{"content":{"parts":[{"text":"!"}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":null}`
		failed   = `{"error":{"code":500,"message":"internal","status":"INTERNAL"}}`
	)
	for _, c := range []struct {
		name   string
		chunks []string
		finals string // the FinalUsage of each chunk, 0 or 1
		status neutral.UsageStatus
		output int
	}{
		{"usage alone mid-stream, then the finish's", []string{text, empty, finished}, "001", neutral.UsageReported, 3},
		{"usage alone with no candidates, mid-stream", []string{text, none, finished}, "001", neutral.UsageReported, 3},
		{"usage alone, the stream cut after it", []string{text, empty}, "00", neutral.UsagePartial, 1},
		{"usage alone after a finish without usage: the final usage", []string{text, stopOnly, none}, "001", neutral.UsageReported, 4},
		{"usage alone twice after a finish without usage", []string{text, stopOnly, none, none}, "0010", neutral.UsageReported, 4},
		{"usage alone after the finish's own", []string{text, finished, none}, "010", neutral.UsageReported, 4},
		{"usage alone mid-stream, then content and a finish without usage", []string{text, empty, text, stopOnly}, "0000", neutral.UsagePartial, 1},
		{"usage alone mid-stream, then a finish whose usage is null", []string{text, empty, nullStop}, "000", neutral.UsagePartial, 1},
		{"usage alone mid-stream, then an error", []string{text, empty, failed}, "000", neutral.UsagePartial, 1},
		{"a blocked prompt", []string{blocked}, "1", neutral.UsageReported, 0},
		{"two finishes with usage (one per candidate): one final usage", []string{text, finished, finished}, "010", neutral.UsageReported, 3},
	} {
		var in strings.Builder
		for _, ch := range c.chunks {
			in.WriteString("data: " + ch + "\n\n")
		}
		raw := GenerateContent.NewRawStream(strings.NewReader(in.String()))
		var finals strings.Builder
		for raw.Next() {
			if raw.Facts().FinalUsage {
				finals.WriteByte('1')
			} else {
				finals.WriteByte('0')
			}
		}
		if err := raw.Err(); err != nil && c.status == neutral.UsageReported {
			t.Errorf("%s: %v", c.name, err)
		}
		if finals.String() != c.finals || raw.UsageStatus() != c.status || raw.Usage().OutputTokens != c.output {
			t.Errorf("%s: finals %s, status %s, output %d; want %s, %s, %d", c.name, finals.String(), raw.UsageStatus(),
				raw.Usage().OutputTokens, c.finals, c.status, c.output)
		}
	}
}
