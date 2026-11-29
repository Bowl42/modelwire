package speech_test

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/speech"
	"github.com/Bowl42/modelwire/neutral"
)

// A gateway reads a raw stream, describes its own raw stream from the start event and writes the audio
// through: headers and bytes agree.
func TestRawGateway(t *testing.T) {
	audio := bytes.Repeat([]byte("mp3!"), 20000)
	req := &neutral.SpeechRequest{Model: "gpt-4o-mini-tts", Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy"}},
		Output: neutral.AudioFormat{Codec: "mp3"}, Stream: neutral.FramingRaw}
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"audio/mpeg"}}, Body: io.NopCloser(bytes.NewReader(audio))}
	s := speech.Speech.ReadStream(resp, dialect.ForRequest(req))
	start, err := s.Start()
	if err != nil || start.Format == nil || start.Format.Container != "mpeg_audio" {
		t.Fatalf("start %+v %v", start, err)
	}
	d, err := speech.Speech.DescribeStream(req, &start)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	speech.Speech.ResponseHeader(h, d)
	if h.Get("Content-Type") != "audio/mpeg" {
		t.Errorf("Content-Type %q", h.Get("Content-Type"))
	}
	var out bytes.Buffer
	w := speech.Speech.NewStreamWriter(&out, d)
	for s.Next() {
		if err := w.Write(s.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), audio) {
		t.Errorf("%d bytes written, want %d", out.Len(), len(audio))
	}
	// the events framing is not written
	if _, err := speech.Speech.DescribeStream(&neutral.SpeechRequest{Text: "hi", Stream: neutral.FramingEvents}, &start); err == nil {
		t.Error("an events stream described")
	}
}

// The raw passthrough: each piece's bytes are the media.
func TestRawPassthrough(t *testing.T) {
	audio := bytes.Repeat([]byte{7}, 100000)
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"audio/mpeg"}}, Body: io.NopCloser(bytes.NewReader(audio))}
	rs := speech.Speech.ReadRaw(resp, dialect.ForRequest(&neutral.SpeechRequest{Text: "hi", Stream: neutral.FramingRaw}))
	n := 0
	for rs.Next() {
		f := rs.Facts()
		if f.MediaEncoding != "raw" || f.Media.End != len(rs.Event().Data) {
			t.Fatalf("facts %+v", f)
		}
		n += len(rs.Event().Data)
	}
	if err := rs.Err(); err != nil || n != len(audio) {
		t.Errorf("%d bytes, %v", n, err)
	}
}
