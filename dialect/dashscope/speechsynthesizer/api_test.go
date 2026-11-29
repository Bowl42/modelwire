package speechsynthesizer

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
)

func httpResponse(ct string, body []byte) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(bytes.NewReader(body))}
}

// TestAPI drives the codec through its dialect.API: a stream read, described, written; a passthrough;
// a whole answer read as it arrives.
func TestAPI(t *testing.T) {
	stream := read(t, "stream.txt")
	sr := 24000
	req := &neutral.SpeechRequest{Model: "cosyvoice-v3-plus", Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}},
		Output: neutral.AudioFormat{Container: "wav", SampleRate: &sr}, Stream: neutral.FramingEvents}
	s := SpeechSynthesizer.ReadStream(httpResponse("text/event-stream", stream), dialect.ForRequest(req))
	start, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	if start.Format.Container != "wav" || *start.Format.SampleRate != 24000 {
		t.Fatalf("%+v", start.Format)
	}
	d, err := SpeechSynthesizer.DescribeStream(req, &start)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w := SpeechSynthesizer.NewStreamWriter(&out, d)
	n := 0
	for s.Next() {
		if err := w.Write(s.Event()); err != nil {
			t.Fatal(err)
		}
		n++
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if n != 5 || !bytes.Contains(out.Bytes(), []byte(`"data":"UklGRg=="`)) {
		t.Errorf("%d events\n%s", n, out.Bytes())
	}

	raw := SpeechSynthesizer.ReadRaw(httpResponse("text/event-stream", stream), dialect.ForRequest(req))
	media := 0
	for raw.Next() {
		if raw.Facts().MediaEncoding == "base64" {
			media++
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	if u := raw.Usage(); media != 1 || u.Units["text_in_characters"] != "15" {
		t.Errorf("media %d usage %+v", media, u)
	}

	b, err := SpeechSynthesizer.ReadAudio(httpResponse("application/json", read(t, "response.json")), dialect.ForRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	rest, err := b.Response()
	if err != nil || rest.Audio.URL == "" || rest.Format.Container != "wav" {
		t.Errorf("%+v %v", rest, err)
	}
}
