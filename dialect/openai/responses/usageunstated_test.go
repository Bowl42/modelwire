package responses

import (
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unstatedPaths are the paths of the usage_unstated issues of an encoding.
func unstatedPaths(is []dialect.Issue) []string {
	var out []string
	for _, i := range is {
		if i.Code == wire.LossUsageUnstated {
			out = append(out, i.Path)
		}
	}
	slices.Sort(out)
	return out
}

// TestUsageUnstated: a usage of another dialect that does not state a member ResponseUsage requires is
// refused (usage_unstated, the member's path); allowed, the member is left out, never written as 0, nor
// a total made of a count not stated. Counts are written by States: an input the usage could not read is
// not written as the cache counts it holds.
func TestUsageUnstated(t *testing.T) {
	in, out := neutral.CountOf(neutral.UsageInputTokens), neutral.CountOf(neutral.UsageOutputTokens)
	for _, c := range []struct {
		name   string
		u      *neutral.Usage
		paths  []string
		absent []string
		has    []string
	}{
		{"input unread, cache read", &neutral.Usage{InputTokens: 40, CacheReadTokens: 40, InputSplit: true, OutputTokens: 5,
			Reported: neutral.UsageCacheReadTokens | neutral.UsageOutputTokens,
			Unread:   []neutral.UnreadCount{{Name: "input_tokens", Value: []byte(`"x"`), Count: in}}},
			[]string{"usage.input_tokens", "usage.output_tokens_details", "usage.total_tokens"},
			[]string{`"input_tokens"`, `"total_tokens"`, "40,", `"x"`}, []string{`"cached_tokens":40`, `"output_tokens":5`}},
		{"output unread", &neutral.Usage{InputTokens: 7, Reported: neutral.UsageInputTokens,
			Unread: []neutral.UnreadCount{{Name: "output_tokens", Value: []byte(`"x"`), Count: out}}},
			[]string{"usage.input_tokens_details", "usage.output_tokens", "usage.output_tokens_details", "usage.total_tokens"},
			[]string{`"output_tokens"`, `"total_tokens"`, ":0"}, []string{`"input_tokens":7`}},
		{"nothing stated", &neutral.Usage{},
			[]string{"usage.input_tokens", "usage.input_tokens_details", "usage.output_tokens", "usage.output_tokens_details", "usage.total_tokens"},
			[]string{":0"}, nil},
		{"details count unstated", &neutral.Usage{InputTokens: 9, OutputTokens: 3, ReasoningTokens: 1, CacheWriteTokens: map[string]int{"": 2},
			Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens},
			[]string{"usage.input_tokens_details.cached_tokens"},
			[]string{`"cached_tokens"`}, []string{`"total_tokens":12`, `"reasoning_tokens":1`, `"cache_write_tokens":2`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &neutral.Response{ID: "resp_1", Model: "m", StopReason: neutral.StopEnd, Usage: c.u,
				Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}
			_, _, err := Responses.EncodeResponse(http.Header{}, r)
			var ie *dialect.IssueError
			if !errors.As(err, &ie) || !slices.Equal(unstatedPaths(ie.Issues), c.paths) {
				t.Fatalf("refused %v, want usage_unstated at %v", err, c.paths)
			}
			body, issues, err := Responses.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated, "usage_unread"))
			if err != nil || !slices.Equal(unstatedPaths(issues), c.paths) {
				t.Fatalf("allowed: %v, issues %v", err, unstatedPaths(issues))
			}
			usage := string(body[strings.Index(string(body), `"usage":`):])
			for _, a := range c.absent {
				if strings.Contains(usage, a) {
					t.Errorf("%s has %s", usage, a)
				}
			}
			for _, h := range c.has {
				if !strings.Contains(usage, h) {
					t.Errorf("%s has no %s", usage, h)
				}
			}
		})
	}
}

// TestUsageUnstatedSamples: the API's own answers (Origin) written again raise no usage_unstated: they
// state their members, carry them as they came, or left them out themselves (a compatible API's answer
// without the details or the total, which is written as the sum of the counts it states; an empty
// details object stays out).
func TestUsageUnstatedSamples(t *testing.T) {
	bodies := map[string][]byte{
		"compatible": []byte(`{"id":"resp_1","object":"response","status":"completed","model":"m","output":[],` +
			`"usage":{"input_tokens":3,"output_tokens":2}}`),
		"null counts": []byte(`{"id":"resp_1","object":"response","status":"completed","model":"m","output":[],` +
			`"usage":{"input_tokens":3,"input_tokens_details":{"cached_tokens":null},"output_tokens":2,"output_tokens_details":{},"total_tokens":null}}`),
		"unread": []byte(`{"id":"resp_1","object":"response","status":"completed","model":"m","output":[],` +
			`"usage":{"input_tokens":"3","input_tokens_details":"x","output_tokens":2,"output_tokens_details":{"reasoning_tokens":1.5},"total_tokens":5}}`),
	}
	for _, f := range []string{"response.json", "response_web_search.json"} {
		b, err := os.ReadFile("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		bodies[f] = b
	}
	check := func(name string, r *neutral.Response) []byte {
		t.Helper()
		body, issues, err := Responses.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated, "stop_reason", "response_field"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p := unstatedPaths(issues); len(p) > 0 {
			t.Errorf("%s: usage_unstated at %v", name, p)
		}
		return body
	}
	for name, body := range bodies {
		r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out := check(name, r)
		got, _ := jsonscan.Find(out, "usage")
		want, _ := jsonscan.Find(body, "usage")
		switch name {
		case "compatible":
			want = []byte(`{"input_tokens":3,"output_tokens":2,"total_tokens":5}`)
		case "null counts":
			want = []byte(`{"input_tokens":3,"input_tokens_details":{"cached_tokens":null},"output_tokens":2,"total_tokens":null}`)
		}
		if !wire.JSONEqual(got, want) {
			t.Errorf("%s: usage written again %s, want %s", name, got, want)
		}
	}
	stream, err := os.Open("testdata/stream.sse")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for _, e := range dialecttest.Events(t, codec{}, stream) {
		if e.Type == neutral.EventEnd {
			r := *e.Response
			r.ID, r.Model = "resp_1", "m"
			check("stream.sse", &r)
		}
	}
}
