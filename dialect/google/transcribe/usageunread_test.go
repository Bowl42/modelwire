package transcribe

import (
	"bytes"
	"maps"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// unreadNames are the names of a usage's unread counts.
func unreadNames(u *neutral.Usage) []string {
	var out []string
	for _, c := range u.Unread {
		out = append(out, c.Name)
	}
	return out
}

// TestUsageUnread reads the usage's counts one by one through every path (the response decoder,
// DecodeUsage, ScanBody): a member not read as a count never makes the usage unreadable; a count that
// is no count, a list entry's too, is left out alone and named in Unread, the others read the same on
// each path, and written again as it came; a usage that is no object is refused.
func TestUsageUnread(t *testing.T) {
	c := codec{}
	const (
		in = neutral.UsageInputTokens
		ot = neutral.UsageOutputTokens
		rs = neutral.UsageReasoningTokens
		ti = neutral.UsageToolInputTokens
	)
	for _, x := range []struct {
		name          string
		usage         string
		input, output int
		reported      neutral.UsageFields
		inBy, outBy   map[string]int
		unread        []string
	}{
		{"unknown members", `{"total_input_tokens":10,"total_output_tokens":4,"future":"x","future_details":{"a":"b"},` +
			`"input_tokens_by_modality":[{"modality":"audio","tokens":10,"note":"x"}]}`,
			10, 4, in | ot, map[string]int{"audio": 10}, nil, nil},
		{"string", `{"total_input_tokens":"800","total_output_tokens":4,"total_thought_tokens":1}`,
			0, 5, ot | rs, nil, nil, []string{"total_input_tokens"}},
		{"fraction", `{"total_input_tokens":10,"total_output_tokens":4.5}`,
			10, 0, in, nil, nil, []string{"total_output_tokens"}}, // the thoughts' sum not stated
		{"negative tool use", `{"total_input_tokens":10,"total_tool_use_tokens":-1,"total_output_tokens":4}`,
			0, 4, ot, nil, nil, []string{"total_tool_use_tokens"}},
		{"list entry", `{"total_input_tokens":12,"total_tool_use_tokens":2,"input_tokens_by_modality":[{"modality":"text","tokens":2},{"modality":"audio","tokens":"10"}],` +
			`"tool_use_tokens_by_modality":[{"modality":"text","tokens":2}],"total_output_tokens":3,"output_tokens_by_modality":[{"modality":"text","tokens":-3}]}`,
			14, 3, in | ti | ot, map[string]int{"text": 4}, map[string]int{},
			[]string{"input_tokens_by_modality.1.tokens", "output_tokens_by_modality.0.tokens"}},
	} {
		body := `{"id":"v1_1","model":"gemini-3.8-flash","object":"interaction","status":"completed",` +
			`"steps":[{"type":"model_output","content":[{"type":"text","text":"Hello!"}]}],"usage":` + x.usage + `}`
		check := func(path string, u *neutral.Usage) {
			t.Helper()
			if u == nil {
				t.Errorf("%s: %s: no usage", x.name, path)
				return
			}
			for _, c := range u.Unread {
				if c.Count != (neutral.UsageCount{}) && u.States(c.Count) {
					t.Errorf("%s: %s: %s stated and unread", x.name, path, c.Name)
				}
			}
			if u.InputTokens != x.input || u.OutputTokens != x.output || u.Reported != x.reported || !maps.Equal(u.InputByModality, x.inBy) ||
				!maps.Equal(u.OutputByModality, x.outBy) || !slices.Equal(unreadNames(u), x.unread) {
				t.Errorf("%s: %s: input %d output %d reported %v by modality %v %v unread %v", x.name, path,
					u.InputTokens, u.OutputTokens, u.Reported, u.InputByModality, u.OutputByModality, unreadNames(u))
			}
		}
		r, err := c.DecodeResponse(wire.JSONResponse([]byte(body)))
		if err != nil {
			t.Fatalf("%s: decode: %v", x.name, err)
		}
		check("DecodeResponse", r.Usage)
		u, _, err := c.DecodeUsage([]byte(x.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", x.name, err)
		}
		check("DecodeUsage", u)
		bs, err := c.ScanBody([]byte(body))
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody: %v %v", x.name, err, bs.UsageErr)
		}
		check("ScanBody", bs.Usage)
		out, err := c.EncodeResponse(r, wire.ResponseOptions{})
		if err != nil {
			t.Fatalf("%s: encode: %v", x.name, err)
		}
		for _, n := range r.Usage.Unread {
			if !bytes.Contains(out.Body, n.Value) {
				t.Errorf("%s: %s written as %s", x.name, n.Name, out.Body)
			}
		}
		back, err := c.DecodeResponse(out)
		if err != nil {
			t.Fatalf("%s: decode again: %v", x.name, err)
		}
		check("written again", back.Usage)
	}
	for _, usage := range []string{`"x"`, `[1]`} {
		body := `{"id":"v1_1","object":"interaction","status":"completed","steps":[],"usage":` + usage + `}`
		if _, err := c.DecodeResponse(wire.JSONResponse([]byte(body))); err == nil {
			t.Errorf("%s: decoded", usage)
		}
		if bs, err := c.ScanBody([]byte(body)); err != nil || bs.UsageErr == nil || bs.Usage != nil {
			t.Errorf("%s: ScanBody %v %v", usage, err, bs.UsageErr)
		}
	}
}

// TestEncodeUsageUnstated writes a usage of another dialect: a count it does not state, or names unread,
// is left out, never written as 0; a difference below 0, or with a part named unread, is left out; no
// total is computed.
func TestEncodeUsageUnstated(t *testing.T) {
	const (
		in = neutral.UsageInputTokens
		ot = neutral.UsageOutputTokens
		rs = neutral.UsageReasoningTokens
		ti = neutral.UsageToolInputTokens
	)
	unread := func(f neutral.UsageFields) []neutral.UnreadCount {
		return []neutral.UnreadCount{{Name: "x", Value: []byte(`"1"`), Count: neutral.CountOf(f)}}
	}
	for _, c := range []struct {
		name string
		u    *neutral.Usage
		want string
	}{
		{"none", &neutral.Usage{}, `{}`},
		{"output unread", &neutral.Usage{InputTokens: 4, Reported: in, Unread: unread(ot)}, `{"total_input_tokens":4}`},
		{"tool input past input", &neutral.Usage{InputTokens: 4, ToolInputTokens: 6, Reported: in | ti}, `{"total_tool_use_tokens":6}`},
		{"reasoning past output", &neutral.Usage{OutputTokens: 3, ReasoningTokens: 5, Reported: ot | rs}, `{"total_thought_tokens":5}`},
		{"reasoning unread", &neutral.Usage{OutputTokens: 3, Reported: ot, Unread: unread(rs)}, `{}`},
		{"modality below 0", &neutral.Usage{InputTokens: 4, Reported: in, InputByModality: map[string]int{"text": 4, "audio": -1}},
			`{"input_tokens_by_modality":[{"modality":"text","tokens":4}],"total_input_tokens":4}`},
	} {
		got, err := encodeUsage(c.u)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
