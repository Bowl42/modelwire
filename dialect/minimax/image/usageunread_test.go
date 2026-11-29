package image

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"
)

// metadata.success_count written as no count of images is left out of the usage (no images_out, never 0)
// and named in its Unread; the answer decodes all the same and is written again as it came. A metadata
// that is not an object cannot be read.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, count string
		want        string // Units["images_out"]; "" where unread
	}{
		{"digits", `"3"`, "3"},
		{"a number", `3`, "3"},
		{"words", `"three"`, ""},
		{"negative", `"-1"`, ""},
		{"a fraction", `"1.5"`, ""},
		{"a fractional number", `2.0`, ""},
		{"an object", `{"n":3}`, ""},
	} {
		body := fmt.Appendf(nil, `{"id":"1","data":{"image_urls":["https://x/1.jpeg"]},"metadata":{"success_count":%s,"failed_count":"x"},"base_resp":{"status_code":0,"status_msg":"success"}}`, c.count)
		r, err := Image.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if r.Usage == nil || string(r.Usage.Units["images_out"]) != c.want {
			t.Fatalf("%s: usage %+v", c.name, r.Usage)
		}
		bad := len(r.Usage.Unread) == 1 && r.Usage.Unread[0].Name == "metadata.success_count" && string(r.Usage.Unread[0].Value) == c.count
		if bad != (c.want == "") || c.want != "" && len(r.Usage.Unread) > 0 {
			t.Errorf("%s: Unread %v", c.name, r.Usage.Unread)
		}
		out, _, err := Image.EncodeResponse(http.Header{}, r)
		if err != nil || !bytes.Contains(out, []byte(`"success_count":`+c.count)) {
			t.Errorf("%s: encoded %s %v", c.name, out, err)
		}
	}
	for _, m := range []string{`"x"`, `[1]`} {
		body := fmt.Appendf(nil, `{"id":"1","data":{"image_urls":["https://x/1.jpeg"]},"metadata":%s,"base_resp":{"status_code":0,"status_msg":"success"}}`, m)
		if _, err := Image.DecodeResponse(http.Header{}, body); err == nil {
			t.Errorf("metadata %s read", m)
		}
	}
}

// BenchmarkUsage decodes an answer billed by metadata.success_count.
func BenchmarkUsage(b *testing.B) {
	body := []byte(`{"id":"1","data":{"image_urls":["https://x/1.jpeg"]},"metadata":{"success_count":"1","failed_count":"0"},"base_resp":{"status_code":0,"status_msg":"success"}}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Image.DecodeResponse(http.Header{}, body); err != nil {
			b.Fatal(err)
		}
	}
}
