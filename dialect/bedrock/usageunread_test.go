package bedrock

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/bedrock/internal/runtime"
	"github.com/Bowl42/modelwire/internal/eventstream"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// counts are the counts of a usage a test compares, with its unread counts' names.
type counts struct {
	In, Out, CacheRead int
	CacheWrite         map[string]int
	Reported           neutral.UsageFields
	Unread             []string
}

func countsOf(u *neutral.Usage) counts {
	if u == nil {
		return counts{}
	}
	c := counts{In: u.InputTokens, Out: u.OutputTokens, CacheRead: u.CacheReadTokens, CacheWrite: u.CacheWriteTokens, Reported: u.Reported}
	for _, x := range u.Unread {
		c.Unread = append(c.Unread, x.Name)
	}
	return c
}

// converseUsagePaths reads a Converse usage object through every path that reads one: DecodeUsage, the
// response decoder, ScanBody, the stream decoder (its metadata event) and ScanEvent; it fails the test
// where they differ, and returns the usage of the response decoder.
func converseUsagePaths(t *testing.T, name, usage string) (*neutral.Usage, error) {
	t.Helper()
	c := converse{}
	u, _, uerr := c.DecodeUsage([]byte(usage))
	body := []byte(`{"output":{"message":{"role":"assistant","content":[{"text":"Hi"}]}},"stopReason":"end_turn","usage":` + usage + `}`)
	r, derr := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
	bs, serr := c.ScanBody(body)
	if serr != nil {
		t.Fatalf("%s: ScanBody: %v", name, serr)
	}
	if (uerr == nil) != (derr == nil) || (uerr == nil) != (bs.UsageErr == nil) {
		t.Fatalf("%s: DecodeUsage %v, DecodeResponse %v, ScanBody %v", name, uerr, derr, bs.UsageErr)
	}
	// the stream: the same usage on its metadata event
	var frames []byte
	for _, ev := range []struct{ typ, payload string }{
		{"messageStart", `{"role":"assistant"}`},
		{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"Hi"}}`},
		{"contentBlockStop", `{"contentBlockIndex":0}`},
		{"messageStop", `{"stopReason":"end_turn"}`},
		{"metadata", `{"usage":` + usage + `,"metrics":{"latencyMs":10}}`},
	} {
		b, err := eventstream.Encode(runtime.EventFrame(ev.typ, json.RawMessage(ev.payload)))
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, b...)
	}
	d := c.NewEventDecoder(bytes.NewReader(frames), wire.StreamContext{})
	var su *neutral.Usage
	var sterr error
	for {
		e, err := d.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			sterr = err
			break
		}
		if e.Type == neutral.EventEnd {
			su = e.Response.Usage
		}
	}
	var info wire.Scan
	if err := c.ScanEvent(wire.RawEvent{Name: "metadata", Data: []byte(`{"usage":` + usage + `}`)}, nil, &info); err != nil {
		t.Fatalf("%s: ScanEvent: %v", name, err)
	}
	if (uerr == nil) != (sterr == nil) || (uerr == nil) != (info.UsageErr == nil) {
		t.Fatalf("%s: DecodeUsage %v, stream %v, ScanEvent %v", name, uerr, sterr, info.UsageErr)
	}
	if uerr != nil {
		return nil, uerr
	}
	want := countsOf(u)
	for path, got := range map[string]*neutral.Usage{"DecodeResponse": r.Usage, "ScanBody": bs.Usage, "stream": su, "ScanEvent": info.Usage} {
		if g := countsOf(got); !reflect.DeepEqual(g, want) {
			t.Errorf("%s: %s counts %+v, DecodeUsage %+v", name, path, g, want)
		}
	}
	return r.Usage, nil
}

// TestConverseUsageUnread pins how Converse usage is read when a member is unknown or a count is no
// count: unknown members are kept and never unread; a bad count is left out (never 0), named in Unread,
// the others read, through every path alike; only a usage that is no object is unreadable.
func TestConverseUsageUnread(t *testing.T) {
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
		cr  = neutral.UsageCacheReadTokens
	)
	for _, c := range []struct {
		name, usage string
		want        counts
		// kept are members the encoder must write back as they came
		kept []string
	}{
		{name: "unknown members", usage: `{"inputTokens":10,"outputTokens":4,"totalTokens":14,"serverToolUsage":"x","foo":{"a":"b"}}`,
			want: counts{In: 10, Out: 4, Reported: in | out}, kept: []string{`"serverToolUsage":"x"`, `"foo":{"a":"b"}`}},
		{name: "unknown member of a cache entry", usage: `{"inputTokens":10,"outputTokens":4,"cacheWriteInputTokens":5,"cacheDetails":[{"inputTokens":5,"ttl":"5m","foo":"bar"}]}`,
			want: counts{In: 15, Out: 4, CacheWrite: map[string]int{"5m": 5}, Reported: in | out}, kept: []string{`"foo":"bar"`}},
		{name: "outputTokens a string", usage: `{"inputTokens":10,"outputTokens":"800","totalTokens":810}`,
			want: counts{In: 10, Reported: in, Unread: []string{"outputTokens"}}, kept: []string{`"outputTokens":"800"`, `"totalTokens":810`}},
		{name: "inputTokens a fraction", usage: `{"inputTokens":1.5,"outputTokens":4,"cacheReadInputTokens":20}`,
			want: counts{Out: 4, CacheRead: 20, Reported: out | cr, Unread: []string{"inputTokens"}}, kept: []string{`"inputTokens":1.5`}},
		{name: "cacheReadInputTokens negative", usage: `{"inputTokens":10,"outputTokens":4,"cacheReadInputTokens":-3}`,
			want: counts{Out: 4, Reported: out, Unread: []string{"cacheReadInputTokens"}}, kept: []string{`"inputTokens":10`, `"cacheReadInputTokens":-3`}},
		{name: "cacheWriteInputTokens a string", usage: `{"inputTokens":10,"outputTokens":4,"cacheWriteInputTokens":"5","cacheDetails":[{"inputTokens":5,"ttl":"1h"}]}`,
			want: counts{Out: 4, CacheWrite: map[string]int{"1h": 5}, Reported: out, Unread: []string{"cacheWriteInputTokens"}},
			kept: []string{`"inputTokens":10`, `"cacheWriteInputTokens":"5"`}},
		{name: "a cache entry's count a string", usage: `{"inputTokens":10,"outputTokens":4,"cacheWriteInputTokens":15,"cacheDetails":[{"inputTokens":10,"ttl":"1h"},{"inputTokens":"5","ttl":"5m"}]}`,
			want: counts{In: 25, Out: 4, CacheWrite: map[string]int{"1h": 10, "": 5}, Reported: in | out, Unread: []string{"cacheDetails.1.inputTokens"}},
			kept: []string{`"cacheDetails":[{"inputTokens":10,"ttl":"1h"},{"inputTokens":"5","ttl":"5m"}]`, `"cacheWriteInputTokens":15`}},
	} {
		u, err := converseUsagePaths(t, c.name, c.usage)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := countsOf(u); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: counts %+v, want %+v", c.name, got, c.want)
		}
		if (len(c.want.Unread) > 0) != (u.UnreadErr() != nil) {
			t.Errorf("%s: UnreadErr %v", c.name, u.UnreadErr())
		}
		// written back, an unread count is written as it came, never as 0
		b, _ := encodeUsage(u, wire.ResponseOptions{})
		enc := string(b)
		for _, k := range c.kept {
			if !strings.Contains(enc, k) {
				t.Errorf("%s: encoded %s, want %s", c.name, enc, k)
			}
		}
		for _, name := range c.want.Unread {
			if strings.Contains(enc, `"`+name+`":0`) {
				t.Errorf("%s: encoded %s writes %s as 0", c.name, enc, name)
			}
		}
	}

	// a usage that is no object cannot be read at all
	for _, usage := range []string{`"x"`, `[1]`} {
		if _, err := converseUsagePaths(t, usage, usage); err == nil {
			t.Errorf("%s: read", usage)
		}
	}
}

// TestConverseEncodeUnstated pins that the encoder writes no count a usage does not state: a usage of
// another dialect with unread counts and counts it leaves at 0 unreported gets no count of 0, no total
// and no negative uncached input.
func TestConverseEncodeUnstated(t *testing.T) {
	for _, c := range []struct {
		name string
		u    neutral.Usage
		want string
	}{
		{"nothing stated", neutral.Usage{}, `{}`},
		{"output unread", neutral.Usage{InputTokens: 10, Reported: neutral.UsageInputTokens,
			Unread: []neutral.UnreadCount{{Name: "completion_tokens", Value: []byte(`"8"`), Count: neutral.CountOf(neutral.UsageOutputTokens)}}},
			`{"inputTokens":10}`},
		{"cache read unread", neutral.Usage{InputTokens: 10, OutputTokens: 2, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens,
			Unread: []neutral.UnreadCount{{Name: "prompt_tokens_details.cached_tokens", Value: []byte(`"8"`), Count: neutral.CountOf(neutral.UsageCacheReadTokens)}}},
			`{"outputTokens":2}`},
		{"cache writes unread", neutral.Usage{InputTokens: 10, OutputTokens: 2, Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens,
			CacheWriteTokens: map[string]int{"1h": 4},
			Unread:           []neutral.UnreadCount{{Name: "cacheWriteInputTokens", Value: []byte(`"8"`), Count: neutral.CountIn(neutral.UsageCacheWrites, "")}}},
			`{"outputTokens":2,"cacheDetails":[{"inputTokens":4,"ttl":"1h"}]}`},
		{"cache over the input", neutral.Usage{InputTokens: 3, CacheReadTokens: 5, OutputTokens: 1,
			Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens},
			`{"outputTokens":1,"cacheReadInputTokens":5}`},
		{"all stated", neutral.Usage{InputTokens: 10, CacheReadTokens: 5, OutputTokens: 1,
			Reported: neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens},
			`{"inputTokens":5,"outputTokens":1,"totalTokens":11,"cacheReadInputTokens":5}`},
	} {
		if got, _ := encodeUsage(&c.u, wire.ResponseOptions{}); string(got) != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
