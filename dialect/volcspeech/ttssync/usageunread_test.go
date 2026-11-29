package ttssync

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// addition.duration, the audio's length a call is billed by, that is no count of milliseconds is no
// Seconds and no error: the answer's Usage names it in Unread, the scan alike, and it is written back as
// it came. Other members of addition are kept, never read as counts.
func TestDurationUnread(t *testing.T) {
	for _, c := range []struct{ name, duration, seconds string }{
		{"unknown members", `"1960","foo":"bar","x":{"a":"b"}`, "1.96"},
		{"number", `1960`, ""},
		{"fraction", `"1.5"`, ""},
		{"negative", `"-3"`, ""},
		{"text", `"abc"`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := strings.Replace(docAnswer, `"1960"`, c.duration, 1)
			r, err := TTSSync.DecodeResponse(http.Header{}, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			rr, err := TTSSync.ScanResponse([]byte(body))
			if err != nil || rr.UsageErr() != nil {
				t.Fatal(err, rr.UsageErr())
			}
			ru := rr.Usage()
			if c.seconds != "" {
				if r.Seconds == nil || string(*r.Seconds) != c.seconds || r.Usage != nil || len(ru.Unread) != 0 || rr.UsageStatus() != neutral.UsageUnavailable {
					t.Fatalf("%+v %+v %v", r, ru, rr.UsageStatus())
				}
			} else {
				if r.Seconds != nil || r.Usage == nil || len(r.Usage.Unread) != 1 || r.Usage.Unread[0].Name != "addition.duration" ||
					string(r.Usage.Unread[0].Value) != c.duration {
					t.Fatalf("%+v %+v", r, r.Usage)
				}
				if len(ru.Unread) != 1 || ru.Unread[0].Name != "addition.duration" || string(ru.Unread[0].Value) != c.duration ||
					rr.UsageStatus() != neutral.UsagePartial {
					t.Fatalf("%+v %v", ru, rr.UsageStatus())
				}
			}
			b, _, err := TTSSync.EncodeResponse(http.Header{}, r)
			if err != nil {
				t.Fatal(err)
			}
			jsontest.Same(t, "answer", []byte(body), b)
		})
	}
}
