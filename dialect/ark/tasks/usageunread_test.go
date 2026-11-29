package tasks

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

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

// A count of the usage written as none (a string, a fraction, a negative number) is left out and named in
// Unread, the others read, the same by the usage object alone and the poll's answer; written again it is
// as it came. Members the codec does not read as counts never make one.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, usage string
		in          int
		video       string // Units["video_tokens"]
		tools       map[string]int
		unread      []string
	}{
		{"unknown members", `{"prompt_tokens":3,"completion_tokens":108900,"total_tokens":108903,"foo":"bar","bar":{"x":1},"tool_usage":{"web_search":1}}`, 3, "108900", map[string]int{"web_search": 1}, nil},
		{"completion a string", `{"prompt_tokens":3,"completion_tokens":"800","total_tokens":803}`, 3, "", nil, []string{"completion_tokens"}},
		{"completion a fraction", `{"completion_tokens":800.5,"total_tokens":800}`, 0, "", nil, []string{"completion_tokens"}},
		{"prompt negative", `{"prompt_tokens":-3,"completion_tokens":800,"total_tokens":797}`, 0, "800", nil, []string{"prompt_tokens"}},
		{"a tool's count a fraction", `{"completion_tokens":800,"tool_usage":{"web_search":1.5}}`, 0, "800", map[string]int{}, []string{"tool_usage.web_search"}},
		{"total negative", `{"completion_tokens":800,"total_tokens":-1}`, 0, "800", nil, nil},
	} {
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Fatalf("%s: %s: no usage", c.name, path)
			}
			if got := unreadNames(u); !slices.Equal(got, c.unread) {
				t.Errorf("%s: %s: Unread %v, want %v", c.name, path, got, c.unread)
			}
			if u.InputTokens != c.in || string(u.Units["video_tokens"]) != c.video || u.Reported.Has(neutral.UsageInputTokens) != (c.in != 0) {
				t.Errorf("%s: %s: %d %q %v", c.name, path, u.InputTokens, u.Units["video_tokens"], u.Reported)
			}
			if c.tools != nil && !maps.Equal(u.ToolUses, c.tools) {
				t.Errorf("%s: %s: tools %v", c.name, path, u.ToolUses)
			}
		}
		rep, err := Tasks.DecodeUsage([]byte(c.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", c.name, err)
		}
		check("usage", &rep.Usage)
		body := fmt.Appendf(nil, `{"id":"cgt-1","model":"m","status":"succeeded","content":{"video_url":"u"},"usage":%s,"created_at":1,"updated_at":2}`, c.usage)
		j, err := Tasks.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		check("response", j.Usage)
		out, _, err := Tasks.EncodeResponse(http.Header{}, j)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range j.Usage.Unread {
			if !bytes.Contains(out, fmt.Appendf(nil, `"%s":%s`, x.Name[strings.LastIndexByte(x.Name, '.')+1:], x.Value)) {
				t.Errorf("%s: encoded %s", c.name, out)
			}
		}
		if strings.Contains(c.name, "total") && !bytes.Contains(out, []byte(`"total_tokens":-1`)) {
			t.Errorf("%s: encoded %s", c.name, out)
		}
	}
}

// A usage that is not an object cannot be read at all: the answer is refused, as before.
func TestUsageNotObject(t *testing.T) {
	for _, u := range []string{`"x"`, `[1]`} {
		body := fmt.Appendf(nil, `{"id":"cgt-1","model":"m","status":"succeeded","usage":%s}`, u)
		if _, err := Tasks.DecodeResponse(http.Header{}, body); err == nil {
			t.Errorf("%s: decoded", u)
		}
		if _, err := Tasks.DecodeUsage([]byte(u)); err == nil {
			t.Errorf("%s: DecodeUsage read it", u)
		}
	}
}

// Each unread count stands for the count of the usage it is; another dialect's usage is written with
// the counts it states only: an unread, unstated or negative count is left out (never 0), and no total is
// made where any count is unread or a summand unstated.
func TestWriteUsageForeign(t *testing.T) {
	rep, err := Tasks.DecodeUsage([]byte(`{"prompt_tokens":"3","completion_tokens":5.0}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range rep.Usage.Unread {
		if want := map[string]neutral.UsageCount{"prompt_tokens": neutral.CountOf(neutral.UsageInputTokens),
			"completion_tokens": neutral.CountIn(neutral.UsageUnits, "video_tokens")}[x.Name]; x.Count != want {
			t.Errorf("%s: %+v", x.Name, x.Count)
		}
	}
	if len(rep.Usage.Unread) != 2 {
		t.Errorf("Unread %v", rep.Usage.Unread)
	}
	unread := []neutral.UnreadCount{{Name: "x", Value: []byte(`"3"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}
	for _, c := range []struct {
		name string
		u    neutral.Usage
		want string
	}{
		{"video tokens", neutral.Usage{Units: map[string]neutral.Decimal{"video_tokens": "100"}}, `{"completion_tokens":100,"total_tokens":100}`},
		{"output tokens", neutral.Usage{InputTokens: 2, OutputTokens: 100, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"prompt_tokens":2,"completion_tokens":100,"total_tokens":102}`},
		{"none stated", neutral.Usage{}, `{}`},
		{"input unread", neutral.Usage{OutputTokens: 100, Unread: unread, Reported: neutral.UsageOutputTokens}, `{"completion_tokens":100}`},
		{"negative", neutral.Usage{InputTokens: -2, OutputTokens: 100, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}, `{"completion_tokens":100}`},
		{"fractional unit", neutral.Usage{OutputTokens: 7, Units: map[string]neutral.Decimal{"video_tokens": "1.5"}, Reported: neutral.UsageOutputTokens}, `{}`},
	} {
		if got := string(writeUsage(&c.u)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
