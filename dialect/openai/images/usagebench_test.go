package images

import "testing"

// BenchmarkUsage reads a documented usage object as the decoders do.
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"input_tokens":50,"input_tokens_details":{"image_tokens":40,"text_tokens":10},"output_tokens":4160,"total_tokens":4210}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
