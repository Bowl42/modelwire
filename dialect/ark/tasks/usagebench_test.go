package tasks

import "testing"

func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"prompt_tokens":30,"completion_tokens":108900,"total_tokens":108930,"tool_usage":{"web_search":1}}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(raw); err != nil {
			b.Fatal(err)
		}
	}
}
