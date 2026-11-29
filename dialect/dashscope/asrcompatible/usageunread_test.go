package asrcompatible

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

// benchUsage is the usage object of a recognition answer.
const benchUsage = `{"prompt_tokens":120,"completion_tokens":30,"total_tokens":150,"prompt_tokens_details":{"audio_tokens":110,"text_tokens":10},"completion_tokens_details":{"text_tokens":30},"seconds":9}`

// BenchmarkUsage reads a usage object as the decoders (keeping its other members) and the passthrough do.
func BenchmarkUsage(b *testing.B) {
	raw := []byte(benchUsage)
	for _, keep := range []bool{true, false} {
		name := "scan"
		if keep {
			name = "decode"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := decodeUsage(raw, keep); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// unreadCounts are the counts the unread members stand for, by name.
var unreadCounts = map[string]neutral.UsageCount{
	"seconds":                               neutral.CountIn(neutral.UsageUnits, "audio_in_duration"),
	"prompt_tokens":                         neutral.CountOf(neutral.UsageInputTokens),
	"completion_tokens":                     neutral.CountOf(neutral.UsageOutputTokens),
	"prompt_tokens_details.audio_tokens":    neutral.CountIn(neutral.UsageInputByModality, "audio"),
	"prompt_tokens_details.text_tokens":     neutral.CountIn(neutral.UsageInputByModality, "text"),
	"completion_tokens_details.text_tokens": neutral.CountIn(neutral.UsageOutputByModality, "text"),
	"prompt_tokens_details":                 {},
	"completion_tokens_details":             {},
}

// counts is what a usage states, read: its counts, Reported, modalities, Units and the names of its
// unread counts.
func counts(u *neutral.Usage) string {
	if u == nil {
		return "none"
	}
	var unread []string
	for _, c := range u.Unread {
		unread = append(unread, c.Name+"="+string(c.Value))
	}
	slices.Sort(unread)
	return fmt.Sprintf("in=%d out=%d reported=%v in_by=%v out_by=%v units=%v unread=%v", u.InputTokens, u.OutputTokens,
		u.Reported, u.InputByModality, u.OutputByModality, u.Units, unread)
}

// readUsage reads a usage object every way the package reads one: on its own (DecodeUsage), in an answer
// (DecodeResponse, which writes it again as it came), in a stream's usage chunk (the event decoder), in
// a passthrough body (ScanBody) and event (ScanEvent). It returns each path's counts, "error" where the
// usage could not be read at all.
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
	if err := json.Unmarshal(testdata(t, "response.json"), &top); err != nil {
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

	chunk := []byte(`{"model":"qwen3-asr-flash","id":"chatcmpl-1","choices":[],"created":1767685989,"object":"chat.completion.chunk","usage":` + usage + `}`)
	stream := testdata(t, "stream.txt")
	i := bytes.Index(stream, []byte("data: [DONE]"))
	stream = append(append(append(append([]byte(nil), stream[:i]...), "data: "...), chunk...), append([]byte("\n\n"), stream[i:]...)...)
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

	var sc wire.Scan
	if err := c.ScanEvent(wire.RawEvent{Data: chunk}, nil, &sc); err != nil {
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
		{"unknown members", `{"prompt_tokens":42,"completion_tokens":12,"seconds":1,"total_tokens":"x","foo":{"a":"b"},"prompt_tokens_details":{"audio_tokens":42,"cached_tokens":"y","image_tokens":{"n":1}},"completion_tokens_details":{"text_tokens":12,"reasoning_tokens":"z"}}`,
			fmt.Sprintf("in=42 out=12 reported=%v in_by=map[audio:42] out_by=map[text:12] units=map[audio_in_duration:1] unread=[]", both)},
		{"seconds string", `{"prompt_tokens":42,"completion_tokens":12,"seconds":"800"}`,
			fmt.Sprintf(`in=42 out=12 reported=%v in_by=map[] out_by=map[] units=map[] unread=[seconds="800"]`, both)},
		{"prompt fraction", `{"prompt_tokens":4.5,"completion_tokens":12,"seconds":1}`,
			fmt.Sprintf(`in=0 out=12 reported=%v in_by=map[] out_by=map[] units=map[audio_in_duration:1] unread=[prompt_tokens=4.5]`, neutral.UsageOutputTokens)},
		{"completion negative", `{"prompt_tokens":42,"completion_tokens":-1}`,
			fmt.Sprintf(`in=42 out=0 reported=%v in_by=map[] out_by=map[] units=map[] unread=[completion_tokens=-1]`, neutral.UsageInputTokens)},
		{"details count", `{"prompt_tokens":42,"completion_tokens":12,"prompt_tokens_details":{"audio_tokens":42,"text_tokens":"0","other":1}}`,
			fmt.Sprintf(`in=42 out=12 reported=%v in_by=map[audio:42] out_by=map[] units=map[] unread=[prompt_tokens_details.text_tokens="0"]`, both)},
		{"details not an object", `{"prompt_tokens":42,"completion_tokens":12,"completion_tokens_details":"x"}`,
			fmt.Sprintf(`in=42 out=12 reported=%v in_by=map[] out_by=map[] units=map[] unread=[completion_tokens_details="x"]`, both)},
		{"seconds fraction", `{"seconds":5.0}`, `in=0 out=0 reported=0 in_by=map[] out_by=map[] units=map[] unread=[seconds=5.0]`},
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

// TestAppendUsageUnstated: a usage of another dialect is written with the counts it states only: an
// unread count, or a zero one not reported, is no member (never 0), and no total is made up.
func TestAppendUsageUnstated(t *testing.T) {
	u := &neutral.Usage{OutputTokens: 3, Reported: neutral.UsageOutputTokens, InputByModality: map[string]int{"text": 2}}
	u.AddUnread("usage.input_tokens", []byte(`"7"`), neutral.CountOf(neutral.UsageInputTokens))
	u.AddUnread("usage.audio", []byte(`1.5`), neutral.CountIn(neutral.UsageInputByModality, "audio"))
	u.AddUnread("usage.seconds", []byte(`-1`), neutral.CountIn(neutral.UsageUnits, "audio_in_duration"))
	if got := appendUsage(nil, u); !wirejson.Equal(got, []byte(`{"completion_tokens":3,"prompt_tokens_details":{"text_tokens":2}}`)) {
		t.Errorf("written as %s", got)
	}
}

// TestUsageNoRequiredMember: the dialect's documentation marks no usage member required, so the
// samples written again raise no usage_unstated, nor does a usage of another dialect that states few
// counts (some unread): what it does not state is left out, never written as 0.
func TestUsageNoRequiredMember(t *testing.T) {
	for _, file := range []string{"response.json"} {
		r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Body: testdata(t, file)})
		if err != nil {
			t.Fatal(file, err)
		}
		if _, issues, err := ASRCompatible.EncodeResponse(http.Header{}, r); err != nil || len(issues) > 0 {
			t.Errorf("%s: %v %v", file, issues, err)
		}
		u := &neutral.Usage{OutputTokens: 4, Reported: neutral.UsageOutputTokens}
		u.AddUnread("usage.input_tokens", []byte(`"9"`), neutral.CountOf(neutral.UsageInputTokens))
		r.Usage = u
		body, issues, err := ASRCompatible.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss("usage_unread"))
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
