package crosstest

import (
	"bytes"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
)

// The stream readers' buffer policy (design §5.3): a reader grows its buffer by doubling to fit the
// largest event L, keeps that high-water buffer while the stream runs and gives it up at the end of input,
// at an error, at the dialect's terminal event (RawStream) or at Close. The benchmarks below measure, per
// stream shape, the most live heap at an event boundary (sampled after a collection at each event: the
// reader's buffer, the current event and the stream's own state; live-max-at-events-B), what stays live
// once the stream has ended or is closed (live-after-B), and allocations. The transient peak inside a
// growth, when the old and the new buffer both exist, falls between samples: the readers' own tests
// instrument it (internal/sse and internal/eventstream TestBufferHighWater: under 3L).
//
// What "retained" drops: the RawStream itself stays referenced (runtime.KeepAlive) — its buffers are
// what is measured — while the caller's last RawEvent is dropped, since an event is valid only until the
// next Next and a caller that keeps one past the end keeps the buffer under it alive. The upstream body
// (the test's bytes) is allocated before the baseline and is not counted.

// chatChunk is an OpenAI chat chunk carrying content.
func chatChunk(content string) string {
	return `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"` +
		content + `"},"finish_reason":null}]}` + "\n\n"
}

const chatEnd = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}` +
	"\n\ndata: [DONE]\n\n"

// policyStreams are the five shapes of §5.3, as OpenAI chat streams.
func policyStreams() map[string][]byte {
	large := strings.Repeat("x", 100<<10)
	small := ": 0123456789abcdef\n\n" // a 20-byte event
	var steady, alt, altEnd strings.Builder
	steady.WriteString(chatChunk("a"))
	alt.WriteString(chatChunk("a"))
	altEnd.WriteString(chatChunk("a"))
	for range 50 {
		steady.WriteString(chatChunk(large))
		alt.WriteString(chatChunk(large))
		alt.WriteString(small)
		altEnd.WriteString(small)
		altEnd.WriteString(chatChunk(large))
	}
	steady.WriteString(chatEnd)
	alt.WriteString(chatEnd)
	// ending on a large event at EOF: no terminal event after it (the stream is cut there)
	var chat strings.Builder
	for i := range 2000 {
		if i == 1000 {
			chat.WriteString(chatChunk(strings.Repeat("y", 1<<20)))
			continue
		}
		chat.WriteString(chatChunk("word "))
	}
	chat.WriteString(chatEnd)
	return map[string][]byte{"steady_100KB": []byte(steady.String()), "alternating": []byte(alt.String()),
		"alternating_end_large_at_EOF": []byte(altEnd.String()), "chat_1MB_among_2000": []byte(chat.String())}
}

// policyRun reads a stream through a RawStream and writes it to io.Discard; closeAfter > 0 closes it after
// that many events. It returns the most live heap over base at an event boundary, and what is live after.
func policyRun(a *dialect.Chat, stream []byte, closeAfter int, sample bool) (peak, retained int64) {
	var ms runtime.MemStats
	live := func() int64 {
		runtime.GC()
		runtime.ReadMemStats(&ms)
		return int64(ms.HeapAlloc)
	}
	var base int64
	if sample {
		base = live()
	}
	raw := a.NewRawStream(bytes.NewReader(stream))
	w := a.NewRawWriter(io.Discard)
	n := 0
	for raw.Next() {
		_ = w.Write(raw.Event())
		n++
		if sample {
			peak = max(peak, live()-base)
		}
		if closeAfter > 0 && n == closeAfter {
			_ = raw.Close()
			break
		}
	}
	if sample {
		retained = live() - base
	}
	runtime.KeepAlive(raw)
	return peak, retained
}

func BenchmarkBufferPolicy(b *testing.B) {
	a := chatAPI(b, "openai.chat_completions")
	streams := policyStreams()
	cases := []struct {
		name       string
		stream     []byte
		closeAfter int
	}{
		{"steady_100KB", streams["steady_100KB"], 0},
		{"alternating", streams["alternating"], 0},
		{"alternating_end_large_at_EOF", streams["alternating_end_large_at_EOF"], 0},
		{"close_after_first_large", streams["alternating"], 2},
		{"chat_1MB_among_2000", streams["chat_1MB_among_2000"], 0},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			policyRun(a, c.stream, c.closeAfter, false) // what the library keeps across streams, before measuring
			peak, retained := policyRun(a, c.stream, c.closeAfter, true)
			b.ReportAllocs()
			b.SetBytes(int64(len(c.stream)))
			b.ResetTimer()
			for b.Loop() {
				policyRun(a, c.stream, c.closeAfter, false)
			}
			b.ReportMetric(float64(peak), "live-max-at-events-B")
			b.ReportMetric(float64(retained), "live-after-B")
		})
	}
}
