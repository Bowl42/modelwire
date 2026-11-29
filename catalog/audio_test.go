package catalog

import (
	"encoding/json"
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/Bowl42/modelwire/neutral"
)

// A test catalog: a provider with a speech service and a voice creation service, a model with speech,
// transcription and embedding facts that an apis block and a site listing change, and an offer of it on a
// platform.
const (
	testProvider = `{"key": "acme", "display_name": "Acme", "url": "https://example.com/",
  "families": [{"key": "f", "display_name": "F"}],
  "sites": [{"key": "main", "regions": ["us", "eu"],
    "endpoints": [{"base_url": "https://api.example.com/v1", "dialects": ["openai.chat_completions", "openai.responses"],
      "dialect_behavior": [{"dialect": "openai.chat_completions",
        "field_defaults": [{"field": "audio.format", "value": "pcm", "source": {"ref": "docs"}}, {"field": "speed", "value": 1}]}]}],
    "auth": [{"kind": "bearer"}]}],
  "services": [
    {"key": "tts", "kind": "speech_synthesis", "dialect": "openai.chat_completions", "endpoints": ["main"],
     "sites": [{"site": "main", "regions": ["eu"], "speech": {"max_input_characters": 500}}],
     "audio": {"voices": ["a", "b"], "default_voice": "a", "output_formats": [{"value": "mp3", "format": "mp3"}]},
     "speech": {"max_input_characters": 1000, "stream_framings": ["raw"]},
     "constraints": [{"target": "request_fields.speed", "effect": "unavailable"}],
     "prices": [{"currency": "USD", "rules": [{"meter": "text_in_characters", "price": "10", "per": 1000000}]}],
     "source": {"ref": "docs"}},
    {"key": "clone", "kind": "voice_creation", "audio": {"custom_voices": {"from_recording": true, "max_per_organization": 10}},
     "prices": [{"currency": "USD", "rules": [{"meter": "voices_created", "price": "3", "per": 1}]}], "source": {"ref": "docs"}}]}`
	testModel = `{"id": "omni-1", "family": "f", "display_name": "Omni 1", "tasks": ["chat", "text_to_speech", "speech_to_text"],
  "dialects": ["openai.chat_completions", "openai.responses"],
  "modalities": {"input": ["text", "audio"], "output": ["text", "audio"]},
  "audio": {
    "input_formats": [{"value": "wav", "format": "wav"}, {"value": "mp3", "format": "mp3"}],
    "output_formats": [
      {"value": "pcm", "format": "pcm_s16le", "sample_rate": 24000, "channels": 1},
      {"value": "opus", "codec": "opus", "note": "container unstated"},
      {"value": "wav", "container": "wav", "codec": "pcm", "pcm": {"encoding": "signed_int", "bit_depth": 16}}],
    "input_sample_rates": [16000], "output_sample_rates": [16000, 24000], "output_bitrates": [64000], "output_channels": [1, 2],
    "input_forms": ["upload", "url"], "voices": ["alloy", "ash"], "default_voice": "alloy",
    "voice_languages": {"alloy": ["en", "zh"]}, "voices_listed_by": {"dialect": "openai.models", "note": "listing"},
    "custom_voices": {"from_prompt": false, "from_recording": true, "max_per_organization": 20, "id_patterns": ["^voice_"],
      "scope": "account", "bound_to_model": true, "ttl": "P1Y", "note": "n", "source": {"ref": "docs"}},
    "max_input_size": "25 MB", "max_input_duration": "PT30M"},
  "speech": {
    "max_input_characters": 4096, "max_input_counted_as": "billed",
    "billed_characters": {"counts": "code_points", "weights": [{"script": "Hani", "weight": 2}], "instructions": "unstated",
      "ssml": "text_only", "turns": "all_fields", "note": "1 Han character = 2", "source": {"ref": "docs"}},
    "markup": ["ssml"], "instructions": {"max_characters": 4096}, "speed": {"min": "0.25", "max": "4.0", "default": "1"},
    "multi_speaker": {"max_speakers": 2, "preset_voices_only": true}, "timestamps": {"granularities": ["word", "sentence"]},
    "stream_framings": ["raw", "events"], "aggregated_audio_in_stream": true, "languages": ["zh", "en"],
    "languages_as_published": "over 30 languages",
    "when": [{"when": [{"attr": "region", "op": "is", "string": "eu"}], "max_input_characters": 2000, "stream_framings": ["events"], "note": "eu"}],
    "note": "speech", "sources": [{"ref": "docs"}]},
  "transcription": {
    "response_formats": ["json", "text"], "timestamps": ["word", "segment"],
    "diarization": {"max_speakers": 8, "known_speakers": {"max": 4, "clip_seconds": {"min": "2", "max": "10"}}},
    "max_languages": 1, "languages": ["en"], "language_detection": true, "prompt": {"max_tokens": 224},
    "keywords": {"max_items": 100, "weights": {"min": "1", "max": "5"}}, "logprobs": true,
    "channels": {"max": 2, "billed": "each"}, "usage_reports": "billed", "result_file": {"ttl": "PT24H"},
    "when": [{"when": [{"attr": "region", "op": "is", "string": "eu"}], "usage_reports": "audio_length", "max_languages": 3}]},
  "embedding": {
    "dimensions": {"values": [256, 1024], "default": 1024}, "recommended_dimensions": [1024],
    "vector_types": ["float", "int8"], "packings": ["json", "base64"], "records_per_input": "one",
    "max_inputs": 16, "max_input_tokens": 8192, "max_total_tokens": 300000, "max_input_characters": 50000, "max_input_bytes": 100000,
    "max_parts": {"image": 6}, "fuses_parts": true, "token_inputs": false,
    "purposes": [{"word": "query", "value": "RETRIEVAL_QUERY"}],
    "purpose_prefixes": [{"word": "document", "template": "title: {title} | text: {content}"}],
    "truncation": {"values": ["none", "end"], "default": "end"}, "over_length": "truncated", "normalized": "always",
    "instructions": {"max_characters": 100}},
  "apis": [{"dialect": "openai.responses", "speech": {"stream_framings": ["events"]}, "transcription": {"logprobs": false},
            "unknown": ["embedding"]}],
  "sites": [{"site": "main", "regions": ["eu"], "speech": {"max_input_characters": 1000}, "embedding": {"max_inputs": 8}},
            {"site": "main", "regions": ["us"]}],
  "source": {"ref": "docs"}}`
	testOffer = `{"model": {"publisher": "acme", "id": "omni-1"}, "ids": [{"id": "acme/omni-1"}], "dialects": ["openai.chat_completions"],
  "speech": {"max_input_characters": 300}, "source": {"ref": "docs"}}`
	testPlatform = `{"key": "hub", "display_name": "Hub", "url": "https://hub.example.com/",
  "sites": [{"key": "hub", "endpoints": [{"base_url": "https://hub.example.com/v1", "dialects": ["openai.chat_completions"]}], "auth": [{"kind": "bearer"}]}]}`
)

func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := Load(fstest.MapFS{
		"acme/provider.json":               {Data: []byte(testProvider)},
		"acme/models/omni-1.json":          {Data: []byte(testModel)},
		"hub/provider.json":                {Data: []byte(testPlatform)},
		"hub/offers/acme/acme-omni-1.json": {Data: []byte(testOffer)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Each new block reads into its Go types and writes back the same JSON: every property the file states is
// a typed field.
func TestAudioBlocksRoundTrip(t *testing.T) {
	var file map[string]json.RawMessage
	if err := json.Unmarshal([]byte(testModel), &file); err != nil {
		t.Fatal(err)
	}
	m, err := parseModel([]byte(testModel))
	if err != nil {
		t.Fatal(err)
	}
	for name, typed := range map[string]any{"audio": m.Audio, "speech": m.Speech, "transcription": m.Transcription, "embedding": m.Embedding} {
		b, err := json.Marshal(typed)
		if err != nil {
			t.Fatal(err)
		}
		var got, want any
		_ = json.Unmarshal(b, &got)
		_ = json.Unmarshal(file[name], &want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s does not round trip:\n got %s\nwant %s", name, b, file[name])
		}
	}
	if m.Speech.BilledCharacters.Counts != "code_points" || m.Speech.MaxInputCountedAs != "billed" ||
		m.Transcription.UsageReports != "billed" || m.Transcription.Channels.Billed != "each" || *m.Transcription.Channels.Max != 2 {
		t.Errorf("promoted fields: %+v %+v", m.Speech.SpeechLimits, m.Transcription.TranscriptionLimits)
	}
}

// apis blocks merge the new blocks field by field, and unknown removes them; a site listing merges after
// the dialect's block; an offer's view takes them from the offer alone.
func TestAudioBlocksMerge(t *testing.T) {
	c := testCatalog(t)
	m, _ := c.Model("omni-1")
	v, err := m.For("openai.responses")
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Speech.StreamFramings; !reflect.DeepEqual(got, []string{"events"}) || *v.Speech.MaxInputCharacters != 4096 {
		t.Errorf("responses speech: %v %d", got, *v.Speech.MaxInputCharacters)
	}
	if *v.Transcription.Logprobs || v.Transcription.Channels.Billed != "each" {
		t.Errorf("responses transcription: %+v", v.Transcription.TranscriptionLimits)
	}
	if v.Embedding != nil {
		t.Error("embedding unknown on responses, yet in the view")
	}
	chat, _ := m.For("openai.chat_completions")
	eu, err := chat.At(Location{Site: "main", Region: "eu"})
	if err != nil {
		t.Fatal(err)
	}
	if *eu.Speech.MaxInputCharacters != 1000 || *eu.Embedding.MaxInputs != 8 || *eu.Embedding.Dimensions.Default != 1024 ||
		eu.Speech.BilledCharacters == nil {
		t.Errorf("eu listing: speech %d embedding %+v", *eu.Speech.MaxInputCharacters, eu.Embedding)
	}
	us, _ := chat.At(Location{Site: "main", Region: "us"})
	if *us.Speech.MaxInputCharacters != 4096 || *us.Embedding.MaxInputs != 16 {
		t.Error("us listing changed speech or embedding")
	}
	o := c.Offers(m)
	if len(o) != 1 {
		t.Fatalf("offers %v", o)
	}
	ov, err := o[0].Model()
	if err != nil {
		t.Fatal(err)
	}
	if *ov.Speech.MaxInputCharacters != 300 || ov.Speech.BilledCharacters != nil || ov.Audio != nil || ov.Transcription != nil {
		t.Errorf("offer view: speech %+v audio %v transcription %v", ov.Speech, ov.Audio, ov.Transcription)
	}
}

// Under picks the most specific conditional limits.
func TestAudioBlocksUnder(t *testing.T) {
	m, err := parseModel([]byte(testModel))
	if err != nil {
		t.Fatal(err)
	}
	eu := Attrs{Strings: map[string]string{"region": "eu"}}
	s := m.Speech.Under(eu)
	if *s.MaxInputCharacters != 2000 || !reflect.DeepEqual(s.StreamFramings, []string{"events"}) || s.BilledCharacters == nil {
		t.Errorf("speech under eu: %+v", s.SpeechLimits)
	}
	if s := m.Speech.Under(Attrs{}); *s.MaxInputCharacters != 4096 || len(s.StreamFramings) != 2 {
		t.Errorf("speech: %+v", s.SpeechLimits)
	}
	tr := m.Transcription.Under(eu)
	if tr.UsageReports != "audio_length" || *tr.MaxLanguages != 3 || tr.Channels.Billed != "each" {
		t.Errorf("transcription under eu: %+v", tr.TranscriptionLimits)
	}
	if m.Speech.BilledCharacters.WeightOf("Hani") != 2 || m.Speech.BilledCharacters.WeightOf("Latn") != 1 {
		t.Error("script weights")
	}
	if is, known := m.Audio.CustomVoices.IsCustomID("voice_123"); !is || !known {
		t.Error("custom voice id")
	}
	if is, known := m.Audio.CustomVoices.IsCustomID("alloy"); is || !known {
		t.Error("preset taken for a custom voice id")
	}
	if is, known := (&CustomVoices{IDPatterns: []string{"("}}).IsCustomID("("); is || !known {
		t.Error("a pattern that does not compile matched")
	}
}

// A format entry describes its audio by the registry word and its own fields, and shares no memory with
// the catalog.
func TestAudioFormatDescribe(t *testing.T) {
	m, err := parseModel([]byte(testModel))
	if err != nil {
		t.Fatal(err)
	}
	n := func(i int) *int { return &i }
	s16 := &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}
	for _, x := range []struct {
		value string
		want  neutral.AudioFormat
	}{
		{"pcm", neutral.AudioFormat{Container: "none", Codec: "pcm", PCM: s16, SampleRate: n(24000), Channels: n(1)}},
		{"opus", neutral.AudioFormat{Codec: "opus"}},
		{"wav", neutral.AudioFormat{Container: "wav", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16}}},
	} {
		e, ok := m.Audio.OutputFormat(x.value)
		if !ok {
			t.Fatalf("no output format %s", x.value)
		}
		got := e.Describe(nil)
		if !reflect.DeepEqual(got, x.want) {
			t.Errorf("%s: %+v, want %+v", x.value, got, x.want)
		}
		if got.SampleRate != nil && got.SampleRate == e.SampleRate || got.PCM != nil && got.PCM == e.PCM {
			t.Errorf("%s: description shares the catalog's memory", x.value)
		}
	}
	if e, _ := m.Audio.InputFormat("mp3"); !reflect.DeepEqual(e.Describe(nil), neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}) {
		t.Errorf("mp3: %+v", e.Describe(nil))
	}
	if _, ok := m.Audio.OutputFormat("flac"); ok {
		t.Error("an output format the model does not list")
	}
}

// The registry's format words name its own containers and codecs, every dialect has a kind, and the new
// vocabularies are there.
func TestAudioRegistry(t *testing.T) {
	r := Vocabulary()
	for w, f := range r.AudioFormats {
		if _, ok := r.AudioContainers[f.Container]; f.Container != "" && !ok {
			t.Errorf("%s: container %s", w, f.Container)
		}
		if _, ok := r.AudioCodecs[f.Codec]; f.Codec != "" && !ok {
			t.Errorf("%s: codec %s", w, f.Codec)
		}
		if f.PCM != nil && f.Codec != "pcm" {
			t.Errorf("%s: a PCM layout for codec %s", w, f.Codec)
		}
	}
	if d := r.AudioFormats["pcm_s16le"].Describe(); d.Container != "none" || d.Codec != "pcm" || *d.PCM != (neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}) {
		t.Errorf("pcm_s16le: %+v", d)
	}
	kinds := map[string]bool{KindChat: true, KindImages: true, KindImagePrompts: true, KindVideos: true, KindSpeech: true,
		KindTranscriptions: true, KindEmbeddings: true, KindFiles: true, KindBatches: true, KindModels: true, KindTokenCounts: true}
	for name, d := range r.Dialects {
		if !kinds[d.Kind] || d.Description == "" {
			t.Errorf("%s: kind %q", name, d.Kind)
		}
	}
	if r.Kind("openai.chat_completions") != KindChat || r.Kind("openai.files") != KindFiles || r.Kind("no.such") != "" {
		t.Error("Kind")
	}
	for _, m := range []string{"text_in_characters", "audio_in_duration", "audio_out_duration", "voices_created"} {
		if _, ok := r.Meters[m]; !ok {
			t.Errorf("meter %s", m)
		}
	}
	for _, p := range []string{"query", "document", "similarity", "classification", "clustering", "question_answering", "fact_verification", "code_query"} {
		if r.EmbeddingPurposes[p] == "" {
			t.Errorf("purpose %s", p)
		}
	}
	// a model's own purpose value wins; else the dialect's table
	reg := &Registry{Dialects: map[string]DialectEntry{"x.embeddings": {Kind: KindEmbeddings,
		EmbeddingPurposeValues: []EmbeddingPurpose{{Word: "query", Value: "search_query"}, {Word: "document", Value: "search_document"}}}}}
	e := &Embedding{Purposes: []EmbeddingPurpose{{Word: "query", Value: "RETRIEVAL_QUERY"}}}
	if v, ok := e.PurposeValue(reg, "x.embeddings", "query"); !ok || v != "RETRIEVAL_QUERY" {
		t.Errorf("model's own: %s", v)
	}
	if v, ok := e.PurposeValue(reg, "x.embeddings", "document"); !ok || v != "search_document" {
		t.Errorf("dialect's: %s", v)
	}
	if _, ok := e.PurposeValue(reg, "x.embeddings", "clustering"); ok {
		t.Error("a purpose neither states")
	}
}

// A service is viewed as a model: For, At, Price and its blocks work on it; a service without a dialect
// is viewed but served on none; endpoint field defaults are read.
func TestServiceTarget(t *testing.T) {
	c := testCatalog(t)
	p, _ := c.Provider("acme")
	s, _ := p.Service("tts")
	m, err := s.Target()
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "tts" || m.Provider != p || m.Publisher != p || !reflect.DeepEqual(m.Tasks, []string{"text_to_speech"}) ||
		!m.Serves("openai.chat_completions") || m.Audio.DefaultVoice != "a" || len(m.Constraints) != 1 {
		t.Fatalf("target: %+v", m)
	}
	v, err := m.For("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	eu, err := v.At(Location{Site: "main", Region: "eu"})
	if err != nil {
		t.Fatal(err)
	}
	if *eu.Speech.MaxInputCharacters != 500 || !reflect.DeepEqual(eu.Speech.StreamFramings, []string{"raw"}) {
		t.Errorf("service listing: %+v", eu.Speech.SpeechLimits)
	}
	q, err := v.Price("text_in_characters", Attrs{})
	if err != nil || len(q) != 1 || q[0].Tiers[0].String() != "10 per 1000000" {
		t.Errorf("price: %+v %v", q, err)
	}
	clone, _ := p.Service("clone")
	cm, err := clone.Target()
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.Dialects) != 0 || cm.Tasks != nil || *cm.Audio.CustomVoices.MaxPerOrganization != 10 {
		t.Errorf("voice creation target: %+v", cm)
	}
	if _, err := cm.For("openai.chat_completions"); err == nil {
		t.Error("a service without a dialect viewed for one")
	}
	// a service built by hand, not read from a file
	hand := &Service{Key: "h", Kind: "embedding", Dialect: "x.embeddings", Embedding: &Embedding{MaxInputs: new(int)}, Provider: p}
	hm, err := hand.Target()
	if err != nil || hm.Embedding == nil || hm.Tasks[0] != "embedding" {
		t.Errorf("hand-built target: %+v %v", hm, err)
	}
	e, _ := p.Sites[0].Endpoint("openai.chat_completions", "")
	fd := e.DialectBehavior[0].FieldDefaults
	if len(fd) != 2 || fd[0].Value != "pcm" || fd[1].Value != float64(1) || fd[0].Source.Ref != "docs" {
		t.Errorf("endpoint field defaults: %+v", fd)
	}
}

func BenchmarkAudioFormatDescribe(b *testing.B) {
	m, err := parseModel([]byte(testModel))
	if err != nil {
		b.Fatal(err)
	}
	e, _ := m.Audio.OutputFormat("pcm")
	reg := Vocabulary()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = e.Describe(reg)
	}
}

func BenchmarkIsCustomID(b *testing.B) {
	m, err := parseModel([]byte(testModel))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = m.Audio.CustomVoices.IsCustomID("voice_123")
	}
}

// Audio limits that hold where conditions hold: the most specific entry replaces the limits it names.
func TestAudioUnder(t *testing.T) {
	m, err := parseModel([]byte(`{"id": "m", "family": "f", "display_name": "M",
  "audio": {"max_input_duration": "PT1H", "output_sample_rates": [8000, 16000, 24000, 48000],
    "when": [
      {"when": [{"attr": "parameters.diarize", "op": "is", "string": "true"}], "max_input_duration": "PT30M"},
      {"when": [{"attr": "parameters.format", "op": "is", "string": "opus"}], "output_sample_rates": [8000, 48000],
       "output_bitrate_range": {"as_published": {"min": "6 kbps", "max": "510 kbps"}}}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	a := func(k, v string) Attrs { return Attrs{Strings: map[string]string{k: v}} }
	if au := m.Audio.Under(a("parameters.diarize", "true")); au.MaxInputDuration != "PT30M" || len(au.OutputSampleRates) != 4 {
		t.Errorf("diarize: %+v", au)
	}
	if au := m.Audio.Under(a("parameters.format", "opus")); au.MaxInputDuration != "PT1H" || len(au.OutputSampleRates) != 2 ||
		au.OutputBitrateRange == nil || au.OutputBitrateRange.AsPublished.Max != "510 kbps" {
		t.Errorf("opus: %+v", au)
	}
	if au := m.Audio.Under(Attrs{}); au.MaxInputDuration != "PT1H" || au.OutputBitrateRange != nil {
		t.Errorf("none: %+v", au)
	}
}
