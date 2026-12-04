package dialect_test

import (
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect/openai/chat"
)

func BenchmarkDecodeErrorSmall(b *testing.B) {
	body := []byte(`{"error":{"message":"rate limit"}}`)
	h := http.Header{"Content-Type": {"application/json"}}
	b.ReportAllocs()
	for b.Loop() {
		if e := chat.Completions.DecodeError(429, h, body); e.Message != "rate limit" {
			b.Fatal(e)
		}
	}
}
