package crosstest

import (
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/dialect"
	openaiembed "github.com/Bowl42/modelwire/dialect/openai/embeddings"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// checkOnlyTranscription is a transcription codec that only checks: the catalog checker behind its
// CheckRequest is what the budget measures (the rest of the codec contract is never called by Check).
type checkOnlyTranscription struct {
	wire.Endpoint[neutral.TranscriptionRequest, neutral.TranscriptionResponse]
}

func (checkOnlyTranscription) Name() string            { return "test.transcriptions" }
func (checkOnlyTranscription) RequestIDHeader() string { return "" }
func (checkOnlyTranscription) CheckRequest(r *neutral.TranscriptionRequest, opt wire.EncodeOptions, d *wire.Diagnosis) {
	if d.Checking() {
		wire.CheckTranscription("test.transcriptions", r, opt, d)
	}
}

// A check of a transcription request with 25 MB of audio, and of an embedding request of 2048 inputs, each
// against a model with facts on every field the request sets, allocates under 64 KB: nothing of the audio
// is copied, nothing is allocated per input.
func budgetKindChecks(t *testing.T) {
	tm := &catalog.Model{ID: "stt", Dialect: "test.transcriptions", Tasks: []string{"speech_to_text"},
		Audio: &catalog.Audio{InputForms: []string{"upload"}, InputFormats: []catalog.AudioFormatEntry{{Value: "mp3", Format: "mp3"}},
			MaxInputSize: "25 MB"},
		Transcription: &catalog.Transcription{TranscriptionLimits: catalog.TranscriptionLimits{ResponseFormats: []string{"json"},
			Languages: []string{"en"}, MaxLanguages: ptr(1), Timestamps: []string{"segment"}}},
		RequestFields: map[string]bool{"language": true, "response_format": true}}
	tr := dialect.NewSnapshot(&neutral.TranscriptionRequest{Model: "stt", Audio: neutral.Media{Data: make([]byte, 25_000_000), MIMEType: "audio/mpeg"},
		Languages: []string{"en"}, Format: "json", Timestamps: []string{"segment"}})
	ta := apis.Unregistered[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent](checkOnlyTranscription{})
	if c, err := ta.Check(tr, dialect.WithModel(tm)); err != nil || !c.OK() {
		t.Fatalf("the transcription fixture is within the facts: %v %v", c.Issues(), err)
	}
	r := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = ta.Check(tr, dialect.WithModel(tm))
		}
	})
	t.Logf("transcription check: %d bytes, %d allocations", r.AllocedBytesPerOp(), r.AllocsPerOp())
	if n := r.AllocedBytesPerOp(); n > 64<<10 {
		t.Errorf("a check of a transcription request with 25 MB of audio allocates %d bytes; budget 64 KB", n)
	}

	em := &catalog.Model{ID: "emb", Dialect: openaiembed.Name, Modalities: &catalog.Modalities{Input: []string{"text"}},
		Embedding: &catalog.Embedding{MaxInputs: ptr(2048), MaxInputCharacters: ptr(50000), MaxInputBytes: ptr(100000),
			Dimensions: &catalog.EmbeddingDimensions{Values: []int{256, 1024}}, VectorTypes: []string{"float"}, Packings: []string{"json", "base64"},
			MaxParts: map[string]int{"text": 1}}}
	inputs := make([]neutral.EmbeddingInput, 2048)
	for i := range inputs {
		inputs[i].Parts = []neutral.Part{{Type: neutral.PartText, Text: "a sentence to embed, of about the length a query has"}}
	}
	er := dialect.NewSnapshot(&neutral.EmbeddingRequest{Model: "emb", Inputs: inputs, Dimensions: ptr(256), Packing: neutral.PackBase64})
	if c, err := openaiembed.Embeddings.Check(er, dialect.WithModel(em)); err != nil || !c.OK() {
		t.Fatalf("the embedding fixture is within the facts: %v %v", c.Issues(), err)
	}
	r = testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, _ = openaiembed.Embeddings.Check(er, dialect.WithModel(em))
		}
	})
	t.Logf("embedding check: %d bytes, %d allocations", r.AllocedBytesPerOp(), r.AllocsPerOp())
	if n := r.AllocedBytesPerOp(); n > 64<<10 {
		t.Errorf("a check of an embedding request of 2048 inputs allocates %d bytes; budget 64 KB", n)
	}
}
