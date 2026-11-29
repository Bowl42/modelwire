package multimodalembeddings

import "testing"

func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"prompt_tokens":528,"prompt_tokens_details":{"image_tokens":512,"text_tokens":16},"total_tokens":528}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
