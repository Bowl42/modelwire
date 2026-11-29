package generatecontent

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadNames are the names of a usage's unread counts.
func unreadNames(u *neutral.Usage) []string {
	var out []string
	for _, c := range u.Unread {
		out = append(out, c.Name)
	}
	return out
}

// usageAnswer is an answer whose usageMetadata is usage, its first candidate grounded by two web
// searches.
func usageAnswer(usage string) string {
	return `{"candidates":[{"content":{"parts":[{"text":"hi"}],"role":"model"},"finishReason":"STOP","index":0,` +
		`"groundingMetadata":{"webSearchQueries":["a","b"],"groundingChunks":[{"web":{"uri":"https://example.com"}}]}}],` +
		`"usageMetadata":` + usage + `,"modelVersion":"gemini-3.6-flash","responseId":"r1"}`
}

// TestUsageUnread reads usageMetadata counts one by one through every path (the response decoder, the
// stream decoder, DecodeUsage, ScanBody, ScanEvent): a member not read as a count never makes the usage
// unreadable; a count that is no count is left out alone and named in Unread (the usage partial), the
// others read the same on each path; an answer whose usageMetadata is no object is refused.
func TestUsageUnread(t *testing.T) {
	c := codec_(t)
	for _, x := range []struct {
		name          string
		usage         string
		input, output int
		reported      neutral.UsageFields
		inBy          map[string]int
		unread        []string
	}{
		{"unknown members", `{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14,"future":"x","futureDetails":{"a":"b"},` +
			`"promptTokensDetails":[{"modality":"TEXT","tokenCount":10,"note":"x"}]}`,
			10, 4, neutral.UsageInputTokens | neutral.UsageOutputTokens, map[string]int{"text": 10}, nil},
		{"string", `{"promptTokenCount":"800","candidatesTokenCount":4,"totalTokenCount":804}`,
			0, 4, neutral.UsageOutputTokens, nil, []string{"promptTokenCount"}},
		{"fraction", `{"promptTokenCount":10,"candidatesTokenCount":4.5}`,
			10, 0, neutral.UsageInputTokens, nil, []string{"candidatesTokenCount"}},
		{"negative", `{"promptTokenCount":10,"candidatesTokenCount":4,"thoughtsTokenCount":-2}`,
			10, 0, neutral.UsageInputTokens, nil, []string{"thoughtsTokenCount"}}, // output (candidates + thoughts) not stated
		{"list entry", `{"promptTokenCount":12,"promptTokensDetails":[{"modality":"TEXT","tokenCount":9},{"modality":"IMAGE","tokenCount":"3"}]}`,
			12, 0, neutral.UsageInputTokens, map[string]int{"text": 9}, []string{"promptTokensDetails.1.tokenCount"}},
	} {
		body := usageAnswer(x.usage)
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Errorf("%s: %s: no usage", x.name, path)
				return
			}
			for _, c := range u.Unread {
				if c.Count != (neutral.UsageCount{}) && u.States(c.Count) {
					t.Errorf("%s: %s: %s stated and unread", x.name, path, c.Name)
				}
			}
			if u.InputTokens != x.input || u.OutputTokens != x.output || u.Reported != x.reported ||
				!maps.Equal(u.InputByModality, x.inBy) || !slices.Equal(unreadNames(u), x.unread) {
				t.Errorf("%s: %s: input %d output %d reported %v by modality %v unread %v", x.name, path,
					u.InputTokens, u.OutputTokens, u.Reported, u.InputByModality, unreadNames(u))
			}
			if u.ToolUses["google_search_queries"] != 2 && path != "DecodeUsage" && path != "ScanEvent" { // the scan of one chunk counts no grounding
				t.Errorf("%s: %s: tool uses %v", x.name, path, u.ToolUses)
			}
		}
		r, err := c.DecodeResponse(wire.JSONResponse([]byte(body)))
		if err != nil {
			t.Fatalf("%s: decode: %v", x.name, err)
		}
		check("DecodeResponse", r.Usage)
		u, _, err := codec{}.DecodeUsage([]byte(x.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", x.name, err)
		}
		check("DecodeUsage", u)
		var last *neutral.Usage
		for _, e := range dialecttest.Events(t, c, strings.NewReader("data: "+body+"\r\n\r\n")) {
			if e.Type == neutral.EventUsage {
				last = e.Usage
			}
		}
		check("stream", last)
		bs, err := codec{}.ScanBody([]byte(body))
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody: %v %v", x.name, err, bs.UsageErr)
		}
		check("ScanBody", bs.Usage)
		var sc wire.Scan
		if err := (codec{}).ScanEvent(wire.RawEvent{Data: []byte(body)}, nil, &sc); err != nil || sc.UsageErr != nil {
			t.Fatalf("%s: ScanEvent: %v %v", x.name, err, sc.UsageErr)
		}
		check("ScanEvent", sc.Usage)
		// written again, an unread count is as it came, never 0
		out, err := c.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatalf("%s: encode: %v", x.name, err)
		}
		for _, n := range x.unread {
			if v := r.Usage.Unread[slices.IndexFunc(r.Usage.Unread, func(c neutral.UnreadCount) bool { return c.Name == n })].Value; !bytes.Contains(out.Body, v) {
				t.Errorf("%s: %s written as %s", x.name, n, out.Body)
			}
		}
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := usageAnswer(usage)
		if _, err := c.DecodeResponse(wire.JSONResponse([]byte(body))); err == nil {
			t.Errorf("%s: decoded", usage)
		}
		if bs, err := (codec{}).ScanBody([]byte(body)); err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: ScanBody %v %v", usage, err, bs.UsageErr)
		}
		var sc wire.Scan
		if err := (codec{}).ScanEvent(wire.RawEvent{Data: []byte(body)}, nil, &sc); err != nil || sc.UsageErr == nil {
			t.Errorf("%s: ScanEvent %v %v", usage, err, sc.UsageErr)
		}
	}
}
