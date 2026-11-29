package chat

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Only the counts the neutral form holds are read as counts: members of the details objects or of the
// usage it does not read are kept as they came, whatever their values. A known count that is no count (a
// string, a fraction, a negative number) is left out and named in Unread, the others read, through every
// path (answer, stream, DecodeUsage, ScanBody, ScanEvent), and written back as it came, never as 0; only
// a usage that is no object cannot be read at all.
func TestUsageUnread(t *testing.T) {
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
	const all = neutral.UsageInputTokens | neutral.UsageOutputTokens | neutral.UsageCacheReadTokens | neutral.UsageReasoningTokens
	for _, tc := range []struct {
		name, usage       string
		in, out, cached   int
		reasoning         int
		reported          neutral.UsageFields
		unread            []string
		modality          map[string]int
		cost, cacheWrites bool
	}{
		{name: "unknown members", usage: `{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"foo":"bar","x":{"a":1},` +
			`"prompt_tokens_details":{"cached_tokens":4,"foo":"bar","x":{"a":1}},"completion_tokens_details":{"reasoning_tokens":2,"accepted_prediction_tokens":"n","x":{"a":1}}}`,
			in: 10, out: 5, cached: 4, reasoning: 2, reported: all},
		{name: "a string cache hit count", usage: `{"prompt_tokens":10,"completion_tokens":5,"prompt_cache_hit_tokens":"800","prompt_cache_miss_tokens":2}`,
			in: 10, out: 5, reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, unread: []string{"prompt_cache_hit_tokens"}},
		{name: "a string prompt count", usage: `{"prompt_tokens":"800","completion_tokens":5,"total_tokens":805,"prompt_tokens_details":{"cached_tokens":4}}`,
			out: 5, cached: 4, reported: neutral.UsageOutputTokens | neutral.UsageCacheReadTokens, unread: []string{"prompt_tokens"}},
		{name: "a fraction", usage: `{"prompt_tokens":10,"completion_tokens":5.5}`,
			in: 10, reported: neutral.UsageInputTokens, unread: []string{"completion_tokens"}},
		{name: "a string cached count", usage: `{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":"800","audio_tokens":3}}`,
			in: 10, out: 5, reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, unread: []string{"prompt_tokens_details.cached_tokens"},
			modality: map[string]int{"audio": 3}},
		{name: "a negative reasoning count", usage: `{"prompt_tokens":10,"completion_tokens":5,"completion_tokens_details":{"reasoning_tokens":-1}}`,
			in: 10, out: 5, reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, unread: []string{"completion_tokens_details.reasoning_tokens"}},
		{name: "a modality count past an int", usage: `{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":{"image_tokens":99999999999999999999,"cache_write_tokens":3}}`,
			in: 10, out: 5, reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, unread: []string{"prompt_tokens_details.image_tokens"}, cacheWrites: true},
		{name: "details that are no object", usage: `{"prompt_tokens":10,"completion_tokens":5,"prompt_tokens_details":"x","completion_tokens_details":[1]}`,
			in: 10, out: 5, reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, unread: []string{"prompt_tokens_details", "completion_tokens_details"}},
		{name: "a string charge", usage: `{"prompt_tokens":10,"completion_tokens":5,"cost":"0.01"}`,
			in: 10, out: 5, reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, unread: []string{"cost"}},
		{name: "a charge", usage: `{"prompt_tokens":10,"completion_tokens":5,"cost":0.01}`,
			in: 10, out: 5, reported: neutral.UsageInputTokens | neutral.UsageOutputTokens, cost: true},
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
				if u.InputTokens != tc.in || u.OutputTokens != tc.out || u.CacheReadTokens != tc.cached || u.ReasoningTokens != tc.reasoning ||
					u.Reported != tc.reported || strings.Join(names, ",") != strings.Join(tc.unread, ",") || (u.Cost != nil) != tc.cost ||
					(u.CacheWriteTokens != nil) != tc.cacheWrites || len(u.InputByModality) != len(tc.modality) {
					t.Errorf("%s: %+v, unread %v", path, u, names)
				}
				for k, n := range tc.modality {
					if u.InputByModality[k] != n {
						t.Errorf("%s: %s tokens %d, want %d", path, k, u.InputByModality[k], n)
					}
				}
				if (u.UnreadErr() != nil) != (len(tc.unread) > 0) {
					t.Errorf("%s: UnreadErr %v", path, u.UnreadErr())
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
			for _, x := range r.Usage.Unread {
				if !bytes.Contains(back.Body, append([]byte(`":`), x.Value...)) {
					t.Errorf("%s is not written back as it came: %s", x.Name, back.Body)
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
			if err := (codec{}).ScanEvent(wire.RawEvent{Data: []byte(chunk(tc.usage))}, nil, &sc); err != nil || sc.UsageErr != nil || !sc.FinalUsage {
				t.Fatal(err, sc.UsageErr, sc.FinalUsage)
			}
			check("ScanEvent", sc.Usage)
		})
	}
	// a usage that is no object cannot be read at all: the answer's decoder refuses it, the raw paths
	// mark it unreadable
	for _, usage := range []string{`"x"`, `[1]`, `5`} {
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse(body(usage))); err == nil {
			t.Errorf("%s: read", usage)
		}
		if bs, err := (codec{}).ScanBody(body(usage)); err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: ScanBody: %v, %+v", usage, err, bs)
		}
		var sc wire.Scan
		if err := (codec{}).ScanEvent(wire.RawEvent{Data: []byte(chunk(usage))}, nil, &sc); err != nil || sc.UsageErr == nil || sc.Usage != nil {
			t.Errorf("%s: ScanEvent: %v, %+v", usage, err, sc)
		}
	}
}

// A chunk whose usage comes with a choice still open may carry the stream's last usage: the scan marks
// it final at a clean end (UsageAtEnd), never final by itself.
func TestUsageOnOpenChoice(t *testing.T) {
	var sc wire.Scan
	data := []byte(`{"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":null}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	if err := (codec{}).ScanEvent(wire.RawEvent{Data: data}, nil, &sc); err != nil {
		t.Fatal(err)
	}
	if sc.Usage == nil || sc.FinalUsage || !sc.UsageAtEnd {
		t.Errorf("usage %+v, final %v, at end %v", sc.Usage, sc.FinalUsage, sc.UsageAtEnd)
	}
}
