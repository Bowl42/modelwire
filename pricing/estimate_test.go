package pricing

import (
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/neutral"
)

func speechModel(rule *catalog.BilledCharacters) *catalog.Model {
	return &catalog.Model{Speech: &catalog.Speech{SpeechLimits: catalog.SpeechLimits{BilledCharacters: rule}}}
}

func TestEstimateSpeech(t *testing.T) {
	cp := func(f func(*catalog.BilledCharacters)) *catalog.BilledCharacters {
		r := &catalog.BilledCharacters{Counts: "code_points"}
		if f != nil {
			f(r)
		}
		return r
	}
	han2 := func(r *catalog.BilledCharacters) { r.Weights = []catalog.ScriptWeight{{Script: "Hani", Weight: 2}} }
	turns := []neutral.SpeechTurn{{Speaker: "A", Text: "hi", Style: "calm"}, {Speaker: "Bo", Text: "yes"}}
	for _, c := range []struct {
		name string
		req  neutral.SpeechRequest
		rule *catalog.BilledCharacters
		want string
	}{
		{"code points", neutral.SpeechRequest{Text: "héllo 😀"}, cp(nil), "text_in_characters=7@request"},
		{"UTF-16 units", neutral.SpeechRequest{Text: "héllo 😀"}, cp(func(r *catalog.BilledCharacters) { r.Counts = "utf16_units" }), "text_in_characters=8@request"},
		{"bytes", neutral.SpeechRequest{Text: "héllo 😀"}, cp(func(r *catalog.BilledCharacters) { r.Counts = "bytes" }), "text_in_characters=11@request"},
		{"Han weighs 2, punctuation is Common", neutral.SpeechRequest{Text: "你好，ab"}, cp(han2), "text_in_characters=7@request"},
		{"first listed script decides", neutral.SpeechRequest{Text: "日本かな"}, cp(func(r *catalog.BilledCharacters) {
			r.Weights = []catalog.ScriptWeight{{Script: "Jpan", Weight: 3}, {Script: "Hani", Weight: 2}}
		}), "text_in_characters=12@request"},
		{"counts unstated", neutral.SpeechRequest{Text: "hello"}, cp(func(r *catalog.BilledCharacters) { r.Counts = "unstated" }),
			"text_in_characters!unstated_counting"},
		{"no rule", neutral.SpeechRequest{Text: "hello"}, nil, "text_in_characters!no_rule"},
		{"SSML text only", neutral.SpeechRequest{SSML: true,
			Text: `<?xml version="1.0"?><speak><!-- note --><say-as interpret-as="x>y">a&amp;b</say-as><break time='1s'/>中&#x6587;&#65;<![CDATA[<c>]]>&nbsp;</speak>`},
			cp(func(r *catalog.BilledCharacters) { han2(r); r.SSML = "text_only" }), "text_in_characters=17@request"},
		{"SSML markup counted", neutral.SpeechRequest{SSML: true, Text: `<speak>ab</speak>`},
			cp(func(r *catalog.BilledCharacters) { r.SSML = "markup_counted" }), "text_in_characters=17@request"},
		{"SSML unstated", neutral.SpeechRequest{SSML: true, Text: `<speak>ab</speak>`}, cp(nil), "text_in_characters!unstated_component:ssml"},
		{"markup in plain text is text", neutral.SpeechRequest{Text: `<speak>ab</speak>`}, cp(nil), "text_in_characters=17@request"},
		{"instructions counted", neutral.SpeechRequest{Text: "ab", Instructions: "calm"},
			cp(func(r *catalog.BilledCharacters) { r.Instructions = "counted" }), "text_in_characters=6@request"},
		{"instructions not counted", neutral.SpeechRequest{Text: "ab", Instructions: "calm"},
			cp(func(r *catalog.BilledCharacters) { r.Instructions = "not_counted" }), "text_in_characters=2@request"},
		{"instructions unstated", neutral.SpeechRequest{Text: "ab", Instructions: "calm"}, cp(nil),
			"text_in_characters!unstated_component:instructions"},
		{"no instructions, unstated is no matter", neutral.SpeechRequest{Text: "ab"}, cp(nil), "text_in_characters=2@request"},
		{"turns, text only", neutral.SpeechRequest{Turns: turns}, cp(func(r *catalog.BilledCharacters) { r.Turns = "text_only" }),
			"text_in_characters=5@request"},
		{"turns, all fields", neutral.SpeechRequest{Turns: turns}, cp(func(r *catalog.BilledCharacters) { r.Turns = "all_fields" }),
			"text_in_characters=12@request"},
		{"turns unstated", neutral.SpeechRequest{Turns: turns}, cp(nil), "text_in_characters!unstated_component:turns"},
		{"one turn, unstated: its text", neutral.SpeechRequest{Turns: turns[:1]}, cp(nil), "text_in_characters=2@request"},
		{"every unstated component is listed", neutral.SpeechRequest{SSML: true, Text: "x", Instructions: "y", Turns: turns}, cp(nil),
			"text_in_characters!unstated_component:instructions text_in_characters!unstated_component:ssml text_in_characters!unstated_component:turns"},
		{"empty", neutral.SpeechRequest{}, cp(nil), ""},
	} {
		e, err := EstimateRequest(&c.req, speechModel(c.rule))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		for _, q := range e.Quantities {
			if q.Basis != BasisMeasured || q.From != FromRequest {
				t.Errorf("%s: basis %v, from %v", c.name, q.Basis, q.From)
			}
		}
		if got := settled(e.Quantities, e.Missing); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// The catalog's rule decides; the profile's applies only where the catalog states none.
func TestEstimateRuleSource(t *testing.T) {
	req := &neutral.SpeechRequest{Text: "你好"}
	profile := WithProfile(Profile{CharacterRule: &catalog.BilledCharacters{Counts: "bytes"}})
	for _, c := range []struct {
		name string
		m    *catalog.Model
		opts []Option
		want string
	}{
		{"catalog", speechModel(&catalog.BilledCharacters{Counts: "code_points"}), []Option{profile}, "text_in_characters=2@request"},
		{"profile", speechModel(nil), []Option{profile}, "text_in_characters=6@request"},
		{"profile, no model", nil, []Option{profile}, "text_in_characters=6@request"},
		{"profile, no speech block", &catalog.Model{}, []Option{profile}, "text_in_characters=6@request"},
		{"neither", nil, nil, "text_in_characters!no_rule"},
	} {
		e, err := EstimateRequest(req, c.m, c.opts...)
		if err != nil {
			t.Fatal(err)
		}
		if got := settled(e.Quantities, e.Missing); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	for name, r := range map[string]*catalog.BilledCharacters{
		"unknown script":          {Counts: "code_points", Weights: []catalog.ScriptWeight{{Script: "Hans", Weight: 2}}},
		"unknown counts":          {Counts: "graphemes"},
		"unknown ssml":            {Counts: "code_points", SSML: "counted"},
		"unknown turns":           {Counts: "code_points", Turns: "counted"},
		"unknown instructions":    {Counts: "code_points", Instructions: "text_only"},
		"negative script weights": {Counts: "code_points", Weights: []catalog.ScriptWeight{{Script: "Latn", Weight: -1}}},
	} {
		if _, err := EstimateRequest(req, speechModel(r)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// other request kinds: nothing to count
	for _, req := range []any{&neutral.TranscriptionRequest{}, &neutral.EmbeddingRequest{}, &neutral.Request{}} {
		e, err := EstimateRequest(req, nil)
		if err != nil || len(e.Quantities) != 0 || len(e.Missing) != 0 {
			t.Errorf("%T: %+v %v", req, e, err)
		}
	}
	if _, err := EstimateRequest((*neutral.SpeechRequest)(nil), nil); err == nil {
		t.Error("a nil speech request")
	}
}

// Every script code the library resolves names a unicode table.
func TestScriptsResolve(t *testing.T) {
	for code, tabs := range scripts {
		if len(code) != 4 || code[0] < 'A' || code[0] > 'Z' || len(tabs) == 0 {
			t.Errorf("%s: %d tables", code, len(tabs))
		}
		for _, tab := range tabs {
			if tab == nil {
				t.Errorf("%s: nil table", code)
			}
		}
	}
}

// Counting an SSML document allocates nothing per tag.
func TestSSMLCountAllocs(t *testing.T) {
	if race {
		t.Skip("the race detector changes allocation counts")
	}
	doc := `<speak>` + repeat(`<s>word <break time="1s"/>&amp; more</s>`, 200) + `</speak>`
	c := counter{counts: "code_points", weights: []scriptWeight{{scripts["Hani"], 2}}, markup: true}
	if n := testing.AllocsPerRun(50, func() { c.n = 0; c.addSSML(doc) }); n != 0 {
		t.Errorf("addSSML allocates %v times", n)
	}
	if c.n != int64(200*len("word & more")) {
		t.Errorf("counted %d", c.n)
	}
}

func repeat(s string, n int) string {
	out := ""
	for range n {
		out += s
	}
	return out
}
