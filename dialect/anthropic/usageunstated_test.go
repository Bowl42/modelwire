package anthropic

import (
	"bytes"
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

// TestUsageUnstated: a usage of another dialect that does not state input_tokens or output_tokens (or a
// count of an object it writes), which the Messages API's Usage requires, is refused (usage_unstated);
// allowed, the member is left out, never 0. The members that may be null are written null.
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
			[]string{"usage.input_tokens"}, []string{`"input_tokens"`, `"x"`},
			[]string{`"cache_read_input_tokens":40`, `"output_tokens":5`, `"cache_creation_input_tokens":null`, `"server_tool_use":null`}},
		{"chat input unread, cached", &neutral.Usage{CacheReadTokens: 4, OutputTokens: 2, Reported: neutral.UsageCacheReadTokens | neutral.UsageOutputTokens,
			Unread: []neutral.UnreadCount{{Name: "prompt_tokens", Value: []byte(`"800"`), Count: in}}},
			[]string{"usage.input_tokens"}, []string{`"input_tokens"`, "-4"}, []string{`"cache_read_input_tokens":4`}},
		{"output unread", &neutral.Usage{InputTokens: 7, Reported: neutral.UsageInputTokens,
			Unread: []neutral.UnreadCount{{Name: "output_tokens", Value: []byte(`"x"`), Count: out}}},
			[]string{"usage.output_tokens"}, []string{`"output_tokens"`, `"x"`, ":0"}, []string{`"input_tokens":7`}},
		{"nothing stated", &neutral.Usage{}, []string{"usage.input_tokens", "usage.output_tokens"}, []string{":0"},
			[]string{`"cache_read_input_tokens":null`, `"output_tokens_details":null`}},
		{"no usage", nil, []string{"usage.input_tokens", "usage.output_tokens"}, []string{":0"}, nil},
		{"one tool", &neutral.Usage{InputTokens: 3, OutputTokens: 1, ToolUses: map[string]int{"web_search": 2},
			Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens},
			[]string{"usage.server_tool_use.web_fetch_requests"}, []string{`"web_fetch_requests"`}, []string{`"server_tool_use":{"web_search_requests":2}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &neutral.Response{ID: "msg_1", Model: "m", StopReason: neutral.StopEnd, Usage: c.u,
				Parts: []neutral.Part{{Type: neutral.PartText, Text: "hi"}}}
			_, _, err := Messages.EncodeResponse(http.Header{}, r)
			var ie *dialect.IssueError
			if !errors.As(err, &ie) || !slices.Equal(unstatedPaths(ie.Issues), c.paths) {
				t.Fatalf("refused %v, want usage_unstated at %v", err, c.paths)
			}
			body, issues, err := Messages.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated, "usage_unread"))
			if err != nil || !slices.Equal(unstatedPaths(issues), c.paths) {
				t.Fatalf("allowed: %v, issues %v", err, unstatedPaths(issues))
			}
			usage, _ := jsonscan.Find(body, "usage")
			for _, a := range c.absent {
				if strings.Contains(string(usage), a) {
					t.Errorf("%s has %s", usage, a)
				}
			}
			for _, h := range c.has {
				if !strings.Contains(string(usage), h) {
					t.Errorf("%s has no %s", usage, h)
				}
			}
		})
	}
}

// TestUsageUnstatedSamples: the API's own answers written again raise no usage_unstated and give their
// usage back: they state their members, carry them as they came, or left them out themselves (Bedrock's
// and older answers without the cache counts and objects; a count stated null is left out).
func TestUsageUnstatedSamples(t *testing.T) {
	msg := func(usage string) []byte {
		return []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"hi"}],` +
			`"stop_reason":"end_turn","stop_sequence":null,"usage":` + usage + `}`)
	}
	bodies := map[string][]byte{
		"no cache members": msg(`{"input_tokens":3,"output_tokens":2}`),
		"nulls": msg(`{"input_tokens":3,"cache_creation_input_tokens":null,"cache_read_input_tokens":null,"cache_creation":null,` +
			`"output_tokens":2,"output_tokens_details":null,"server_tool_use":null,"service_tier":"standard","inference_geo":null}`),
		"one lifetime": msg(`{"input_tokens":3,"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":5},"output_tokens":2}`),
		"unread":       msg(`{"input_tokens":"3","cache_read_input_tokens":1.5,"output_tokens":2,"server_tool_use":{"web_search_requests":"1"}}`),
	}
	for _, f := range []string{"response.json"} {
		b, err := os.ReadFile("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		bodies[f] = b
	}
	check := func(name string, r *neutral.Response) []byte {
		t.Helper()
		body, issues, err := Messages.EncodeResponse(http.Header{}, r, dialect.WithResponseLoss(wire.LossUsageUnstated, "usage_unread", "stop_reason", "response_field"))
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
		if name == "nulls" {
			want = []byte(`{"input_tokens":3,"output_tokens":2,"output_tokens_details":null,"service_tier":"standard","inference_geo":null}`)
		}
		if !wire.JSONEqual(got, want) {
			t.Errorf("%s: usage written again %s, want %s", name, got, want)
		}
	}
	for _, f := range []string{"stream.sse", "stream_response.sse"} {
		stream, err := os.Open("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range dialecttest.Events(t, codec{}, stream) {
			if e.Type == neutral.EventEnd {
				r := *e.Response
				r.ID, r.Model, r.Origin = "msg_1", "m", Name // the stream's answer, of its start's origin
				check(f, &r)
			}
		}
		stream.Close()
	}
}

// sseUsages are the usage objects of a written stream's message_start and message_delta events.
func sseUsages(t *testing.T, stream []byte) (start, delta []byte) {
	t.Helper()
	for _, line := range strings.Split(string(stream), "\n") {
		d, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		typ, _ := jsonscan.Find([]byte(d), "type")
		switch string(typ) {
		case `"message_start"`:
			start, _ = jsonscan.Path([]byte(d), "message", "usage")
		case `"message_delta"`:
			delta, _ = jsonscan.Find([]byte(d), "usage")
		}
	}
	return start, delta
}

// streamDescriptor is the descriptor of a Messages stream.
func streamDescriptor(t *testing.T) dialect.StreamDescriptor {
	t.Helper()
	d, err := Messages.DescribeStream(&neutral.Request{Stream: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestStreamUsagePassThrough: an Anthropic stream written again writes message_start's usage as it came
// (the start event carries it; its members as JSON objects are, in the order the encoder writes them) and
// raises no loss; message_delta's usage has MessageDeltaUsage's members
// only, the stream's cumulative counts.
func TestStreamUsagePassThrough(t *testing.T) {
	for _, f := range []string{"stream.sse", "stream_response.sse"} {
		in, err := os.ReadFile("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		sw := Messages.NewStreamWriter(&out, streamDescriptor(t))
		for _, e := range dialecttest.Events(t, codec{}, bytes.NewReader(in)) {
			if err := sw.Write(e); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
		}
		if err := sw.Close(); err != nil || len(sw.Losses()) != 0 {
			t.Fatalf("%s: %v, losses %v", f, err, sw.Losses())
		}
		wantStart, _ := sseUsages(t, in)
		start, delta := sseUsages(t, out.Bytes())
		if !wire.JSONEqual(start, wantStart) {
			t.Errorf("%s: message_start usage %s, want %s", f, start, wantStart)
		}
		checkDeltaMembers(t, f, delta)
	}
}

// checkDeltaMembers checks that a message_delta usage has only MessageDeltaUsage's members.
func checkDeltaMembers(t *testing.T, name string, delta []byte) {
	t.Helper()
	_, err := jsonscan.Each(delta, 0, func(m jsonscan.Member) bool {
		if !deltaMember(m.Name()) {
			t.Errorf("%s: message_delta usage %s has %s", name, delta, m.Name())
		}
		return true
	})
	if err != nil || len(delta) == 0 {
		t.Errorf("%s: message_delta usage %s: %v", name, delta, err)
	}
}

// TestForeignStreamStartUsage: a stream of another dialect whose usage is not known at its start is
// refused at message_start (usage_unstated: input_tokens and output_tokens, which a Message's usage
// requires), nothing of it written; allowed, message_start's usage leaves them out (never {} nor 0) and
// writes null for the members that may be null. message_delta's usage writes MessageDeltaUsage's members.
func TestForeignStreamStartUsage(t *testing.T) {
	events := []neutral.Event{
		{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m", Origin: "openai.chat_completions"}},
		{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartText}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Text: "hi"}},
		{Type: neutral.EventPartEnd, Index: 0},
		{Type: neutral.EventUsage, Usage: &neutral.Usage{InputTokens: 17, OutputTokens: 3, CacheReadTokens: 2, CacheWriteTokens: map[string]int{"5m": 5},
			Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens}},
		{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: neutral.StopEnd}},
	}
	var out bytes.Buffer
	sw := Messages.NewStreamWriter(&out, streamDescriptor(t))
	err := sw.Write(events[0])
	var ie *dialect.IssueError
	if !errors.As(err, &ie) || !slices.Equal(unstatedPaths(ie.Issues), []string{"usage.input_tokens", "usage.output_tokens"}) || out.Len() != 0 {
		t.Fatalf("message_start: %v, written %q", err, out.String())
	}
	out.Reset()
	sw = Messages.NewStreamWriter(&out, streamDescriptor(t), dialect.WithResponseLoss(wire.LossUsageUnstated, "usage_field"))
	for _, e := range events {
		if err := sw.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	// message_delta has no cache writes by lifetime: known only at the end, they are lost (in the total)
	var lost []string
	for _, is := range sw.Losses() {
		lost = append(lost, is.Path)
	}
	if !slices.Contains(lost, "usage.cache_write_tokens[5m]") {
		t.Errorf("losses %v: no usage.cache_write_tokens[5m]", lost)
	}
	start, delta := sseUsages(t, out.Bytes())
	for _, w := range []string{`"cache_read_input_tokens":null`, `"cache_creation":null`, `"inference_geo":null`, `"service_tier":null`, `"speed":null`} {
		if !strings.Contains(string(start), w) {
			t.Errorf("message_start usage %s has no %s", start, w)
		}
	}
	if strings.Contains(string(start), `"input_tokens"`) || strings.Contains(string(start), `"output_tokens"`) || strings.Contains(string(start), ":0") {
		t.Errorf("message_start usage %s states a count", start)
	}
	checkDeltaMembers(t, "foreign", delta)
	if strings.Contains(string(delta), "cache_creation\"") {
		t.Errorf("message_delta usage %s has cache_creation", delta)
	}
	for _, w := range []string{`"input_tokens":10`, `"cache_read_input_tokens":2`, `"output_tokens":3`, `"cache_creation_input_tokens":5`} {
		if !strings.Contains(string(delta), w) {
			t.Errorf("message_delta usage %s has no %s", delta, w)
		}
	}
}
