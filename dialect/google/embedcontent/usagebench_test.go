package embedcontent

import "testing"

var benchUsage = []byte(`{"promptTokenCount":12,"promptTokenDetails":[{"modality":"TEXT","tokenCount":8},{"modality":"IMAGE","tokenCount":4}]}`)

func BenchmarkDecodeUsage(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := (codec{}).DecodeUsage(benchUsage); err != nil {
			b.Fatal(err)
		}
	}
}
