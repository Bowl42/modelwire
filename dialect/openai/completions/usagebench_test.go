package completions

import "testing"

// BenchmarkUsage reads a documented usage object as the decoders do.
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
