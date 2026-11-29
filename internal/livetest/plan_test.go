package livetest

import (
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Bowl42/modelwire/auth"
	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/pricing"
)

// The offline tests check how the suite picks targets, credentials, models and requests, on a small
// catalog written here and on the embedded one. They send nothing.

const acmeProvider = `{"key": "acme", "display_name": "Acme", "url": "https://acme.test",
  "sites": [
    {"key": "cn", "endpoints": [{"key": "api", "base_url": "https://api.acme.test/v1",
       "dialects": ["openai.chat_completions", "openai.images_generations", "openai.files"]}],
     "auth": [{"kind": "bearer"}]},
    {"key": "intl", "regions": ["eu", "us"],
     "endpoints": [
       {"key": "api", "base_url": "https://api.acme.test/v1", "dialects": ["openai.chat_completions"]},
       {"key": "residency", "base_url": "https://{region}.acme.test/{workspace_id}/v1", "regions": ["us"],
        "dialects": ["openai.chat_completions"], "variables": [{"name": "workspace_id"}]},
       {"key": "coding", "base_url": "https://coding.acme.test/v1", "dialects": ["anthropic.messages"]}],
     "auth": [{"kind": "header", "name": "x-api-key"}, {"kind": "bearer"}],
     "plans": [{"key": "coder", "endpoints": ["coding"]}]}]}`

func acmeModel(id, extra string) string {
	return `{"id": "` + id + `", "family": "f", "display_name": "` + id + `", ` + extra + `}`
}

func chatPrices(in, out string) string {
	return `"prices": [{"currency": "USD", "rules": [{"meter": "text_in", "price": "` + in + `", "per": 1000000},
	  {"meter": "text_out", "price": "` + out + `", "per": 1000000}]}]`
}

func acme(t *testing.T) *catalog.Catalog {
	t.Helper()
	files := fstest.MapFS{"acme/provider.json": {Data: []byte(acmeProvider)}}
	for name, doc := range map[string]string{
		"cheap":   acmeModel("cheap", `"tasks": ["chat"], "dialects": ["openai.chat_completions"], `+chatPrices("0.10", "0.40")),
		"pricey":  acmeModel("pricey", `"tasks": ["chat"], "dialects": ["openai.chat_completions"], `+chatPrices("1", "4")),
		"half":    acmeModel("half", `"dialects": ["openai.chat_completions"], "prices": [{"currency": "USD", "rules": [{"meter": "text_in", "price": "0", "per": 1000000}]}]`),
		"retired": acmeModel("retired", `"lifecycle": "retired", "dialects": ["openai.chat_completions"], `+chatPrices("0", "0")),
		"gone":    acmeModel("gone", `"dates": {"retires_at": "2020-01-01"}, "dialects": ["openai.chat_completions"], `+chatPrices("0", "0")),
		"locked":  acmeModel("locked", `"access": "restricted", "dialects": ["openai.chat_completions"], `+chatPrices("0", "0")),
		"listed": acmeModel("listed", `"dialects": ["openai.chat_completions"], "sites": [{"site": "cn", "ids": [{"id": "listed-cn"}]}], `+
			chatPrices("0.01", "0.01")),
		"painter": acmeModel("painter", `"tasks": ["image_generation"], "dialects": ["openai.chat_completions", "openai.images_generations"],
		  "image": {"outputs": [{"size": "1024x1024"}, {"size": "512x512"}, {"size": "auto"}]},
		  "prices": [{"currency": "USD", "rules": [{"meter": "images_out", "price": "0.04", "per": 1}]}]`),
	} {
		files["acme/models/"+name+".json"] = &fstest.MapFile{Data: []byte(doc)}
	}
	c, err := catalog.Load(files)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func env(vars map[string]string) Getenv { return func(k string) string { return vars[k] } }

func names(ts []Target) map[string]Target {
	out := map[string]Target{}
	for _, t := range ts {
		out[t.Name()] = t
	}
	return out
}

func TestTargets(t *testing.T) {
	c := acme(t)
	got := names(Targets(c, env(nil)))
	want := []string{"acme/cn/api/openai.chat_completions", "acme/cn/api/openai.images_generations",
		"acme/intl/api/openai.chat_completions", "acme/intl/residency/openai.chat_completions",
		"acme/intl/coding/anthropic.messages"}
	if len(got) != len(want) {
		t.Errorf("targets %v, want %v (files has no chat, image or video codec)", keys(got), want)
	}
	for _, w := range want {
		if _, ok := got[w]; !ok {
			t.Errorf("no target %s", w)
		}
	}
	// The run region of intl is its first region, eu: the residency endpoint serves only us.
	if r := got["acme/intl/residency/openai.chat_completions"]; r.Off == "" || !strings.Contains(r.Off, "AW_ACME_INTL_REGION") {
		t.Errorf("residency endpoint at eu: Off = %q", r.Off)
	}
	if r := got["acme/intl/api/openai.chat_completions"]; r.Region != "eu" || r.Off != "" {
		t.Errorf("regionless endpoint: region %q, off %q; want eu, on", r.Region, r.Off)
	}
	if k := got["acme/cn/api/openai.images_generations"].Kind; k != Image {
		t.Errorf("images_generations is %s", k)
	}
	us := names(Targets(c, env(map[string]string{"AW_ACME_INTL_REGION": "us"})))
	if r := us["acme/intl/residency/openai.chat_completions"]; r.Off != "" || r.Region != "us" {
		t.Errorf("residency endpoint at us: region %q, off %q", r.Region, r.Off)
	}
	if r := us["acme/intl/api/openai.chat_completions"]; r.Region != "" {
		t.Errorf("us goes to the residency endpoint, so the regionless one names none; got %q", r.Region)
	}
}

func keys(m map[string]Target) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestResolve(t *testing.T) {
	c := acme(t)
	ts := names(Targets(c, env(map[string]string{"AW_ACME_INTL_REGION": "us"})))
	cn := ts["acme/cn/api/openai.chat_completions"]
	if _, missing, err := Resolve(cn, env(nil)); err != nil || len(missing) != 2 || missing[0] != "AW_ACME_CN_API_API_KEY" || missing[1] != "AW_ACME_CN_API_KEY" {
		t.Errorf("no key: missing %v, err %v", missing, err)
	}
	a, _, err := Resolve(cn, env(map[string]string{"AW_ACME_CN_API_KEY": "k1"}))
	if err != nil || a.BaseURL != "https://api.acme.test/v1" || a.Auth != auth.Bearer("k1") {
		t.Errorf("cn: %+v, %v", a, err)
	}
	intl := ts["acme/intl/api/openai.chat_completions"]
	if a, _, _ := Resolve(intl, env(map[string]string{"AW_ACME_INTL_API_KEY": "k2"})); a.Auth != (auth.Header{Name: "x-api-key", Key: "k2"}) {
		t.Errorf("intl takes the site's first auth kind, the x-api-key header: %+v", a.Auth)
	}
	res := ts["acme/intl/residency/openai.chat_completions"]
	if _, missing, _ := Resolve(res, env(map[string]string{"AW_ACME_INTL_API_KEY": "k2"})); len(missing) != 1 || missing[0] != "AW_ACME_INTL_WORKSPACE_ID" {
		t.Errorf("residency without workspace: missing %v", missing)
	}
	a, _, err = Resolve(res, env(map[string]string{"AW_ACME_INTL_API_KEY": "k2", "AW_ACME_INTL_WORKSPACE_ID": "ws9"}))
	if err != nil || a.BaseURL != "https://us.acme.test/ws9/v1" || !contains(a.Secrets, "ws9") {
		t.Errorf("residency: %+v, %v", a, err)
	}
	coding := ts["acme/intl/coding/anthropic.messages"]
	a, _, _ = Resolve(coding, env(map[string]string{"AW_ACME_INTL_API_KEY": "k2", "AW_ACME_INTL_CODING_API_KEY": "plan"}))
	if a.Auth != (auth.Header{Name: "x-api-key", Key: "plan"}) {
		t.Errorf("an endpoint's own key wins: %+v", a.Auth)
	}
}

func TestCandidates(t *testing.T) {
	c := acme(t)
	ts := names(Targets(c, env(nil)))
	now := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	cs, rej, err := Candidates(c, ts["acme/cn/api/openai.chat_completions"], nil, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range cs {
		got = append(got, x.ID)
	}
	// listed-cn (0.0000110 per probe) < cheap (0.000140) < pricey; half prices no text_out and sorts
	// last; painter makes images, not chat; retired, gone and locked are out.
	if want := "listed-cn cheap pricey half"; strings.Join(got, " ") != want {
		t.Errorf("candidates %v, want %s", got, want)
	}
	if rej[rejRetired] != 2 || rej[rejAccess] != 1 || rej[rejTask] != 1 {
		t.Errorf("rejections %v", rej)
	}
	if a := cs[1].Cost.Amount; a == nil || a.Cmp(big.NewRat(14, 100000)) != 0 || cs[1].Cost.Currency != "USD" {
		t.Errorf("cheap costs %v", cs[1].Cost)
	}
	// The listing names cn only: intl does not serve listed.
	cs, _, _ = Candidates(c, ts["acme/intl/api/openai.chat_completions"], nil, now)
	for _, x := range cs {
		if x.Model.ID == "listed" {
			t.Errorf("listed is not served on intl")
		}
	}
	img, _, err := Candidates(c, ts["acme/cn/api/openai.images_generations"], nil, now)
	if err != nil || len(img) != 1 {
		t.Fatalf("image candidates %v, %v", img, err)
	}
	if p := img[0].Media; p.Size != "512x512" || img[0].Cost.Meter != "images_out" {
		t.Errorf("image plan %+v, cost %v", p, img[0].Cost)
	}
}

// On the embedded catalog: selection is deterministic, and the pick is never dearer than another
// candidate priced on the same meter in the same currency.
func TestCandidatesEmbedded(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, tg := range Targets(c, env(nil)) {
		if tg.Off != "" {
			continue
		}
		a, _, err := Candidates(c, tg, nil, now)
		if err != nil {
			t.Errorf("%s: %v", tg.Name(), err)
			continue
		}
		b, _, _ := Candidates(c, tg, nil, now)
		for i := range a {
			if a[i].ID != b[i].ID || a[i].Model.ID != b[i].Model.ID {
				t.Errorf("%s: order differs at %d: %s, %s", tg.Name(), i, a[i].ID, b[i].ID)
				break
			}
		}
		if len(a) == 0 || a[0].Cost.Amount == nil {
			continue
		}
		for _, x := range a[1:] {
			if x.Cost.Amount != nil && x.Cost.Currency == a[0].Cost.Currency && x.Cost.Meter == a[0].Cost.Meter &&
				x.Cost.Amount.Cmp(a[0].Cost.Amount) < 0 {
				t.Errorf("%s: picked %s at %v over %s at %v", tg.Name(), a[0].ID, a[0].Cost, x.ID, x.Cost)
			}
		}
	}
}

func TestPer(t *testing.T) {
	for s, want := range map[string]int64{"1": 1, "1000000": 1000000, "PT1S": 1, "PT20M": 1200, "PT1H": 3600} {
		r, ok := Per(s)
		if !ok || r.Cmp(big.NewRat(want, 1)) != 0 {
			t.Errorf("Per(%q) = %v, %v; want %d", s, r, ok, want)
		}
	}
	for _, s := range []string{"model_id", "0", "PT", "P1D", "PTxS"} {
		if _, ok := Per(s); ok {
			t.Errorf("Per(%q) took it", s)
		}
	}
}

func TestPlanMedia(t *testing.T) {
	five := 5
	v := &catalog.Model{Tasks: []string{"video_generation"}, Video: &catalog.Video{OutputModes: []catalog.VideoMode{
		{InputType: "image", Resolution: "480p", Seconds: []int{2}},
		{InputType: "text", Resolution: "1080p", Seconds: []int{5, 10}},
		{InputType: "text", Resolution: "720p", Seconds: []int{10, 5}},
		{InputType: "text", Operation: "extend", Resolution: "480p", Seconds: []int{1}},
		{InputType: "video", Resolution: "480p", Seconds: []int{1}},
	}}}
	p, ok := PlanMedia(v, Video)
	if !ok || p.Resolution != "720p" || p.Seconds == nil || *p.Seconds != 5 || p.Input != "" {
		t.Errorf("video plan %+v", p)
	}
	v.Video.OutputModes = v.Video.OutputModes[:1]
	v.Video.InputForms = []string{"url"}
	if p, ok := PlanMedia(v, Video); !ok || p.Input != neutral.RoleFirstFrame || !p.InputURLOnly {
		t.Errorf("image-to-video plan %+v", p)
	}
	v.Video.OutputModes = []catalog.VideoMode{{InputType: "text", SecondsRange: &catalog.Range{Min: "3"}}}
	if p, _ := PlanMedia(v, Video); p.Seconds == nil || *p.Seconds != 3 {
		t.Errorf("range plan %+v", p)
	}
	v.Video.OutputModes = []catalog.VideoMode{{InputType: "video"}}
	if _, ok := PlanMedia(v, Video); ok {
		t.Errorf("a video-to-video model got a plan")
	}
	img := &catalog.Model{Tasks: []string{"image_edit"}, Image: &catalog.Image{
		OutputSizeRule: &catalog.SizeRule{MinPixels: &[]int{250000}[0], MinEdgePx: &five, MultipleOfPx: &[]int{16}[0]}}}
	if p, _ := PlanMedia(img, Image); p.Size != "512x512" || p.Input != neutral.RoleSource {
		t.Errorf("edit plan %+v", p)
	}
	img = &catalog.Model{Image: &catalog.Image{Outputs: []catalog.ImageOutput{{Resolution: "2K"}, {Resolution: "1K", AspectRatio: "1:1"}}}}
	if p, _ := PlanMedia(img, Image); p.Resolution != "1K" || p.AspectRatio != "1:1" || p.Input != "" {
		t.Errorf("resolution plan %+v", p)
	}
}

func TestThinkingPlan(t *testing.T) {
	min := 1024
	if _, ok := ThinkingPlan(&catalog.Model{}); ok {
		t.Error("no thinking facts, a plan")
	}
	if _, ok := ThinkingPlan(&catalog.Model{Thinking: &catalog.Thinking{Control: "x"}}); ok {
		t.Error("a control alone, a plan")
	}
	th, ok := ThinkingPlan(&catalog.Model{Thinking: &catalog.Thinking{Modes: []catalog.ThinkingMode{
		{Name: "off", Thinks: "no"}, {Name: "adaptive", Thinks: "dynamic"}, {Name: "enabled", Thinks: "yes", BudgetRange: &catalog.Bounds{Min: &min}}}}})
	if !ok || th.Settings.Mode != "enabled" || *th.Settings.Budget != 1024 || !th.MustShow || th.MaxTokens != 1024+ThinkingMaxTokens {
		t.Errorf("modes: %+v %+v", th, th.Settings)
	}
	th, ok = ThinkingPlan(&catalog.Model{Thinking: &catalog.Thinking{Levels: []catalog.ThinkingLevel{
		{Name: "none", Thinks: "no"}, {Name: "minimal", TreatedAs: "low"}, {Name: "low"}, {Name: "high"}}}})
	if !ok || th.Settings.Level != "low" || th.Settings.Mode != "" || th.MustShow {
		t.Errorf("levels: %+v %+v", th, th.Settings)
	}
	th, _ = ThinkingPlan(&catalog.Model{Thinking: &catalog.Thinking{
		Modes:  []catalog.ThinkingMode{{Name: "thinking", Thinks: "yes", Levels: []string{"none", "medium"}}},
		Levels: []catalog.ThinkingLevel{{Name: "none", Thinks: "no"}, {Name: "medium"}}}})
	if th.Settings.Mode != "thinking" || th.Settings.Level != "medium" {
		t.Errorf("mode levels: %+v", th.Settings)
	}
}

func TestToolPlan(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		tools *catalog.Tools
		ok    bool
		want  neutral.ToolChoiceMode
	}{
		{nil, false, ""},
		{&catalog.Tools{Function: &no}, false, ""},
		{&catalog.Tools{Function: &yes}, true, neutral.ToolAuto},
		{&catalog.Tools{Function: &yes, Choice: &yes, ForcedChoice: &no}, true, neutral.ToolAuto},
		{&catalog.Tools{Function: &yes, Choice: &yes, ForcedChoice: &yes}, true, neutral.ToolRequired},
	} {
		got, ok, why := ToolPlan(&catalog.Model{Tools: c.tools})
		if ok != c.ok || got != c.want || !ok && why == "" {
			t.Errorf("%+v: %s %v %q", c.tools, got, ok, why)
		}
	}
	first := ToolCall("m", neutral.ToolAuto)
	resp := &neutral.Response{Parts: []neutral.Part{{Type: neutral.PartReasoning, Signature: "s"},
		{Type: neutral.PartToolCall, ToolCall: &neutral.ToolCall{ID: "c1", Name: ToolName, Arguments: []byte(`{"city":"Paris"}`)}}}}
	second := ToolAnswer(first, resp)
	if len(second.Messages) != 3 || len(second.Messages[1].Parts) != 2 || second.Messages[2].Role != neutral.RoleTool ||
		second.Messages[2].Parts[0].ToolResult.CallID != "c1" || len(first.Messages) != 1 {
		t.Errorf("round trip messages %+v", second.Messages)
	}
}

// Every variable the suite reads for the embedded catalog is documented in the package doc and the README.
func TestVarsDocumented(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"doc.go", "../../README.md"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range Vars(c) {
			if !strings.Contains(string(b), v) {
				t.Errorf("%s does not name %s", f, v)
			}
		}
	}
}

// On a coding plan endpoint the probe is billed from the plan; a model variable picks a candidate, the
// endpoint's over the site's, and a name that is no candidate leaves the cheapest with a note.
func TestPlanCostAndPickModel(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	var tg Target
	for _, x := range Targets(c, env(nil)) {
		if x.Name() == "bytedance/ark/coding_v3/openai.chat_completions" {
			tg = x
		}
	}
	if tg.Provider == nil {
		t.Fatal("no Ark coding_v3 chat target")
	}
	cands, _, err := Candidates(c, tg, nil, time.Now())
	if err != nil || len(cands) < 2 {
		t.Fatalf("%d candidates, %v", len(cands), err)
	}
	for _, x := range cands {
		if x.Cost.Plans == nil {
			t.Errorf("%s: cost %v, want billed from a plan", x.ID, x.Cost)
		}
	}
	last := cands[len(cands)-1].ID
	pick, note := PickModel(tg, cands, env(map[string]string{"AW_BYTEDANCE_ARK_MODEL": cands[0].ID,
		"AW_BYTEDANCE_ARK_CODING_V3_MODEL": last}))
	if pick.ID != last || note != "" {
		t.Errorf("endpoint variable: picked %s (%s)", pick.ID, note)
	}
	pick, note = PickModel(tg, cands, env(map[string]string{"AW_BYTEDANCE_ARK_MODEL": "no-such-model"}))
	if pick.ID != cands[0].ID || !strings.Contains(note, "AW_BYTEDANCE_ARK_MODEL=no-such-model") {
		t.Errorf("unknown model: picked %s (%s)", pick.ID, note)
	}
}

// A site with scopes views a model in the run region's scope its listing names.
func TestCandidatesScope(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range Targets(c, env(map[string]string{"AW_ALIBABA_INTL_REGION": "ap-southeast-1"})) {
		if x.Name() != "alibaba/intl/shared_openai_ap-southeast-1/openai.chat_completions" {
			continue
		}
		cands, rej, err := Candidates(c, x, nil, time.Now())
		if err != nil || len(cands) == 0 {
			t.Fatalf("no candidates (%s) %v", rej, err)
		}
		if cands[0].Scope != "international" {
			t.Errorf("%s viewed in scope %q", cands[0].ID, cands[0].Scope)
		}
		return
	}
	t.Fatal("no target")
}

// Every registered dialect is sent as the kind its registry entry names, and only the kinds the suite
// sends are: the kinds come from the codecs, so a dialect registered later is covered without a change
// here.
func TestKindOfRegistered(t *testing.T) {
	want := map[string]Kind{"chat": Chat, "images": Image, "videos": Video, "speech": Speech, "transcriptions": Transcription,
		"embeddings": Embedding}
	reg := catalog.Vocabulary()
	seen := map[Kind]bool{}
	for _, name := range dialect.Names() {
		e, ok := reg.Dialects[name]
		if !ok {
			t.Errorf("%s is registered but not in the registry", name)
			continue
		}
		got, ok := KindOf(name)
		w, sent := want[e.Kind]
		switch {
		case sent && (!ok || got != w):
			t.Errorf("%s (registry kind %s): KindOf %q, %v; want %s", name, e.Kind, got, ok, w)
		case !sent && ok:
			t.Errorf("%s (registry kind %s): KindOf %q, want none", name, e.Kind, got)
		}
		seen[got] = true
	}
	for _, k := range []Kind{Speech, Transcription, Embedding} {
		if !seen[k] {
			t.Errorf("no registered dialect is a %s dialect", k)
		}
	}
}

// On the embedded catalog every speech, transcription and embedding target that is sent has candidates
// whose cost is one unit of a meter of its kind, and each kind has a priced candidate somewhere.
func TestCandidatesAudioEmbedded(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	priced := map[Kind]int{}
	for _, tg := range Targets(c, env(nil)) {
		if tg.Off != "" || (tg.Kind != Speech && tg.Kind != Transcription && tg.Kind != Embedding) {
			continue
		}
		cs, _, err := Candidates(c, tg, nil, time.Now())
		if err != nil {
			t.Errorf("%s: %v", tg.Name(), err)
			continue
		}
		for _, x := range cs {
			if x.Media != nil {
				t.Errorf("%s: %s has a media plan", tg.Name(), x.ID)
			}
			if x.Cost.Amount != nil && !contains(MetersOf(tg.Kind), x.Cost.Meter) {
				t.Errorf("%s: %s priced by %s, not a %s meter", tg.Name(), x.ID, x.Cost.Meter, tg.Kind)
			}
		}
		if len(cs) > 0 && cs[0].Cost.Amount != nil {
			priced[tg.Kind]++
		}
		if tg.Kind == Speech && len(cs) > 0 {
			if p := PlanSpeech(cs[0].Model); p.Framing == neutral.FramingNone {
				t.Errorf("%s: no framing for the streamed request", tg.Name())
			}
		}
	}
	for _, k := range []Kind{Speech, Transcription, Embedding} {
		if priced[k] == 0 {
			t.Errorf("no %s target of the embedded catalog has a priced candidate", k)
		}
	}
}

func TestPlanSpeech(t *testing.T) {
	v := &catalog.Model{Audio: &catalog.Audio{Voices: []string{"a", "b"}, OutputFormats: []catalog.AudioFormatEntry{
		{Value: "pcm", Format: "pcm"}, {Value: "opus", Format: "opus"}, {Value: "wav", Format: "wav"}, {Value: "mp3", Format: "mp3"}}},
		Speech: &catalog.Speech{SpeechLimits: catalog.SpeechLimits{StreamFramings: []string{"raw"}}}}
	p := PlanSpeech(v)
	if p.Voice != "a" || p.OutputValue != "mp3" || p.Output.Container != "mpeg_audio" || p.Framing != neutral.FramingRaw {
		t.Errorf("plan %+v", p)
	}
	v.Audio.DefaultVoice = "b"
	v.Audio.OutputFormats = v.Audio.OutputFormats[:2]
	if p := PlanSpeech(v); p.Voice != "b" || p.OutputValue != "pcm" {
		t.Errorf("no container among the formats: the first is asked; plan %+v", p)
	}
	p = PlanSpeech(&catalog.Model{})
	if p.Voice != "" || !p.Output.IsZero() || p.Framing != neutral.FramingEvents {
		t.Errorf("no facts: plan %+v", p)
	}
	r := SpeechRequest("m", p, neutral.FramingNone)
	if r.Text != SpeechText || r.Voice != nil || r.Stream != neutral.FramingNone {
		t.Errorf("request %+v", r)
	}
}

func TestPickFixture(t *testing.T) {
	mp3 := Fixture{From: "b/speech", Format: catalog.AudioFormatEntry{Format: "mp3"}.Describe(nil), Data: []byte{1}}
	pcm := Fixture{From: "a/speech", Format: catalog.AudioFormatEntry{Format: "pcm"}.Describe(nil), Data: []byte{2}}
	takes := func(forms []string, formats ...string) *catalog.Model {
		au := &catalog.Audio{InputForms: forms}
		for _, f := range formats {
			au.InputFormats = append(au.InputFormats, catalog.AudioFormatEntry{Value: f, Format: f})
		}
		return &catalog.Model{Audio: au}
	}
	if f, why, ok := PickFixture(takes([]string{"upload"}, "wav", "mp3"), []Fixture{mp3, pcm}); !ok || f.From != mp3.From {
		t.Errorf("mp3 taker: %+v %q", f, why)
	}
	if f, _, ok := PickFixture(&catalog.Model{}, []Fixture{pcm, mp3}); !ok || f.From != mp3.From {
		t.Errorf("no facts: any fixture in a container; got %+v", f)
	}
	if _, why, ok := PickFixture(takes([]string{"url"}, "mp3"), []Fixture{mp3}); ok || !strings.Contains(why, "url") {
		t.Errorf("URL only: %v %q", ok, why)
	}
	if _, why, ok := PickFixture(takes(nil, "flac"), []Fixture{mp3, pcm}); ok || !strings.Contains(why, "flac") || !strings.Contains(why, "mpeg_audio") {
		t.Errorf("flac only: %v %q", ok, why)
	}
	if _, why, ok := PickFixture(takes(nil, "mp3"), nil); ok || why == "" {
		t.Errorf("no fixtures: %v %q", ok, why)
	}
	r := TranscriptionRequest("m", mp3, neutral.FramingEvents)
	if r.Audio.MIMEType != "audio/mpeg" || r.Audio.Filename != "speech.mp3" || r.Input.Container != "mpeg_audio" {
		t.Errorf("request %+v", r)
	}
	// "the" is said twice, and heard twice
	if h, of := Heard("the QUICK brown fox... jumped"); h != 5 || of != 9 {
		t.Errorf("heard %d of %d", h, of)
	}
}

func TestEmbeddingSplit(t *testing.T) {
	one := 1
	v := &catalog.Model{Embedding: &catalog.Embedding{MaxInputs: &one}}
	r := EmbeddingRequest("m")
	if len(r.Inputs) != 2 || r.Inputs[1].Parts[0].Text != EmbeddingTexts[1] {
		t.Fatalf("request %+v", r)
	}
	for _, c := range []struct {
		issues []wire.Issue
		want   int
	}{
		{nil, 0},
		{[]wire.Issue{wire.InputsUnrepresentable("one input")}, 1},
		{[]wire.Issue{{Code: "count_over_limit", Path: "inputs"}}, 1},
		{[]wire.Issue{{Code: "count_over_limit", Path: "inputs[0].parts"}}, 0},
	} {
		if got := EmbeddingSplit(v, c.issues); got != c.want {
			t.Errorf("%v: %d, want %d", c.issues, got, c.want)
		}
	}
}

func TestCaptures(t *testing.T) {
	b, err := WithMember([]byte(`{"model":"m","input":"x","stream_format":"audio"}`), "stream_format", json.RawMessage(`"sse"`))
	if err != nil || string(b) != `{"input":"x","model":"m","stream_format":"sse"}` {
		t.Errorf("WithMember: %s, %v", b, err)
	}
	if _, err := WithMember([]byte(`--boundary`), "stream", json.RawMessage(`true`)); err == nil {
		t.Error("a body that is not a JSON object took a member")
	}
	root := t.TempDir()
	if d, err := CaptureDir(env(nil), root); d != "" || err != nil {
		t.Errorf("unset: %q, %v", d, err)
	}
	if _, err := CaptureDir(env(map[string]string{EnvCapture: filepath.Join(root, "x")}), root); err == nil {
		t.Error("a directory inside the repository was taken")
	}
	out := t.TempDir()
	if d, err := CaptureDir(env(map[string]string{EnvCapture: out}), root); err != nil || d != out {
		t.Errorf("outside: %q, %v", d, err)
	}
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tg := range Targets(c, env(nil)) {
		if cp, ok := CaptureFor(tg); ok {
			if tg.Kind != Speech {
				t.Errorf("%s: capture %s on a %s target", tg.Name(), cp.Name, tg.Kind)
			}
			got[cp.Name] = true
		}
	}
	for _, cp := range Captures {
		if !got[cp.Name] {
			t.Errorf("capture %s is taken on no target of the embedded catalog", cp.Name)
		}
	}
}

// BillCalls prices a speech request by the characters the catalog's rule counts, a transcription by the
// length the answer states where the usage reports none, and an embedding split in two by each call's
// tokens; an answer that measures nothing priced is Unmeasured, a priced meter without a rule Uncounted.
func TestBillCalls(t *testing.T) {
	files := fstest.MapFS{"acme/provider.json": {Data: []byte(acmeProvider)}}
	for name, doc := range map[string]string{
		"voice": acmeModel("voice", `"tasks": ["text_to_speech"], "dialects": ["openai.audio_speech"],
		  "speech": {"billed_characters": {"counts": "code_points"}},
		  "prices": [{"currency": "USD", "rules": [{"meter": "text_in_characters", "price": "15", "per": 1000000}]}]`),
		"norule": acmeModel("norule", `"tasks": ["text_to_speech"], "dialects": ["openai.audio_speech"],
		  "prices": [{"currency": "USD", "rules": [{"meter": "text_in_characters", "price": "15", "per": 1000000}]}]`),
		"tokens": acmeModel("tokens", `"tasks": ["text_to_speech"], "dialects": ["openai.audio_speech"],
		  "prices": [{"currency": "USD", "rules": [{"meter": "text_in", "price": "1", "per": 1000000}, {"meter": "audio_out", "price": "10", "per": 1000000}]}]`),
		"ear": acmeModel("ear", `"tasks": ["speech_to_text"], "dialects": ["openai.audio_transcriptions"],
		  "prices": [{"currency": "USD", "rules": [{"meter": "audio_in_duration", "price": "0.006", "per": "PT1M"}]}]`),
		"vec": acmeModel("vec", `"tasks": ["embedding"], "dialects": ["openai.embeddings"],
		  "prices": [{"currency": "USD", "rules": [{"meter": "text_in", "price": "0.02", "per": 1000000}]}]`),
	} {
		files["acme/models/"+name+".json"] = &fstest.MapFile{Data: []byte(doc)}
	}
	c, err := catalog.Load(files)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := c.Provider("acme")
	tg := Target{Provider: p, Site: &p.Sites[0], Endpoint: p.Sites[0].Endpoints[0]}
	model := func(id string) *catalog.Model {
		for _, m := range c.Models() {
			if m.ID == id {
				return m
			}
		}
		t.Fatalf("no model %s", id)
		return nil
	}
	bill := func(id string, k Kind, calls ...Call) *Bill {
		t.Helper()
		tg.Kind = k
		b, err := BillCalls(model(id), k, Attrs(tg, Candidate{}), "USD", calls)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return b
	}
	speech := SpeechRequest("voice", SpeechPlan{}, neutral.FramingNone)
	b := bill("voice", Speech, Call{Request: speech, Response: &neutral.SpeechResponse{}})
	// 44 code points at 15 per million
	if b.Assessment == nil || b.Assessment.Total.Cmp(big.NewRat(44*15, 1000000)) != 0 || !b.Assessment.AllPriced() {
		t.Errorf("speech: %+v", b.Assessment)
	}
	if b := bill("norule", Speech, Call{Request: speech}); len(b.Uncounted) != 1 || b.Uncounted[0].Meter != "text_in_characters" {
		t.Errorf("no rule: uncounted %+v", b.Uncounted)
	}
	if b := bill("tokens", Speech, Call{Request: speech}); b.Assessment != nil || strings.Join(b.Unmeasured, " ") != "audio_out text_in" {
		t.Errorf("tokens without usage: unmeasured %v, assessment %+v", b.Unmeasured, b.Assessment)
	}
	secs := neutral.Decimal("30")
	b = bill("ear", Transcription, Call{Request: &neutral.TranscriptionRequest{}, Response: &neutral.TranscriptionResponse{Seconds: &secs}})
	if b.Assessment == nil || b.Assessment.Total.Cmp(big.NewRat(3, 1000)) != 0 || b.Quantities[0].From != pricing.FromResponseLength {
		t.Errorf("transcription by its stated length: %+v %+v", b.Assessment, b.Quantities)
	}
	u := func(n int) *neutral.Usage {
		return &neutral.Usage{InputTokens: n, Reported: neutral.UsageInputTokens}
	}
	b = bill("vec", Embedding, Call{Request: EmbeddingRequest("vec"), Usage: u(10)}, Call{Request: EmbeddingRequest("vec"), Usage: u(12)})
	if b.Assessment == nil || b.Assessment.Total.Cmp(big.NewRat(22*2, 100000000)) != 0 || len(b.Quantities[0].Parts) != 2 {
		t.Errorf("embedding in two calls: %+v %+v", b.Assessment, b.Quantities)
	}
	if g := UsageGaps(&neutral.Usage{InputTokens: 3}); len(g) != 1 {
		t.Errorf("gaps %v", g)
	}
	if g := UsageGaps(u(3)); g != nil {
		t.Errorf("gaps %v", g)
	}
}
