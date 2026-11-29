package audiotts

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The audio's duration that is no number of seconds is no Seconds and no error: the answer's Usage names
// it in Unread, the body scan alike, and it is written back as it came; the audio's other members are
// never read as counts.
func TestDurationUnread(t *testing.T) {
	const name = "data.task_result.audios.0.duration"
	for _, c := range []struct{ name, duration, seconds string }{
		{"unknown members", `"4.32","foo":"bar","x":{"a":"b"}`, "4.32"},
		{"text", `"abc"`, ""},
		{"negative", `"-3"`, ""},
		{"object", `{}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := []byte(strings.Replace(string(read(t, "response.json")), `"4.32"`, c.duration, 1))
			r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: body})
			if err != nil {
				t.Fatal(err)
			}
			s, err := codec{}.ScanBody(body)
			if err != nil || s.UsageErr != nil {
				t.Fatal(err, s.UsageErr)
			}
			if c.seconds != "" {
				if r.Seconds == nil || string(*r.Seconds) != c.seconds || r.Usage != nil || s.Usage != nil {
					t.Fatalf("%+v %+v", r, s.Usage)
				}
			} else {
				for path, u := range map[string]*neutral.Usage{"DecodeResponse": r.Usage, "ScanBody": s.Usage} {
					if u == nil || len(u.Unread) != 1 || u.Unread[0].Name != name || string(u.Unread[0].Value) != c.duration {
						t.Fatalf("%s: %+v", path, u)
					}
				}
				if r.Seconds != nil {
					t.Fatal(*r.Seconds)
				}
			}
			w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
			if err != nil {
				t.Fatal(err)
			}
			jsontest.Same(t, "answer", body, w.Body)
		})
	}
}
