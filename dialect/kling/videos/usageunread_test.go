package videos

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const docUsage = `{
        "input_duration": "8.03",
        "output_duration": "5"
      }`

// Only the two durations are read: other members never make the usage unreadable; a duration that is no
// number of seconds is left out of Units and named in Unread, the other read, alike on its own and in
// the task, and written back as it came.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, usage string
		units       map[string]neutral.Decimal
		unread      []neutral.UnreadCount
	}{
		{"unknown members", `{"input_duration":"8.03","output_duration":"5","foo":"bar","x":{"a":"b"}}`,
			map[string]neutral.Decimal{"video_in_seconds": "8.03", "video_out_seconds": "5"}, nil},
		{"text", `{"input_duration":"8.03","output_duration":"abc"}`,
			map[string]neutral.Decimal{"video_in_seconds": "8.03"}, []neutral.UnreadCount{{Name: "output_duration", Value: []byte(`"abc"`), Count: neutral.CountIn(neutral.UsageUnits, "video_out_seconds")}}},
		{"negative", `{"input_duration":-3,"output_duration":"5"}`,
			map[string]neutral.Decimal{"video_out_seconds": "5"}, []neutral.UnreadCount{{Name: "input_duration", Value: []byte(`-3`), Count: neutral.CountIn(neutral.UsageUnits, "video_in_seconds")}}},
		{"object", `{"input_duration":{},"output_duration":"-1"}`, map[string]neutral.Decimal{},
			[]neutral.UnreadCount{{Name: "output_duration", Value: []byte(`"-1"`), Count: neutral.CountIn(neutral.UsageUnits, "video_out_seconds")}, {Name: "input_duration", Value: []byte(`{}`), Count: neutral.CountIn(neutral.UsageUnits, "video_in_seconds")}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			check := func(path string, u *neutral.Usage) {
				t.Helper()
				if !reflect.DeepEqual(u.Units, c.units) || len(u.Unread) != len(c.unread) || len(c.unread) > 0 && !reflect.DeepEqual(u.Unread, c.unread) {
					t.Errorf("%s: %v %v", path, u.Units, u.Unread)
				}
			}
			u, _, err := codec{}.DecodeUsage([]byte(c.usage))
			if err != nil {
				t.Fatal(err)
			}
			check("DecodeUsage", u)
			body := []byte(strings.Replace(string(read(t, "poll_response.json")), docUsage, c.usage, 1))
			j, err := codec{}.DecodeResponse(wire.JSONResponse(body))
			if err != nil {
				t.Fatal(err)
			}
			check("DecodeResponse", j.Usage)
			w, _ := codec{}.EncodeResponse(j, wire.ResponseOptions{})
			jsontest.Same(t, "answer", body, w.Body)
		})
	}
}

// Written for a usage of another dialect, an unread duration is left out: the raw value is the
// dialect's own, and no 0 stands for it.
func TestUsageForeignUnread(t *testing.T) {
	u := &neutral.Usage{Units: map[string]neutral.Decimal{"video_in_seconds": "3"}}
	u.AddUnread("usage.output_duration", []byte(`"x"`), neutral.CountIn(neutral.UsageUnits, "video_out_seconds"))
	j := &neutral.VideoJob{Job: neutral.Job{ID: "t", Status: neutral.JobCompleted}, Usage: u}
	w, err := codec{}.EncodeResponse(j, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(w.Body), "output_duration") || !strings.Contains(string(w.Body), `"input_duration":"3"`) {
		t.Errorf("%s", w.Body)
	}
}

// A usage member that is no object cannot be read at all.
func TestUsageNotObject(t *testing.T) {
	for _, usage := range []string{`"x"`, `[1]`} {
		if _, _, err := (codec{}).DecodeUsage([]byte(usage)); err == nil {
			t.Errorf("%s: read", usage)
		}
		body := []byte(strings.Replace(string(read(t, "poll_response.json")), docUsage, usage, 1))
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse(body)); err == nil {
			t.Errorf("%s: decoded", usage)
		}
	}
}

func BenchmarkDecodeUsage(b *testing.B) {
	raw := []byte(`{"output_duration":"5","input_duration":3.5}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
