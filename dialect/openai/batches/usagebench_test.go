package batches

import "testing"

// BenchmarkUsage reads a documented usage object as the decoders do.
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"input_tokens":5,"input_tokens_details":{"cached_tokens":0},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":12}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
