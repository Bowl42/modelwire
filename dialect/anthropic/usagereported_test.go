package anthropic

import (
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// TestUsageReported pins what a usage object states: a count present as 0 is reported, one left out (or
// null) is not, the input total is reported by input_tokens whether the cache counts come or not, and a
// stream's usage is the union of what message_start and message_delta state.
func TestUsageReported(t *testing.T) {
	const (
		in  = neutral.UsageInputTokens
		out = neutral.UsageOutputTokens
		cr  = neutral.UsageCacheReadTokens
	)
	for _, c := range []struct {
		name string
		raw  string
		want neutral.UsageFields
	}{
		{"zeros", `{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`, in | out | cr},
		{"no cache counts", `{"input_tokens":12,"output_tokens":3}`, in | out},
		{"delta", `{"output_tokens":15}`, out},
		{"null", `{"input_tokens":null,"output_tokens":1,"cache_read_input_tokens":null}`, out},
	} {
		u, _, err := decodeUsage([]byte(c.raw))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Reported != c.want {
			t.Errorf("%s: Reported %v, want %v", c.name, u.Reported, c.want)
		}
	}
	start, _, _ := decodeUsage([]byte(`{"input_tokens":12,"cache_read_input_tokens":0,"output_tokens":1}`))
	raw := []byte(`{"output_tokens":15}`)
	delta, _, _ := decodeUsage(raw)
	if u := neutral.Merge(start, delta); u.Reported != in|out|cr || u.InputTokens != 12 || u.OutputTokens != 15 {
		t.Errorf("merged %+v, want the union of what both events state", u)
	}
}

// Reported zeros are written back: cache counts the upstream stated as 0 come back as 0, and counts it
// left out stay out.
func TestReportedZerosWritten(t *testing.T) {
	for raw, want := range map[string][]string{
		`{"input_tokens":5,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}`: {`"cache_creation_input_tokens":0`, `"cache_read_input_tokens":0`},
		`{"input_tokens":5,"cache_read_input_tokens":0,"output_tokens":1}`:                                 {`"cache_read_input_tokens":0`},
		`{"input_tokens":5,"cache_creation_input_tokens":0,"output_tokens":1}`:                             {`"cache_creation_input_tokens":0`},
		`{"input_tokens":5,"output_tokens":1}`:                                                             nil,
	} {
		u, _, err := decodeUsage([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		got := string(encodeUsageOf(u))
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: wrote %s, without %s", raw, got, w)
			}
		}
		for _, m := range []string{"cache_creation_input_tokens", "cache_read_input_tokens"} {
			if strings.Contains(got, m) && !strings.Contains(raw, m) {
				t.Errorf("%s: wrote %s, with %s it did not state", raw, got, m)
			}
		}
	}
}

// A response decoded from this dialect encodes again with no loss: its own stop reason (StopDetail) is
// the stop_reason written.
func TestOwnStopDetailWritten(t *testing.T) {
	for _, sr := range []string{"end_turn", "max_tokens", "stop_sequence", "tool_use", "pause_turn", "refusal"} {
		body := `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"hi"}],"stop_reason":"` + sr + `","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}`
		r, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		d := &wire.Diagnosis{}
		w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: d})
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Issues) > 0 {
			t.Errorf("%s: losses %v", sr, d.Issues)
		}
		if !strings.Contains(string(w.Body), `"stop_reason":"`+sr+`"`) {
			t.Errorf("%s: wrote %s", sr, w.Body)
		}
	}
}
