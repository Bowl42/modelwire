package transcribe

import "testing"

var benchUsage = []byte(`{"total_input_tokens":120,"input_tokens_by_modality":[{"modality":"text","tokens":100},{"modality":"audio","tokens":20}],` +
	`"total_cached_tokens":40,"cached_tokens_by_modality":[{"modality":"audio","tokens":40}],"total_output_tokens":30,` +
	`"output_tokens_by_modality":[{"modality":"text","tokens":30}],"total_thought_tokens":12,"total_tokens":162}`)

func BenchmarkDecodeUsage(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := decodeUsage(benchUsage); err != nil {
			b.Fatal(err)
		}
	}
}
