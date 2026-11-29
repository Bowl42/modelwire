package generatecontent

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Content filtering is part of a successful answer (GenerateContentResponse,
// https://aistudio.google.com/api-reference/generate-content, checked 2026-11-22) and reads as a stop:
// a blocked prompt (promptFeedback.blockReason, no candidates) and a candidate stopped by a filter
// (finishReason SAFETY, LANGUAGE, IMAGE_OTHER, ...) are StopContentFilter with the wire value as
// StopDetail, alike in a whole body, a decoded stream and a forwarded one (Facts: no Error, the stream
// whole).
func TestContentFilterStops(t *testing.T) {
	usage := `"usageMetadata":{"promptTokenCount":8,"totalTokenCount":8}`
	blocked := func(reason string) string {
		return `{"promptFeedback":{"blockReason":"` + reason + `","safetyRatings":[{"category":"HARM_CATEGORY_HARASSMENT","probability":"HIGH"}]},` +
			usage + `,"modelVersion":"gemini-3-flash","responseId":"r1"}`
	}
	finished := func(reason string) string {
		return `{"candidates":[{"content":{"parts":[{"text":"Hi"}],"role":"model"},"finishReason":"` + reason + `","index":0}],` +
			usage + `,"modelVersion":"gemini-3-flash","responseId":"r1"}`
	}
	for _, c := range []struct {
		name, body, detail string
		parts              int
	}{
		{"prompt blocked for safety", blocked("SAFETY"), "SAFETY", 0},
		{"prompt blocked for other reasons", blocked("OTHER"), "OTHER", 0},
		{"prompt blocked by the blocklist", blocked("BLOCKLIST"), "BLOCKLIST", 0},
		{"prompt blocked with an empty candidates list", `{"candidates":[],` + blocked("PROHIBITED_CONTENT")[1:], "PROHIBITED_CONTENT", 0},
		{"candidate stopped for safety", finished("SAFETY"), "SAFETY", 1},
		{"candidate flagged for its language", finished("LANGUAGE"), "LANGUAGE", 1},
		{"image generation stopped", finished("IMAGE_OTHER"), "IMAGE_OTHER", 1},
	} {
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: []byte(c.body)})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if r.StopReason != neutral.StopContentFilter || r.StopDetail != c.detail || len(r.Parts) != c.parts || r.Usage == nil {
			t.Errorf("%s: whole %s %q parts %d usage %v", c.name, r.StopReason, r.StopDetail, len(r.Parts), r.Usage)
		}
		stream := []byte("data: " + c.body + "\n\n")
		ev := dialecttest.Events(t, codec_(t), bytes.NewReader(stream))
		end := ev[len(ev)-1]
		if end.Type != neutral.EventEnd || end.Response.StopReason != neutral.StopContentFilter || end.Response.StopDetail != c.detail {
			t.Errorf("%s: stream end %+v", c.name, end)
		}
		raw := GenerateContent.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{},
			Body: io.NopCloser(bytes.NewReader(stream))})
		for raw.Next() {
			if f := raw.Facts(); f.Error != nil {
				t.Errorf("%s: forwarded with an error %v", c.name, f.Error)
			}
		}
		if err := raw.Err(); err != nil || raw.UsageStatus() != neutral.UsageReported {
			t.Errorf("%s: forwarded: %v, usage %s", c.name, err, raw.UsageStatus())
		}
		raw.Close()
		rr, err := GenerateContent.ScanResponse([]byte(c.body))
		if err != nil || rr.Usage().InputTokens != 8 {
			t.Errorf("%s: scanned: %v", c.name, err)
		}
	}
}
