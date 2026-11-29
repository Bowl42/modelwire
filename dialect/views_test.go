package dialect_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/dialect/openai/speech"
	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
	"github.com/Bowl42/modelwire/neutral"
)

// A raw speech answer reads as its bytes, with the format the asked response_format fixes (pcm: 24 kHz
// 16-bit signed little-endian, as OpenAI documents it), and the rest of the answer after them.
func TestReadAudio(t *testing.T) {
	audio := bytes.Repeat([]byte{1, 2, 3, 4}, 10000)
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/octet-stream"}},
		Body: io.NopCloser(bytes.NewReader(audio))}
	req := &neutral.SpeechRequest{Model: "gpt-4o-mini-tts", Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy"}},
		Output: neutral.AudioFormat{Container: "none", Codec: "pcm"}}
	b, err := speech.Speech.ReadAudio(resp, dialect.ForRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	f, err := b.Format()
	if err != nil {
		t.Fatal(err)
	}
	if f.Codec != "pcm" || f.SampleRate == nil || *f.SampleRate != 24000 {
		t.Errorf("format %+v", f)
	}
	got, err := io.ReadAll(b)
	if err != nil || !bytes.Equal(got, audio) {
		t.Fatalf("audio: %d bytes, %v", len(got), err)
	}
	if _, err := b.Response(); err != nil {
		t.Fatal(err)
	}

	resp = &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"error":{"message":"bad voice","type":"invalid_request_error"}}`))}
	var ne *neutral.Error
	if _, err := speech.Speech.ReadAudio(resp); !errors.As(err, &ne) || ne.Status != 400 {
		t.Errorf("an error status: %v", err)
	}
	resp = &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}
	if _, err := transcriptions.Transcriptions.ReadAudio(resp); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("a dialect without audio answers: %v", err)
	}
	resp = &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}
	if _, err := speech.Speech.ReadResultFile(resp); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("a dialect without result files: %v", err)
	}
}

// Interpretations lists the API's own view first; a name that is no sibling of it is an error, and so is
// an Inbound that names no request.
func TestInterpretationsRefusesNonSiblings(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	in, err := chat.Completions.Inbound(r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := in.Interpretations()
	if err != nil || len(got) != 1 || got[0].Dialect != chat.Name || !got[0].Representable {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := in.Interpretations("openai.responses"); err == nil {
		t.Error("openai.responses taken for a sibling of Chat Completions")
	}
	r = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":5}`))
	in, err = chat.Completions.Inbound(r)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := in.Interpretations(); err != nil || got[0].Representable || len(got[0].Issues) != 1 {
		t.Errorf("a body that does not decode: %+v %v", got, err)
	}
}
