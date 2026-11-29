package anthropic

import (
	"bytes"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadBody is a message whose usage is usage.
func unreadBody(usage string) string {
	return `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-1","content":[{"type":"text","text":"hi"}],` +
		`"stop_reason":"end_turn","stop_sequence":null,"usage":` + usage + `}`
}

// unreadStream is a stream whose message_start carries usage, and the events that do (ScanEvent's).
func unreadStream(usage string) (stream string, events []wire.RawEvent) {
	start := `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-1",` +
		`"content":[],"stop_reason":null,"stop_sequence":null,"usage":` + usage + `}}`
	delta := `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":` + usage + `}`
	stream = "event: message_start\ndata: " + start + "\n\n" +
		"event: message_delta\ndata: " + delta + "\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	return stream, []wire.RawEvent{{Name: "message_start", Data: []byte(start)}, {Name: "message_delta", Data: []byte(delta)}}
}

// TestUsageUnread pins per-count reading: members Anthropic does not read as counts never make usage
// unreadable, a known count that is no count (or a count object that is no object) is left out, never 0,
// and named in Unread, the others read, alike through every path; encoding again writes it as it came.
func TestUsageUnread(t *testing.T) {
	const full = `{"input_tokens":12,"cache_creation_input_tokens":300,"cache_read_input_tokens":4000,` +
		`"cache_creation":{"ephemeral_5m_input_tokens":200,"ephemeral_1h_input_tokens":100},"output_tokens":90,` +
		`"output_tokens_details":{"thinking_tokens":30},"server_tool_use":{"web_search_requests":2,"web_fetch_requests":1},"service_tier":"standard"}`
	const all = neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens | neutral.UsageReasoningTokens
	type want struct {
		in, out, cached, thinking int
		reported                  neutral.UsageFields
		writes, tools             map[string]int
		unread                    []string
	}
	writes := map[string]int{"5m": 200, "1h": 100}
	tools := map[string]int{"web_search": 2, "web_fetch": 1}
	for _, c := range []struct {
		name, usage string
		want        want
	}{
		{"read", full, want{4312, 90, 4000, 30, all, writes, tools, nil}},
		{"unknown members", strings.NewReplacer(`"service_tier":"standard"`, `"service_tier":"standard","foo":"bar","obj":{"a":"b"}`,
			`"ephemeral_1h_input_tokens":100`, `"ephemeral_1h_input_tokens":100,"note":"x"`,
			`"thinking_tokens":30`, `"thinking_tokens":30,"x":"800"`,
			`"web_fetch_requests":1`, `"web_fetch_requests":1,"other":{"k":"v"}`).Replace(full),
			want{4312, 90, 4000, 30, all, writes, tools, nil}},
		{"string input", strings.Replace(full, `"input_tokens":12`, `"input_tokens":"800"`, 1),
			want{4300, 90, 4000, 30, all &^ neutral.UsageInputTokens, writes, tools, []string{"input_tokens"}}},
		{"fraction cache read", strings.Replace(full, `"cache_read_input_tokens":4000`, `"cache_read_input_tokens":1.5`, 1),
			want{312, 90, 0, 30, all &^ neutral.UsageCacheReadTokens, writes, tools, []string{"cache_read_input_tokens"}}},
		{"negative output", strings.Replace(full, `"output_tokens":90`, `"output_tokens":-1`, 1),
			want{4312, 0, 4000, 30, all &^ neutral.UsageOutputTokens, writes, tools, []string{"output_tokens"}}},
		{"string cache writes", strings.Replace(full, `"cache_creation_input_tokens":300`, `"cache_creation_input_tokens":"300"`, 1),
			want{4312, 90, 4000, 30, all, writes, tools, []string{"cache_creation_input_tokens"}}},
		{"string lifetime", strings.Replace(full, `"ephemeral_1h_input_tokens":100`, `"ephemeral_1h_input_tokens":"100"`, 1),
			want{4312, 90, 4000, 30, all, map[string]int{"5m": 200, "": 100}, tools, []string{"cache_creation.ephemeral_1h_input_tokens"}}},
		{"lifetimes not an object", strings.Replace(full, `{"ephemeral_5m_input_tokens":200,"ephemeral_1h_input_tokens":100}`, `"x"`, 1),
			want{4312, 90, 4000, 30, all, map[string]int{"": 300}, tools, []string{"cache_creation"}}},
		{"fraction thinking", strings.Replace(full, `"thinking_tokens":30`, `"thinking_tokens":2.5`, 1),
			want{4312, 90, 4000, 0, all &^ neutral.UsageReasoningTokens, writes, tools, []string{"output_tokens_details.thinking_tokens"}}},
		{"string web search", strings.Replace(full, `"web_search_requests":2`, `"web_search_requests":"2"`, 1),
			want{4312, 90, 4000, 30, all, writes, map[string]int{"web_fetch": 1}, []string{"server_tool_use.web_search_requests"}}},
		{"server tools not an object", strings.Replace(full, `{"web_search_requests":2,"web_fetch_requests":1}`, `[1]`, 1),
			want{4312, 90, 4000, 30, all, writes, nil, []string{"server_tool_use"}}},
		{"two bad counts", strings.NewReplacer(`"input_tokens":12`, `"input_tokens":"1"`, `"output_tokens":90`, `"output_tokens":9e99`).Replace(full),
			want{4300, 0, 4000, 30, all &^ (neutral.UsageInputTokens | neutral.UsageOutputTokens), writes, tools, []string{"input_tokens", "output_tokens"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			check := func(path string, u *neutral.Usage) {
				t.Helper()
				if u == nil {
					t.Fatalf("%s: no usage", path)
				}
				w := c.want
				var names []string
				for _, x := range u.Unread {
					names = append(names, x.Name)
				}
				if u.InputTokens != w.in || u.OutputTokens != w.out || u.CacheReadTokens != w.cached || u.ReasoningTokens != w.thinking ||
					u.Reported != w.reported || !reflect.DeepEqual(u.CacheWriteTokens, w.writes) || !reflect.DeepEqual(u.ToolUses, w.tools) ||
					!reflect.DeepEqual(names, w.unread) {
					t.Errorf("%s: usage %+v, want %+v", path, u, w)
				}
			}
			u, _, err := codec{}.DecodeUsage([]byte(c.usage))
			if err != nil {
				t.Fatalf("DecodeUsage: %v", err)
			}
			check("DecodeUsage", u)
			// encoding again writes every count as it came: an unread one is never 0
			if out := encodeUsageOf(u); !wire.JSONEqual(out, []byte(c.usage)) {
				t.Errorf("encoded again:\n%s\nwant\n%s", out, c.usage)
			}
			body := []byte(unreadBody(c.usage))
			r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
			if err != nil {
				t.Fatalf("DecodeResponse: %v", err)
			}
			check("DecodeResponse", r.Usage)
			bs, err := codec{}.ScanBody(body)
			if err != nil || bs.UsageErr != nil {
				t.Fatalf("ScanBody: %v %v", err, bs.UsageErr)
			}
			check("ScanBody", bs.Usage)
			stream, events := unreadStream(c.usage)
			for _, ev := range events {
				var sc wire.Scan
				if err := (codec{}).ScanEvent(ev, nil, &sc); err != nil || sc.UsageErr != nil {
					t.Fatalf("ScanEvent %s: %v %v", ev.Name, err, sc.UsageErr)
				}
				check("ScanEvent "+ev.Name, sc.Usage)
			}
			var su *neutral.Usage
			for _, e := range dialecttest.Events(t, codec{}, strings.NewReader(stream)) {
				if e.Type == neutral.EventEnd {
					su = e.Response.Usage
				}
			}
			check("stream", su)
		})
	}
}

// TestUsageNotObject: a usage that is no object cannot be read at all, as before: the decoders refuse
// it, the raw scans give UsageErr.
func TestUsageNotObject(t *testing.T) {
	for _, usage := range []string{`"x"`, `[1]`, `5`} {
		if _, _, err := (codec{}).DecodeUsage([]byte(usage)); err == nil {
			t.Errorf("DecodeUsage(%s): no error", usage)
		}
		body := []byte(unreadBody(usage))
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse(body)); err == nil {
			t.Errorf("DecodeResponse(usage %s): no error", usage)
		}
		bs, err := codec{}.ScanBody(body)
		if err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("ScanBody(usage %s): %v, UsageErr %v, usage %+v", usage, err, bs.UsageErr, bs.Usage)
		}
		stream, events := unreadStream(usage)
		for _, ev := range events {
			var sc wire.Scan
			if err := (codec{}).ScanEvent(ev, nil, &sc); err != nil || sc.UsageErr == nil {
				t.Errorf("ScanEvent %s(usage %s): %v, UsageErr %v", ev.Name, usage, err, sc.UsageErr)
			}
		}
		d := codec{}.NewEventDecoder(bytes.NewReader([]byte(stream)), wire.StreamContext{})
		var serr error
		for serr == nil {
			_, serr = d.Next()
		}
		if serr == io.EOF {
			t.Errorf("stream(usage %s): no error", usage)
		}
	}
}

// TestUsageOtherMeters: tool uses and cache write lifetimes the Messages API has no member for are not
// written under made-up members: other lifetimes are in the cache write total, and both are reported lost.
func TestUsageOtherMeters(t *testing.T) {
	r := &neutral.Response{ID: "msg_1", Model: "m", StopReason: neutral.StopEnd, Usage: &neutral.Usage{InputTokens: 100, OutputTokens: 5,
		CacheWriteTokens: map[string]int{"5m": 10, "30m": 20}, ToolUses: map[string]int{"web_search": 1, "google_search_queries": 2},
		Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens}}
	diag := &wire.Diagnosis{}
	out, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: diag})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`"cache_creation_input_tokens":30`, `"cache_creation":{"ephemeral_5m_input_tokens":10}`,
		`"server_tool_use":{"web_search_requests":1}`, `"input_tokens":70`} {
		if !strings.Contains(string(out.Body), w) {
			t.Errorf("body %s: no %s", out.Body, w)
		}
	}
	lost := map[string]bool{}
	for _, i := range diag.Issues {
		lost[i.Path] = true
	}
	for _, p := range []string{"usage.cache_write_tokens[30m]", "usage.tool_uses[google_search_queries]"} {
		if !lost[p] {
			t.Errorf("%s not reported lost: %+v", p, diag.Issues)
		}
	}
	if lost["usage.tool_uses[web_search]"] || lost["usage.cache_write_tokens[5m]"] {
		t.Errorf("a written count reported lost: %+v", diag.Issues)
	}
}

// TestUsageUnreadCounts: each unread value stands for the count it is of, and no count is both read
// (Reported, a key) and unread.
func TestUsageUnreadCounts(t *testing.T) {
	const full = `{"input_tokens":12,"cache_creation_input_tokens":300,"cache_read_input_tokens":4000,` +
		`"cache_creation":{"ephemeral_5m_input_tokens":200,"ephemeral_1h_input_tokens":100},"output_tokens":90,` +
		`"output_tokens_details":{"thinking_tokens":30},"server_tool_use":{"web_search_requests":2,"web_fetch_requests":1}}`
	for _, c := range []struct {
		from, to string
		want     neutral.UsageCount
	}{
		{`"input_tokens":12`, `"input_tokens":12.0`, neutral.CountOf(neutral.UsageInputTokens)},
		{`"output_tokens":90`, `"output_tokens":"90"`, neutral.CountOf(neutral.UsageOutputTokens)},
		{`"cache_read_input_tokens":4000`, `"cache_read_input_tokens":-1`, neutral.CountOf(neutral.UsageCacheReadTokens)},
		{`"cache_creation_input_tokens":300`, `"cache_creation_input_tokens":3.5`, neutral.CountIn(neutral.UsageCacheWrites, "")},
		{`"ephemeral_5m_input_tokens":200`, `"ephemeral_5m_input_tokens":"200"`, neutral.CountIn(neutral.UsageCacheWrites, "5m")},
		{`"ephemeral_1h_input_tokens":100`, `"ephemeral_1h_input_tokens":1e2`, neutral.CountIn(neutral.UsageCacheWrites, "1h")},
		{`"thinking_tokens":30`, `"thinking_tokens":"30"`, neutral.CountOf(neutral.UsageReasoningTokens)},
		{`"web_search_requests":2`, `"web_search_requests":2.0`, neutral.CountIn(neutral.UsageToolUses, "web_search")},
		{`"web_fetch_requests":1`, `"web_fetch_requests":"1"`, neutral.CountIn(neutral.UsageToolUses, "web_fetch")},
		{`{"web_search_requests":2,"web_fetch_requests":1}`, `"x"`, neutral.UsageCount{}},
		// a member named twice: the last is the one read
		{`"output_tokens":90`, `"output_tokens":90,"output_tokens":"x"`, neutral.CountOf(neutral.UsageOutputTokens)},
	} {
		u, _, err := decodeUsage([]byte(strings.Replace(full, c.from, c.to, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if len(u.Unread) != 1 || u.Unread[0].Count != c.want {
			t.Errorf("%s: unread %+v, want one standing for %+v", c.to, u.Unread, c.want)
			continue
		}
		if c.want != (neutral.UsageCount{}) && u.States(c.want) {
			t.Errorf("%s: %+v both stated and unread: %+v", c.to, c.want, u)
		}
	}
	// named twice, the last a count: read, not unread
	u, _, _ := decodeUsage([]byte(`{"input_tokens":1,"output_tokens":"x","output_tokens":5}`))
	if len(u.Unread) != 0 || u.OutputTokens != 5 || !u.Reported.Has(neutral.UsageOutputTokens) {
		t.Errorf("read again: %+v", u)
	}
}

// TestStreamLaterUnread: a later event that states a count unread leaves it out of the stream's usage,
// whatever an earlier event said (never Reported and unread both), and the encoder writes it as it came.
func TestStreamLaterUnread(t *testing.T) {
	start := `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],` +
		`"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`
	delta := `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":"x"}}`
	stream := "event: message_start\ndata: " + start + "\n\nevent: message_delta\ndata: " + delta +
		"\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	check := func(path string, u *neutral.Usage) {
		t.Helper()
		if u == nil || u.OutputTokens != 0 || u.Reported.Has(neutral.UsageOutputTokens) || u.InputTokens != 10 ||
			len(u.Unread) != 1 || u.Unread[0].Count != neutral.CountOf(neutral.UsageOutputTokens) {
			t.Fatalf("%s: usage %+v", path, u)
		}
	}
	var su *neutral.Usage
	for _, e := range dialecttest.Events(t, codec{}, strings.NewReader(stream)) {
		if e.Type == neutral.EventEnd {
			su = e.Response.Usage
		}
	}
	check("stream", su)
	if out := string(encodeUsageOf(su)); !strings.Contains(out, `"output_tokens":"x"`) || !strings.Contains(out, `"input_tokens":10`) {
		t.Errorf("encoded %s, want output_tokens as it came", out)
	}
	var sc wire.Scan
	if err := (codec{}).ScanEvent(wire.RawEvent{Name: "message_start", Data: []byte(start)}, nil, &sc); err != nil {
		t.Fatal(err)
	}
	so := sc.Usage
	sc = wire.Scan{}
	if err := (codec{}).ScanEvent(wire.RawEvent{Name: "message_delta", Data: []byte(delta)}, so, &sc); err != nil || sc.UsageCountErr == nil {
		t.Fatalf("ScanEvent: %v, UsageCountErr %v", err, sc.UsageCountErr)
	}
	check("ScanEvent", sc.Usage)
}

// TestUnstatedNotWritten: a usage of another dialect is written with only the counts it states: no count
// it could not read, no 0 for a count nobody stated, never a negative input.
func TestUnstatedNotWritten(t *testing.T) {
	in := neutral.CountOf(neutral.UsageInputTokens)
	for _, c := range []struct {
		name   string
		u      *neutral.Usage
		absent []string
		has    []string
	}{
		{"input unread, cached", &neutral.Usage{CacheReadTokens: 4, Reported: neutral.UsageCacheReadTokens,
			Unread: []neutral.UnreadCount{{Name: "prompt_tokens", Value: []byte(`"800"`), Count: in}}},
			[]string{`"input_tokens"`, `"output_tokens"`, `"cache_creation":{`}, []string{`"cache_read_input_tokens":4`, `"cache_creation":null`}},
		{"output unread", &neutral.Usage{InputTokens: 7, Reported: neutral.UsageInputTokens,
			Unread: []neutral.UnreadCount{{Name: "output_tokens", Value: []byte(`"x"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}},
			[]string{`"output_tokens"`, `"x"`}, []string{`"input_tokens":7`}},
		{"total input, cached unread", &neutral.Usage{InputTokens: 100, OutputTokens: 3, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens,
			Unread: []neutral.UnreadCount{{Name: "prompt_tokens_details.cached_tokens", Value: []byte(`"40"`), Count: neutral.CountOf(neutral.UsageCacheReadTokens)}}},
			[]string{`"input_tokens"`, `"cache_read_input_tokens":0`, `"40"`}, []string{`"output_tokens":3`, `"cache_read_input_tokens":null`}},
		{"cache counts above the input", &neutral.Usage{InputTokens: 5, CacheReadTokens: 10, Reported: neutral.UsageInputTokens | neutral.UsageCacheReadTokens},
			[]string{`"input_tokens"`, "-"}, []string{`"cache_read_input_tokens":10`}},
		{"a lifetime unread", &neutral.Usage{InputTokens: 50, CacheWriteTokens: map[string]int{"5m": 10}, Reported: neutral.UsageInputTokens,
			Unread: []neutral.UnreadCount{{Name: "w", Value: []byte(`"1"`), Count: neutral.CountIn(neutral.UsageCacheWrites, "1h")}}},
			[]string{`"input_tokens"`, `"cache_creation_input_tokens":1`}, []string{`"ephemeral_5m_input_tokens":10`, `"cache_creation_input_tokens":null`}},
		{"nothing stated", &neutral.Usage{}, []string{`"input_tokens"`, `"output_tokens"`}, nil},
	} {
		out := string(encodeForeign(c.u))
		for _, a := range c.absent {
			if strings.Contains(out, a) {
				t.Errorf("%s: %s has %s", c.name, out, a)
			}
		}
		for _, h := range c.has {
			if !strings.Contains(out, h) {
				t.Errorf("%s: %s has no %s", c.name, out, h)
			}
		}
	}
}

// encodeUsageOf is a usage of this dialect written in an answer (encodeUsage).
func encodeUsageOf(u *neutral.Usage) []byte {
	b, _ := encodeUsage(u, "", true, false, wire.ResponseOptions{})
	return b
}

// encodeForeign is a usage of another dialect written in an answer (encodeUsage), its losses allowed.
func encodeForeign(u *neutral.Usage) []byte {
	b, _ := encodeUsage(u, "", false, false, wire.ResponseOptions{})
	return b
}
