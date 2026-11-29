package qwenasr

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
	"seconds":       neutral.CountIn(neutral.UsageUnits, "audio_in_duration"),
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

// lastUsage is the usage object of the stream's last event, which ends it.
const lastUsage = `"usage":{"input_tokens_details":{"text_tokens":0},"output_tokens_details":{"text_tokens":6},"seconds":1}`

// readUsage reads a usage object every way the package reads one: on its own (DecodeUsage), in an answer
// (DecodeResponse, which writes it again as it came), in a stream (the event decoder), in a passthrough
// body (ScanBody) and event (ScanEvent). It returns each path's counts, "error" where the usage could not
// be read at all.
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
	u, _, err := c().DecodeUsage([]byte(usage))
	put("DecodeUsage", u, err)

	var top map[string]json.RawMessage
	if err := json.Unmarshal(read(t, "response.json"), &top); err != nil {
		t.Fatal(err)
	}
	top["usage"] = json.RawMessage(usage)
	body, _ := json.Marshal(top)
	r, err := c().DecodeResponse(&wire.Response{Status: 200, Body: body})
	u = nil
	if err == nil {
		u = r.Usage
		// an unread count is written again as it came, never as 0
		w, err := c().EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if back, _ := jsonscan.Find(w.Body, "usage"); !wirejson.Equal(back, []byte(usage)) {
			t.Errorf("%s written again as %s", usage, back)
		}
	}
	put("DecodeResponse", u, err)

	stream := read(t, "stream.txt")
	i := bytes.LastIndex(stream, []byte(lastUsage))
	stream = append(append(append([]byte(nil), stream[:i]...), `"usage":`+usage...), stream[i+len(lastUsage):]...)
	es, err := decode(t, stream, wire.StreamContext{Request: &neutral.TranscriptionRequest{Model: "qwen3-asr-flash"}})
	u = nil
	for _, e := range es {
		if e.Usage != nil {
			u = e.Usage
		}
	}
	put("stream", u, err)

	bs, err := c().ScanBody(body)
	if err == nil {
		err = bs.UsageErr
	}
	put("ScanBody", bs.Usage, err)

	var data []byte
	for _, l := range bytes.Split(stream, []byte("\n")) {
		if bytes.HasPrefix(l, []byte("data:")) {
			data = l[len("data:"):]
		}
	}
	var sc wire.Scan
	if err := c().ScanEvent(wire.RawEvent{Name: "result", Data: data}, nil, &sc); err != nil {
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
		{"unknown members", `{"seconds":1,"input_tokens":5,"output_tokens":2,"foo":"bar","x":{"y":"z"},"input_tokens_details":{"text_tokens":"q"},"output_tokens_details":{"audio_tokens":1.5}}`,
			fmt.Sprintf("in=5 out=2 reported=%v units=map[audio_in_duration:1] unread=[]", both)},
		{"seconds string", `{"seconds":"800","input_tokens":5,"output_tokens":2}`,
			fmt.Sprintf(`in=5 out=2 reported=%v units=map[] unread=[seconds="800"]`, both)},
		{"seconds negative", `{"seconds":-1,"output_tokens":2}`,
			fmt.Sprintf(`in=0 out=2 reported=%v units=map[] unread=[seconds=-1]`, neutral.UsageOutputTokens)},
		{"tokens fraction", `{"seconds":1,"input_tokens":1.5,"output_tokens":2}`,
			fmt.Sprintf(`in=0 out=2 reported=%v units=map[audio_in_duration:1] unread=[input_tokens=1.5]`, neutral.UsageOutputTokens)},
		{"tokens string", `{"seconds":1,"input_tokens":5,"output_tokens":"2"}`,
			fmt.Sprintf(`in=5 out=0 reported=%v units=map[audio_in_duration:1] unread=[output_tokens="2"]`, neutral.UsageInputTokens)},
		{"seconds fraction", `{"seconds":5.0}`, `in=0 out=0 reported=0 units=map[] unread=[seconds=5.0]`},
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
		if _, issues, err := QwenASR.EncodeResponse(http.Header{}, r); err != nil || len(issues) > 0 {
			t.Errorf("%s: %v %v", file, issues, err)
		}
		u := &neutral.Usage{OutputTokens: 4, Reported: neutral.UsageOutputTokens}
		u.AddUnread("usage.input_tokens", []byte(`"9"`), neutral.CountOf(neutral.UsageInputTokens))
		r.Usage = u
		body, issues, err := QwenASR.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss("usage_unread"))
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
