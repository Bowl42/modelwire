package wire

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Every control that lists a path on a dialect gives it the same role, flag and selects: a decoder
// reads a path one way whichever control a body turns out to use.
func TestControlsAgreeOnPaths(t *testing.T) {
	type key struct{ dialect, path string }
	seen := map[key]catalog.ControlField{}
	owner := map[key]string{}
	names := sortedKeys(catalog.Vocabulary().Controls)
	for _, name := range names {
		for _, f := range catalog.Vocabulary().Controls[name].Fields {
			k := key{f.Dialect, f.Path}
			prev, ok := seen[k]
			if !ok {
				seen[k], owner[k] = f, name
				continue
			}
			pf, _ := json.Marshal(prev.Flag)
			ff, _ := json.Marshal(f.Flag)
			ps, _ := json.Marshal(prev.Selects)
			fs, _ := json.Marshal(f.Selects)
			if prev.Role != f.Role || !wirejson.Equal(pf, ff) || !wirejson.Equal(ps, fs) {
				t.Errorf("%s %s: %s and %s disagree (%s %s %s / %s %s %s)", f.Dialect, f.Path, owner[k], name,
					prev.Role, pf, ps, f.Role, ff, fs)
			}
		}
	}
}

// A dialect's own control lists the dialect.
func TestOwnControls(t *testing.T) {
	reg := catalog.Vocabulary()
	for d, own := range reg.OwnControls {
		if _, ok := reg.Dialects[d]; !ok {
			t.Errorf("own control of unknown dialect %s", d)
		}
		if len(controlFields(reg.Controls[own.Control], d, "")) == 0 {
			t.Errorf("%s: own control %s lists no field on it", d, own.Control)
		}
		if own.Source == nil {
			t.Errorf("%s: no source", d)
		} else if p, ok := reg.Page(*own.Source); !ok || p.URL == "" {
			t.Errorf("%s: no source", d)
		}
	}
}

func model(t *testing.T, id, dialect string) *catalog.Model {
	t.Helper()
	if id == "" {
		return nil
	}
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model(id)
	if !ok {
		t.Fatalf("no %s in the catalog", id)
	}
	v, err := m.For(dialect)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func fieldsJSON(fs []ThinkingField) string {
	var parts []string
	for _, f := range fs {
		parts = append(parts, f.Path+"="+string(f.Value))
	}
	return strings.Join(parts, " ")
}

// issuePaths lists the paths of the issues (notes say how a setting was sent).
func issuePaths(d *Diagnosis) string {
	var out []string
	for _, i := range d.Issues {
		out = append(out, i.Path)
	}
	return strings.Join(out, " ")
}

// One case per registry control, against real catalog models: the fields a setting renders to and the
// settings dropped.
func TestEncodeThinking(t *testing.T) {
	yes, no := true, false
	n := func(v int) *int { return &v }
	for _, tc := range []struct {
		control, model, dialect, root string
		in                            neutral.Thinking
		want, warns                   string
	}{
		{"anthropic_thinking", "claude-fable-5", "anthropic.messages", "", neutral.Thinking{Level: "high", Display: "summarized"},
			// a display in thinking turns thinking on: the model's default mode
			`thinking.type="adaptive" output_config.effort="high" thinking.display="summarized"`, ""},
		{"anthropic_thinking", "", "anthropic.messages", "", neutral.Thinking{Mode: "enabled", Budget: n(2048)},
			`thinking.type="enabled" thinking.budget_tokens=2048`, ""},
		{"ark_thinking", "doubao-seed-2-0-lite-260215", "openai.chat_completions", "", neutral.Thinking{Mode: "disabled", Level: "max", Budget: n(10)},
			`thinking.type="disabled" reasoning_effort="max"`, "thinking.budget"},
		{"ark_thinking", "", "ark.batch_chat", "", neutral.Thinking{Control: "ark_thinking", Mode: "enabled", Level: "high"},
			`thinking.type="enabled"`, "thinking.level"},
		{"dashscope_thinking", "qwen-flash", "dashscope.text_generation", "", neutral.Thinking{Mode: "thinking", Budget: n(1024), Retain: &yes},
			`parameters.enable_thinking=true parameters.thinking_budget=1024 parameters.preserve_thinking=true`, ""},
		{"dashscope_thinking", "qwen-flash", "openai.chat_completions", "", neutral.Thinking{Mode: "non_thinking"},
			`enable_thinking=false`, ""},
		{"dashscope_thinking", "qwen-flash", "dashscope.text_generation", "parameters", neutral.Thinking{On: &yes, Display: "summarized"},
			`enable_thinking=true thinking_display="summarized"`, ""},
		{"deepseek_thinking", "deepseek-flash", "openai.chat_completions", "", neutral.Thinking{Mode: "enabled", Level: "minimal", Display: "x"},
			// minimal is an alias of low there: sent as the request wrote it
			`thinking.type="enabled" reasoning_effort="minimal"`, "thinking.display"},
		{"gemini_thinking_budget", "gemini-2.5-flash", "google.generate_content", "generationConfig", neutral.Thinking{Mode: "dynamic", Shown: &yes},
			`thinkingConfig.thinkingBudget=-1 thinkingConfig.includeThoughts=true`, ""},
		{"gemini_thinking_level", "gemini-3.5-flash", "google.generate_content", "generationConfig", neutral.Thinking{Level: "low", Display: "auto"},
			`thinkingConfig.thinkingLevel="low" thinkingConfig.includeThoughts=true`, ""},
		{"gemini_thinking_level", "gemini-3.5-flash", "google.generate_content", "generationConfig", neutral.Thinking{Mode: "off", Display: "none"},
			`thinkingConfig.thinkingBudget=0 thinkingConfig.includeThoughts=false`, ""},
		{"gemini_thinking_level", "gemini-3.5-flash", "google.interactions", "", neutral.Thinking{Level: "high", Display: "auto", Budget: n(5)},
			`generation_config.thinking_level="high" generation_config.thinking_summaries="auto"`, "thinking.budget"},
		{"minimax_thinking", "MiniMax-M3", "openai.chat_completions", "", neutral.Thinking{On: &no, Split: &yes},
			`thinking.type="disabled" reasoning_split=true`, ""},
		{"moonshot_thinking", "kimi-k2.6", "openai.chat_completions", "", neutral.Thinking{Mode: "enabled", Retain: &yes},
			`thinking.type="enabled" thinking.keep="all"`, ""},
		{"moonshot_thinking", "kimi-k2.6", "openai.chat_completions", "", neutral.Thinking{Retain: &no},
			``, ""}, // no off value: left out
		{"nova_reasoning", "", "bedrock.nova_messages", "", neutral.Thinking{Mode: "enabled", Level: "low"},
			`inferenceConfig.reasoningConfig.type="enabled" inferenceConfig.reasoningConfig.maxReasoningEffort="low"`, ""},
		{"nova_reasoning", "amazon.nova-2-lite-v1:0", "bedrock.converse", "additionalModelRequestFields", neutral.Thinking{On: &yes, Level: "medium"},
			`reasoningConfig.type="enabled" reasoningConfig.maxReasoningEffort="medium"`, ""},
		// Converse has no own control: without a model only a decoded request's control applies
		{"", "", "bedrock.converse", "", neutral.Thinking{Level: "high"}, ``, "thinking.level"},
		{"anthropic_thinking", "", "openai.chat_completions", "", neutral.Thinking{Control: "anthropic_thinking", Origin: "anthropic.messages", Mode: "adaptive", Level: "high", Display: "summarized"},
			// a control read on another dialect gives way to the dialect's own: only the effort goes
			`reasoning_effort="high"`, "thinking.display thinking.mode"},
		{"anthropic_thinking", "", "openai.chat_completions", "", neutral.Thinking{Control: "anthropic_thinking", Origin: "openai.chat_completions", Mode: "enabled", Budget: n(2000)},
			// read on this dialect (Anthropic's Chat Completions endpoint), it is written back the same way
			`thinking.type="enabled" thinking.budget_tokens=2000`, ""},
		{"nova_reasoning", "", "bedrock.converse", "additionalModelRequestFields", neutral.Thinking{Control: "nova_reasoning", Level: "high"},
			`reasoningConfig.maxReasoningEffort="high"`, ""},
		{"openai_reasoning_effort", "gpt-5-2025-08-07", "openai.responses", "", neutral.Thinking{Level: "minimal", Mode: "pro", Display: "auto", Budget: n(1)},
			`reasoning.mode="pro" reasoning.effort="minimal" reasoning.summary="auto"`, "thinking.budget"},
		{"openai_reasoning_effort", "gpt-5-2025-08-07", "openai.chat_completions", "", neutral.Thinking{Level: "low"},
			`reasoning_effort="low"`, ""},
		{"zhipu_thinking", "glm-4.5-air", "zhipu.chat_async", "", neutral.Thinking{Mode: "enabled", Retain: &yes},
			`thinking.type="enabled" thinking.clear_thinking=false`, ""},
		{"zhipu_thinking", "glm-4.5-air", "openai.chat_completions", "", neutral.Thinking{On: &no, Retain: &no},
			`thinking.type="disabled" thinking.clear_thinking=true`, ""},
		{"", "", "minimax.chatcompletion_v2", "", neutral.Thinking{Mode: "adaptive"}, ``, "thinking.mode"},
	} {
		name := fmt.Sprintf("%s/%s/%s/%+v", tc.control, tc.model, tc.dialect, tc.in)
		m := model(t, tc.model, tc.dialect)
		if m != nil && tc.control != "" && m.Thinking.Control != tc.control {
			t.Errorf("%s: the model's control is %s", name, m.Thinking.Control)
		}
		in := tc.in
		d := &Diagnosis{}
		fs, err := EncodeThinking(tc.dialect, tc.root, &in, EncodeOptions{Model: m}, d)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := fieldsJSON(fs); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
		if got := issuePaths(d); got != tc.warns {
			t.Errorf("%s: issues %v, want %s", name, d.Issues, tc.warns)
		}
		for _, i := range d.Issues {
			if i.Scope != ScopeDialect || len(i.Actions) != 1 || i.Actions[0].Edits[0].Path != i.Path {
				t.Errorf("%s: an issue of the dialect, with the action removing it: %+v", name, i)
			}
		}
	}
}

// Decoding takes a control's fields out of a body and encoding the settings again, without a model,
// gives the same fields back; what the decoder does not read stays.
func TestDecodeThinkingRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		dialect, root, body, control, left string
	}{
		{"anthropic.messages", "", `{"model":"m","thinking":{"type":"enabled","budget_tokens":2048,"display":"omitted"},"output_config":{"effort":"high","format":{"type":"text"}}}`,
			"anthropic_thinking", `{"model":"m","output_config":{"format":{"type":"text"}}}`},
		{"bedrock.converse", "", `{"additionalModelRequestFields":{"thinking":{"type":"adaptive"},"output_config":{"effort":"max"},"anthropic_beta":["x"]}}`,
			"anthropic_thinking", `{"additionalModelRequestFields":{"anthropic_beta":["x"]}}`},
		{"ark.batch_chat", "", `{"thinking":{"type":"disabled"}}`, "ark_thinking", `{}`},
		{"dashscope.text_generation", "parameters", `{"enable_thinking":false,"thinking_budget":100,"preserve_thinking":true,"thinking_display":"summarized","reasoning_effort":"high","seed":1}`,
			"dashscope_thinking", `{"seed":1}`},
		// deepseek's fields are all ark_thinking's too: the first control in name order is named
		{"openai.chat_completions", "", `{"thinking":{"type":"enabled"},"reasoning_effort":"high"}`, "ark_thinking", `{}`},
		{"google.generate_content", "", `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"LOW","thinkingBudget":0},"seed":2}}`,
			"gemini_thinking_level", `{"generationConfig":{"seed":2}}`},
		{"google.interactions", "", `{"generation_config":{"thinking_level":"high","thinking_summaries":"none"}}`, "gemini_thinking_level", `{}`},
		{"openai.chat_completions", "", `{"reasoning_split":false,"reasoning_effort":"low"}`, "minimax_thinking", `{}`},
		{"openai.chat_completions", "", `{"thinking":{"type":"enabled","keep":"all"}}`, "moonshot_thinking", `{}`},
		{"bedrock.nova_messages", "", `{"inferenceConfig":{"maxTokens":5,"reasoningConfig":{"type":"enabled","maxReasoningEffort":"low"}}}`,
			"nova_reasoning", `{"inferenceConfig":{"maxTokens":5}}`},
		{"openai.responses", "", `{"reasoning":{"effort":"low","mode":"pro","summary":"auto"}}`, "openai_reasoning_effort", `{}`},
		{"zhipu.chat_async", "", `{"thinking":{"type":"enabled","clear_thinking":false},"reasoning_effort":"high"}`, "zhipu_thinking", `{}`},
		// a value no field takes stays in the body
		{"openai.chat_completions", "", `{"thinking":{"keep":"some"},"enable_thinking":"yes"}`, "", `{"thinking":{"keep":"some"},"enable_thinking":"yes"}`},
	} {
		// the body is the object at root (the request body where root is empty)
		o, err := wirejson.Parse([]byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		th := DecodeThinking(tc.dialect, tc.root, o)
		left, _ := json.Marshal(o)
		if !wirejson.Equal(left, []byte(tc.left)) {
			t.Errorf("%s %s: left %s, want %s", tc.dialect, tc.body, left, tc.left)
		}
		if tc.control == "" {
			if th != nil {
				t.Errorf("%s %s: decoded %+v", tc.dialect, tc.body, th)
			}
			continue
		}
		if th == nil || th.Control != tc.control {
			t.Errorf("%s %s: decoded %+v, want control %s", tc.dialect, tc.body, th, tc.control)
			continue
		}
		d := &Diagnosis{}
		fs, err := EncodeThinking(tc.dialect, tc.root, th, EncodeOptions{}, d)
		if err != nil || len(d.Issues) > 0 {
			t.Errorf("%s: encode %v %v", tc.dialect, d.Issues, err)
		}
		// as a codec does: the fields left first, then the thinking fields set into them
		var b wirejson.Builder
		for _, k := range sortedKeys(o) {
			b.Set(k, o[k])
		}
		for _, f := range fs {
			b.SetPath(f.Path, f.Value)
		}
		if !wirejson.Equal(b.Bytes(), []byte(tc.body)) {
			t.Errorf("%s: encoded again %s, want %s", tc.dialect, b.Bytes(), tc.body)
		}
	}
}

// The check applies the model's facts: aliases are taken; unsupported words, words the catalog says are
// rejected, turning thinking off where the model cannot, a budget outside the range are issues whose
// first action removes them; a level the model treats as another is a note.
func TestCheckThinking(t *testing.T) {
	no := false
	n := func(v int) *int { return &v }
	closed := func(m *catalog.Model) *catalog.Model {
		th := *m.Thinking
		th.Unlisted = &catalog.Unlisted{Gets: "rejected"}
		m.Thinking = &th
		return m
	}
	ranged := func(m *catalog.Model) *catalog.Model {
		th := *m.Thinking
		lo, hi := 100, 200
		th.Modes = append([]catalog.ThinkingMode(nil), th.Modes...)
		for i := range th.Modes {
			if th.Modes[i].Thinks == "yes" {
				th.Modes[i].BudgetRange = &catalog.Bounds{Min: &lo, Max: &hi}
			}
		}
		m.Thinking = &th
		return m
	}
	noOff := func(m *catalog.Model) *catalog.Model {
		th := *m.Thinking
		f := false
		th.CanTurnOff = &f
		m.Thinking = &th
		return m
	}
	for _, tc := range []struct {
		name, model, dialect string
		edit                 func(*catalog.Model) *catalog.Model
		in, want             neutral.Thinking
		warns, notes         string
	}{
		{"alias", "deepseek-flash", "openai.chat_completions", nil, neutral.Thinking{Level: "minimal"}, neutral.Thinking{Level: "minimal"}, "", ""},
		{"unsupported", "MiniMax-M3.1-Flash", "openai.chat_completions", nil, neutral.Thinking{Mode: "disabled", Level: "none"},
			neutral.Thinking{}, "thinking.level thinking.mode", ""},
		{"cannot turn off", "kimi-k2.7-code", "openai.chat_completions", nil, neutral.Thinking{On: &no}, neutral.Thinking{}, "thinking.on", ""},
		{"mode that does not think", "kimi-k2.6", "openai.chat_completions", noOff, neutral.Thinking{Mode: "disabled"}, neutral.Thinking{}, "thinking.mode", ""},
		{"unlisted unknown", "gemini-3.5-flash", "google.generate_content", nil, neutral.Thinking{Level: "xhigh"}, neutral.Thinking{Level: "xhigh"}, "", ""},
		{"unlisted rejected", "gemini-3.5-flash", "google.generate_content", closed, neutral.Thinking{Level: "xhigh"}, neutral.Thinking{}, "thinking.level", ""},
		{"budget in range", "qwen-flash", "dashscope.text_generation", ranged, neutral.Thinking{Mode: "thinking", Budget: n(150)},
			neutral.Thinking{Mode: "thinking", Budget: n(150)}, "", ""},
		{"budget out of range", "qwen-flash", "dashscope.text_generation", ranged, neutral.Thinking{Mode: "thinking", Budget: n(50)},
			neutral.Thinking{Mode: "thinking"}, "thinking.budget", ""},
		{"treated as", "doubao-seed-2-0-lite-260215", "openai.chat_completions", nil, neutral.Thinking{Level: "xhigh"},
			neutral.Thinking{Level: "xhigh"}, "", "thinking.level"},
		{"display not listed", "claude-fable-5", "anthropic.messages", nil, neutral.Thinking{Display: "auto"}, neutral.Thinking{}, "thinking.display", ""},
	} {
		m := model(t, tc.model, tc.dialect)
		if tc.edit != nil {
			m = tc.edit(m)
		}
		in := tc.in
		r := &neutral.Request{Model: tc.model, Thinking: &in}
		d := check(r, EncodeOptions{Model: m})
		var th []Issue // the thinking settings' issues (the model may carry others: access conditions)
		for _, i := range d.Issues {
			if strings.HasPrefix(i.Path, "thinking") {
				th = append(th, i)
			}
		}
		d.Issues = th
		fixed, err := ApplyEdits(r, EditsOf(FirstChoice(d.Issues)))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got, _ := json.Marshal(fixed.Thinking)
		want, _ := json.Marshal(tc.want)
		if !wirejson.Equal(got, want) {
			t.Errorf("%s: fixed %s, want %s", tc.name, got, want)
		}
		before, _ := json.Marshal(tc.in)
		if now, _ := json.Marshal(in); !wirejson.Equal(before, now) {
			t.Errorf("%s: the check changed the request: %s", tc.name, now)
		}
		ws := strings.Fields(issuePaths(d))
		sort.Strings(ws)
		if strings.Join(ws, " ") != tc.warns {
			t.Errorf("%s: issues %v, want %s", tc.name, d.Issues, tc.warns)
		}
		var notes []string
		for _, x := range d.Notes {
			if strings.HasPrefix(x.Path, "thinking") {
				notes = append(notes, x.Path)
			}
		}
		if strings.Join(notes, " ") != tc.notes {
			t.Errorf("%s: notes %v, want %s", tc.name, d.Notes, tc.notes)
		}
		for _, i := range d.Issues {
			if i.Scope != ScopeModel || i.Source.Model != m.ID || i.Source.Fact == "" {
				t.Errorf("%s: an issue of the model's facts, with its source: %+v", tc.name, i)
			}
		}
	}
}
