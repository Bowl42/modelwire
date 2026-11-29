package filetranscription

import (
	"bytes"
	"encoding/json"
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

// readUsage reads a usage object every way the package reads one: on its own (DecodeUsage), in a task
// answer (DecodeResponse, which writes it again as it came) and in a passthrough body (ScanBody). It
// returns each path's counts, "error" where the usage could not be read at all.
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

	var top map[string]json.RawMessage
	if err := json.Unmarshal(read(t, "poll.json"), &top); err != nil {
		t.Fatal(err)
	}
	top["usage"] = json.RawMessage(usage)
	body, _ := json.Marshal(top)
	r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
	u = nil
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

	bs, err := c.ScanBody(body)
	if err == nil {
		err = bs.UsageErr
	}
	put("ScanBody", bs.Usage, err)
	if len(got) != 3 {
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
		{"unknown members", `{"duration":3,"input_tokens":5,"output_tokens":2,"foo":"bar","x":{"y":"z"},"input_tokens_details":{"text_tokens":"q"}}`,
			fmt.Sprintf("in=5 out=2 reported=%v units=map[audio_in_duration:3] unread=[]", both)},
		{"length string", `{"duration":"800","input_tokens":5,"output_tokens":2}`,
			fmt.Sprintf(`in=5 out=2 reported=%v units=map[] unread=[duration="800"]`, both)},
		{"length negative", `{"duration":-3}`, `in=0 out=0 reported=0 units=map[] unread=[duration=-3]`},
		{"tokens fraction", `{"duration":3,"input_tokens":1.5,"output_tokens":2}`,
			fmt.Sprintf(`in=0 out=2 reported=%v units=map[audio_in_duration:3] unread=[input_tokens=1.5]`, neutral.UsageOutputTokens)},
		{"seconds fraction", `{"duration":2.5}`, `in=0 out=0 reported=0 units=map[audio_in_duration:2.5] unread=[]`},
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

// TestResultFileLengthUnread: an audio length in the result file that is no count of milliseconds is
// left out (Seconds nil, never 0) and named in the Unread of a usage holding only it; the file is read
// whole all the same.
func TestResultFileLengthUnread(t *testing.T) {
	body := read(t, "result.json")
	const member = `"original_duration_in_milliseconds":3834`
	for _, v := range []string{`"3834"`, `3834.5`, `-1`, `{}`, `null`} {
		b := bytes.Replace(body, []byte(member), []byte(`"original_duration_in_milliseconds":`+v), 1)
		r, err := codec{}.ReadResultFile(bytes.NewReader(b), http.Header{}, wire.BodyLimits{})
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if r.Seconds != nil || len(r.Segments) != 1 {
			t.Errorf("%s: %+v", v, r)
		}
		want := `in=0 out=0 reported=0 units=map[] unread=[properties.original_duration_in_milliseconds=` + v + `]`
		if v == "null" {
			want = "none"
		}
		if got := counts(r.Usage); got != want {
			t.Errorf("%s: %s, want %s", v, got, want)
		}
		if r.Usage != nil && r.Usage.Unread[0].Count != neutral.CountIn(neutral.UsageUnits, "audio_in_duration") {
			t.Errorf("%s stands for %+v", v, r.Usage.Unread[0].Count)
		}
	}
}

// TestUsageNoRequiredMember: the dialect's documentation marks no usage member required, so the
// samples written again raise no usage_unstated, nor does a usage of another dialect that states few
// counts (some unread): what it does not state is left out, never written as 0.
func TestUsageNoRequiredMember(t *testing.T) {
	for _, file := range []string{"submit.json", "poll.json", "poll_failed.json"} {
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: read(t, file)})
		if err != nil {
			t.Fatal(file, err)
		}
		if _, issues, err := FileTranscription.EncodeResponse(http.Header{}, r); err != nil || len(issues) > 0 {
			t.Errorf("%s: %v %v", file, issues, err)
		}
		u := &neutral.Usage{OutputTokens: 4, Reported: neutral.UsageOutputTokens}
		u.AddUnread("usage.input_tokens", []byte(`"9"`), neutral.CountOf(neutral.UsageInputTokens))
		r.Usage = u
		body, issues, err := FileTranscription.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss("usage_unread"))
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
