package tts

// Fixtures: the request body is the example of https://api-docs.deepseek.com/api/tts (curl, read
// 2026-11-20); the second request adds the documented format and filter_markdown members to it.

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

const docRequest = `{"text": "Hello from DeepSeek.", "voice_id": "stella"}`

func TestRequestRoundTrip(t *testing.T) {
	for _, body := range []string{docRequest,
		`{"text": "Hello from DeepSeek.", "voice_id": "tide", "format": "pcm", "filter_markdown": false}`} {
		r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) > 0 || len(d.Notes) > 0 {
			t.Fatal(body, d.Issues, d.Notes)
		}
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || out.Path != Path || out.Method != "POST" {
			t.Fatal(err, out)
		}
		jsontest.Same(t, body, []byte(body), out.Body.Flat())
	}
	r, _ := codec{}.DecodeRequest(&wire.Inbound{Body: []byte(`{"text":"x","format":"pcm"}`)})
	if r.Output.Codec != "pcm" || *r.Output.SampleRate != 24000 || r.Output.PCM.BitDepth != 16 || r.Output.PCM.Endian != "" {
		t.Errorf("%+v", r.Output)
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Body: []byte(`{"text":"a","text":"b"}`)}); err == nil {
		t.Error("a member named twice decoded")
	}
	p, err := codec{}.Peek(&wire.Inbound{Body: []byte(docRequest)})
	if err != nil || p != (wire.Peek{}) {
		t.Error(p, err)
	}
}

func TestCheck(t *testing.T) {
	speed := 1.5
	br := 128000
	r := &neutral.SpeechRequest{Model: "tts", Text: "hi", Speed: &speed, Language: "en", Stream: neutral.FramingEvents,
		Voice:  &neutral.Voice{Mix: []neutral.VoiceWeight{{Voice: neutral.VoiceRef{ID: "stella"}, Weight: 1}}},
		Output: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3", Bitrate: &br}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"voice", "input_unrepresentable"}, {"stream", "field_unrepresentable"},
		{"output.bitrate", "output_format_unrepresentable"}, {"output", "output_format_unrepresentable"},
		{"language", "field_unrepresentable"}, {"speed", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
	if len(d.Notes) != 1 || d.Notes[0].Code != "model_not_on_wire" {
		t.Errorf("%v", d.Notes)
	}
	// a format the wav entry fits in part: sent, with a note
	d = &wire.Diagnosis{}
	r = &neutral.SpeechRequest{Text: "hi", Output: neutral.AudioFormat{Container: "wav", Codec: "pcm"}, Stream: neutral.FramingRaw}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 || len(d.Notes) != 1 || d.Notes[0].Code != "output_format_partial" {
		t.Fatal(d.Issues, d.Notes)
	}
	out, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "partial", []byte(`{"text":"hi","format":"wav"}`), out.Body.Flat())
	if d := (&wire.Diagnosis{}); true {
		codec{}.CheckRequest(&neutral.SpeechRequest{}, wire.EncodeOptions{}, d)
		if !dialecttest.Has(d, "text", "field_required") {
			t.Error(d.Issues)
		}
	}
}

// TestCheckService checks requests against the catalog's tts service (its voices and formats).
func TestCheckService(t *testing.T) {
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cat.Provider("deepseek")
	var m *catalog.Model
	for _, s := range p.Services {
		if s.Key == "tts" {
			if m, err = s.Target(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if m == nil {
		t.Fatal("no tts service in the catalog")
	}
	opt := wire.EncodeOptions{Model: m}
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(&neutral.SpeechRequest{Text: strings.Repeat("语", 5001)}, opt, d)
	if !dialecttest.Has(d, "text", "prompt_too_long") {
		t.Error(d.Issues)
	}
	pcm, _ := FormatOf("pcm")
	r := &neutral.SpeechRequest{Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "tide"}}, Output: pcm}
	d = &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, opt, d)
	if len(d.Issues) > 0 {
		t.Error(d.Issues)
	}
	out, _ := codec{}.EncodeRequest(r, opt)
	jsontest.Same(t, "service", []byte(`{"text":"hi","voice_id":"tide","format":"pcm"}`), out.Body.Flat())
}

func TestFieldPaths(t *testing.T) {
	ps := codec{}.FieldPaths()
	v, ok := ps[0].Value("wav", nil)
	if !ok || v.(neutral.AudioFormat).Container != "wav" {
		t.Error(v, ok)
	}
	if _, ok := ps[0].Value("mp3", nil); ok {
		t.Error("mp3 read as a format")
	}
	if ps[1].Field != "voice_id" || ps[1].Path != "voice.ref.id" {
		t.Error(ps[1])
	}
}

func audioResponse(ct string, b []byte) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(bytes.NewReader(b))}
}

func TestStream(t *testing.T) {
	audio := bytes.Repeat([]byte{1, 2, 3, 4}, 20000)
	req := &neutral.SpeechRequest{Text: "hi", Output: neutral.AudioFormat{Codec: "pcm"}, Stream: neutral.FramingRaw}
	s := TTS.ReadStream(audioResponse("audio/pcm", audio), dialect.ForRequest(req))
	var acc neutral.SpeechAccumulator
	var types []neutral.SpeechEventType
	for s.Next() {
		e := s.Event()
		if e.Type != neutral.SpeechAudio || len(types) == 0 || types[len(types)-1] != neutral.SpeechAudio {
			types = append(types, e.Type)
		}
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	if len(types) != 3 || types[0] != neutral.SpeechStart || types[1] != neutral.SpeechAudio || types[2] != neutral.SpeechEnd {
		t.Fatal(types)
	}
	resp, _ := acc.Response()
	if !bytes.Equal(resp.Audio.Data, audio) || *resp.Format.SampleRate != 24000 || resp.Format.PCM.BitDepth != 16 {
		t.Fatalf("%+v", resp.Format)
	}

	// the start format: the Content-Type, else the asked format, else wav
	for _, c := range []struct {
		ct   string
		req  *neutral.SpeechRequest
		want string
	}{{"audio/wav", nil, "wav"}, {"application/octet-stream", &neutral.SpeechRequest{Text: "x"}, "wav"},
		{"application/octet-stream", nil, ""}} {
		var opts []dialect.ReadOption
		if c.req != nil {
			opts = append(opts, dialect.ForRequest(c.req))
		}
		s := TTS.ReadStream(audioResponse(c.ct, []byte("RIFF")), opts...)
		e, err := s.Start()
		if err != nil || e.Format.Container != c.want {
			t.Error(c.ct, err, e.Format)
		}
		s.Close()
	}
}

func TestStreamWriter(t *testing.T) {
	pcm, _ := FormatOf("pcm")
	start := neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &pcm}
	req := &neutral.SpeechRequest{Text: "x", Output: pcm, Stream: neutral.FramingRaw}
	desc, err := TTS.DescribeStream(req, &start)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	TTS.ResponseHeader(h, desc)
	if h.Get("Content-Type") != "audio/pcm" {
		t.Error(h)
	}
	var buf bytes.Buffer
	w := TTS.NewStreamWriter(&buf, desc)
	for _, e := range []neutral.SpeechEvent{start, {Type: neutral.SpeechAudio, Audio: []byte("ab")}, {Type: neutral.SpeechAudio, Audio: []byte("cd")}} {
		if err := w.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil || buf.String() != "abcd" {
		t.Fatal(err, buf.String())
	}
	buf.Reset()
	w = TTS.NewStreamWriter(&buf, desc)
	_ = w.Write(start)
	if err := w.Write(neutral.SpeechEvent{Type: neutral.SpeechUsage, Usage: &neutral.Usage{InputTokens: 1}}); err == nil || buf.Len() > 0 {
		t.Error("usage written to raw audio")
	}
	w = TTS.NewStreamWriter(&buf, desc, dialect.WithResponseLoss("usage_field"))
	_ = w.Write(start)
	if err := w.Write(neutral.SpeechEvent{Type: neutral.SpeechEnd, Usage: &neutral.Usage{InputTokens: 1}}); err != nil {
		t.Error(err)
	}
	// a start whose format contradicts the descriptor
	wav, _ := FormatOf("wav")
	w = TTS.NewStreamWriter(&buf, desc)
	if err := w.Write(neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &wav}); err == nil {
		t.Error("a contradicting start written")
	}
}

func TestAudioBody(t *testing.T) {
	audio := []byte("RIFF....WAVEfmt ")
	b, err := TTS.ReadAudio(audioResponse("audio/wav", audio))
	if err != nil {
		t.Fatal(err)
	}
	f, _ := b.Format()
	got, _ := io.ReadAll(io.LimitReader(b, 4))
	r, err := b.Response()
	if err != nil || f.Container != "wav" || string(got) != "RIFF" || r.Audio.Data != nil || r.Format.Container != "wav" {
		t.Error(f, string(got), r, err)
	}
	b.Close()
}

func TestWholeResponse(t *testing.T) {
	audio := []byte{0, 1, 2, 3}
	r, err := TTS.DecodeResponse(http.Header{"Content-Type": {"audio/pcm"}}, audio)
	if err != nil || !bytes.Equal(r.Audio.Data, audio) || r.Format.Codec != "pcm" {
		t.Fatal(r, err)
	}
	h := http.Header{}
	b, losses, err := TTS.EncodeResponse(h, r)
	if err != nil || len(losses) > 0 || !bytes.Equal(b, audio) || h.Get("Content-Type") != "audio/pcm" {
		t.Fatal(err, losses, h)
	}
	r.Usage = &neutral.Usage{Units: map[string]neutral.Decimal{"text_in_characters": "4"}}
	if _, _, err := TTS.EncodeResponse(http.Header{}, r); err == nil {
		t.Error("usage written to an audio body")
	}
	e := codec{}.DecodeError(&wire.Response{Status: 429, Body: []byte(`{"error":{"message":"busy","type":"rate_limit"}}`)})
	if e.Kind != neutral.ErrRateLimit || e.Message != "busy" {
		t.Error(e)
	}
	if e := (codec{}).DecodeError(&wire.Response{Status: 504, Body: []byte("timeout")}); e.Kind != neutral.ErrTimeout {
		t.Error(e)
	}
	w := codec{}.EncodeError(&neutral.Error{Kind: neutral.ErrOverloaded, Message: "busy"})
	if w.Status != 503 || !strings.Contains(string(w.Body), "busy") {
		t.Error(w.Status, string(w.Body))
	}
}

func TestPassthrough(t *testing.T) {
	audio := bytes.Repeat([]byte("x"), 70000)
	s := TTS.ReadRaw(audioResponse("audio/wav", audio))
	n := 0
	var out bytes.Buffer
	w := TTS.NewRawWriter(&out)
	for s.Next() {
		f := s.Facts()
		if f.MediaEncoding != "raw" || f.Media.End != len(s.Event().Data) || !f.Content {
			t.Fatal(f)
		}
		n += f.Media.End
		if err := w.Write(s.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if s.Err() != nil || n != len(audio) || !bytes.Equal(out.Bytes(), audio) {
		t.Fatal(s.Err(), n)
	}
	if err := s.AddUsage(patch.Member{Name: "x", Value: []byte("1")}); err == nil {
		t.Error("usage added to raw audio")
	}
	if _, err := (codec{}).PatchBody(nil, audio, nil, []patch.Member{{Name: "x", Value: []byte("1")}}); !errors.Is(err, errNoUsage) {
		t.Error(err)
	}
}
