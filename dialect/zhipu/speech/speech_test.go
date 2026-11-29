package speech

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// request.json is the page's request example (https://docs.bigmodel.cn/api-reference/模型-api/文本转语音);
// request_full.json is it with the optional fields the page lists, at their stated defaults. The audio
// bytes below are not an API sample (the answer's body is the audio file itself, whatever its bytes), and
// the error body is a minimal one of the shape the page's Error schema gives.

func read(t *testing.T, name string) []byte {
	t.Helper()
	return dialecttest.Read(t, "testdata/"+name)
}

func TestRequests(t *testing.T) {
	for _, tc := range []struct {
		file   string
		format neutral.AudioFormat
	}{
		{"request.json", neutral.AudioFormat{Container: "wav"}},
		{"request_full.json", neutral.AudioFormat{Container: "none", Codec: "pcm"}},
	} {
		body := read(t, tc.file)
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Voice.Ref.ID != "tongtong" || r.Output.Conflict(tc.format) != "" || r.Output.Container != tc.format.Container || r.Text == "" {
			t.Errorf("%s: %+v", tc.file, r)
		}
		w, d := dialecttest.Encode(t, codec{}, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(tc.file, d.Issues)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
		if tc.file == "request_full.json" && !bytes.Contains(w.Body.Flat(), []byte(`"speed":1.0`)) {
			t.Errorf("speed not written as read: %s", w.Body.Flat())
		}
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Path: Path, Body: []byte(`{"model":"glm-tts","input":"a","input":"b","voice":"x"}`)}); err == nil {
		t.Error("input twice: no error")
	}
}

func TestCheck(t *testing.T) {
	r := &neutral.SpeechRequest{Model: "glm-tts", Text: "hi", Stream: neutral.FramingEvents, Output: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"},
		Voice: &neutral.Voice{Reference: &neutral.Media{URL: "u"}}, Language: "zh", Timestamps: []string{"word"}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, w := range [][2]string{{"stream", "stream_unsupported"}, {"output", "output_format_unrepresentable"}, {"voice.reference", "input_unrepresentable"},
		{"language", "field_unrepresentable"}, {"timestamps", "field_unrepresentable"}} {
		if !dialecttest.Has(d, w[0], w[1]) {
			t.Errorf("no %s at %s: %v", w[1], w[0], d.Issues)
		}
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.SpeechRequest{Model: "glm-tts"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "text", "field_required") || !dialecttest.Has(d, "voice", "field_required") {
		t.Errorf("required: %v", d.Issues)
	}
	clean := &neutral.SpeechRequest{Model: "glm-tts", Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "tongtong"}}}
	if n := testing.AllocsPerRun(100, func() { codec{}.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean request's check allocates %v times", n)
	}
	// stream true decodes as a request for events, which the codec does not write
	sr, err := codec{}.DecodeRequest(&wire.Inbound{Path: Path, Body: []byte(`{"model":"glm-tts","input":"a","voice":"x","stream":true,"encode_format":"hex"}`)})
	if err != nil || sr.Stream != neutral.FramingEvents {
		t.Fatalf("%+v %v", sr, err)
	}
	if _, err := (codec{}).EncodeRequest(sr, wire.EncodeOptions{}); err == nil {
		t.Error("a stream request encodes")
	}
	if p, err := (codec{}).Peek(&wire.Inbound{Body: []byte(`{"model":"glm-tts","stream":true}`)}); err != nil || !p.Stream || p.Model != "glm-tts" {
		t.Errorf("peek %+v %v", p, err)
	}
}

var audio = []byte("RIFF\x24\x00\x00\x00WAVEfmt ")

func TestResponses(t *testing.T) {
	w := &wire.Response{Status: 200, Headers: http.Header{wire.HeaderContentType: {"audio/wav"}}, Body: audio}
	r, err := codec{}.DecodeResponse(w)
	if err != nil || !bytes.Equal(r.Audio.Data, audio) || r.Format.Container != "wav" {
		t.Fatalf("%+v %v", r, err)
	}
	d := &wire.Diagnosis{}
	back, err := codec{}.EncodeResponse(r, wire.ResponseOptions{Diag: d})
	if err != nil || len(d.Issues) > 0 || back.Headers.Get(wire.HeaderContentType) != "audio/wav" || !bytes.Equal(back.Body, audio) {
		t.Errorf("%+v %v %v", back, err, d.Issues)
	}
	d = &wire.Diagnosis{}
	codec{}.EncodeResponse(&neutral.SpeechResponse{Audio: neutral.Media{Data: audio}, Words: []neutral.Word{{Text: "a"}}}, wire.ResponseOptions{Diag: d})
	if !dialecttest.Has(d, "words", "not_read_back") {
		t.Errorf("timings written: %v", d.Issues)
	}
}

// The body reader passes the audio through, its format filled from the asked one: pcm (the default) for a
// request asking none, with no rate or layout; a body short of its Content-Length is truncated.
func TestAudioBodies(t *testing.T) {
	ctx := wire.StreamContext{Header: http.Header{wire.HeaderContentType: {"application/octet-stream"}},
		Request: &neutral.SpeechRequest{Model: "glm-tts", Text: "a"}}
	br := codec{}.NewAudioBodyReader(iotest.OneByteReader(bytes.NewReader(audio)), ctx, wire.BodyLimits{})
	f, _ := br.Format()
	if f.Container != "none" || f.Codec != "pcm" || f.PCM != nil || f.SampleRate != nil {
		t.Errorf("format %+v", f)
	}
	got, err := io.ReadAll(br)
	if err != nil || !bytes.Equal(got, audio) {
		t.Errorf("%q %v", got, err)
	}
	resp, err := br.Response()
	if err != nil || resp.Audio.Data != nil || resp.Format.Codec != "pcm" {
		t.Errorf("%+v %v", resp, err)
	}
	ctx = wire.StreamContext{Header: http.Header{wire.HeaderContentType: {"audio/wav"}, "Content-Length": {"100"}},
		Request: &neutral.SpeechRequest{Output: neutral.AudioFormat{Container: "wav"}}}
	br = codec{}.NewAudioBodyReader(bytes.NewReader(audio), ctx, wire.BodyLimits{})
	if f, _ := br.Format(); f.Container != "wav" {
		t.Errorf("wav format %+v", f)
	}
	if _, err := io.ReadAll(br); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("short body: %v", err)
	}
}

func TestErrors(t *testing.T) {
	body := []byte(`{"error":{"code":"1214","message":"input 不能为空"}}`)
	e := codec{}.DecodeError(&wire.Response{Status: 400, Body: body})
	if e.Code != "1214" || e.Kind != neutral.ErrInvalidRequest {
		t.Errorf("%+v", e)
	}
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 400, Body: body}); err == nil {
		t.Error("an error status decodes")
	}
}

func hasNote(d *wire.Diagnosis, path, code string) bool {
	for _, n := range d.Notes {
		if n.Path == path && n.Code == code {
			return true
		}
	}
	return false
}

// What the body has no place for is reported: other dialects' fields, a voice's Extra and transcript; a
// format the chosen response_format may not be (its rate and layout unstated) is noted, as is inline data,
// the only answer.
func TestCheckReportsWhatIsNotSent(t *testing.T) {
	r := &neutral.SpeechRequest{Model: "glm-tts", Text: "hi",
		Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "tongtong"}, ReferenceText: "a sample", Extra: neutral.Extra{"x.dialect": {"tone": []byte(`"warm"`)}}},
		Output: neutral.AudioFormat{Container: "none", Codec: "pcm", SampleRate: ptr(24000),
			PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}},
		Deliver: neutral.DeliverData,
		Extra:   neutral.Extra{"fal.queue_speech": {"stability": []byte(`0.5`)}, Name: {"volume": []byte(`1`)}}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, w := range [][2]string{{"extra[fal.queue_speech][stability]", "foreign_field"}, {"voice.extra[x.dialect][tone]", "foreign_field"},
		{"voice.reference_text", "input_unrepresentable"}} {
		if !dialecttest.Has(d, w[0], w[1]) {
			t.Errorf("no %s at %s: %v", w[1], w[0], d.Issues)
		}
	}
	if dialecttest.Has(d, "extra[zhipu.audio_speech][volume]", "foreign_field") {
		t.Errorf("the dialect's own field reported: %v", d.Issues)
	}
	if !hasNote(d, "output", "output_format_partial") || !hasNote(d, "deliver", "as_asked") {
		t.Errorf("notes: %v", d.Notes)
	}
	if len(d.Issues) != 3 {
		t.Errorf("issues: %v", d.Issues)
	}
}

func ptr[T any](v T) *T { return &v }
