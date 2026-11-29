package crosstest

import (
	"bytes"
	"io"
	"testing"

	"github.com/Bowl42/modelwire/dialect/openai/speech"
)

// BenchmarkRawAudioPassthrough forwards a megabyte of raw audio (an OpenAI speech answer in its raw
// framing) from a fast upstream to a writer, as a gateway does: events per answer and the time.
func BenchmarkRawAudioPassthrough(b *testing.B) {
	audio := bytes.Repeat([]byte{0xff, 0xf3, 0x44, 0xc4}, 1<<18)
	up := newReplay(audio)
	up.resp.Header.Set("Content-Type", "audio/mpeg")
	b.SetBytes(int64(len(audio)))
	b.ReportAllocs()
	events := 0
	for b.Loop() {
		raw := speech.Speech.ReadRaw(up.next())
		w := speech.Speech.NewRawWriter(io.Discard)
		events = 0
		for raw.Next() {
			events++
			if err := w.Write(raw.Event()); err != nil {
				b.Fatal(err)
			}
		}
		if err := raw.Err(); err != nil {
			b.Fatal(err)
		}
		raw.Close()
	}
	b.ReportMetric(float64(events), "events/op")
}
