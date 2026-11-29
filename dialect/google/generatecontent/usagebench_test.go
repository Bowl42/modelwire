package generatecontent

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

var benchUsage = []byte(`{"promptTokenCount":1200,"cachedContentTokenCount":800,"candidatesTokenCount":64,` +
	`"toolUsePromptTokenCount":350,"thoughtsTokenCount":210,"totalTokenCount":1824,` +
	`"promptTokensDetails":[{"modality":"TEXT","tokenCount":900},{"modality":"IMAGE","tokenCount":300}],` +
	`"cacheTokensDetails":[{"modality":"TEXT","tokenCount":800}],"toolUsePromptTokensDetails":[{"modality":"TEXT","tokenCount":350}]}`)

func BenchmarkDecodeUsage(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := decodeUsage(benchUsage); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScanBodyUsage(b *testing.B) {
	body := []byte(`{"candidates":[{"content":{"parts":[{"text":"hi"}],"role":"model"},"finishReason":"STOP","index":0}],` +
		`"usageMetadata":` + string(benchUsage) + `,"modelVersion":"gemini-3.6-flash","responseId":"r1"}`)
	b.ReportAllocs()
	for b.Loop() {
		bs, err := codec{}.ScanBody(body)
		if err != nil || bs.Usage == nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScanEventUsage(b *testing.B) {
	ev := wire.RawEvent{Data: []byte(`{"candidates":[{"content":{"parts":[{"text":"hi"}],"role":"model"},"finishReason":"STOP","index":0}],` +
		`"usageMetadata":` + string(benchUsage) + `,"modelVersion":"gemini-3.6-flash","responseId":"r1"}`)}
	b.ReportAllocs()
	for b.Loop() {
		var sc wire.Scan
		if err := (codec{}).ScanEvent(ev, nil, &sc); err != nil || sc.Usage == nil {
			b.Fatal(err)
		}
	}
}
