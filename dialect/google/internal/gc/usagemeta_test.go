package gc

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/Bowl42/modelwire/internal/jsontest"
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

// TestReadUsageUnread pins how ReadUsage reads counts one by one: a member it does not read as a count
// (at the top or in a modality list entry) never makes usage unreadable; a count that is no count is
// left out alone, its name and value in Unread, the other counts read; only an object that is none is
// an error.
func TestReadUsageUnread(t *testing.T) {
	const (
		in = neutral.UsageInputTokens
		ot = neutral.UsageOutputTokens
		cr = neutral.UsageCacheReadTokens
		rs = neutral.UsageReasoningTokens
		ti = neutral.UsageToolInputTokens
	)
	for _, c := range []struct {
		name               string
		raw                string
		input, output, rsn int
		reported           neutral.UsageFields
		inBy, outBy        map[string]int
		unread             []string
		counts             []neutral.UsageCount // the counts the unread stand for
		back               string               // as AppendUsage writes it again, where not raw
	}{
		{name: "unknown members", raw: `{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14,"futureCount":"x","futureDetails":{"a":"b"},` +
			`"promptTokensDetails":[{"modality":"TEXT","tokenCount":10,"note":"x","more":{"a":1}}]}`,
			input: 10, output: 4, reported: in | ot, inBy: map[string]int{"text": 10}},
		{name: "string count", raw: `{"promptTokenCount":"800","candidatesTokenCount":4,"thoughtsTokenCount":2,"cachedContentTokenCount":3}`,
			output: 6, rsn: 2, reported: ot | rs | cr, unread: []string{"promptTokenCount"}, counts: []neutral.UsageCount{neutral.CountOf(in)}},
		{name: "fraction count", raw: `{"promptTokenCount":10,"candidatesTokenCount":4.5,"thoughtsTokenCount":2}`,
			input: 10, rsn: 2, reported: in | rs, unread: []string{"candidatesTokenCount"}, counts: []neutral.UsageCount{neutral.CountOf(ot)}},
		{name: "negative count", raw: `{"promptTokenCount":10,"toolUsePromptTokenCount":-3,"candidatesTokenCount":4}`,
			output: 4, reported: ot, unread: []string{"toolUsePromptTokenCount"}, counts: []neutral.UsageCount{neutral.CountOf(in)}},
		{name: "snake case", raw: `{"prompt_token_count":10,"thoughts_token_count":"2","candidates_token_count":4}`,
			input: 10, reported: in, unread: []string{"thoughts_token_count"}, counts: []neutral.UsageCount{neutral.CountOf(ot)},
			back: `{"promptTokenCount":10,"thoughtsTokenCount":"2","candidatesTokenCount":4}`},
		{name: "list entry", raw: `{"promptTokenCount":1200,"promptTokensDetails":[{"modality":"TEXT","tokenCount":900},{"modality":"IMAGE","tokenCount":"300"}]}`,
			input: 1200, reported: in, inBy: map[string]int{"text": 900}, unread: []string{"promptTokensDetails.1.tokenCount"},
			counts: []neutral.UsageCount{neutral.CountIn(neutral.UsageInputByModality, "image")}},
		{name: "list entry with a total", raw: `{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14,` +
			`"candidatesTokensDetails":[{"modality":"TEXT","tokenCount":"4"}]}`,
			input: 10, output: 4, reported: in | ot, outBy: map[string]int{}, unread: []string{"candidatesTokensDetails.0.tokenCount"},
			counts: []neutral.UsageCount{neutral.CountIn(neutral.UsageOutputByModality, "text")}},
		{name: "list entry snake case", raw: `{"prompt_token_count":5,"candidates_tokens_details":[{"modality":"AUDIO","token_count":-1},{"modality":"TEXT","token_count":5}]}`,
			input: 5, reported: in, outBy: map[string]int{"text": 5}, unread: []string{"candidates_tokens_details.0.token_count"},
			counts: []neutral.UsageCount{neutral.CountIn(neutral.UsageOutputByModality, "audio")},
			back:   `{"promptTokenCount":5,"candidatesTokensDetails":[{"modality":"AUDIO","token_count":-1},{"modality":"TEXT","token_count":5}]}`},
		{name: "tool list entry", raw: `{"promptTokenCount":10,"toolUsePromptTokenCount":5,` +
			`"promptTokensDetails":[{"modality":"TEXT","tokenCount":8},{"modality":"IMAGE","tokenCount":2}],` +
			`"toolUsePromptTokensDetails":[{"modality":"TEXT","tokenCount":"5"}]}`,
			input: 15, reported: in | ti, inBy: map[string]int{"image": 2}, unread: []string{"toolUsePromptTokensDetails.0.tokenCount"},
			counts: []neutral.UsageCount{neutral.CountIn(neutral.UsageInputByModality, "text")}},
		{name: "list not a list", raw: `{"promptTokenCount":10,"promptTokensDetails":{"modality":"TEXT"}}`,
			input: 10, reported: in, unread: []string{"promptTokensDetails"}, counts: []neutral.UsageCount{{}}},
		{name: "tool list beside no list", raw: `{"promptTokenCount":10,"toolUsePromptTokenCount":2,"promptTokensDetails":"x",` +
			`"toolUsePromptTokensDetails":[{"modality":"TEXT","tokenCount":-2}]}`,
			input: 12, reported: in | ti, unread: []string{"promptTokensDetails", "toolUsePromptTokensDetails.0.tokenCount"},
			counts: []neutral.UsageCount{{}, neutral.CountIn(neutral.UsageInputByModality, "text")}},
	} {
		u, _, err := ReadUsage("o", []byte(c.raw))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.InputTokens != c.input || u.OutputTokens != c.output || u.ReasoningTokens != c.rsn || u.Reported != c.reported {
			t.Errorf("%s: input %d output %d reasoning %d reported %v", c.name, u.InputTokens, u.OutputTokens, u.ReasoningTokens, u.Reported)
		}
		if !maps.Equal(u.InputByModality, c.inBy) || !maps.Equal(u.OutputByModality, c.outBy) {
			t.Errorf("%s: by modality %v %v", c.name, u.InputByModality, u.OutputByModality)
		}
		if got := unreadNames(u); !slices.Equal(got, c.unread) {
			t.Errorf("%s: unread %v, want %v", c.name, got, c.unread)
		}
		for i, x := range u.Unread {
			if i < len(c.counts) && x.Count != c.counts[i] {
				t.Errorf("%s: %s stands for %+v, want %+v", c.name, x.Name, x.Count, c.counts[i])
			}
			if x.Count != (neutral.UsageCount{}) && u.States(x.Count) {
				t.Errorf("%s: %s stated and unread", c.name, x.Name)
			}
		}
		// written again, an unread count is as it came, never 0
		back := c.raw
		if c.back != "" {
			back = c.back
		}
		jsontest.Same(t, c.name, []byte(back), AppendUsage(nil, "o", u, ""))
	}
	for _, raw := range []string{`"x"`, `[1]`, `{"promptTokenCount":1,"promptTokenCount":2}`, `{"promptTokenCount":`} {
		if _, _, err := ReadUsage("o", []byte(raw)); err == nil {
			t.Errorf("%s: read", raw)
		}
	}
}

// TestModalityCounts reads a modality list's entries one by one.
func TestModalityCounts(t *testing.T) {
	for _, c := range []struct {
		raw    string
		want   map[string]int
		exact  bool
		unread []string
	}{
		{`[{"modality":"TEXT","tokenCount":3},{"modality":"IMAGE"}]`, map[string]int{"text": 3}, false, nil}, // a count left out is not stated
		{`null`, map[string]int{}, true, nil},
		{`[{"modality":"TEXT","tokenCount":null},{"modality":"IMAGE","tokenCount":2}]`, map[string]int{"image": 2}, false, nil},
		{`[{"modality":"TEXT","tokenCount":3},{"modality":"TEXT","tokenCount":2},{"modality":"AUDIO","tokenCount":1}]`, map[string]int{"audio": 1}, false, nil},
		{`[{"modality":"TEXT","tokenCount":3,"x":"y"}]`, map[string]int{"text": 3}, false, nil},
		{`[{"tokenCount":"3"},5,{"modality":"TEXT","tokenCount":1e2}]`, map[string]int{}, false, []string{"l.0.tokenCount", "l.2.tokenCount"}},
		{`"TEXT"`, nil, false, []string{"l"}},
	} {
		u := &neutral.Usage{}
		m, exact := ModalityCounts(u, "l", []byte(c.raw), neutral.UsageInputByModality)
		if !maps.Equal(m, c.want) || (m == nil) != (c.want == nil) || exact != c.exact || !slices.Equal(unreadNames(u), c.unread) {
			t.Errorf("%s: %v %v unread %v", c.raw, m, exact, unreadNames(u))
		}
	}
}

// TestAppendUsageUnstated writes a usage of another dialect: a count it does not state, or names unread,
// is left out, never written as 0; a difference below 0 is left out; a total only where both summands
// are stated and nothing is unread.
func TestAppendUsageUnstated(t *testing.T) {
	const (
		in = neutral.UsageInputTokens
		ot = neutral.UsageOutputTokens
		rs = neutral.UsageReasoningTokens
		ti = neutral.UsageToolInputTokens
	)
	for _, c := range []struct {
		name string
		u    *neutral.Usage
		want string
	}{
		{"none", nil, `{}`},
		{"input only", &neutral.Usage{InputTokens: 4, Reported: in}, `{"promptTokenCount":4}`},
		{"both", &neutral.Usage{InputTokens: 4, OutputTokens: 2, Reported: in | ot}, `{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}`},
		{"output unread", &neutral.Usage{InputTokens: 4, Reported: in,
			Unread: []neutral.UnreadCount{{Name: "output_tokens", Value: []byte(`"2"`), Count: neutral.CountOf(ot)}}}, `{"promptTokenCount":4}`},
		{"unread beside both", &neutral.Usage{InputTokens: 4, OutputTokens: 2, Reported: in | ot,
			Unread: []neutral.UnreadCount{{Name: "x", Value: []byte(`"2"`), Count: neutral.CountOf(neutral.UsageCacheReadTokens)}}},
			`{"promptTokenCount":4,"candidatesTokenCount":2}`},
		{"tool input past input", &neutral.Usage{InputTokens: 4, ToolInputTokens: 6, Reported: in | ti}, `{"toolUsePromptTokenCount":6}`},
		{"reasoning past output", &neutral.Usage{OutputTokens: 3, ReasoningTokens: 5, Reported: ot | rs}, `{"thoughtsTokenCount":5}`},
		{"reasoning unread", &neutral.Usage{OutputTokens: 3, Reported: ot,
			Unread: []neutral.UnreadCount{{Name: "r", Value: []byte(`"1"`), Count: neutral.CountOf(rs)}}}, `{}`},
	} {
		jsontest.Same(t, c.name, []byte(c.want), AppendUsage(nil, "o", c.u, ""))
	}
}

// TestAppendUsageKeptListUnstated writes a usage whose modality count a later report named unread while
// its lists kept in Extra still hold the readable value: the entry is written as the value that came
// unread, never the readable one, unless a list of its map carries it as no count already.
func TestAppendUsageKeptListUnstated(t *testing.T) {
	text := neutral.CountIn(neutral.UsageInputByModality, "text")
	unread := []neutral.UnreadCount{{Name: "x", Value: []byte(`"7"`), Count: text}}
	for _, c := range []struct {
		name string
		kept map[string]json.RawMessage
		want string
	}{
		{"tool list", map[string]json.RawMessage{"toolUsePromptTokensDetails": json.RawMessage(`[{"modality":"TEXT","tokenCount":350}]`)},
			`{"promptTokenCount":4,"toolUsePromptTokensDetails":[{"modality":"TEXT","tokenCount":"7"}]}`},
		{"carried", map[string]json.RawMessage{"promptTokensDetails": json.RawMessage(`[{"modality":"TEXT","token_count":8}]`),
			"toolUsePromptTokensDetails": json.RawMessage(`[{"modality":"TEXT","tokenCount":-1}]`)},
			`{"promptTokenCount":4,"promptTokensDetails":[{"modality":"TEXT","token_count":8}],"toolUsePromptTokensDetails":[{"modality":"TEXT","tokenCount":-1}]}`},
	} {
		u := &neutral.Usage{InputTokens: 4, Reported: neutral.UsageInputTokens, Unread: unread, Extra: neutral.Extra{"o": c.kept}}
		got := AppendUsage(nil, "o", u, "")
		jsontest.Same(t, c.name, []byte(c.want), got)
		back, _, err := ReadUsage("o", got)
		if err != nil || back.States(text) {
			t.Errorf("%s: read back %+v %v", c.name, back, err)
		}
	}
}

// TestAppendUsagePartsOfSums writes a usage that states a part of a sum but not the sum (another
// dialect's output unread beside its reasoning, its input unread beside a tool-use count): the part is
// left out and reported (UsagePartsLeftOut), since ReadUsage would read it alone as the sum; kept as it
// came (the same dialect), it is written again.
func TestAppendUsagePartsOfSums(t *testing.T) {
	out := neutral.CountOf(neutral.UsageOutputTokens)
	in := neutral.CountOf(neutral.UsageInputTokens)
	for _, c := range []struct {
		name string
		u    *neutral.Usage
		want string
		lost []string
	}{
		{"output unread", &neutral.Usage{InputTokens: 10, ReasoningTokens: 512, Reported: neutral.UsageInputTokens | neutral.UsageReasoningTokens,
			Unread: []neutral.UnreadCount{{Name: "completion_tokens", Value: []byte(`"640"`), Count: out}}},
			`{"promptTokenCount":10}`, []string{"usage.reasoning_tokens"}},
		{"input unread", &neutral.Usage{ToolInputTokens: 40, OutputTokens: 5, Reported: neutral.UsageToolInputTokens | neutral.UsageOutputTokens,
			Unread: []neutral.UnreadCount{{Name: "prompt_tokens", Value: []byte(`"9"`), Count: in}}},
			`{"candidatesTokenCount":5}`, []string{"usage.tool_input_tokens"}},
	} {
		got := AppendUsage(nil, "o", c.u, "")
		jsontest.Same(t, c.name, []byte(c.want), got)
		if l := UsagePartsLeftOut(c.u, "o"); !slices.Equal(l, c.lost) {
			t.Errorf("%s: left out %v", c.name, l)
		}
		back, _, _ := ReadUsage("o", got)
		if back.States(out) && !c.u.States(out) || back.States(in) && !c.u.States(in) {
			t.Errorf("%s: read back states a sum: %+v", c.name, back)
		}
	}
	// the same dialect: thoughts read beside candidates unread are kept, and written again
	raw := `{"promptTokenCount":10,"candidatesTokenCount":"64","thoughtsTokenCount":210}`
	u, _, _ := ReadUsage("o", []byte(raw))
	jsontest.Same(t, "same dialect", []byte(raw), AppendUsage(nil, "o", u, ""))
	if l := UsagePartsLeftOut(u, "o"); l != nil {
		t.Errorf("same dialect: left out %v", l)
	}
}

// A modality entry that leaves its tokenCount out states no count for its modality (never 0): the key is
// absent, and so is the key of a sum holding it (the prompt and tool-use lists added); the list is
// written back as it came.
func TestModalityCountLeftOut(t *testing.T) {
	raw := `{"promptTokenCount":10,"toolUsePromptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":17,` +
		`"promptTokensDetails":[{"modality":"TEXT","tokenCount":8},{"modality":"IMAGE"}],` +
		`"toolUsePromptTokensDetails":[{"modality":"IMAGE","tokenCount":5}]}`
	u, _, err := ReadUsage("o", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := u.InputByModality["image"]; ok || u.InputByModality["text"] != 8 || len(u.Unread) != 0 {
		t.Errorf("%+v", u)
	}
	if !u.States(neutral.CountOf(neutral.UsageInputTokens)) || u.States(neutral.CountIn(neutral.UsageInputByModality, "image")) {
		t.Errorf("states %+v", u)
	}
	jsontest.Same(t, "written back", []byte(raw), AppendUsage(nil, "o", u, ""))
}

// TestReadUsageKeepsTotal keeps totalTokenCount where the writer would not compute it again (a summand
// not stated: a blocked prompt states no candidates): written back, the total is as it came.
func TestReadUsageKeepsTotal(t *testing.T) {
	for _, raw := range []string{
		`{"promptTokenCount":5,"totalTokenCount":5}`,
		`{"promptTokenCount":5,"promptTokensDetails":[{"modality":"TEXT"}],"totalTokenCount":5}`,
		`{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}`,
	} {
		u, _, err := ReadUsage("o", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, raw, []byte(raw), AppendUsage(nil, "o", u, ""))
	}
}
