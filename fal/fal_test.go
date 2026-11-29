package fal

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/catalog"
	falspeech "github.com/Bowl42/modelwire/dialect/fal/speech"
	faltranscriptions "github.com/Bowl42/modelwire/dialect/fal/transcriptions"
	falvideos "github.com/Bowl42/modelwire/dialect/fal/videos"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// testdata/models.json holds entries of fal's own GET /v1/models answers (find mode with
// expand=openapi-3.0; fal-ai/wan-i2v from search mode, and elevenlabs/tts/eleven-v4 without the expansion,
// as find mode answered not_found for them); testdata/pricing.json is the pricing API's documented example.
// testdata/audio_models.json holds entries of the public models API read on 2026-11-20, unchanged, as one
// page: xai/tts/v1, fal-ai/minimax/speech-2.8-hd and fal-ai/qwen-3-tts/text-to-speech/1.7b from
// https://api.fal.ai/v1/models?category=text-to-speech&expand=openapi-3.0&limit=10 (and its next pages),
// fal-ai/elevenlabs/speech-to-text/scribe-v2 from
// https://api.fal.ai/v1/models?category=speech-to-text&expand=openapi-3.0&limit=10 , fal-ai/whisper from
// https://api.fal.ai/v1/models?endpoint_id=fal-ai/whisper&expand=openapi-3.0 , fal-ai/elevenlabs/tts/eleven-v3
// from https://api.fal.ai/v1/models?category=text-to-audio&limit=1 and fal-ai/demucs from
// https://api.fal.ai/v1/models?category=audio-to-audio&limit=1 .
func serve(t *testing.T, modelsFile string) (*httptest.Server, *[]*http.Request) {
	t.Helper()
	models, err := os.ReadFile("testdata/" + modelsFile)
	if err != nil {
		t.Fatal(err)
	}
	pricing, err := os.ReadFile("testdata/pricing.json")
	if err != nil {
		t.Fatal(err)
	}
	var seen []*http.Request
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			w.Write(models)
		case "/v1/models/pricing":
			if r.Header.Get("Authorization") != "Key k" {
				w.WriteHeader(401)
				w.Write([]byte(`{"error":{"type":"authorization_error","message":"API key authentication required"}}`))
				return
			}
			w.Write(pricing)
		}
	}))
	t.Cleanup(s.Close)
	return s, &seen
}

// redirect sends requests for api.fal.ai to the test server.
type redirect struct{ to string }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = "http", strings.TrimPrefix(r.to, "http://")
	return http.DefaultTransport.RoundTrip(req)
}

// testCatalog is the catalog of catalog/embedded with fal's queue endpoint serving the speech and
// transcription dialects too (added where the provider file does not list them yet).
func testCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	const name = "fal/provider.json"
	dir := os.DirFS("../catalog/embedded")
	b, err := fs.ReadFile(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	for _, s := range p["sites"].([]any) {
		for _, e := range s.(map[string]any)["endpoints"].([]any) {
			e := e.(map[string]any)
			ds := e["dialects"].([]any)
			for _, d := range []string{falspeech.Name, faltranscriptions.Name} {
				if !slices.Contains(ds, any(d)) {
					ds = append(ds, d)
				}
			}
			e["dialects"] = ds
		}
	}
	if b, err = json.Marshal(p); err != nil {
		t.Fatal(err)
	}
	c, err := catalog.Load(overlay{dir, fstest.MapFS{name: {Data: b}}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// overlay serves the files of over in place of base's.
type overlay struct {
	base fs.FS
	over fstest.MapFS
}

func (o overlay) Open(name string) (fs.File, error) {
	if _, ok := o.over[name]; ok {
		return o.over.Open(name)
	}
	return o.base.Open(name)
}

func offers(t *testing.T) (*catalog.Catalog, map[string]*catalog.Offer) {
	t.Helper()
	s, seen := serve(t, "models.json")
	hc := &http.Client{Transport: redirect{s.URL}}
	ms, err := FetchModels(context.Background(), hc, "", map[string][]string{"expand": {"openapi-3.0"}})
	if err != nil || len(ms) != 6 {
		t.Fatal(len(ms), err)
	}
	if (*seen)[0].URL.Query().Get("expand") != "openapi-3.0" || (*seen)[0].Header.Get("Authorization") != "" {
		t.Error((*seen)[0].URL)
	}
	if _, err := FetchPrices(context.Background(), hc, "", []string{"fal-ai/flux/dev"}); err == nil {
		t.Error("prices read without a key")
	}
	ids := make([]string, len(ms))
	for i, m := range ms {
		ids[i] = m.EndpointID
	}
	prices, err := FetchPrices(context.Background(), hc, "k", ids)
	if err != nil || len(prices) != 1 || prices[0].UnitPrice.String() != "0.025" {
		t.Fatal(prices, err)
	}
	c := testCatalog(t)
	list, err := Offers(c, ms, prices)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*catalog.Offer{}
	for _, o := range list {
		byID[o.IDs[0].ID] = o
	}
	if len(list) != 6 {
		t.Fatalf("%d offers", len(list))
	}
	return c, byID
}

func TestOffers(t *testing.T) {
	_, byID := offers(t)
	g := byID["xai/grok-imagine-image"]
	if g.Of == nil || g.Of.ID != "grok-imagine-image" {
		t.Errorf("xai/grok-imagine-image serves %v", g.Of)
	}
	veo := byID["fal-ai/veo3.1"]
	if veo.Of != nil {
		t.Error("fal-ai/veo3.1 names a catalog model")
	}
	v, err := veo.Model()
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Dialects) != 1 || v.Dialects[0] != "fal.queue_videos" || v.DisplayName != "Veo 3.1" {
		t.Errorf("%v %q", v.Dialects, v.DisplayName)
	}
	d, ok := v.Parameter("duration")
	if !ok || strings.Join(d.Values, ",") != "4s,6s,8s" || d.Default != "8s" {
		t.Errorf("duration %+v", d)
	}
	if s, ok := v.Parameter("seed"); !ok || !s.Integer || s.Nullable == nil || !*s.Nullable {
		t.Errorf("seed %+v", s)
	}
	if p, ok := v.Parameter("prompt"); !ok || p.Input != "text" {
		t.Errorf("prompt %+v", p)
	}
	w := byID["fal-ai/wan-i2v"]
	wv, _ := w.Model()
	if wv.Dates == nil || wv.Dates.RetiresAt != "2027-01-04T08:00:00Z" || wv.Migration == nil ||
		strings.Join(wv.Migration.Suggested, ",") != "minimax/h3-max/image-to-video" {
		t.Errorf("%+v %+v", wv.Dates, wv.Migration)
	}
	fv, _ := byID["fal-ai/flux/dev"].Model()
	qs, err := fv.Price(Meter, catalog.Attrs{})
	if err != nil || len(qs) != 1 || qs[0].Currency != "USD" || qs[0].Tiers[0].Price.FloatString(3) != "0.025" {
		t.Fatalf("%+v %v", qs, err)
	}
	if qs, _ := v.Price(Meter, catalog.Attrs{}); len(qs) != 0 {
		t.Error("an endpoint the pricing API did not answer for is priced")
	}
	// A text-to-speech endpoint read without the expansion: an offer on fal.queue_speech without parameters.
	ev, err := byID["elevenlabs/tts/eleven-v4"].Model()
	if err != nil || len(ev.Dialects) != 1 || ev.Dialects[0] != falspeech.Name || len(ev.Parameters) != 0 {
		t.Errorf("%+v %v", ev, err)
	}
}

// The fal.queue_videos codec takes an endpoint's spelling of its fields from the offer's parameters.
func TestCheckThroughOffer(t *testing.T) {
	_, byID := offers(t)
	v, err := byID["fal-ai/veo3.1/first-last-frame-to-video"].Model()
	if err != nil {
		t.Fatal(err)
	}
	view, err := v.For(falvideos.Name)
	if err != nil {
		t.Fatal(err)
	}
	s, s2 := 8.0, 5.0
	frames := []neutral.MediaInput{
		{Role: neutral.RoleFirstFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/a.png"}},
		{Role: neutral.RoleLastFrame, Kind: "image", Media: neutral.Media{URL: "https://example.com/b.png"}}}
	fc, err := wire.CodecOf[wire.VideoCodec](falvideos.Name)
	if err != nil {
		t.Fatal(err)
	}
	w, d := dialecttest.Encode[neutral.VideoRequest, neutral.VideoJob](t, fc, &neutral.VideoRequest{Model: v.ID, Prompt: "p", Seconds: &s, Inputs: frames},
		wire.EncodeOptions{Model: view})
	if len(d.Issues) != 0 {
		t.Fatal(d.Issues)
	}
	if w.Path != "fal-ai/veo3.1/first-last-frame-to-video" {
		t.Error(w.Path)
	}
	jsontest.Same(t, "fitted", []byte(`{"prompt":"p","first_frame_url":"https://example.com/a.png",
		"last_frame_url":"https://example.com/b.png","duration":"8s"}`), w.Body.Flat())
	_, d = dialecttest.Encode[neutral.VideoRequest, neutral.VideoJob](t, fc, &neutral.VideoRequest{Model: v.ID, Prompt: "p", Seconds: &s2, Resolution: "8k", Inputs: frames},
		wire.EncodeOptions{Model: view})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "seconds", "") || !dialecttest.Has(d, "resolution", "") { // 5 s is not a duration it takes; 8k not a resolution
		t.Error(d.Issues)
	}
}

func audioOffers(t *testing.T) map[string]*catalog.Offer {
	t.Helper()
	s, _ := serve(t, "audio_models.json")
	ms, err := FetchModels(context.Background(), &http.Client{Transport: redirect{s.URL}}, "", map[string][]string{"expand": {"openapi-3.0"}})
	if err != nil || len(ms) != 7 {
		t.Fatal(len(ms), err)
	}
	list, err := Offers(testCatalog(t), ms, nil)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*catalog.Offer{}
	for _, o := range list {
		byID[o.IDs[0].ID] = o
	}
	return byID
}

func view(t *testing.T, o *catalog.Offer, dialectName string) *catalog.Model {
	t.Helper()
	m, err := o.Model()
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Dialects) != 1 || m.Dialects[0] != dialectName {
		t.Fatalf("%s: dialects %v", m.ID, m.Dialects)
	}
	v, err := m.For(dialectName)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// text-to-speech endpoints are fal.queue_speech offers, speech-to-text fal.queue_transcriptions; text-to-audio
// (here a speech endpoint fal files there) and audio-to-audio get none.
func TestAudioOffers(t *testing.T) {
	byID := audioOffers(t)
	if len(byID) != 5 || byID["fal-ai/elevenlabs/tts/eleven-v3"] != nil || byID["fal-ai/demucs"] != nil {
		t.Fatalf("%d offers: %v", len(byID), byID)
	}
	for _, id := range []string{"xai/tts/v1", "fal-ai/minimax/speech-2.8-hd", "fal-ai/qwen-3-tts/text-to-speech/1.7b"} {
		view(t, byID[id], falspeech.Name)
	}
	for _, id := range []string{"fal-ai/whisper", "fal-ai/elevenlabs/speech-to-text/scribe-v2"} {
		view(t, byID[id], faltranscriptions.Name)
	}
	if byID["xai/tts/v1"].Of != nil {
		t.Error("xai/tts/v1 names a catalog model")
	}
	x := view(t, byID["xai/tts/v1"], falspeech.Name)
	if v, ok := x.Parameter("voice"); !ok || !slices.Contains(v.Values, "eve") || v.Default != "eve" {
		t.Errorf("voice %+v", v)
	}
	if o, ok := x.Parameter("output_format"); !ok || o.Input != "json" {
		t.Errorf("output_format %+v", o)
	}
	w := view(t, byID["fal-ai/whisper"], faltranscriptions.Name)
	if p, ok := w.Parameter("task"); !ok || strings.Join(p.Values, ",") != "transcribe,translate" || p.Default != "transcribe" {
		t.Errorf("task %+v", p)
	}
	if p, ok := w.Parameter("num_speakers"); !ok || !p.Integer || p.Nullable == nil || !*p.Nullable || p.Min == nil || p.Min.String() != "1" {
		t.Errorf("num_speakers %+v", p)
	}
}

// The speech and transcription codecs take an endpoint's spelling of each value, and the values it takes,
// from the offer's parameters.
func TestAudioThroughOffer(t *testing.T) {
	byID := audioOffers(t)
	sc, err := wire.CodecOf[wire.SpeechCodec](falspeech.Name)
	if err != nil {
		t.Fatal(err)
	}
	speech := func(id string, r *neutral.SpeechRequest) (*wire.Outbound, *wire.Diagnosis) {
		r.Model = id
		opt := wire.EncodeOptions{Model: view(t, byID[id], falspeech.Name)}
		d := &wire.Diagnosis{Check: true}
		sc.CheckRequest(r, opt, d)
		w, err := sc.EncodeRequest(r, opt)
		if err != nil {
			t.Fatal(err)
		}
		return w, d
	}
	eve := &neutral.Voice{Ref: &neutral.VoiceRef{ID: "eve"}}
	w, d := speech("xai/tts/v1", &neutral.SpeechRequest{Text: "Hello", Voice: eve, Language: "pt-BR"})
	if len(d.Issues) != 0 || w.Path != "xai/tts/v1" {
		t.Fatal(d.Issues, w.Path)
	}
	jsontest.Same(t, "xai", []byte(`{"text":"Hello","voice":"eve","language":"pt-BR"}`), w.Body.Flat())
	_, d = speech("xai/tts/v1", &neutral.SpeechRequest{Text: "Hello", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "nova"}}, Language: "pt"})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "voice.ref.id", "value_unsupported") || !dialecttest.Has(d, "language", "value_unsupported") {
		t.Error(d.Issues)
	}
	// MiniMax Speech 2.8 takes its text in prompt and its voice in voice_setting (no voice by name).
	w, d = speech("fal-ai/minimax/speech-2.8-hd", &neutral.SpeechRequest{Text: "Hello", Voice: eve})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "voice", "input_unrepresentable") {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "minimax", []byte(`{"prompt":"Hello"}`), w.Body.Flat())
	// Qwen 3 TTS has text and a style prompt: the text goes in text; its languages are names.
	w, d = speech("fal-ai/qwen-3-tts/text-to-speech/1.7b", &neutral.SpeechRequest{Text: "Hello", Language: "en"})
	if len(d.Issues) != 1 || !dialecttest.Has(d, "language", "value_unsupported") {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "qwen", []byte(`{"text":"Hello","language":"en"}`), w.Body.Flat())

	tc, err := wire.CodecOf[wire.TranscriptionCodec](faltranscriptions.Name)
	if err != nil {
		t.Fatal(err)
	}
	transcribe := func(id string, r *neutral.TranscriptionRequest) (*wire.Outbound, *wire.Diagnosis) {
		r.Model = id
		r.Audio = neutral.Media{URL: "https://example.com/a.mp3"}
		opt := wire.EncodeOptions{Model: view(t, byID[id], faltranscriptions.Name)}
		d := &wire.Diagnosis{Check: true}
		tc.CheckRequest(r, opt, d)
		w, err := tc.EncodeRequest(r, opt)
		if err != nil {
			t.Fatal(err)
		}
		return w, d
	}
	yes, two := true, 2
	w, d = transcribe("fal-ai/whisper", &neutral.TranscriptionRequest{Task: neutral.TaskTranslate, Languages: []string{"es"},
		Diarize: &yes, Speakers: &neutral.SpeakerHints{Count: &two}})
	if len(d.Issues) != 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "whisper", []byte(`{"audio_url":"https://example.com/a.mp3","task":"translate","language":"es","diarize":true,"num_speakers":2}`), w.Body.Flat())
	// Scribe v2 has no task (a translation is not representable), language_code and keyterms.
	w, d = transcribe("fal-ai/elevenlabs/speech-to-text/scribe-v2", &neutral.TranscriptionRequest{Task: neutral.TaskTranslate,
		Languages: []string{"spa"}, Keywords: []neutral.Keyword{{Text: "fal"}}, Prompt: "p"})
	if len(d.Issues) != 2 || !dialecttest.Has(d, "task", "operation_unrepresentable") || !dialecttest.Has(d, "prompt", "field_unrepresentable") {
		t.Error(d.Issues)
	}
	jsontest.Same(t, "scribe", []byte(`{"audio_url":"https://example.com/a.mp3","language_code":"spa","keyterms":["fal"]}`), w.Body.Flat())
}
