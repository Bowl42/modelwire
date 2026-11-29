package t2aasync

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// usage_characters written as no number is left out of the usage (no text_in_characters, never 0) and
// named in its Unread, the same by the decoder and the raw scan; written again as it came.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, chars string
		want        string // Units["text_in_characters"]; "" where unread
	}{
		{"a number", `163`, "163"},
		{"a string", `"163"`, ""},
		{"negative", `-1`, ""},
		{"a fraction", `163.5`, ""},
	} {
		body := fmt.Appendf(nil, `{"task_id":1,"status":"Success","file_id":2,"usage_characters":%s,"extra":"x","base_resp":{"status_code":0,"status_msg":"success"}}`, c.chars)
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil || string(u.Units["text_in_characters"]) != c.want {
				t.Fatalf("%s: %s: usage %+v", c.name, path, u)
			}
			bad := len(u.Unread) == 1 && u.Unread[0].Name == "usage_characters" && string(u.Unread[0].Value) == c.chars
			if bad != (c.want == "") || c.want != "" && len(u.Unread) > 0 {
				t.Errorf("%s: %s: Unread %v", c.name, path, u.Unread)
			}
		}
		r, err := T2AAsync.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		check("response", r.Usage)
		out, _, err := T2AAsync.EncodeResponse(http.Header{}, r)
		if err != nil || !bytes.Contains(out, []byte(`"usage_characters":`+c.chars)) {
			t.Errorf("%s: encoded %s %v", c.name, out, err)
		}
		rr, err := T2AAsync.ScanResponse(body)
		if err != nil || rr.UsageErr() != nil {
			t.Fatalf("%s: ScanResponse: %v %v", c.name, err, rr.UsageErr())
		}
		u := rr.Usage()
		check("raw", &u)
		if want := map[bool]neutral.UsageStatus{true: neutral.UsageReported, false: neutral.UsagePartial}[c.want != ""]; rr.UsageStatus() != want {
			t.Errorf("%s: raw status %v", c.name, rr.UsageStatus())
		}
	}
}

// BenchmarkUsage reads an answer's usage (usage_characters) by ScanResponse.
func BenchmarkUsage(b *testing.B) {
	body := []byte(`{"task_id":95157322514444,"status":"Success","file_id":95157322514496,"usage_characters":163,"base_resp":{"status_code":0,"status_msg":"success"}}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := T2AAsync.ScanResponse(body); err != nil {
			b.Fatal(err)
		}
	}
}
