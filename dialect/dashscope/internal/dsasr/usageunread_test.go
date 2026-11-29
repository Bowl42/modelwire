package dsasr

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// BenchmarkUsage reads a task answer's usage object on its own (DecodeSecondsUsage).
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"duration":9,"input_tokens":120,"output_tokens":30}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := DecodeSecondsUsage("dashscope.audio_asr", Seconds{Name: "duration", Whole: true}, raw); err != nil {
			b.Fatal(err)
		}
	}
}

// TestSecondsUsageUnread: the counts a usage reads name the count they stand for; Whole seconds that are
// a fraction (5.0 too) are unread, others read exactly; the encoder writes no count the usage does not
// state (no 0 for an unread or unreported count), an unread one of its own dialect as it came.
func TestSecondsUsageUnread(t *testing.T) {
	const name = "dashscope.audio_asr"
	for _, tc := range []struct {
		raw   string
		whole bool
		want  map[string]neutral.UsageCount // unread, by name
		units string
	}{
		{`{"duration":5.0,"input_tokens":1}`, true, map[string]neutral.UsageCount{"duration": audioIn}, ""},
		{`{"duration":2.5}`, false, nil, "2.5"},
		{`{"duration":"3","input_tokens":-1,"output_tokens":1.5}`, false, map[string]neutral.UsageCount{"duration": audioIn,
			"input_tokens": neutral.CountOf(neutral.UsageInputTokens), "output_tokens": neutral.CountOf(neutral.UsageOutputTokens)}, ""},
	} {
		u, err := DecodeSecondsUsage(name, Seconds{Name: "duration", Whole: tc.whole}, []byte(tc.raw))
		if err != nil {
			t.Fatal(err)
		}
		if len(u.Unread) != len(tc.want) || string(u.Units["audio_in_duration"]) != tc.units {
			t.Errorf("%s: unread %v, units %v", tc.raw, u.Unread, u.Units)
		}
		for _, c := range u.Unread {
			if c.Count != tc.want[c.Name] || u.States(c.Count) {
				t.Errorf("%s: %s stands for %+v (stated %v)", tc.raw, c.Name, c.Count, u.States(c.Count))
			}
		}
		if back := AppendSecondsUsage(nil, name, Seconds{Name: "duration", Whole: tc.whole}, u); !wirejson.Equal(back, []byte(tc.raw)) {
			t.Errorf("%s written again as %s", tc.raw, back)
		}
	}
	// a usage of another dialect: its unread and unreported counts are not written
	u := &neutral.Usage{}
	u.AddUnread("usage.input_tokens", []byte(`"7"`), neutral.CountOf(neutral.UsageInputTokens))
	u.AddUnread("usage.seconds", []byte(`-1`), audioIn)
	if back := AppendSecondsUsage(nil, name, Seconds{Name: "duration"}, u); string(back) != `{}` {
		t.Errorf("written as %s", back)
	}
	// a non-zero count an unread entry stands for is not stated: not written
	u = &neutral.Usage{InputTokens: 5, OutputTokens: 2, Reported: neutral.UsageOutputTokens}
	u.AddUnread("usage.input_tokens", []byte(`"5"`), neutral.CountOf(neutral.UsageInputTokens))
	if back := AppendSecondsUsage(nil, name, Seconds{Name: "duration"}, u); string(back) != `{"output_tokens":2}` {
		t.Errorf("written as %s", back)
	}
}
