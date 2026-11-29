package interactions

import "testing"

var benchUsage = []byte(`{"total_input_tokens":120,"input_tokens_by_modality":[{"modality":"text","tokens":100},{"modality":"image","tokens":20}],` +
	`"total_cached_tokens":40,"total_output_tokens":30,"total_thought_tokens":12,"total_tool_use_tokens":8,` +
	`"tool_use_tokens_by_modality":[{"modality":"text","tokens":8}],"total_tokens":170,"grounding_tool_count":[{"type":"google_search","count":2}]}`)

func BenchmarkDecodeUsage(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := decodeUsage(benchUsage); err != nil {
			b.Fatal(err)
		}
	}
}
