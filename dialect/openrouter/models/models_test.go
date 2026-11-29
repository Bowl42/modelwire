package models

import (
	"os"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/neutral"
)

// The samples are the 200 examples of the API reference's three listings, as given.
func TestRoundTrip(t *testing.T) {
	for _, f := range []string{"models.json", "images_models.json", "videos_models.json"} {
		body, err := os.ReadFile("testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		l, err := codec{}.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatal(err)
		}
		lost := &wire.Diagnosis{}
		w, err := codec{}.EncodeResponse(l, wire.ResponseOptions{Diag: lost})
		if err != nil {
			t.Fatal(err)
		}
		jsontest.Same(t, f, body, w.Body)
		if len(lost.Issues) > 0 {
			t.Errorf("%s: lost %v", f, lost.Issues)
		}
	}
}

func TestDecode(t *testing.T) {
	body, _ := os.ReadFile("testdata/models.json")
	l, _ := codec{}.DecodeResponse(wire.JSONResponse(body))
	m := l.Models[0]
	if m.ID != "openai/gpt-4" || m.Slug != "openai/gpt-4" || *m.ContextWindow != 8192 || *m.OutputTokenLimit != 4096 ||
		m.Prices["text_in"] != "0.00003" || m.Prices["text_out"] != "0.00006" || m.Prices["requests"] != "0" ||
		m.Prices["images_in"] != "0" || m.PriceCurrency != "USD" || len(m.Endpoints) != 4 || len(m.Parameters) != 3 ||
		m.InputModalities[0] != "text" || m.Defaults != nil {
		t.Errorf("decoded %+v", m)
	}
	body, _ = os.ReadFile("testdata/videos_models.json")
	l, _ = codec{}.DecodeResponse(wire.JSONResponse(body))
	v := l.Models[0].Video
	if v == nil || len(v.Durations) != 2 || v.Resolutions[0] != "720p" || !*v.Audio || v.Seed != nil || v.Sizes != nil || len(v.FrameImages) != 2 {
		t.Errorf("video %+v", v)
	}
}

// A gateway writes its own listing in OpenRouter's shape from neutral facts.
func TestEncodeFromScratch(t *testing.T) {
	ctx := 200000
	l := &neutral.ModelList{Models: []neutral.ModelInfo{{
		ID: "acme/model", DisplayName: "Model", Created: 1, ContextWindow: &ctx,
		InputModalities: []string{"text", "image"}, OutputModalities: []string{"text"},
		Prices: map[string]string{"text_in": "0.000001", "cache_write_5m": "0.00000125", "video_out_seconds": "0.1"}, PriceCurrency: "USD",
		Parameters: []string{"tools"},
	}}}
	lost := &wire.Diagnosis{}
	w, err := codec{}.EncodeResponse(l, wire.ResponseOptions{Diag: lost})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "listing", []byte(`{"data":[{"id":"acme/model","name":"Model","created":1,"context_length":200000,
		"architecture":{"input_modalities":["text","image"],"output_modalities":["text"]},
		"pricing":{"prompt":"0.000001","input_cache_write":"0.00000125"},"supported_parameters":["tools"]}]}`), w.Body)
	if len(lost.Issues) != 1 || lost.Issues[0].Path != "models[0].prices.video_out_seconds" || lost.Issues[0].Code != "price" {
		t.Errorf("lost %v", lost.Issues)
	}
}

func TestRequests(t *testing.T) {
	for task, path := range map[string]string{"": "models", "image_generation": "images/models", "video_generation": "videos/models"} {
		w, err := codec{}.EncodeRequest(&neutral.ModelsRequest{Task: task}, wire.EncodeOptions{})
		if err != nil || w.Path != path {
			t.Fatalf("%s: %+v %v", task, w, err)
		}
		if r, err := (codec{}).DecodeRequest(w.Inbound()); err != nil || r.Task != task {
			t.Errorf("%s: %+v %v", path, r, err)
		}
	}
	var x neutral.Extra
	x.Set(Name, "output_modalities", []byte(`"all"`))
	n := 2
	w, d := dialecttest.Encode(t, codec{}, &neutral.ModelsRequest{Page: &neutral.Page{Limit: &n, After: "a"}, Extra: x}, wire.EncodeOptions{})
	if w.Path != "models?limit=2&output_modalities=all" || len(d.Issues) != 1 || !dialecttest.Has(d, "page.after", "field_unrepresentable") {
		t.Errorf("%s %v", w.Path, d.Issues)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.ModelsRequest{ID: "x", Task: "audio"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "id", "operation_unrepresentable") || !dialecttest.Has(d, "task", "task_unrepresentable") || d.Issues[0].Kind != wire.Invalid {
		t.Errorf("check: %v", d.Issues)
	}
	if _, err := (codec{}).EncodeRequest(&neutral.ModelsRequest{ID: "x"}, wire.EncodeOptions{}); err == nil {
		t.Error("a get encoded")
	}
}
