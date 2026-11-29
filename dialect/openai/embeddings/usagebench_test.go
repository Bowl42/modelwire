package embeddings

import "testing"

// BenchmarkUsage reads a documented usage object as the decoders do.
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"prompt_tokens":10,"completion_tokens":0,"total_tokens":10,"cost":0.0001,"is_byok":false,"prompt_tokens_details":{"text_tokens":8,"image_tokens":258}}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
