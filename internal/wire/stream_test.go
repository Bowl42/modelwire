package wire

import (
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/neutral"
)

// FramingOf reads a Content-Type without allocating; AudioMediaType and AudioFormatOf name only what a
// registered media type fixes.
func TestFramingAndMediaTypes(t *testing.T) {
	for ct, want := range map[string]neutral.StreamFraming{"": "", "text/event-stream": neutral.FramingEvents,
		"Text/Event-Stream; charset=utf-8": neutral.FramingEvents, ContentTypeEventStream: neutral.FramingEvents,
		"audio/mpeg": neutral.FramingRaw, "application/octet-stream": neutral.FramingRaw,
		"application/json": neutral.FramingJSONArray, "text/plain": ""} {
		h := http.Header{HeaderContentType: {ct}}
		if got := FramingOf(h); got != want {
			t.Errorf("%q: %q, want %q", ct, got, want)
		}
		if n := testing.AllocsPerRun(10, func() { FramingOf(h) }); n != 0 {
			t.Errorf("%q: %v allocations", ct, n)
		}
	}
	rate := 24000
	l16 := neutral.AudioFormat{Container: "none", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "big"}, SampleRate: &rate}
	if got := AudioMediaType(l16); got != "audio/L16;rate=24000" {
		t.Errorf("L16: %q", got)
	}
	le := l16
	le.PCM = &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}
	if got := AudioMediaType(le); got != "" {
		t.Errorf("little-endian PCM has no registered type: %q", got)
	}
	back := AudioFormatOf(http.Header{HeaderContentType: {"audio/L16; rate=24000"}})
	if back.Conflict(l16) != "" || back.SampleRate == nil || *back.SampleRate != 24000 {
		t.Errorf("%+v", back)
	}
	if f := AudioFormatOf(http.Header{HeaderContentType: {"audio/mpeg"}}); f.Container != "mpeg_audio" || f.Codec != "mp3" {
		t.Errorf("%+v", f)
	}
}
