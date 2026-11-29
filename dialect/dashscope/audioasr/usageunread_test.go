package audioasr

import (
	"bytes"
	"fmt"
	"github.com/Bowl42/modelwire/dialect"
	"net/http"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadCounts are the counts the unread members stand for, by name.
var unreadCounts = map[string]neutral.UsageCount{
	"duration":      neutral.CountIn(neutral.UsageUnits, "audio_in_duration"),
	"input_tokens":  neutral.CountOf(neutral.UsageInputTokens),
	"output_tokens": neutral.CountOf(neutral.UsageOutputTokens),
}

// counts is what a usage states, read: its counts, Reported, Units and the names of its unread counts.
func counts(u *neutral.Usage) string {
	if u == nil {
		return "none"
	}
	var unread []string
	for _, c := range u.Unread {
		unread = append(unread, c.Name+"="+string(c.Value))
	}
	slices.Sort(unread)
	return fmt.Sprintf("in=%d out=%d reported=%v units=%v unread=%v", u.InputTokens, u.OutputTokens, u.Reported, u.Units, unread)
}

// readUsage reads a usage object every way the package reads one: on its own (DecodeUsage), in an answer
// (DecodeResponse), in a stream (the event decoder), in a passthrough body (ScanBody) and event
// (ScanEvent). It returns each path's usage, or its error where the usage could not be read at all.
func readUsage(t *testing.T, usage string) map[string]string {
	t.Helper()
	got := map[string]string{}
	put := func(path string, u *neutral.Usage, err error) {
		if err != nil {
			got[path] = "error"
			return
		}
		got[path] = counts(u)
		for _, c := range u.Unread {
			if want, ok := unreadCounts[c.Name]; !ok || c.Count != want || u.States(c.Count) {
				t.Errorf("%s: %s stands for %+v (stated %v)", path, c.Name, c.Count, u.States(c.Count))
			}
		}
	}
	c := codec{}
	u, _, err := c.DecodeUsage([]byte(usage))
	put("DecodeUsage", u, err)

	body := bytes.Replace(read(t, "response.json"), []byte("{\n        \"duration\": 4\n    }"), []byte(usage), 1)
	r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err == nil {
		u = r.Usage
		// an unread count is written again as it came, never as 0
		w, err := c.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if back, _ := jsonscan.Find(w.Body, "usage"); !wirejson.Equal(back, []byte(usage)) {
			t.Errorf("%s written again as %s", usage, back)
		}
	}
	put("DecodeResponse", u, err)

	stream := bytes.Replace(read(t, "stream_partial.txt"), []byte(`"usage":{"duration":4}`), []byte(`"usage":`+usage), 1)
	es, err := decode(t, stream)
	u = nil
	for _, e := range es {
		if e.Usage != nil {
			u = e.Usage
		}
	}
	put("stream", u, err)

	bs, err := c.ScanBody(body)
	if err == nil {
		err = bs.UsageErr
	}
	put("ScanBody", bs.Usage, err)

	lines := bytes.Split(stream, []byte("\n"))
	var data []byte
	for _, l := range lines {
		if bytes.HasPrefix(l, []byte("data:")) {
			data = l[len("data:"):]
		}
	}
	var sc wire.Scan
	if err := c.ScanEvent(wire.RawEvent{Name: "result", Data: data}, nil, &sc); err != nil {
		t.Fatal(err)
	}
	if sc.Usage != nil && (len(sc.Usage.Unread) > 0) != (sc.UsageCountErr != nil) {
		t.Errorf("%s: event UsageCountErr %v, unread %v", usage, sc.UsageCountErr, sc.Usage.Unread)
	}
	put("ScanEvent", sc.Usage, sc.UsageErr)
	if len(got) != 5 {
		t.Fatalf("%d paths", len(got))
	}
	return got
}

// TestUsageUnread: members the usage reader does not know never make usage unreadable; a known count
// (or the audio's length) that is none is left out and named in Unread, the others read, alike on every
// path; only a usage that is not an object is unreadable.
func TestUsageUnread(t *testing.T) {
	const both = neutral.UsageInputTokens | neutral.UsageOutputTokens
	for _, tc := range []struct {
		name, usage, want string
	}{
		{"unknown members", `{"duration":4,"input_tokens":5,"output_tokens":2,"foo":"bar","total_tokens":{"x":"y"},"input_tokens_details":{"text_tokens":"q"}}`,
			fmt.Sprintf("in=5 out=2 reported=%v units=map[audio_in_duration:4] unread=[]", both)},
		{"duration string", `{"duration":"800","input_tokens":5,"output_tokens":2}`,
			fmt.Sprintf(`in=5 out=2 reported=%v units=map[] unread=[duration="800"]`, both)},
		{"duration negative", `{"duration":-4,"input_tokens":5}`,
			fmt.Sprintf(`in=5 out=0 reported=%v units=map[] unread=[duration=-4]`, neutral.UsageInputTokens)},
		{"tokens fraction", `{"duration":4,"input_tokens":1.5,"output_tokens":2}`,
			fmt.Sprintf(`in=0 out=2 reported=%v units=map[audio_in_duration:4] unread=[input_tokens=1.5]`, neutral.UsageOutputTokens)},
		{"tokens negative", `{"duration":4,"input_tokens":5,"output_tokens":-2}`,
			fmt.Sprintf(`in=5 out=0 reported=%v units=map[audio_in_duration:4] unread=[output_tokens=-2]`, neutral.UsageInputTokens)},
		{"seconds fraction", `{"duration":5.0}`, `in=0 out=0 reported=0 units=map[] unread=[duration=5.0]`},
	} {
		for path, got := range readUsage(t, tc.usage) {
			if got != tc.want {
				t.Errorf("%s, %s: %s, want %s", tc.name, path, got, tc.want)
			}
		}
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		for path, got := range readUsage(t, usage) {
			if got != "error" {
				t.Errorf("usage %s, %s: %s, want unreadable", usage, path, got)
			}
		}
	}
}

// TestUsageNoRequiredMember: the dialect's documentation marks no usage member required, so the
// samples written again raise no usage_unstated, nor does a usage of another dialect that states few
// counts (some unread): what it does not state is left out, never written as 0.
func TestUsageNoRequiredMember(t *testing.T) {
	for _, file := range []string{"response.json"} {
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: read(t, file)})
		if err != nil {
			t.Fatal(file, err)
		}
		if _, issues, err := AudioASR.EncodeResponse(http.Header{}, r); err != nil || len(issues) > 0 {
			t.Errorf("%s: %v %v", file, issues, err)
		}
		u := &neutral.Usage{OutputTokens: 4, Reported: neutral.UsageOutputTokens}
		u.AddUnread("usage.input_tokens", []byte(`"9"`), neutral.CountOf(neutral.UsageInputTokens))
		r.Usage = u
		body, issues, err := AudioASR.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss("usage_unread"))
		if err != nil {
			t.Fatal(file, err)
		}
		for _, is := range issues {
			if is.Code == wire.LossUsageUnstated {
				t.Errorf("%s: %+v", file, is)
			}
		}
		if back, _ := jsonscan.Find(body, "usage"); bytes.Contains(back, []byte(":0")) {
			t.Errorf("%s: usage written as %s", file, back)
		}
	}
}
