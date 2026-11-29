package images

import "testing"

func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"generated_images":1,"input_images":2,"input_tokens":30,"output_tokens":16384,"total_tokens":16414,"tool_usage":{"web_search":1}}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
