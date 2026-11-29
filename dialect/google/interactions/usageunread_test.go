package interactions

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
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

// usageInteraction is a completed interaction whose usage is usage.
func usageInteraction(usage string) string {
	return `{"id":"v1_1","object":"interaction","model":"gemini-4-hydrogen","status":"completed","steps":[],"usage":` + usage + `}`
}

// TestUsageUnread reads the usage's counts one by one through every path (the response decoder, the
// stream decoder, DecodeUsage, ScanBody, ScanEvent): a member not read as a count never makes the usage
// unreadable; a count that is no count, total_tool_use_tokens and the list entries' too, is left out
// alone and named in Unread, the others read the same on each path; a usage that is no object is
// refused.
func TestUsageUnread(t *testing.T) {
	c, err := wire.CodecOf[wire.Codec](Name)
	if err != nil {
		t.Fatal(err)
	}
	const (
		in = neutral.UsageInputTokens
		ot = neutral.UsageOutputTokens
		ti = neutral.UsageToolInputTokens
	)
	for _, x := range []struct {
		name          string
		usage         string
		input, output int
		reported      neutral.UsageFields
		inBy, tools   map[string]int
		unread        []string
	}{
		{"unknown members", `{"total_input_tokens":10,"total_output_tokens":4,"future":"x","future_details":{"a":"b"},` +
			`"input_tokens_by_modality":[{"modality":"text","tokens":10,"note":"x"}],"grounding_tool_count":[{"type":"google_search","count":2,"x":{}}]}`,
			10, 4, in | ot, map[string]int{"text": 10}, map[string]int{"google_search_queries": 2}, nil},
		{"string", `{"total_input_tokens":"800","total_output_tokens":4,"total_tool_use_tokens":3}`,
			0, 4, ot | ti, nil, nil, []string{"total_input_tokens"}},
		{"tool use fraction", `{"total_input_tokens":10,"total_output_tokens":4,"total_tool_use_tokens":2.5}`,
			0, 4, ot, nil, nil, []string{"total_tool_use_tokens"}},
		{"negative thoughts", `{"total_input_tokens":10,"total_output_tokens":4,"total_thought_tokens":-1}`,
			10, 0, in, nil, nil, []string{"total_thought_tokens"}},
		{"list entry", `{"total_input_tokens":12,"input_tokens_by_modality":[{"modality":"text","tokens":9},{"modality":"image","tokens":"3"}],` +
			`"total_tool_use_tokens":2,"tool_use_tokens_by_modality":[{"modality":"text","tokens":2}]}`,
			14, 0, in | ti, map[string]int{"text": 11}, nil, []string{"input_tokens_by_modality.1.tokens"}},
		{"tool list entry", `{"total_input_tokens":12,"input_tokens_by_modality":[{"modality":"text","tokens":9},{"modality":"image","tokens":3}],` +
			`"total_tool_use_tokens":2,"tool_use_tokens_by_modality":[{"modality":"text","tokens":-2}]}`,
			14, 0, in | ti, map[string]int{"image": 3}, nil, []string{"tool_use_tokens_by_modality.0.tokens"}},
		{"grounding entry", `{"total_input_tokens":1,"grounding_tool_count":[{"type":"google_search","count":"2"},{"type":"google_maps","count":1}]}`,
			1, 0, in, nil, map[string]int{"google_maps_queries": 1}, []string{"grounding_tool_count.0.count"}},
	} {
		body := usageInteraction(x.usage)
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
				!maps.Equal(u.ToolUses, x.tools) || !slices.Equal(unreadNames(u), x.unread) {
				t.Errorf("%s: %s: input %d output %d reported %v by modality %v tools %v unread %v", x.name, path,
					u.InputTokens, u.OutputTokens, u.Reported, u.InputByModality, u.ToolUses, unreadNames(u))
			}
		}
		r, err := c.DecodeResponse(wire.JSONResponse([]byte(body)))
		if err != nil {
			t.Fatalf("%s: decode: %v", x.name, err)
		}
		check("DecodeResponse", r.Usage)
		u, _, err := codec{}.DecodeUsage([]byte(x.usage))
		if err != nil {
			t.Fatalf("%s: DecodeUsage: %v", x.name, err)
		}
		check("DecodeUsage", u)
		stream := `event: interaction.completed` + "\n" + `data: {"interaction":` + body + `,"event_type":"interaction.completed"}` + "\n\n"
		var last *neutral.Usage
		for _, e := range dialecttest.Events(t, c, strings.NewReader(stream)) {
			switch {
			case e.Type == neutral.EventUsage:
				last = e.Usage
			case e.Type == neutral.EventEnd && e.Response != nil && e.Response.Usage != nil:
				last = e.Response.Usage
			}
		}
		check("stream", last)
		bs, err := codec{}.ScanBody([]byte(body))
		if err != nil || bs.UsageErr != nil {
			t.Fatalf("%s: ScanBody: %v %v", x.name, err, bs.UsageErr)
		}
		check("ScanBody", bs.Usage)
		var sc wire.Scan
		ev := wire.RawEvent{Data: []byte(`{"interaction":` + body + `,"event_type":"interaction.completed"}`)}
		if err := (codec{}).ScanEvent(ev, nil, &sc); err != nil || sc.UsageErr != nil {
			t.Fatalf("%s: ScanEvent: %v %v", x.name, err, sc.UsageErr)
		}
		check("ScanEvent", sc.Usage)
		// written again, an unread count is as it came, never 0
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
		body := usageInteraction(usage)
		if _, err := c.DecodeResponse(wire.JSONResponse([]byte(body))); err == nil {
			t.Errorf("%s: decoded", usage)
		}
		if bs, err := (codec{}).ScanBody([]byte(body)); err != nil || bs.UsageErr == nil || bs.Usage != nil {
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
		{"below 0", &neutral.Usage{InputTokens: 4, Reported: in, InputByModality: map[string]int{"text": 4, "audio": -1},
			ToolUses: map[string]int{"google_search_queries": -2}}, `{"total_input_tokens":4,"input_tokens_by_modality":[{"modality":"text","tokens":4}]}`},
	} {
		if got := encodeUsage(c.u); string(got) != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
