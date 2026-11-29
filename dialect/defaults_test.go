package dialect_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	openaispeech "github.com/Bowl42/modelwire/dialect/openai/speech"
	"github.com/Bowl42/modelwire/neutral"
)

// endpointFixture is a catalog endpoint built in the test (no catalog facts): a speech endpoint stating
// its default response_format.
func endpointFixture(t *testing.T, key, base, format string) catalog.Endpoint {
	t.Helper()
	var e catalog.Endpoint
	js := `{"key": "` + key + `", "base_url": "` + base + `", "dialects": ["openai.audio_speech"], "dialect_behavior": [
		{"dialect": "openai.audio_speech", "field_defaults": [{"field": "response_format", "value": "` + format + `"}]}]}`
	if err := json.Unmarshal([]byte(js), &e); err != nil {
		t.Fatal(err)
	}
	return e
}

// A request written for an OpenAI-shaped endpoint whose response_format default is mp3, sent to a reseller
// endpoint whose default is pcm: default_differs, Kind Differs, endpoint scope; its action sets the format
// the source meant, and the request then renders it. Without WithSourceDefaults nothing is compared.
func TestSourceDefaults(t *testing.T) {
	api := openaispeech.Speech
	source := endpointFixture(t, "openai", "https://speech.example/v1", "mp3")
	reseller := &catalog.Provider{Key: "reseller", Sites: []catalog.Site{{Key: "main",
		Endpoints: []catalog.Endpoint{endpointFixture(t, "api", "https://reseller.example/v1", "pcm")}}}}
	m := &catalog.Model{ID: "tts", Dialect: openaispeech.Name, Provider: reseller}
	req := &neutral.SpeechRequest{Model: "tts", Text: "hello", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy"}}}
	snap := dialect.NewSnapshot(req)

	plain, err := api.Check(snap, dialect.WithModel(m))
	if err != nil {
		t.Fatal(err)
	}
	if !plain.OK() || len(plain.Notes) != 0 {
		t.Fatalf("without a source context nothing is compared: %v %v", plain.Issues(), plain.Notes)
	}

	c, err := api.Check(snap, dialect.WithModel(m), dialect.WithSourceDefaults(dialect.DefaultContext{Dialect: openaispeech.Name, Endpoint: &source}))
	if err != nil {
		t.Fatal(err)
	}
	is, ok := find(c.Compatibility, "output", "default_differs")
	if !ok || is.Kind != dialect.Differs || is.Scope != dialect.ScopeEndpoint || len(is.Actions) != 1 || is.Actions[0].Key != "set" ||
		is.Actions[0].Impact != dialect.ImpactChangesOutputFormat || len(c.Encoding) != 0 {
		t.Fatalf("default_differs: %+v (encoding %v)", c.Compatibility, c.Encoding)
	}
	if n := c.Notes; len(n) != 1 || n[0].Code != "defaults_equivalent" || n[0].Path != "speed" {
		t.Errorf("speed means 1 on both sides (the registry's openai.audio_speech default): %+v", n)
	}
	fixed, err := c.Apply(is.Actions[0])
	if err != nil {
		t.Fatal(err)
	}
	if fixed.Output.Container != "mpeg_audio" || fixed.Output.Codec != "mp3" || !req.Output.IsZero() {
		t.Fatalf("set the source's mp3: %+v (checked %+v)", fixed.Output, req.Output)
	}
	hr, _, err := api.NewRequest(context.Background(), fixed, dialect.WithModel(m), dialect.WithBaseURL("https://reseller.example/v1"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(hr.Body)
	if !strings.Contains(string(body), `"response_format":"mp3"`) {
		t.Errorf("rendered: %s", body)
	}

	// the same default on both sides: a note, no issue
	same := endpointFixture(t, "openai", "https://speech.example/v1", "pcm")
	c, err = api.Check(snap, dialect.WithModel(m), dialect.WithSourceDefaults(dialect.DefaultContext{Dialect: openaispeech.Name, Endpoint: &same}))
	if err != nil {
		t.Fatal(err)
	}
	if !c.OK() || len(c.Notes) != 2 || c.Notes[0].Code != "defaults_equivalent" {
		t.Errorf("equivalent: %v %+v", c.Issues(), c.Notes)
	}
}
