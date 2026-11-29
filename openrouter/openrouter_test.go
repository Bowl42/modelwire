package openrouter

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
)

// testdata/models.json is OpenRouter's own GET /api/v1/models?output_modalities=all response, cut down to
// seven of its models (the total_count and links keys left out).
func serve(t *testing.T) *httptest.Server {
	t.Helper()
	b, err := os.ReadFile("testdata/models.json")
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	t.Cleanup(s.Close)
	return s
}

func fetch(t *testing.T) []Model {
	t.Helper()
	s := serve(t)
	ms, err := Fetch(context.Background(), s.Client(), s.URL+"/api/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

func TestFetch(t *testing.T) {
	ms := fetch(t)
	if len(ms) != 7 {
		t.Fatalf("%d models", len(ms))
	}
	m := ms[0]
	if m.ID != "anthropic/claude-sonnet-4.5" || m.CanonicalSlug != "anthropic/claude-4.5-sonnet-20250929" ||
		m.HuggingFaceID == nil || *m.HuggingFaceID != "" || *m.ContextLength != 1000000 ||
		*m.TopProvider.MaxCompletionTokens != 64000 || m.ExpirationDate != nil || len(m.Endpoints) != 4 {
		t.Fatalf("%+v", m)
	}
	p := m.Pricing
	if p.Prompt != "0.000003" || p.Completion != "0.000015" || p.InputCacheWrite1h != "0.000006" ||
		len(p.Overrides) != 1 || p.Overrides[0].MinPromptTokens.String() != "200000" || p.Overrides[0].Prompt != "0.000006" {
		t.Fatalf("pricing %+v", p)
	}
	if ms[5].ID != "google/gemma-4-31b-it:free" || *ms[5].HuggingFaceID != "google/gemma-4-31B-it" ||
		ms[5].DefaultParameters["top_k"].String() != "64" || ms[5].DefaultParameters["top_a"] != nil {
		t.Fatalf("%+v", ms[5])
	}
	if ms[6].Pricing.Request != "0.001" || ms[6].Architecture.OutputModalities[0] != "decisions" {
		t.Fatalf("%+v", ms[6])
	}
}

func TestFetchPages(t *testing.T) {
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("offset") == "" {
			w.Write([]byte(`{"data":[{"id":"a/one"}],"total_count":2,"links":{"next":"/api/v1/models?offset=1"}}`))
			return
		}
		w.Write([]byte(`{"data":[{"id":"a/two"}],"total_count":2,"links":{"next":null}}`))
	}))
	defer s.Close()
	ms, err := Fetch(context.Background(), s.Client(), s.URL+"/api/v1/models")
	if err != nil || len(ms) != 2 || ms[1].ID != "a/two" {
		t.Fatalf("%v %+v", err, ms)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusTooManyRequests)
	}))
	defer bad.Close()
	if _, err := Fetch(context.Background(), bad.Client(), bad.URL); err == nil {
		t.Fatal("a 429 is an error")
	}
}

func offers(t *testing.T) (*catalog.Catalog, map[string]*catalog.Offer) {
	t.Helper()
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	list, err := Offers(c, fetch(t))
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*catalog.Offer{}
	for _, o := range list {
		if o.Provider.Key != Key {
			t.Fatalf("provider %s", o.Provider.Key)
		}
		byID[o.IDs[0].ID] = o
	}
	if len(list) != 6 || byID["parallel/decisions-fast"] != nil {
		t.Fatalf("%d offers; a model served only on /api/alpha/decisions has none", len(list))
	}
	return c, byID
}

// one returns the single tier of a meter's single USD quote as a string ("" when unpriced).
func one(t *testing.T, v *catalog.Model, meter string, tokens int64) string {
	t.Helper()
	a := catalog.Attrs{Numbers: map[string]*big.Rat{"input_tokens": big.NewRat(tokens, 1)}, Time: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}
	qs, err := v.Price(meter, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) == 0 {
		return ""
	}
	if len(qs) != 1 || qs[0].Currency != "USD" || len(qs[0].Tiers) != 1 {
		t.Fatalf("%s: %+v", meter, qs)
	}
	return qs[0].Tiers[0].String()
}

func TestOffers(t *testing.T) {
	_, byID := offers(t)

	o := byID["anthropic/claude-sonnet-4.5"]
	if o.Of != nil || o.ModelRef != nil {
		t.Fatalf("claude-sonnet-4.5 must not match claude-sonnet-4-5: %v", o.Of)
	}
	v, err := o.Model()
	if err != nil {
		t.Fatal(err)
	}
	if v.ID != "anthropic/claude-sonnet-4.5" || *v.Text.ContextWindow != 1000000 || *v.Text.MaxOutputTokens != 64000 {
		t.Fatalf("text %+v", v.Text)
	}
	for _, d := range []string{"openai.chat_completions", "openai.responses", "anthropic.messages"} {
		if !v.Serves(d) {
			t.Fatalf("does not serve %s: %v", d, v.Dialects)
		}
	}
	if v.Serves("openrouter.images") {
		t.Fatal("a text model is not on the image API")
	}
	if takes, known := v.Field("top_k"); !takes || !known {
		t.Fatal("top_k is a supported parameter")
	}
	if _, known := v.Field("seed"); known {
		t.Fatal("seed is not listed, so it is unknown, never false")
	}
	if got := v.Modalities.Input; len(got) != 2 || got[0] != "text" || got[1] != "image" {
		t.Fatalf("input modalities %v (file is no catalog word)", got)
	}
	for _, c := range []struct {
		meter  string
		tokens int64
		want   string
	}{
		{"text_in", 1000, "0.000003 per 1"},
		{"text_in", 200000, "0.000003 per 1"},
		{"text_in", 200001, "0.000006 per 1"},
		{"text_out", 300000, "0.0000225 per 1"},
		{"cache_read", 1000, "0.0000003 per 1"},
		{"cache_write_5m", 1000, "0.00000375 per 1"},
		{"cache_write_1h", 1000, "0.000006 per 1"},
		{"cache_write_1h", 250000, "0.000012 per 1"},
		{"web_search", 1000, "0.01 per 1"},
		{"images_in", 1000, ""},
		{"reasoning_out", 1000, ""},
		{"cache_write", 1000, ""}, // input_cache_write is the 5-minute rate here
	} {
		if got := one(t, v, c.meter, c.tokens); got != c.want {
			t.Errorf("claude-sonnet-4.5 %s at %v tokens: %q, want %q", c.meter, c.tokens, got, c.want)
		}
	}

	// exact ids: openai/gpt-6.2-sol is the catalog's gpt-6.2-sol, google/gemini-2.5-pro its gemini-2.5-pro
	g := byID["google/gemini-2.5-pro"]
	if g.Of == nil || g.Of.ID != "gemini-2.5-pro" || g.ModelRef == nil || g.ModelRef.Publisher != "google" {
		t.Fatalf("gemini-2.5-pro not matched: %+v", g)
	}
	gv, err := g.Model()
	if err != nil {
		t.Fatal(err)
	}
	if gv.Publisher.Key != "google" || gv.Provider.Key != Key || *gv.Text.ContextWindow != 1048576 ||
		*gv.Text.MaxOutputTokens != 65536 {
		t.Fatalf("view %v %v %+v", gv.Publisher, gv.Provider, gv.Text)
	}
	if gv.Serves("google.generate_content") {
		t.Fatal("the publisher's dialects are not the platform's")
	}
	for _, c := range []struct {
		meter  string
		tokens int64
		want   string
	}{
		{"text_in", 1000, "0.00000125 per 1"},
		{"text_in", 250000, "0.0000025 per 1"},
		{"audio_in", 250000, "0.0000025 per 1"},
		{"web_search", 1, "0.014 per 1"},
		{"reasoning_out", 1000, "0.00001 per 1"},
		{"cache_audio", 1000, "0.000000125 per 1"},
		{"cache_audio", 250000, "0.00000025 per 1"},
		{"cache_write", 1000, "0.000000375 per 1"},
		{"cache_write_5m", 1000, ""},              // no 1-hour price, so OpenRouter states no write lifetime
		{"images_in", 1000, "0.00000125 per 1"},   // documented per input image; the value is the prompt price
		{"images_in", 250000, "0.00000125 per 1"}, // overrides never give image
		{"image_tokens", 1000, ""},
	} {
		if got := one(t, gv, c.meter, c.tokens); got != c.want {
			t.Errorf("gemini-2.5-pro %s at %v tokens: %q, want %q", c.meter, c.tokens, got, c.want)
		}
	}
	if s := byID["openai/gpt-6.2-sol"]; s.Of == nil || s.Of.ID != "gpt-6.2-sol" || s.Of.Publisher.Key != "openai" {
		t.Fatalf("gpt-6.2-sol not matched: %+v", s)
	}

	img := byID["google/gemini-3-pro-image"]
	iv, err := img.Model()
	if err != nil {
		t.Fatal(err)
	}
	if img.Of == nil || img.Of.ID != "gemini-3-pro-image" || !iv.Serves("openrouter.images") ||
		!iv.Serves("openai.chat_completions") || len(iv.Modalities.Output) != 2 {
		t.Fatalf("gemini-3-pro-image: %v %v %v", img.Of, iv.Dialects, iv.Modalities)
	}
	// image_output is documented "per output image"; 0.00012 is Google's price per image output token
	if got := one(t, iv, "images_out", 1); got != "0.00012 per 1" {
		t.Fatalf("image_output: %s", got)
	}
	if got := one(t, iv, "reasoning_out", 1); got != "0.000012 per 1" {
		t.Fatalf("internal_reasoning: %s", got)
	}

	free := byID["google/gemma-4-31b-it:free"]
	fv, _ := free.Model()
	if free.Of != nil || one(t, fv, "text_in", 1) != "0 per 1" {
		t.Fatalf("gemma :free: %v", free.Of)
	}
	if x := byID["x-ai/grok-4.20"]; x.Of != nil {
		t.Fatal("x-ai is not a catalog provider key")
	}
}

// Constructed cases (not OpenRouter data): near misses do not match, an alias and a canonical slug do.
func TestMatch(t *testing.T) {
	c, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		id, canonical, want string
	}{
		{"google/gemini-2.5-pro", "", "gemini-2.5-pro"},
		{"google/gemini-2.5-pro:free", "", ""},
		{"google/Gemini-2.5-pro", "", ""},
		{"google/gemini-2-5-pro", "", ""},
		{"openai/gemini-2.5-pro", "", ""},
		{"gemini-2.5-pro", "", ""},
		{"anthropic/claude-sonnet-4-5", "", "claude-sonnet-4-5-20250929"},
		{"anthropic/claude-sonnet-4.5", "anthropic/claude-4.5-sonnet-20250929", ""},
		{"google/some-name", "google/gemini-2.5-pro", "gemini-2.5-pro"},
		{"google/some-name", "openai/gemini-2.5-pro", ""},
		{"openrouter/auto", "", ""},
	} {
		got := ""
		if m := Match(c, &Model{ID: x.id, CanonicalSlug: x.canonical}); m != nil {
			got = m.ID
		}
		if got != x.want {
			t.Errorf("%s (%s): %q, want %q", x.id, x.canonical, got, x.want)
		}
	}
}

// Constructed pricing (shaped as OpenRouter's overrides): later overrides win, time windows wrap.
func TestOverrides(t *testing.T) {
	var p Pricing
	if err := json.Unmarshal([]byte(`{"prompt":"0.000001","completion":"-1","overrides":[
		{"min_prompt_tokens":100000,"prompt":"0.000002"},
		{"min_prompt_tokens":200000,"prompt":"0.000003"}]}`), &p); err != nil {
		t.Fatal(err)
	}
	got := marshal(priceRules(&p))
	want := `[{"meter":"text_in","per":1,"price":"0.000001"},` +
		`{"meter":"text_in","per":1,"price":"0.000002","when":[{"attr":"input_tokens","number":"100000","op":">"},{"attr":"input_tokens","number":"200000","op":"<="}]},` +
		`{"meter":"text_in","per":1,"price":"0.000003","when":[{"attr":"input_tokens","number":"200000","op":">"}]}]`
	if got != want {
		t.Fatalf("thresholds:\n%s\nwant\n%s", got, want)
	}

	p = Pricing{}
	json.Unmarshal([]byte(`{"prompt":"0.00000015","completion":"0.0000006","overrides":[
		{"utc_start":1500,"utc_end":100,"prompt":"0.000000075"},
		{"utc_start":100,"utc_end":1500,"prompt":"0.00000015"}]}`), &p)
	got = marshal(priceRules(&p))
	want = `[{"meter":"text_in","per":1,"price":"0.00000015"},` +
		`{"meter":"text_in","per":1,"price":"0.000000075","when":[{"attr":"time","op":"within","time":{"time_zone":"UTC","windows":[{"hours":["15:00-24:00","00:00-01:00"],"weekdays":[1,2,3,4,5,6,7]}]}}]},` +
		`{"meter":"text_in","per":1,"price":"0.00000015","when":[{"attr":"time","op":"within","time":{"time_zone":"UTC","windows":[{"hours":["01:00-15:00"],"weekdays":[1,2,3,4,5,6,7]}]}}]},` +
		`{"meter":"text_out","per":1,"price":"0.0000006"}]`
	if got != want {
		t.Fatalf("time windows:\n%s\nwant\n%s", got, want)
	}

	// overlapping windows cannot be stated with most-specific-rule semantics: the meter is left out
	p = Pricing{}
	json.Unmarshal([]byte(`{"prompt":"0.1","completion":"0.2","overrides":[
		{"utc_start":0,"utc_end":1600,"prompt":"0.3"},
		{"utc_start":1500,"utc_end":0,"utc_days":["monday"],"prompt":"0.4"}]}`), &p)
	got = marshal(priceRules(&p))
	if got != `[{"meter":"text_out","per":1,"price":"0.2"}]` {
		t.Fatalf("overlap: %s", got)
	}
}

// Constructed pricing (not OpenRouter data): the keys the sample does not carry, and discount. Every meter
// is in the registry, or priceRules would leave it out.
func TestPricingKeys(t *testing.T) {
	var p Pricing
	if err := json.Unmarshal([]byte(`{"prompt":"0","completion":"0","image":"0.01","image_token":"0.00000958",
		"image_output":"0.00000958","audio_output":"0.00008","request":"0.001","discount":0}`), &p); err != nil {
		t.Fatal(err)
	}
	got := marshal(priceRules(&p))
	want := `[{"meter":"text_in","per":1,"price":"0"},{"meter":"text_out","per":1,"price":"0"},` +
		`{"meter":"audio_out","per":1,"price":"0.00008"},{"meter":"images_in","per":1,"price":"0.01"},` +
		`{"meter":"images_out","per":1,"price":"0.00000958"},{"meter":"image_tokens","per":1,"price":"0.00000958"},` +
		`{"meter":"requests","per":1,"price":"0.001"}]`
	if got != want {
		t.Fatalf("keys:\n%s\nwant\n%s", got, want)
	}
	p = Pricing{}
	json.Unmarshal([]byte(`{"prompt":"0.000001","completion":"0.000002","discount":0.25}`), &p)
	if rs := priceRules(&p); len(rs) != 2 || discount(&p) != "0.25" {
		t.Fatalf("a discounted book: %v %q", rs, discount(&p))
	}
}

func marshal(v any) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(v)
	return strings.TrimSpace(b.String())
}

// testdata/embeddings_models.json is the example of GET /api/v1/embeddings/models in OpenRouter's
// OpenAPI spec (https://openrouter.ai/openapi.json, operation listEmbeddingsModels): its endpoint maps to
// openai.embeddings; speech and transcription models without endpoints map by their output modality.
func TestEmbeddingAndAudioDialects(t *testing.T) {
	b, err := os.ReadFile("testdata/embeddings_models.json")
	if err != nil {
		t.Fatal(err)
	}
	var page modelsPage
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatal(err)
	}
	served := map[string]bool{"openai.embeddings": true, "openai.audio_speech": true, "openai.audio_transcriptions": true}
	if got := modelDialects(&page.Data[0], served); len(got) != 1 || got[0] != "openai.embeddings" {
		t.Errorf("embeddings model: %v", got)
	}
	for out, want := range map[string]string{"speech": "openai.audio_speech", "transcription": "openai.audio_transcriptions"} {
		m := &Model{Architecture: Architecture{OutputModalities: []string{out}}}
		if got := modelDialects(m, served); len(got) != 1 || got[0] != want {
			t.Errorf("%s model: %v", out, got)
		}
	}
	if got := modelDialects(&page.Data[0], map[string]bool{}); got != nil {
		t.Errorf("a dialect the provider serves on no endpoint: %v", got)
	}
}
