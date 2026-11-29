package responses

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

var benchUsage = []byte(`{"input_tokens":194,"input_tokens_details":{"cached_tokens":64},"output_tokens":20,` +
	`"output_tokens_details":{"reasoning_tokens":8},"total_tokens":214}`)

func BenchmarkDecodeUsage(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := decodeUsage(benchUsage); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScanBodyUsage(b *testing.B) {
	body := []byte(`{"id":"resp_1","object":"response","status":"completed","model":"gpt-5","output":[` +
		`{"type":"web_search_call","id":"ws_1","status":"completed"},{"type":"message","id":"m_1","role":"assistant",` +
		`"content":[{"type":"output_text","text":"hi","annotations":[]}]}],"tool_usage":{"web_search":{"num_requests":1}},"usage":` +
		string(benchUsage) + `}`)
	b.ReportAllocs()
	for b.Loop() {
		bs, err := codec{}.ScanBody(body)
		if err != nil || bs.Usage == nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScanEventUsage(b *testing.B) {
	ev := wire.RawEvent{Data: []byte(`{"type":"response.completed","response":{"id":"resp_1","object":"response",` +
		`"status":"completed","model":"gpt-5","output":[],"usage":` + string(benchUsage) + `}}`)}
	b.ReportAllocs()
	for b.Loop() {
		var sc wire.Scan
		if err := (codec{}).ScanEvent(ev, nil, &sc); err != nil || sc.Usage == nil {
			b.Fatal(err)
		}
	}
}
