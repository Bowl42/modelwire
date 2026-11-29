package dsspeech

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

// benchUsage is the usage object of a Qwen-TTS answer.
const benchUsage = `{"input_tokens":0,"output_tokens":0,"characters":195}`

// BenchmarkUsage reads a usage object on its own (DecodeUsage) and in a stream event (ScanEvent).
func BenchmarkUsage(b *testing.B) {
	raw := []byte(benchUsage)
	b.Run("decode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := DecodeUsage("dashscope.qwen_tts", raw); err != nil {
				b.Fatal(err)
			}
		}
	})
	ev := wire.RawEvent{Name: "result", Data: []byte(`{"request_id":"r","output":{"finish_reason":"stop","audio":{"data":"","url":"https://example.com/a.wav"}},"usage":` + benchUsage + `}`)}
	b.Run("scanevent", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var sc wire.Scan
			if err := ScanEvent("dashscope.qwen_tts", ev, &sc); err != nil {
				b.Fatal(err)
			}
		}
	})
}
