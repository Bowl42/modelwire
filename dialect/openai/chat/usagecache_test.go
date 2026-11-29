package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The cache read a usage states twice, as DeepSeek's prompt_cache_hit_tokens (checked by
// prompt_cache_hit_tokens + prompt_cache_miss_tokens = prompt_tokens) and as
// prompt_tokens_details.cached_tokens, is read only where both are counts, the hit count is checked and
// they are equal; otherwise neither is read: the count is left out, never Reported while an unread count
// stands for it, and the members are written back as they came. Stated once, it is read as stated.
func TestUsageCacheStatedTwice(t *testing.T) {
	body := func(usage string) []byte {
		return []byte(`{"id":"c","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":` + usage + `}`)
	}
	chunk := func(usage string) string {
		return `{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[],"usage":` + usage + `}`
	}
	stream := func(usage string) string {
		return `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}` +
			"\n\ndata: " + chunk(usage) + "\n\ndata: [DONE]\n\n"
	}
	type unreadWant struct{ name, value, unconfirmed string }
	for _, tc := range []struct {
		name, usage string
		cached      int
		read        bool // the cache read is Reported
		unread      []unreadWant
	}{
		// stated twice
		{name: "a string cached count beside a checked hit count",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4,"prompt_tokens_details":{"cached_tokens":"6"}}`,
			unread: []unreadWant{{"prompt_tokens_details.cached_tokens", `"6"`, ""}}},
		{name: "agreeing and checked",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4,"prompt_tokens_details":{"cached_tokens":6}}`,
			cached: 6, read: true},
		{name: "a cached count of 0 beside a hit count",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4,"prompt_tokens_details":{"cached_tokens":0}}`,
			unread: []unreadWant{{"prompt_tokens_details.cached_tokens", `0`, "prompt_cache_hit_tokens"}}},
		{name: "disagreeing",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4,"prompt_tokens_details":{"cached_tokens":4}}`,
			unread: []unreadWant{{"prompt_tokens_details.cached_tokens", `4`, "prompt_cache_hit_tokens"}}},
		{name: "equal, the hit count unchecked",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":3,"prompt_tokens_details":{"cached_tokens":6}}`,
			unread: []unreadWant{{"prompt_tokens_details.cached_tokens", `6`, "prompt_cache_hit_tokens"}}},
		{name: "equal, no miss count",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_tokens_details":{"cached_tokens":6}}`,
			unread: []unreadWant{{"prompt_tokens_details.cached_tokens", `6`, "prompt_cache_hit_tokens"}}},
		{name: "a string hit count beside a cached count",
			usage: `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":"6","prompt_cache_miss_tokens":4,"prompt_tokens_details":{"cached_tokens":6}}`,
			unread: []unreadWant{{"prompt_cache_hit_tokens", `"6"`, ""},
				{"prompt_tokens_details.cached_tokens", `6`, "prompt_cache_hit_tokens"}}},
		{name: "details that are no object beside a checked hit count",
			usage: `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4,"prompt_tokens_details":"x"}`,
			unread: []unreadWant{{"prompt_tokens_details", `"x"`, ""},
				{"prompt_cache_hit_tokens", `6`, "prompt_tokens_details"}}},
		// stated once
		{name: "a checked hit count alone",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4}`,
			cached: 6, read: true},
		{name: "an unchecked hit count alone",
			usage: `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":3}`},
		{name: "a cached count alone",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":4}}`,
			cached: 4, read: true},
		{name: "a string cached count alone",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":"4"}}`,
			unread: []unreadWant{{"prompt_tokens_details.cached_tokens", `"4"`, ""}}},
		{name: "a null cached count beside a checked hit count",
			usage:  `{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4,"prompt_tokens_details":{"cached_tokens":null}}`,
			cached: 6, read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cr := neutral.CountOf(neutral.UsageCacheReadTokens)
			check := func(path string, u *neutral.Usage) {
				t.Helper()
				if u == nil {
					t.Fatalf("%s: no usage", path)
				}
				if u.InputTokens != 10 || u.OutputTokens != 1 || u.CacheReadTokens != tc.cached || u.Reported.Has(neutral.UsageCacheReadTokens) != tc.read {
					t.Errorf("%s: counts %+v", path, u)
				}
				if len(u.Unread) != len(tc.unread) {
					t.Fatalf("%s: unread %+v, want %+v", path, u.Unread, tc.unread)
				}
				for i, w := range tc.unread {
					if x := u.Unread[i]; x.Name != w.name || string(x.Value) != w.value || x.Unconfirmed != w.unconfirmed {
						t.Errorf("%s: unread %d %+v, want %+v", path, i, x, w)
					}
				}
				// one count is never both read and unread
				if u.States(cr) && u.Unstated(cr) || u.States(cr) && hasUnread(u, cr) {
					t.Errorf("%s: the cache read is read and unread: %+v", path, u)
				}
				if v, ok := u.UnreadValue(cr); ok && strings.Contains(tc.usage, `"cached_tokens":`) && !strings.Contains(tc.usage, `"cached_tokens":`+string(v)) &&
					!strings.Contains(tc.usage, `"prompt_tokens_details":"x"`) {
					t.Errorf("%s: cached_tokens would be written back as %s", path, v)
				}
				if err := u.UnreadErr(); (err != nil) != (len(tc.unread) > 0) {
					t.Errorf("%s: UnreadErr %v", path, err)
				} else if err != nil {
					var e *neutral.UnreadCountsError
					if !errors.As(err, &e) {
						t.Errorf("%s: UnreadErr %T", path, err)
					}
					for _, w := range tc.unread {
						if w.unconfirmed != "" && !strings.Contains(err.Error(), w.name+" is "+w.value+", not confirmed by "+w.unconfirmed) {
							t.Errorf("%s: UnreadErr %v", path, err)
						}
					}
				}
			}
			r, err := codec{}.DecodeResponse(wire.JSONResponse(body(tc.usage)))
			if err != nil {
				t.Fatal(err)
			}
			check("response", r.Usage)
			back, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.read || tc.cached == 0 {
				// the cache members are written back as they came
				for _, m := range []string{"prompt_cache_hit_tokens", "prompt_cache_miss_tokens", "prompt_tokens_details"} {
					raw := memberOf(t, []byte(tc.usage), m)
					if raw != "" && memberOf(t, usageOf(t, back.Body), m) != raw {
						t.Errorf("%s written back as %s, came as %s", m, memberOf(t, usageOf(t, back.Body), m), raw)
					}
				}
			}
			again, err := codec{}.DecodeResponse(wire.JSONResponse(back.Body))
			if err != nil {
				t.Fatal(err)
			}
			check("written back", again.Usage)
			check("stream", dialecttest.Accumulate(t, dialecttest.Events(t, codec{}, strings.NewReader(stream(tc.usage)))).Usage)
			u, _, err := codec{}.DecodeUsage([]byte(tc.usage))
			if err != nil {
				t.Fatal(err)
			}
			check("DecodeUsage", u)
			bs, err := codec{}.ScanBody(body(tc.usage))
			if err != nil || bs.UsageErr != nil {
				t.Fatal(err, bs.UsageErr)
			}
			check("ScanBody", bs.Usage)
			var sc wire.Scan
			if err := (codec{}).ScanEvent(wire.RawEvent{Data: []byte(chunk(tc.usage))}, nil, &sc); err != nil || sc.UsageErr != nil {
				t.Fatal(err, sc.UsageErr)
			}
			check("ScanEvent", sc.Usage)
		})
	}
}

// hasUnread reports whether an unread count stands for c.
func hasUnread(u *neutral.Usage, c neutral.UsageCount) bool {
	for _, x := range u.Unread {
		if x.Count == c {
			return true
		}
	}
	return false
}

// usageOf is the usage member of an answer's body.
func usageOf(t *testing.T, b []byte) []byte {
	t.Helper()
	return []byte(memberOf(t, b, "usage"))
}

// memberOf is a member of a JSON object as written, compacted; "" where it is not there.
func memberOf(t *testing.T, b []byte, name string) string {
	t.Helper()
	v, ok := jsonscan.Find(b, name)
	if !ok {
		return ""
	}
	var c bytes.Buffer
	if err := json.Compact(&c, v); err != nil {
		t.Fatal(err)
	}
	return c.String()
}

// Usages merged (neutral.Merge) keep the later report's unread value for a count both name, and write it
// back in its own member: never another member's value in its place.
func TestUsageCacheMergedWrittenBack(t *testing.T) {
	for _, tc := range []struct{ a, b, want string }{
		// a: cached unconfirmed (4); b: the hit count unread ("7"), no cached_tokens: b's hit stays its own
		{`{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4,"prompt_tokens_details":{"cached_tokens":4}}`,
			`{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":"7","prompt_cache_miss_tokens":3}`, `"cached_tokens":4`},
		// a: cached unread ("5"); b: cached 6 unconfirmed by an unread hit count: b's cached is the later
		{`{"prompt_tokens":10,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":"5"}}`,
			`{"prompt_tokens":10,"completion_tokens":1,"prompt_cache_hit_tokens":"6","prompt_cache_miss_tokens":4,"prompt_tokens_details":{"cached_tokens":6}}`, `"cached_tokens":6`},
	} {
		a, err := decodeUsage([]byte(tc.a))
		if err != nil {
			t.Fatal(err)
		}
		b, err := decodeUsage([]byte(tc.b))
		if err != nil {
			t.Fatal(err)
		}
		m := neutral.Merge(a, b)
		cr := neutral.CountOf(neutral.UsageCacheReadTokens)
		if m.States(cr) || !m.Unstated(cr) {
			t.Errorf("merged: the cache read is stated: %+v", m)
		}
		out, _ := encodeUsage(m, wire.ResponseOptions{})
		if !bytes.Contains(out, []byte(tc.want)) {
			t.Errorf("merged %s + %s written as %s, want %s", tc.a, tc.b, out, tc.want)
		}
	}
}
