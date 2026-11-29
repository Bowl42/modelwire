package crosstest

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

// chatAudioWriter is a Chat Completions stream writer for a caller who asked for a stream.
func chatAudioWriter(t testing.TB, w io.Writer, opts ...dialect.ResponseOption) *dialect.StreamWriter[neutral.Event] {
	t.Helper()
	a := chatAPI(t, "openai.chat_completions")
	d, err := a.DescribeStream(&neutral.Request{Stream: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a.NewStreamWriter(w, d, opts...)
}

func issueCode(err error) string {
	var ie *dialect.IssueError
	if errors.As(err, &ie) && len(ie.Issues) > 0 {
		return ie.Issues[0].Code + " " + ie.Issues[0].Path
	}
	return ""
}

// An audio part's description is checked before the event that carries it is written: a part start with
// only metadata (timings Chat Completions has no member for) is refused at the start, and a delta whose
// media states a media type the message's audio has no member for is refused at that delta; nothing of
// either is written.
func TestChatAudioLossesBeforeWriting(t *testing.T) {
	start := neutral.Event{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m"}}

	var out bytes.Buffer
	sw := chatAudioWriter(t, &out)
	if err := sw.Write(start); err != nil {
		t.Fatal(err)
	}
	before := out.Len()
	err := sw.Write(neutral.Event{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartAudio,
		Audio: &neutral.SpokenAudio{Words: []neutral.Word{{Text: "hi", Start: 0, End: 0.1}}}}})
	if got := issueCode(err); got != "audio_field parts[0].audio.words" {
		t.Errorf("metadata-only start: %v", err)
	}
	if out.Len() != before {
		t.Errorf("the refused start wrote %q", out.Bytes()[before:])
	}

	out.Reset()
	sw = chatAudioWriter(t, &out)
	for _, e := range []neutral.Event{start, {Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartAudio}},
		{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Media: &neutral.Media{Data: []byte{1, 2}}}}} {
		if err := sw.Write(e); err != nil {
			t.Fatal(err) // bytes alone: Chat Completions carries them
		}
	}
	before = out.Len()
	err = sw.Write(neutral.Event{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Media: &neutral.Media{MIMEType: "audio/wav", Data: []byte{3}}}})
	if got := issueCode(err); got != "audio_field parts[0].media.mime_type" {
		t.Errorf("media-only delta with a media type: %v", err)
	}
	if out.Len() != before {
		t.Errorf("the refused delta wrote %q", out.Bytes()[before:])
	}
}

// A decoded chat-audio stream written through a StreamWriter holds constant memory: the loss checks keep
// what decides a loss (whether the part has bytes), never the bytes, so a stream of 1000 chunks of audio
// holds what one of 100 chunks holds.
func TestChatAudioWriterMemory(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("measures memory")
	}
	chunk := bytes.Repeat([]byte{7}, 32<<10)
	held := func(n int) int64 {
		var ms runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&ms)
		base := int64(ms.HeapAlloc)
		sw := chatAudioWriter(t, io.Discard)
		events := []neutral.Event{{Type: neutral.EventStart, Response: &neutral.Response{ID: "r", Model: "m"}},
			{Type: neutral.EventPartStart, Index: 0, Part: &neutral.Part{Type: neutral.PartAudio, ID: "audio_1", Origin: "openai.chat_completions"}}}
		for _, e := range events {
			if err := sw.Write(e); err != nil {
				t.Fatal(err)
			}
		}
		for range n {
			if err := sw.Write(neutral.Event{Type: neutral.EventDelta, Index: 0, Delta: &neutral.Delta{Media: &neutral.Media{Data: chunk}, Text: "word "}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := sw.Write(neutral.Event{Type: neutral.EventPartEnd, Index: 0}); err != nil {
			t.Fatal(err)
		}
		runtime.GC()
		runtime.ReadMemStats(&ms)
		h := int64(ms.HeapAlloc) - base
		if err := sw.Write(neutral.Event{Type: neutral.EventEnd, Response: &neutral.Response{StopReason: neutral.StopEnd}}); err != nil {
			t.Fatal(err)
		}
		runtime.KeepAlive(sw)
		return h
	}
	held(10)
	small, large := min(held(100), held(100)), min(held(1000), held(1000))
	t.Logf("held with 100 chunks of 32 KB: %d bytes; with 1000: %d", small, large)
	// the transcript (5 bytes a chunk) is text, kept as a stream's text is; the audio is not kept
	if large-small > 64<<10 {
		t.Errorf("1000 chunks hold %d bytes more than 100: the audio is kept", large-small)
	}
}
