package transcriptions

import "testing"

// BenchmarkUsage reads a documented usage object as the decoders do.
func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"type":"tokens","input_tokens":14,"input_token_details":{"text_tokens":10,"audio_tokens":4},"output_tokens":45,"total_tokens":59}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
