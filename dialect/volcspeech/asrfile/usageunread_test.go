package asrfile

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// audio_info.duration that is no count of milliseconds is no Seconds and no error: the answer's Usage
// names it in Unread, the scan alike. audio_info named twice is read by its last value on both paths
// (the page's example names it twice).
func TestDurationUnread(t *testing.T) {
	for _, c := range []struct{ name, first, last, seconds string }{
		{"the last read", `"x"`, `3696, "foo": {"a": "b"}`, "3.696"},
		{"string", `10000`, `"800"`, ""},
		{"fraction", `10000`, `1.5`, ""},
		{"negative", `10000`, `-3`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := strings.Replace(docAnswer, `{"duration": 10000}`, `{"duration": `+c.first+`}`, 1)
			body = strings.Replace(body, `"duration": 3696`, `"duration": `+c.last, 1)
			r, err := codec{}.DecodeResponse(answer("20000000", "OK", body))
			if err != nil {
				t.Fatal(err)
			}
			rr, err := FileRecognition.ScanResponse([]byte(body))
			if err != nil || rr.UsageErr() != nil {
				t.Fatal(err, rr.UsageErr())
			}
			ru := rr.Usage()
			if c.seconds != "" {
				if r.Seconds == nil || string(*r.Seconds) != c.seconds || r.Usage != nil || len(ru.Unread) != 0 {
					t.Fatalf("%+v %+v", r, ru)
				}
				return
			}
			if r.Seconds != nil || r.Usage == nil || len(r.Usage.Unread) != 1 || r.Usage.Unread[0].Name != "audio_info.duration" ||
				string(r.Usage.Unread[0].Value) != c.last {
				t.Fatalf("%+v %+v", r, r.Usage)
			}
			if len(ru.Unread) != 1 || string(ru.Unread[0].Value) != c.last || rr.UsageStatus() != neutral.UsagePartial {
				t.Fatalf("%+v %v", ru, rr.UsageStatus())
			}
			b, _, err := FileRecognition.EncodeResponse(http.Header{}, r)
			if err != nil || !strings.Contains(strings.ReplaceAll(string(b), " ", ""), `"duration":`+c.last) {
				t.Fatal(err, string(b))
			}
		})
	}
}
