package chatasync

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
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

// The answer's usage is read as Chat Completions reads it: a count written as none (a string, a
// fraction, a negative number) is left out and named in Unread, the others read, the same by the usage
// object alone, the whole answer and the raw answer; written again it is as it came. Members the codec
// does not read as counts never make one.
func TestUsageUnread(t *testing.T) {
	for _, c := range []struct {
		name, usage    string
		in, out, cache int
		unread         []string
	}{
		{"unknown members", `{"prompt_tokens":20,"completion_tokens":9,"total_tokens":29,"prompt_tokens_details":{"cached_tokens":4,"foo":"bar"},"completion_tokens_details":{"x":{"y":1}},"foo":"bar"}`, 20, 9, 4, nil},
		{"completion a string", `{"prompt_tokens":20,"completion_tokens":"9","total_tokens":29}`, 20, 0, 0, []string{"completion_tokens"}},
		{"prompt a fraction", `{"prompt_tokens":20.5,"completion_tokens":9,"total_tokens":29}`, 0, 9, 0, []string{"prompt_tokens"}},
		{"cached negative", `{"prompt_tokens":20,"completion_tokens":9,"total_tokens":29,"prompt_tokens_details":{"cached_tokens":-4}}`, 20, 9, 0, []string{"prompt_tokens_details.cached_tokens"}},
	} {
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Fatalf("%s: %s: no usage", c.name, path)
			}
			if got := unreadNames(u); !slices.Equal(got, c.unread) {
				t.Errorf("%s: %s: Unread %v, want %v", c.name, path, got, c.unread)
			}
			if u.InputTokens != c.in || u.OutputTokens != c.out || u.CacheReadTokens != c.cache {
				t.Errorf("%s: %s: %d %d %d", c.name, path, u.InputTokens, u.OutputTokens, u.CacheReadTokens)
			}
		}
		rep, err := ChatAsync.DecodeUsage([]byte(c.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", c.name, err)
		}
		check("usage", &rep.Usage)
		body := fmt.Appendf(nil, `{"id":"x","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":%s,"request_id":"r","task_status":"SUCCESS"}`, c.usage)
		r, err := ChatAsync.DecodeResponse(http.Header{}, body)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		check("response", r.Usage)
		out, _, err := ChatAsync.EncodeResponse(http.Header{}, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range r.Usage.Unread {
			if !bytes.Contains(out, x.Value) {
				t.Errorf("%s: encoded %s", c.name, out)
			}
		}
		rr, err := ChatAsync.ScanResponse(body)
		if err != nil || rr.UsageErr() != nil {
			t.Fatalf("%s: ScanResponse: %v %v", c.name, err, rr.UsageErr())
		}
		u := rr.Usage()
		check("raw", &u)
		want := neutral.UsageReported
		if len(c.unread) > 0 {
			want = neutral.UsagePartial
		}
		if rr.UsageStatus() != want || (rr.UsageCountErr() != nil) != (len(c.unread) > 0) {
			t.Errorf("%s: raw status %v, %v", c.name, rr.UsageStatus(), rr.UsageCountErr())
		}
	}
}

// A usage that is not an object cannot be read at all: the answer is refused, and the raw answer's usage
// is unreadable, as before.
func TestUsageNotObject(t *testing.T) {
	for _, u := range []string{`"x"`, `[1]`} {
		body := fmt.Appendf(nil, `{"id":"x","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":%s,"request_id":"r","task_status":"SUCCESS"}`, u)
		if _, err := ChatAsync.DecodeResponse(http.Header{}, body); err == nil {
			t.Errorf("%s: decoded", u)
		}
		if _, err := ChatAsync.DecodeUsage([]byte(u)); err == nil {
			t.Errorf("%s: DecodeUsage read it", u)
		}
		rr, err := ChatAsync.ScanResponse(body)
		if err != nil || rr.UsageErr() == nil || rr.UsageStatus() != neutral.UsageUnreadable {
			t.Errorf("%s: ScanResponse: %v %v", u, err, rr.UsageErr())
		}
	}
}
