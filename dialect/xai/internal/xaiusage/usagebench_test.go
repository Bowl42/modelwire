package xaiusage

import "testing"

func BenchmarkUsage(b *testing.B) {
	raw := []byte(`{"cost_in_usd_ticks":700000000,"input_tokens":12,"input_tokens_details":{"cached_tokens":0,"text_tokens":12},"output_tokens":1290,"output_tokens_details":{"reasoning_tokens":0,"image_tokens":1290},"total_tokens":1302}`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Read(raw, "xai.test"); err != nil {
			b.Fatal(err)
		}
	}
}
