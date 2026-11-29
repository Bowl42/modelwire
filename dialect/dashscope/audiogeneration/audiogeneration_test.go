package audiogeneration

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples, from https://www.alibabacloud.com/help/en/model-studio/audio-generation-api: request.json (the
// cURL request), references_request.json (the Python example's JSON body, its two base64 clips replaced by
// a few bytes of WAV header: a minimal edit), response.json (the example response) and error.json (the
// example error response), as the page shows them.

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var c codec

func TestRequest(t *testing.T) {
	for _, name := range []string{"request.json", "references_request.json"} {
		body := read(t, name)
		r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if r.Model != "qwen-audio-3.1-tts-next" || r.Text == "" || r.Output.Container != "wav" || len(r.Extra) != 0 {
			t.Fatalf("%s: %+v", name, r)
		}
		w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(name, d.Issues)
		}
		jsontest.Same(t, name, body, w.Body.Flat())
		again, err := c.DecodeRequest(w.Inbound())
		if err != nil {
			t.Fatal(err)
		}
		w2, _ := c.EncodeRequest(again, wire.EncodeOptions{})
		if !bytes.Equal(w.Body.Flat(), w2.Body.Flat()) {
			t.Errorf("round trip not byte-equal:\n%s\n%s", w.Body.Flat(), w2.Body.Flat())
		}
	}

	r, err := c.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "request.json")})
	if err != nil {
		t.Fatal(err)
	}
	if *r.Output.SampleRate != 48000 || *r.Output.Channels != 2 {
		t.Errorf("%+v", r.Output)
	}

	r, err = c.DecodeRequest(&wire.Inbound{Path: Path, Body: read(t, "references_request.json")})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Voices) != 2 || r.Voices[1].Speaker != "voice2" || string(r.Voices[1].Voice.Reference.Data) != "RIFF$" ||
		r.Voices[0].Voice.Reference.MIMEType != "audio/wav" {
		t.Fatalf("%+v", r.Voices)
	}
	// the clips are lazy segments over the request's bytes
	w, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(w.Body.Flat()), `"audio_data":"data:audio/wav;base64,UklGRiQ="`) {
		t.Errorf("%s", w.Body.Flat())
	}

	// one clip by URL, numbers kept as written, members kept
	in := []byte(`{"model":"qwen-audio-3.1-tts-next","input":{"text_prompt":"@voice1 says hi","references":[{"audio_url":"https://example.com/a.wav"}],"format":"mp3","enable_cbr":true,"bit_rate":64,"rate":1.0,"seed":7,"volume":60}}`)
	r, err = c.DecodeRequest(&wire.Inbound{Path: Path, Body: in})
	if err != nil {
		t.Fatal(err)
	}
	if r.Voice == nil || r.Voice.Reference.URL != "https://example.com/a.wav" || *r.Output.Bitrate != 64000 || *r.Seed != 7 || *r.Speed != 1 {
		t.Fatalf("%+v", r)
	}
	d := &wire.Diagnosis{}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	w, err = c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "url request", in, w.Body.Flat())
	if !strings.Contains(string(w.Body.Flat()), `"rate":1.0`) {
		t.Errorf("%s", w.Body.Flat())
	}

	// a list not of the documented form stays as it came
	odd := []byte(`{"model":"m","input":{"text_prompt":"x","references":[{"audio_url":"u","audio_data":"data:audio/wav;base64,AA=="}]}}`)
	r, err = c.DecodeRequest(&wire.Inbound{Path: Path, Body: odd})
	if err != nil {
		t.Fatal(err)
	}
	if r.Voice != nil || len(r.Voices) != 0 {
		t.Fatalf("%+v", r)
	}
	w, _ = c.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "odd", odd, w.Body.Flat())

	p, err := c.Peek(w.Inbound())
	if err != nil || p.Model != "m" || p.Stream {
		t.Errorf("%+v %v", p, err)
	}
	if _, err := c.DecodeRequest(&wire.Inbound{Path: Path, Body: []byte(`{"model":"a","model":"b","input":{}}`)}); err == nil {
		t.Error("model named twice decoded")
	}
	if _, err := c.DecodeRequest(&wire.Inbound{Path: "api/v1/other", Body: in}); err == nil {
		t.Error("another path decoded")
	}
}

func TestCheck(t *testing.T) {
	br := 128000
	r := &neutral.SpeechRequest{Model: "qwen-audio-3.1-tts-next", Text: "x", Voice: &neutral.Voice{Reference: &neutral.Media{Data: make([]byte, 4<<20), MIMEType: "audio/wav"}},
		Output: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3", Bitrate: &br}}
	r.Extra.Set(Name, "input", []byte(`{"enable_cbr":true}`))
	d := &wire.Diagnosis{}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	w, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.Body.Len(); got < 4<<20 {
		t.Errorf("body length %d", got)
	}
	if n := testing.AllocsPerRun(100, func() { c.CheckRequest(r, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean check allocates %v times", n)
	}

	odd := 1500
	bad := &neutral.SpeechRequest{Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "longanyang"}}, Output: neutral.AudioFormat{Container: "ogg", Bitrate: &odd},
		Timestamps: []string{"word"}, Stream: neutral.FramingEvents, Deliver: neutral.DeliverData, Instructions: "slowly",
		Voices: []neutral.SpeakerVoice{{Speaker: "Ann", Voice: neutral.Voice{Reference: &neutral.Media{URL: "u"}}}}}
	d = &wire.Diagnosis{}
	c.CheckRequest(bad, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"text", "field_required"}, {"voice.ref", "input_unrepresentable"}, {"voices[0].speaker", "field_unrepresentable"},
		{"output", "output_format_unrepresentable"}, {"output.bitrate", "field_unrepresentable"}, {"stream", "stream_unsupported"},
		{"deliver", "field_unrepresentable"}, {"timestamps", "field_unrepresentable"}, {"instructions", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
	// the bitrate needs mp3 with enable_cbr
	r2 := &neutral.SpeechRequest{Text: "x", Output: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3", Bitrate: &br}}
	d = &wire.Diagnosis{}
	c.CheckRequest(r2, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "output.bitrate", "field_unrepresentable") {
		t.Error(d.Issues)
	}
}

func TestResponse(t *testing.T) {
	body := read(t, "response.json")
	r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Audio.URL != "https://example.com/generated.wav" || r.Audio.Data != nil || r.Seconds == nil || *r.Seconds != "1.12" ||
		r.Usage == nil || len(r.Usage.Units) != 0 || string(r.Usage.Raw) == "" {
		t.Fatalf("%+v %+v", r, r.Usage)
	}
	d := &wire.Diagnosis{}
	w, err := c.EncodeResponse(r, wire.ResponseOptions{Diag: d})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "response", body, w.Body)
	if len(d.Issues) > 0 {
		t.Error(d.Issues)
	}
	if _, ok := r.Extra.Of(Name)["audio"]; !ok || strings.Contains(string(r.Extra.Of(Name)["audio"]), "duration") {
		t.Errorf("the response was changed by encoding: %s", r.Extra.Of(Name)["audio"])
	}
	if _, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body[:len(body)/2]}); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("a cut answer: %v", err)
	}

	e := c.DecodeError(&wire.Response{Status: 400, Body: read(t, "error.json")})
	if e == nil || e.Code != "CLIENT_ERROR" || !strings.Contains(e.Message, "3000") {
		t.Fatalf("%+v", e)
	}
	back := c.EncodeError(e)
	if back.Status != 400 || !bytes.Contains(back.Body, []byte(`"CLIENT_ERROR"`)) {
		t.Errorf("%d %s", back.Status, back.Body)
	}

	sc, err := c.ScanBody(body)
	if err != nil || sc.Usage == nil {
		t.Errorf("%+v %v", sc, err)
	}

	// audio bodies: the default format, the rest from the body
	ctx := wire.StreamContext{Request: &neutral.SpeechRequest{Text: "x"}}
	ab := c.NewAudioBodyReader(bytes.NewReader(body), ctx, wire.BodyLimits{})
	f, _ := ab.Format()
	if f.Container != "wav" || *f.SampleRate != 48000 || *f.Channels != 2 {
		t.Errorf("%+v", f)
	}
	if n, err := io.Copy(io.Discard, ab); n != 0 || err != nil {
		t.Errorf("%d %v", n, err)
	}
	rest, err := ab.Response()
	if err != nil || rest.Audio.URL == "" || rest.Seconds == nil || *rest.Seconds != "1.12" {
		t.Errorf("%+v %v", rest, err)
	}
	ab = c.NewAudioBodyReader(bytes.NewReader(body), ctx, wire.BodyLimits{Rest: 10})
	if _, err := ab.Response(); !errors.Is(err, wire.ErrBodyTooLarge) {
		t.Errorf("past the bound: %v", err)
	}
}

// TestAPI drives the codec through its dialect.API: a whole answer read as it arrives.
func TestAPI(t *testing.T) {
	ch := 1
	req := &neutral.SpeechRequest{Model: "qwen-audio-3.1-tts-next", Text: "x", Output: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3", Channels: &ch}}
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(read(t, "response.json")))}
	b, err := AudioGeneration.ReadAudio(resp, dialect.ForRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	rest, err := b.Response()
	if err != nil || rest.Audio.URL == "" || rest.Format.Codec != "mp3" || *rest.Format.Channels != 1 || *rest.Format.SampleRate != 48000 {
		t.Errorf("%+v %v", rest, err)
	}
}
