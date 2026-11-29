package batches

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadCounts are the counts the unread names stand for (a details object that is no object, none).
var unreadCounts = map[string]neutral.UsageCount{
	"input_tokens": neutral.CountOf(neutral.UsageInputTokens), "output_tokens": neutral.CountOf(neutral.UsageOutputTokens),
	"input_tokens_details.cached_tokens": neutral.CountOf(neutral.UsageCacheReadTokens), "input_tokens_details": {},
}

// TestUsageUnread: a known count that is no count is left out and named in Unread (the batch, DecodeUsage),
// the others read, and written back as it came, also where the counts changed since; unknown members
// never make the usage unreadable; only a usage that is no object does.
func TestUsageUnread(t *testing.T) {
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
		cr  = neutral.UsageCacheReadTokens
		rs  = neutral.UsageReasoningTokens
	)
	body := func(usage string) []byte {
		return []byte(`{"id":"batch_1","object":"batch","endpoint":"/v1/responses","status":"completed","usage":` + usage + `}`)
	}
	for _, tc := range []struct {
		name, usage   string
		in, out, read int
		reported      neutral.UsageFields
		unread        []string
	}{
		{"unknown members", `{"input_tokens":5,"input_tokens_details":{"cached_tokens":2,"foo":"bar","odd":{"a":1}},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":1,"x":"y"},"total_tokens":12,"foo":"bar","x":{"y":1}}`,
			5, 7, 2, in | out | cr | rs, nil},
		{"string count", `{"input_tokens":"800","output_tokens":7,"total_tokens":807}`, 0, 7, 0, out, []string{"input_tokens"}},
		{"fraction", `{"input_tokens":5,"output_tokens":7.5}`, 5, 0, 0, in, []string{"output_tokens"}},
		{"negative detail", `{"input_tokens":5,"input_tokens_details":{"cached_tokens":-1},"output_tokens":7}`, 5, 7, 0, in | out, []string{"input_tokens_details.cached_tokens"}},
		{"details no object", `{"input_tokens":5,"input_tokens_details":"x","output_tokens":7}`, 5, 7, 0, in | out, []string{"input_tokens_details"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(path string, u *neutral.Usage) {
				t.Helper()
				if u == nil {
					t.Fatalf("%s: no usage", path)
				}
				var names []string
				for _, x := range u.Unread {
					names = append(names, x.Name)
					if x.Count != unreadCounts[x.Name] {
						t.Errorf("%s: %s stands for %+v, want %+v", path, x.Name, x.Count, unreadCounts[x.Name])
					}
				}
				if u.InputTokens != tc.in || u.OutputTokens != tc.out || u.CacheReadTokens != tc.read || u.Reported != tc.reported || strings.Join(names, ",") != strings.Join(tc.unread, ",") {
					t.Errorf("%s: %+v, unread %v", path, u, names)
				}
			}
			r, err := codec{}.DecodeResponse(wire.JSONResponse(body(tc.usage)))
			if err != nil {
				t.Fatal(err)
			}
			u := r.Batches[0].Usage
			check("batch", u)
			if got := encodeUsage(u, wire.ResponseOptions{}, "usage."); string(got) != tc.usage {
				t.Errorf("written %s, want the object kept", got)
			}
			du, _, err := codec{}.DecodeUsage([]byte(tc.usage))
			if err != nil {
				t.Fatal(err)
			}
			check("DecodeUsage", du)
			// counts changed: the object is written from them, an unread count as it came, never as 0
			u.ReasoningTokens++
			got := encodeUsage(u, wire.ResponseOptions{}, "usage.")
			for _, x := range u.Unread {
				if !bytes.Contains(got, x.Value) {
					t.Errorf("%s not written back as it came: %s", x.Name, got)
				}
			}
		})
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse(body(usage))); err == nil {
			t.Errorf("%s: read", usage)
		}
	}
}

// TestUnstatedNotWritten: a usage of another dialect whose input is unread, its other counts 0 and not
// reported, is written with no input count, no total and no 0 for a count nobody stated.
func TestUnstatedNotWritten(t *testing.T) {
	u := &neutral.Usage{OutputTokens: 7, Reported: neutral.UsageOutputTokens,
		Unread: []neutral.UnreadCount{{Name: "promptTokenCount", Value: []byte(`"9"`), Count: neutral.CountOf(neutral.UsageInputTokens)}}}
	if got := string(encodeUsage(u, wire.ResponseOptions{}, "usage.")); got != `{"output_tokens":7}` {
		t.Errorf("usage %s", got)
	}
	if got := string(encodeUsage(&neutral.Usage{}, wire.ResponseOptions{}, "usage.")); got != `{}` {
		t.Errorf("empty usage %s", got)
	}
	got := string(encodeUsage(&neutral.Usage{InputTokens: 3, OutputTokens: 7, ReasoningTokens: 2,
		Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageReasoningTokens}, wire.ResponseOptions{}, "usage."))
	if got != `{"input_tokens":3,"output_tokens":7,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":10}` {
		t.Errorf("usage %s", got)
	}
	// the batch's own usage, its input unread and its counts changed: the input as it came, the total kept
	du, _, err := codec{}.DecodeUsage([]byte(`{"input_tokens":"8","input_tokens_details":{"cached_tokens":0},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15}`))
	if err != nil {
		t.Fatal(err)
	}
	du.OutputTokens = 9
	if got := string(encodeUsage(du, wire.ResponseOptions{}, "usage.")); got != `{"input_tokens":"8","input_tokens_details":{"cached_tokens":0},"output_tokens":9,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15}` {
		t.Errorf("usage %s", got)
	}
}
