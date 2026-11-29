package videos

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadNames is the names of a usage's unread counts.
func unreadNames(u *neutral.Usage) []string {
	var s []string
	for _, c := range u.Unread {
		s = append(s, c.Name)
	}
	return s
}

// The video's duration is the video_out_seconds billed: one that is no number of seconds (a string, a
// negative number) is left out (Seconds nil, no unit) and named in Unread, on a usage of its own where
// the answer has none, the usage's counts read all the same; written again it is as it came.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, video, usage string // usage "" for none
		seconds            string // Units["video_out_seconds"]
		in                 int
		unread             []string
	}{
		{"read", `{"url":"u","duration":6,"respect_moderation":true}`, "", "6", 0, nil},
		{"duration a string", `{"url":"u","duration":"6"}`, "", "", 0, []string{"video.duration"}},
		{"duration negative", `{"url":"u","duration":-6}`, "", "", 0, []string{"video.duration"}},
		{"with a usage", `{"url":"u","duration":"6"}`, `{"input_tokens":5,"foo":"bar"}`, "", 5, []string{"video.duration"}},
		{"a count of the usage a string", `{"url":"u","duration":6}`, `{"input_tokens":"5"}`, "6", 0, []string{"input_tokens"}},
	} {
		usage := ""
		if c.usage != "" {
			usage = `,"usage":` + c.usage
		}
		body := fmt.Appendf(nil, `{"status":"done","video":%s,"model":"grok-imagine-video"%s}`, c.video, usage)
		j, err := Videos.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		u := j.Usage
		if u == nil {
			t.Fatalf("%s: no usage", c.name)
		}
		if got := unreadNames(u); !slices.Equal(got, c.unread) {
			t.Errorf("%s: Unread %v, want %v", c.name, got, c.unread)
		}
		if string(u.Units["video_out_seconds"]) != c.seconds || u.InputTokens != c.in || (j.Videos[0].Seconds != nil) != (c.seconds != "") {
			t.Errorf("%s: %+v %v", c.name, u, j.Videos[0].Seconds)
		}
		out, _, err := Videos.EncodeResponse(http.Header{}, j)
		if err != nil {
			t.Fatal(err)
		}
		if d, _ := jsonscan.Find([]byte(c.video), "duration"); !bytes.Contains(out, append([]byte(`"duration":`), d...)) {
			t.Errorf("%s: encoded %s", c.name, out)
		}
		if c.usage == "" && bytes.Contains(out, []byte(`"usage"`)) {
			t.Errorf("%s: encoded a usage: %s", c.name, out)
		}
	}
}
