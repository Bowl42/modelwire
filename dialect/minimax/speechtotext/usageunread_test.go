package speechtotext

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// The duration an answer is billed by, written as none, is left out (Seconds nil, no audio_in_duration)
// and named in the usage's Unread ("duration"), the same by every path: the whole answer, the stream,
// the raw answer and the raw stream; written again as it came. Members the codec does not read stay.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, dur string
		want      string // Units["audio_in_duration"]; "" where unread
	}{
		{"a number", `26.325`, "26.325"},
		{"a string", `"26.325"`, ""},
		{"negative", `-1`, ""},
		{"an object", `{"s":1}`, ""},
	} {
		body := fmt.Appendf(nil, `{"text":"hi","duration":%s,"n_speakers":"x","trace_id":"t"}`, c.dur)
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Fatalf("%s: %s: no usage", c.name, path)
			}
			if got := u.Units["audio_in_duration"]; string(got) != c.want {
				t.Errorf("%s: %s: duration %q, want %q", c.name, path, got, c.want)
			}
			bad := len(u.Unread) == 1 && u.Unread[0].Name == "duration" && string(u.Unread[0].Value) == c.dur
			if bad != (c.want == "") || c.want != "" && len(u.Unread) > 0 {
				t.Errorf("%s: %s: Unread %v", c.name, path, u.Unread)
			}
		}
		r, err := SpeechToText.DecodeResponse(http.Header{"Content-Type": {"application/json"}}, body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		check("response", r.Usage)
		if (r.Seconds == nil) != (c.want == "") {
			t.Errorf("%s: Seconds %v", c.name, r.Seconds)
		}
		out, _, err := SpeechToText.EncodeResponse(http.Header{}, r)
		if err != nil || !bytes.Contains(out, []byte(`"duration":`+c.dur)) {
			t.Errorf("%s: encoded %s %v", c.name, out, err)
		}
		stream := fmt.Appendf(nil, "data: {\"index\":0,\"delta\":\"hi\",\"finish\":false}\n\ndata: {\"index\":1,\"delta\":\"\",\"finish\":true,\"duration\":%s}\n\n", c.dur)
		es, err := events(t, stream)
		if err != nil || len(es) == 0 || es[len(es)-1].Type != neutral.TranscriptEnd {
			t.Fatalf("%s: stream: %v %v", c.name, es, err)
		}
		check("stream", es[len(es)-1].Usage)
		want := neutral.UsageReported
		if c.want == "" {
			want = neutral.UsagePartial
		}
		rr, err := SpeechToText.ScanResponse(body)
		if err != nil || rr.UsageErr() != nil || rr.UsageStatus() != want {
			t.Fatalf("%s: ScanResponse: %v %v %v", c.name, err, rr.UsageErr(), rr.UsageStatus())
		}
		u := rr.Usage()
		check("raw", &u)
		s := SpeechToText.ReadRaw(sseResponse(stream))
		for s.Next() {
		}
		if s.Err() != nil || s.UsageErr() != nil || s.UsageStatus() != want {
			t.Fatalf("%s: raw stream: %v %v %v", c.name, s.Err(), s.UsageErr(), s.UsageStatus())
		}
		u = s.Usage()
		check("raw stream", &u)
	}
}

// BenchmarkUsage reads an answer's usage (its duration) by ScanResponse.
func BenchmarkUsage(b *testing.B) {
	body := read(b, "response_json.json")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := SpeechToText.ScanResponse(body); err != nil {
			b.Fatal(err)
		}
	}
}
