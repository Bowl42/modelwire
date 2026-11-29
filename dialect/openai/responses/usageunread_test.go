package responses

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadBody is a response with a web_search_call item, tool_usage and usage (its members given).
func unreadBody(usage, toolUsage string) string {
	b := `{"id":"resp_1","object":"response","status":"completed","incomplete_details":null,"model":"gpt-5","output":[` +
		`{"type":"web_search_call","id":"ws_1","status":"completed"},{"type":"file_search_call","id":"fs_1","status":"completed","queries":[]},` +
		`{"type":"message","id":"m_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hi","annotations":[]}]}]`
	if toolUsage != "" {
		b += `,"tool_usage":` + toolUsage
	}
	return b + `,"usage":` + usage + `}`
}

// TestUsageUnread pins per-count reading: members Responses does not read as counts never make usage
// unreadable, a known count that is no count is left out (never 0, never the item count) and named in
// Unread, the others read, alike through every path; only a usage that is no object is unreadable.
func TestUsageUnread(t *testing.T) {
	const full = `{"input_tokens":100,"input_tokens_details":{"cached_tokens":40},"output_tokens":20,` +
		`"output_tokens_details":{"reasoning_tokens":8},"total_tokens":120}`
	type want struct {
		in, out, cached, reasoning int
		reported                   neutral.UsageFields
		writes                     map[string]int
		tools                      map[string]int
		unread                     []string
	}
	const all = neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens | neutral.UsageReasoningTokens
	tools := map[string]int{"web_search": 1, "file_search": 1}
	for _, c := range []struct {
		name, usage, toolUsage string
		want                   want
	}{
		{"unknown members", `{"input_tokens":100,"input_tokens_details":{"cached_tokens":40,"foo":"bar","obj":{"a":"b"}},` +
			`"output_tokens":20,"output_tokens_details":{"reasoning_tokens":8,"x":"800"},"total_tokens":120,"extra":"s","more":{"k":"v"}}`, "",
			want{100, 20, 40, 8, all, nil, tools, nil}},
		{"unknown write lifetime member", `{"input_tokens":100,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":30,` +
			`"cache_write_tokens_details":{"ttl_30m_tokens":10,"note":"x"}},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":8},"total_tokens":120}`, "",
			want{100, 20, 40, 8, all, map[string]int{"30m": 10, "": 20}, tools, nil}},
		{"string input", strings.Replace(full, `"input_tokens":100`, `"input_tokens":"800"`, 1), "",
			want{0, 20, 40, 8, all &^ neutral.UsageInputTokens, nil, tools, []string{"input_tokens"}}},
		{"fraction cached", strings.Replace(full, `"cached_tokens":40`, `"cached_tokens":1.5`, 1), "",
			want{100, 20, 0, 8, all &^ neutral.UsageCacheReadTokens, nil, tools, []string{"input_tokens_details.cached_tokens"}}},
		{"negative reasoning", strings.Replace(full, `"reasoning_tokens":8`, `"reasoning_tokens":-1`, 1), "",
			want{100, 20, 40, 0, all &^ neutral.UsageReasoningTokens, nil, tools, []string{"output_tokens_details.reasoning_tokens"}}},
		{"details not an object", strings.Replace(full, `{"reasoning_tokens":8}`, `"x"`, 1), "",
			want{100, 20, 40, 0, all &^ neutral.UsageReasoningTokens, nil, tools, []string{"output_tokens_details"}}},
		{"string cache writes", `{"input_tokens":100,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":"30"},` +
			`"output_tokens":20,"output_tokens_details":{"reasoning_tokens":8},"total_tokens":120}`, "",
			want{100, 20, 40, 8, all, nil, tools, []string{"input_tokens_details.cache_write_tokens"}}},
		{"string write lifetime", `{"input_tokens":100,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":30,` +
			`"cache_write_tokens_details":{"ttl_30m_tokens":"10","ttl_12h_tokens":5}},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":8},"total_tokens":120}`, "",
			want{100, 20, 40, 8, all, map[string]int{"12h": 5}, tools, []string{"input_tokens_details.cache_write_tokens_details.ttl_30m_tokens"}}},
		{"string cost", strings.Replace(full, `"total_tokens":120`, `"total_tokens":120,"cost":"0.5"`, 1), "",
			want{100, 20, 40, 8, all, nil, tools, []string{"cost"}}},
		{"num_requests read", full, `{"web_search":{"num_requests":3}}`,
			want{100, 20, 40, 8, all, nil, map[string]int{"web_search": 3, "file_search": 1}, nil}},
		{"string num_requests", full, `{"web_search":{"num_requests":"3"}}`,
			want{100, 20, 40, 8, all, nil, map[string]int{"file_search": 1}, []string{numRequests}}},
		{"negative num_requests, bad count", strings.Replace(full, `"output_tokens":20`, `"output_tokens":2.5`, 1), `{"web_search":{"num_requests":-2}}`,
			want{100, 0, 40, 8, all &^ neutral.UsageOutputTokens, nil, map[string]int{"file_search": 1}, []string{"output_tokens", numRequests}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := []byte(unreadBody(c.usage, c.toolUsage))
			check := func(path string, u *neutral.Usage, withTools bool) {
				t.Helper()
				if u == nil {
					t.Fatalf("%s: no usage", path)
				}
				w := c.want
				var names []string
				for _, x := range u.Unread {
					if withTools || x.Name != numRequests {
						names = append(names, x.Name)
					}
				}
				wantNames := w.unread
				if !withTools {
					wantNames = nil
					for _, n := range w.unread {
						if n != numRequests {
							wantNames = append(wantNames, n)
						}
					}
				}
				if u.InputTokens != w.in || u.OutputTokens != w.out || u.CacheReadTokens != w.cached || u.ReasoningTokens != w.reasoning ||
					u.Reported != w.reported || !reflect.DeepEqual(u.CacheWriteTokens, w.writes) || !reflect.DeepEqual(names, wantNames) {
					t.Errorf("%s: usage %+v, want %+v", path, u, w)
				}
				if withTools && !reflect.DeepEqual(u.ToolUses, w.tools) {
					t.Errorf("%s: tool uses %v, want %v", path, u.ToolUses, w.tools)
				}
			}
			u, mode, err := codec{}.DecodeUsage([]byte(c.usage))
			if err != nil || mode != "" {
				t.Fatalf("DecodeUsage: %v", err)
			}
			check("DecodeUsage", u, false)
			r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
			if err != nil {
				t.Fatalf("DecodeResponse: %v", err)
			}
			check("DecodeResponse", r.Usage, true)
			bs, err := codec{}.ScanBody(body)
			if err != nil || bs.UsageErr != nil {
				t.Fatalf("ScanBody: %v %v", err, bs.UsageErr)
			}
			check("ScanBody", bs.Usage, true)
			ev := wire.RawEvent{Data: []byte(`{"type":"response.completed","response":` + string(body) + `}`)}
			var sc wire.Scan
			if err := (codec{}).ScanEvent(ev, nil, &sc); err != nil || sc.UsageErr != nil || !sc.FinalUsage {
				t.Fatalf("ScanEvent: %v %v", err, sc.UsageErr)
			}
			check("ScanEvent", sc.Usage, true)
			var su *neutral.Usage
			for _, e := range dialecttest.Events(t, codec{}, bytes.NewReader([]byte("event: response.completed\ndata: "+string(ev.Data)+"\n\n"))) {
				if e.Type == neutral.EventEnd {
					su = e.Response.Usage
				}
			}
			check("stream", su, true)
			// encoding again writes every count as it came: an unread one is never 0
			out, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !wire.JSONEqual(out.Body, body) {
				t.Errorf("encoded again:\n%s\nwant\n%s", out.Body, body)
			}
		})
	}
}

// TestNumRequestsUnreadNoUsage: a response without usage whose num_requests is no count gets a usage
// holding only that unread count, through every path; the web_search_call item is not counted instead.
func TestNumRequestsUnreadNoUsage(t *testing.T) {
	body := []byte(`{"id":"resp_1","object":"response","status":"completed","incomplete_details":null,"model":"gpt-5","output":[` +
		`{"type":"web_search_call","id":"ws_1","status":"completed"}],"tool_usage":{"web_search":{"num_requests":"1"}},"usage":null}`)
	want := []neutral.UnreadCount{{Name: numRequests, Value: []byte(`"1"`), Count: webSearches}}
	r, err := codec{}.DecodeResponse(wire.JSONResponse(body))
	if err != nil {
		t.Fatal(err)
	}
	bs, err := codec{}.ScanBody(body)
	if err != nil {
		t.Fatal(err)
	}
	var sc wire.Scan
	if err := (codec{}).ScanEvent(wire.RawEvent{Data: []byte(`{"type":"response.completed","response":` + string(body) + `}`)}, nil, &sc); err != nil {
		t.Fatal(err)
	}
	for path, u := range map[string]*neutral.Usage{"DecodeResponse": r.Usage, "ScanBody": bs.Usage, "ScanEvent": sc.Usage} {
		if u == nil || len(u.ToolUses) != 0 || u.Reported != 0 || !reflect.DeepEqual(u.Unread, want) {
			t.Errorf("%s: usage %+v", path, u)
		}
	}
}

// TestUsageNotObject: a usage that is no object cannot be read at all, as before.
func TestUsageNotObject(t *testing.T) {
	for _, usage := range []string{`"x"`, `[1]`, `5`} {
		if _, _, err := (codec{}).DecodeUsage([]byte(usage)); err == nil {
			t.Errorf("DecodeUsage(%s): no error", usage)
		}
		body := []byte(unreadBody(usage, ""))
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse(body)); err == nil {
			t.Errorf("DecodeResponse(usage %s): no error", usage)
		}
		bs, err := codec{}.ScanBody(body)
		if err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("ScanBody(usage %s): %v, UsageErr %v, usage %+v", usage, err, bs.UsageErr, bs.Usage)
		}
		var sc wire.Scan
		if err := (codec{}).ScanEvent(wire.RawEvent{Data: []byte(`{"type":"response.completed","response":` + string(body) + `}`)}, nil, &sc); err != nil || sc.UsageErr == nil {
			t.Errorf("ScanEvent(usage %s): %v, UsageErr %v", usage, err, sc.UsageErr)
		}
	}
}

// TestUsageUnreadCounts: each unread entry names the count it stands for, and a count is never both
// read and unread.
func TestUsageUnreadCounts(t *testing.T) {
	for _, c := range []struct {
		usage, toolUsage string
		want             map[string]neutral.UsageCount
	}{
		{`{"input_tokens":"1","input_tokens_details":{"cached_tokens":5.0},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":-1},"total_tokens":3}`, "",
			map[string]neutral.UsageCount{"input_tokens": neutral.CountOf(neutral.UsageInputTokens),
				"input_tokens_details.cached_tokens":     neutral.CountOf(neutral.UsageCacheReadTokens),
				"output_tokens_details.reasoning_tokens": neutral.CountOf(neutral.UsageReasoningTokens)}},
		{`{"input_tokens":1,"input_tokens_details":{"cache_write_tokens":"9","cache_write_tokens_details":{"ttl_30m_tokens":"4"}},"output_tokens":"x","cost":"1"}`,
			`{"web_search":{"num_requests":1.5}}`,
			map[string]neutral.UsageCount{"output_tokens": neutral.CountOf(neutral.UsageOutputTokens),
				"input_tokens_details.cache_write_tokens":                        neutral.CountIn(neutral.UsageCacheWrites, ""),
				"input_tokens_details.cache_write_tokens_details.ttl_30m_tokens": neutral.CountIn(neutral.UsageCacheWrites, "30m"),
				"cost":      neutral.CountIn(neutral.UsageCost, ""),
				numRequests: neutral.CountIn(neutral.UsageToolUses, "web_search")}},
		{`{"input_tokens":1,"input_tokens_details":[1],"output_tokens":2}`, "",
			map[string]neutral.UsageCount{"input_tokens_details": {}}},
	} {
		r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(unreadBody(c.usage, c.toolUsage))))
		if err != nil {
			t.Fatal(err)
		}
		u := r.Usage
		got := map[string]neutral.UsageCount{}
		for _, x := range u.Unread {
			got[x.Name] = x.Count
			if x.Count != (neutral.UsageCount{}) && u.States(x.Count) {
				t.Errorf("%s: %s both read and unread", c.usage, x.Name)
			}
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: unread %v, want %v", c.usage, got, c.want)
		}
	}
}

// TestUsageUnstatedNotWritten: a usage of another dialect is written with only the counts it states: an
// unread count, and a 0 nobody stated, are left out, never 0; no total is made from them.
func TestUsageUnstatedNotWritten(t *testing.T) {
	for _, c := range []struct {
		name  string
		u     neutral.Usage
		wants []string
		nots  []string
	}{
		{"output unread", neutral.Usage{InputTokens: 10, Reported: neutral.UsageInputTokens,
			Unread: []neutral.UnreadCount{{Name: "output_tokens", Value: []byte(`"x"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}},
			[]string{`"input_tokens":10`}, []string{"output_tokens", "total_tokens", "cached_tokens", "reasoning_tokens"}},
		{"input unread, cache read", neutral.Usage{CacheReadTokens: 4, OutputTokens: 3, Reported: neutral.UsageCacheReadTokens | neutral.UsageOutputTokens,
			Unread: []neutral.UnreadCount{{Name: "prompt_tokens", Value: []byte(`"800"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}},
			[]string{`"cached_tokens":4`, `"output_tokens":3`}, []string{"input_tokens\"", "total_tokens", "-"}},
		{"held, not reported", neutral.Usage{OutputTokens: 7},
			nil, []string{"output_tokens", "input_tokens", "total_tokens", "cached_tokens", "reasoning_tokens"}},
		{"both stated", neutral.Usage{InputTokens: 5, OutputTokens: 7, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens},
			[]string{`"total_tokens":12`}, nil},
		{"cache write total unread", neutral.Usage{InputTokens: 5, OutputTokens: 7, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens,
			CacheWriteTokens: map[string]int{"30m": 2},
			Unread:           []neutral.UnreadCount{{Name: "cache_creation_input_tokens", Value: []byte(`"9"`), Count: neutral.CountIn(neutral.UsageCacheWrites, "")}}},
			[]string{`"ttl_30m_tokens":2`}, []string{"cache_write_tokens\"", "total_tokens"}},
	} {
		got := string(encodeUsage(&c.u, false, wire.ResponseOptions{}))
		for _, w := range c.wants {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %s has no %s", c.name, got, w)
			}
		}
		for _, n := range c.nots {
			if strings.Contains(got, n) {
				t.Errorf("%s: %s has %s", c.name, got, n)
			}
		}
	}
}

// TestCacheWriteTotalBelowLifetimes: a total of cache writes less than its lifetimes' leaves no negative
// count over; it is written again as it came.
func TestCacheWriteTotalBelowLifetimes(t *testing.T) {
	const usage = `{"input_tokens":100,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":10,` +
		`"cache_write_tokens_details":{"ttl_30m_tokens":30}},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":105}`
	u, _, err := codec{}.DecodeUsage([]byte(usage))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(u.CacheWriteTokens, map[string]int{"30m": 30}) {
		t.Errorf("cache writes %v", u.CacheWriteTokens)
	}
	if out := encodeUsage(u, true, wire.ResponseOptions{}); !wire.JSONEqual(out, []byte(usage)) {
		t.Errorf("encoded again %s", out)
	}
}
