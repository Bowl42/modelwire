package embeddings

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// A request of 2048 well-formed inputs checks without allocating.
func TestCheckRequestAllocations(t *testing.T) {
	req := &neutral.EmbeddingRequest{Model: "m"}
	for range 2048 {
		req.Inputs = append(req.Inputs, neutral.EmbeddingInput{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a sentence"}}})
	}
	n := testing.AllocsPerRun(10, func() {
		var d wire.Diagnosis
		codec{}.CheckRequest(req, wire.EncodeOptions{}, &d)
	})
	if n > 0 {
		t.Errorf("%v allocations for 2048 inputs", n)
	}
}

// A fused input of several parts is an OpenRouter multimodal item: representable (the catalog says which
// models take one).
func TestFusedInput(t *testing.T) {
	req := &neutral.EmbeddingRequest{Inputs: []neutral.EmbeddingInput{{Parts: []neutral.Part{{Type: neutral.PartText, Text: "a"}, {Type: neutral.PartText, Text: "b"}}}}}
	var d wire.Diagnosis
	codec{}.CheckRequest(req, wire.EncodeOptions{}, &d)
	if len(d.Issues) > 0 {
		t.Errorf("%+v", d.Issues)
	}
	w, err := codec{}.EncodeRequest(req, wire.EncodeOptions{})
	if err != nil || string(w.Body.Flat()) != `{"model":"","input":[{"content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}]}` {
		t.Errorf("%s %v", w.Body.Flat(), err)
	}
}
