package anthropic

import (
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
)

var benchUsage = []byte(`{"input_tokens":12,"cache_creation_input_tokens":300,"cache_read_input_tokens":4000,` +
	`"cache_creation":{"ephemeral_5m_input_tokens":200,"ephemeral_1h_input_tokens":100},"output_tokens":90,` +
	`"server_tool_use":{"web_search_requests":2},"service_tier":"standard"}`)

func BenchmarkDecodeUsage(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := decodeUsage(benchUsage); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScanBodyUsage(b *testing.B) {
	body := []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-1","content":[` +
		`{"type":"text","text":"hi"}],"stop_reason":"end_turn","stop_sequence":null,"usage":` + string(benchUsage) + `}`)
	b.ReportAllocs()
	for b.Loop() {
		bs, err := codec{}.ScanBody(body)
		if err != nil || bs.Usage == nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScanEventUsage(b *testing.B) {
	ev := wire.RawEvent{Name: "message_delta", Data: []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn",` +
		`"stop_sequence":null},"usage":` + string(benchUsage) + `}`)}
	b.ReportAllocs()
	for b.Loop() {
		var sc wire.Scan
		if err := (codec{}).ScanEvent(ev, nil, &sc); err != nil || sc.Usage == nil {
			b.Fatal(err)
		}
	}
}
