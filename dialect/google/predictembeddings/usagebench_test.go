package predictembeddings

import "testing"

func BenchmarkScanBodyUsage(b *testing.B) {
	body := []byte(`{"predictions":[{"embeddings":{"values":[0.1,0.2],"statistics":{"token_count":5,"truncated":false}}},` +
		`{"embeddings":{"values":[0.3,0.4],"statistics":{"token_count":7,"truncated":false}}}]}`)
	b.ReportAllocs()
	for b.Loop() {
		if u, err := bodyUsage(body); err != nil || u == nil {
			b.Fatal(err)
		}
	}
}
