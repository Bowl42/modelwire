package orusage

import "testing"

func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"prompt_tokens":120,"completion_tokens":1290,"total_tokens":1410,"cost":0.0387,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},"completion_tokens_details":{"reasoning_tokens":0,"image_tokens":1290}}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Read(raw, "openrouter.test"); err != nil {
			b.Fatal(err)
		}
	}
}
