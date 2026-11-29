package dsvideo

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread pins how a video task's usage is read, on its own and inside an answer alike: members
// the codec does not read as amounts are kept whatever their values; an amount that is not one leaves
// only that amount out (named in Unread, written back as it came, never read from the older field
// instead), the others read; a usage that is no object cannot be read at all.
func TestUsageUnread(t *testing.T) {
	const name = "dashscope.test"
	meters := map[string]string{}
	for _, f := range unitFields {
		meters[f.field] = f.meter
	}
	for _, c := range []struct {
		name, usage string
		units       map[string]neutral.Decimal
		unread      string // the amount named in Unread; "" for none
		value       string
	}{
		{"unknown members", `{"duration":5,"output_video_duration":5,"video_count":1,"SR":"720","size":{"w":1}}`,
			map[string]neutral.Decimal{"video_out_seconds": "5", "videos_out": "1"}, "", ""},
		// output_video_duration read: video_duration (the older field) is not read in its place
		{"both durations", `{"output_video_duration":5,"video_duration":10,"video_count":1}`,
			map[string]neutral.Decimal{"video_out_seconds": "5", "videos_out": "1"}, "", ""},
		{"duration fraction", `{"video_duration":10.23,"fps":25}`,
			map[string]neutral.Decimal{"video_out_seconds": "10.23"}, "", ""},
		{"output string", `{"output_video_duration":"5","video_duration":4,"video_count":1}`,
			map[string]neutral.Decimal{"videos_out": "1"}, "output_video_duration", `"5"`},
		{"older field negative", `{"video_duration":-5,"input_video_duration":3}`,
			map[string]neutral.Decimal{"video_in_seconds": "3"}, "video_duration", `-5`},
		{"count object", `{"output_video_duration":5.5,"video_count":{"n":1}}`,
			map[string]neutral.Decimal{"video_out_seconds": "5.5"}, "video_count", `{"n":1}`},
		{"count fraction", `{"output_video_duration":5,"video_count":1.0}`,
			map[string]neutral.Decimal{"video_out_seconds": "5"}, "video_count", `1.0`},
	} {
		body := []byte(`{"request_id":"r","output":{"task_id":"t","task_status":"SUCCEEDED","video_url":"https://example.com/v.mp4"},"usage":` + c.usage + `}`)
		alone, err := DecodeVideoUsage(name, []byte(c.usage))
		if err != nil {
			t.Fatalf("%s: DecodeVideoUsage: %v", c.name, err)
		}
		j, err := Decode(name, body, Hooks{})
		if err != nil {
			t.Fatalf("%s: Decode: %v", c.name, err)
		}
		for path, u := range map[string]*neutral.Usage{"DecodeVideoUsage": alone, "Decode": j.Usage} {
			if len(u.Units) != len(c.units) {
				t.Errorf("%s: %s: Units %v, want %v", c.name, path, u.Units, c.units)
			}
			for k, v := range c.units {
				if u.Units[k] != v {
					t.Errorf("%s: %s: Units %v, want %v", c.name, path, u.Units, c.units)
				}
			}
			switch {
			case c.unread == "" && len(u.Unread) != 0:
				t.Errorf("%s: %s: Unread %v", c.name, path, u.Unread)
			case c.unread != "" && (len(u.Unread) != 1 || u.Unread[0].Name != c.unread || string(u.Unread[0].Value) != c.value):
				t.Errorf("%s: %s: Unread %v, want %s %s", c.name, path, u.Unread, c.unread, c.value)
			case c.unread != "" && (u.Unread[0].Count != neutral.CountIn(neutral.UsageUnits, meters[c.unread]) || u.States(u.Unread[0].Count)):
				t.Errorf("%s: %s: Unread %v stands for no unit left out", c.name, path, u.Unread)
			}
			if mark := u.Extra.Of(name)["@out_field"]; (mark != nil) != (c.units["video_out_seconds"] != "" && !strings.Contains(c.usage, "output_video_duration")) {
				t.Errorf("%s: %s: out_field mark %s", c.name, path, mark)
			}
		}
		if _, ok := c.units["video_out_seconds"]; !ok && j.Videos[0].Seconds != nil {
			t.Errorf("%s: Seconds %v from an unread duration", c.name, *j.Videos[0].Seconds)
		}
		w := Encode(name, j, Hooks{})
		if c.unread != "" && !bytes.Contains(w, []byte(`"`+c.unread+`":`+c.value)) {
			t.Errorf("%s: the unread amount not written back as it came: %s", c.name, w)
		}
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := []byte(`{"request_id":"r","output":{"task_id":"t","task_status":"RUNNING"},"usage":` + usage + `}`)
		if _, err := Decode(name, body, Hooks{}); err == nil {
			t.Errorf("usage %s: read", usage)
		}
		if _, err := DecodeVideoUsage(name, []byte(usage)); err == nil {
			t.Errorf("usage %s: read on its own", usage)
		}
	}
}

// BenchmarkUsage reads a video task's usage object on its own (DecodeVideoUsage).
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"duration":5,"output_video_duration":5,"input_video_duration":3,"video_count":1,"SR":720,"ratio":"16:9"}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := DecodeVideoUsage("dashscope.test", raw); err != nil {
			b.Fatal(err)
		}
	}
}
