package completions

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageUnread: the usage is the Chat Completions codec's; a known count that is no count is left out
// and named in Unread through every path (answer, stream, DecodeUsage, ScanBody, ScanEvent), the others
// read; unknown members never make the usage unreadable; only a usage that is no object does.
func TestUsageUnread(t *testing.T) {
	body := func(usage string) []byte {
		return []byte(`{"id":"c","object":"text_completion","created":1,"model":"m","choices":[{"text":"hi","index":0,"logprobs":null,"finish_reason":"stop"}],"usage":` + usage + `}`)
	}
	chunk := func(usage string) string {
		return "data: " + `{"id":"c","object":"text_completion","created":1,"model":"m","choices":[{"text":"hi","index":0,"logprobs":null,"finish_reason":"stop"}],"usage":` + usage + "}\n\ndata: [DONE]\n\n"
	}
	for _, tc := range []struct {
		name, usage string
		in, out     int
		reported    neutral.UsageFields
		unread      []string
	}{
		{"unknown members", `{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12,"foo":"bar","x":{"y":1},"prompt_tokens_details":{"cached_tokens":2,"foo":"bar","odd":{"a":1}},"completion_tokens_details":{"reasoning_tokens":1,"accepted_prediction_tokens":"n"}}`,
			5, 7, neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens | neutral.UsageReasoningTokens, nil},
		{"string count", `{"prompt_tokens":"800","completion_tokens":7,"total_tokens":807}`, 0, 7, neutral.UsageOutputTokens, []string{"prompt_tokens"}},
		{"fraction", `{"prompt_tokens":5,"completion_tokens":7.5}`, 5, 0, neutral.UsageInputTokens, []string{"completion_tokens"}},
		{"negative detail", `{"prompt_tokens":5,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":-1}}`, 5, 7, neutral.UsageInputTokens | neutral.UsageOutputTokens, []string{"prompt_tokens_details.cached_tokens"}},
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
				}
				if u.InputTokens != tc.in || u.OutputTokens != tc.out || u.Reported != tc.reported || strings.Join(names, ",") != strings.Join(tc.unread, ",") {
					t.Errorf("%s: %+v, unread %v", path, u, names)
				}
			}
			r, err := c().DecodeResponse(wire.JSONResponse(body(tc.usage)))
			if err != nil {
				t.Fatal(err)
			}
			check("response", r.Usage)
			back, err := c().EncodeResponse(r, wire.ResponseOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range r.Usage.Unread {
				if !bytes.Contains(back.Body, x.Value) {
					t.Errorf("%s not written back as it came: %s", x.Name, back.Body)
				}
			}
			stream := dialecttest.Accumulate(t, dialecttest.Events(t, c(), strings.NewReader(chunk(tc.usage))))
			check("stream", stream.Usage)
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
			data := []byte(strings.TrimSuffix(strings.TrimPrefix(chunk(tc.usage), "data: "), "\n\ndata: [DONE]\n\n"))
			if err := (codec{}).ScanEvent(wire.RawEvent{Data: data}, nil, &sc); err != nil || sc.UsageErr != nil {
				t.Fatal(err, sc.UsageErr)
			}
			check("ScanEvent", sc.Usage)
		})
	}
	// a usage that is no object cannot be read at all
	for _, usage := range []string{`"x"`, `[1]`} {
		if _, err := c().DecodeResponse(wire.JSONResponse(body(usage))); err == nil {
			t.Errorf("%s: read", usage)
		}
		if bs, _ := (codec{}).ScanBody(body(usage)); bs.UsageErr == nil {
			t.Errorf("%s: ScanBody read it: %+v", usage, bs.Usage)
		}
	}
}
