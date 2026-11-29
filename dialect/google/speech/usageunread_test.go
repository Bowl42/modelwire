package speech

import (
	"bytes"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread reads usageMetadata (gc.ReadUsage) through every path (the response decoder, the
// stream decoder, DecodeUsage, ScanBody, ScanEvent): a member not read as a count never makes the usage
// unreadable; a count that is no count is left out alone and named in Unread, the others read the same
// on each path, and written again as it came; a usageMetadata that is no object is refused.
func TestUsageUnread(t *testing.T) {
	for _, x := range []struct {
		name          string
		usage         string
		input, output int
		audio         int
		unread        []string
	}{
		{"unknown members", `{"promptTokenCount":6,"candidatesTokenCount":25,"totalTokenCount":31,"future":"x","futureDetails":{"a":"b"},` +
			`"candidatesTokensDetails":[{"modality":"AUDIO","tokenCount":25,"note":"x"}]}`, 6, 25, 25, nil},
		{"string", `{"promptTokenCount":"6","candidatesTokenCount":25,"totalTokenCount":31}`, 0, 25, 0, []string{"promptTokenCount"}},
		{"list entry", `{"promptTokenCount":6,"candidatesTokenCount":25,"candidatesTokensDetails":[{"modality":"AUDIO","tokenCount":2.5}]}`,
			6, 25, 0, []string{"candidatesTokensDetails.0.tokenCount"}},
	} {
		body := `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/L16;codec=pcm;rate=24000","data":"BQY="}}],"role":"model"},` +
			`"finishReason":"STOP"}],"usageMetadata":` + x.usage + `,"modelVersion":"gemini-3.8-flash-lite-tts","responseId":"r2"}`
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Errorf("%s: %s: no usage", x.name, path)
				return
			}
			var names []string
			for _, c := range u.Unread {
				names = append(names, c.Name)
			}
			if u.InputTokens != x.input || u.OutputTokens != x.output || u.OutputByModality["audio"] != x.audio || !slices.Equal(names, x.unread) {
				t.Errorf("%s: %s: input %d output %d by modality %v unread %v", x.name, path, u.InputTokens, u.OutputTokens, u.OutputByModality, names)
			}
		}
		r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(body)))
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
		for _, e := range events(t, "data: "+body+"\r\n\r\n", wire.StreamContext{}) {
			switch {
			case e.Usage != nil:
				last = e.Usage
			case e.Response != nil && e.Response.Usage != nil:
				last = e.Response.Usage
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
		out, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatalf("%s: encode: %v", x.name, err)
		}
		for _, n := range r.Usage.Unread {
			if !bytes.Contains(out.Body, n.Value) {
				t.Errorf("%s: %s written as %s", x.name, n.Name, out.Body)
			}
		}
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := `{"candidates":[{"content":{"parts":[],"role":"model"},"finishReason":"STOP"}],"usageMetadata":` + usage + `}`
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse([]byte(body))); err == nil {
			t.Errorf("%s: decoded", usage)
		}
		if bs, err := (codec{}).ScanBody([]byte(body)); err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: ScanBody %v %v", usage, err, bs.UsageErr)
		}
	}
}
