package speech

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// Fixtures (testdata): request_openai.json and request_openai_sse.json are the examples of
// https://developers.openai.com/api/reference/resources/audio/subresources/speech/methods/create;
// request_openrouter.json is the request example of POST /audio/speech in https://openrouter.ai/openapi.json;
// request_openrouter_references.json joins that spec's examples of a turn and of input_references (the
// reference audio's base64, cut short with "..." in the spec, ends before the dots: a minimal edit).

func fixture(t testing.TB, name string) []byte {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return reflect.DeepEqual(x, y)
}

func decode(t *testing.T, body []byte) *neutral.SpeechRequest {
	t.Helper()
	r, err := codec{}.DecodeRequest(&wire.Inbound{Body: body})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func issues(r *neutral.SpeechRequest, opt wire.EncodeOptions) []string {
	var d wire.Diagnosis
	codec{}.CheckRequest(r, opt, &d)
	var out []string
	for _, is := range d.Issues {
		out = append(out, is.Path+" "+is.Code)
	}
	return out
}

// The documented requests decode, check clean and encode back to the same JSON.
func TestDocumentedRequests(t *testing.T) {
	for _, name := range []string{"request_openai.json", "request_openrouter.json", "request_openrouter_references.json"} {
		body := fixture(t, name)
		r := decode(t, body)
		if is := issues(r, wire.EncodeOptions{}); len(is) > 0 {
			t.Errorf("%s: %v", name, is)
		}
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !jsonEqual(t, body, out.Body.Flat()) {
			t.Errorf("%s written back as %s", name, out.Body.Flat())
		}
		again, err := codec{}.DecodeRequest(out.Inbound())
		if err != nil || !reflect.DeepEqual(again, r) {
			t.Errorf("%s: read back %+v, %v; want %+v", name, again, err, r)
		}
	}
}

// What the requests are, in neutral terms.
func TestRequestMeaning(t *testing.T) {
	r := decode(t, fixture(t, "request_openrouter.json"))
	if r.Text != "Hello world" || r.Voice.Ref.ID != "en_paul_neutral" || *r.Speed != 1 || r.Output.Codec != "pcm" || *r.Output.SampleRate != 24000 {
		t.Errorf("%+v", r)
	}
	r = decode(t, fixture(t, "request_openrouter_references.json"))
	if len(r.Turns) != 1 || r.Turns[0].Speaker != "Kore" || r.Turns[0].Style != "whispering" || len(r.Voices) != 1 || r.Voices[0].Voice.Ref.ID != "Kore" {
		t.Errorf("turns %+v voices %+v", r.Turns, r.Voices)
	}
	if v := r.Voice; v == nil || v.Reference == nil || v.Reference.MIMEType != "audio/wav" || string(v.Reference.Data[:4]) != "RIFF" ||
		v.ReferenceText != "I used to rule the world." {
		t.Errorf("voice %+v", r.Voice)
	}
	custom := decode(t, []byte(`{"model":"m","input":"hi","voice":{"id":"voice_1234"}}`))
	if !custom.Voice.Ref.Custom || custom.Voice.Ref.ID != "voice_1234" {
		t.Errorf("custom voice %+v", custom.Voice.Ref)
	}
}

// A compact request in the encoder's order round-trips byte for byte, its unknown members included.
func TestByteRoundTrip(t *testing.T) {
	for _, body := range []string{
		`{"model":"tts-1","input":"hi","voice":{"id":"voice_1"},"instructions":"calm","response_format":"wav","speed":1.5,"stream_format":"audio","user":"u","provider":{"only":["OpenAI"]},"x":1}`,
		`{"model":"m","input":"hi","voice":"alloy","response_format":"ogg"}`,
		`{"input":[{"text":"a","voice":"Kore"},{"text":"b"}],"input_references":[{"type":"text","text":"t"},{"type":"input_audio","input_audio":{"url":"https://example.com/a.wav","format":"wav"}}]}`,
	} {
		out, err := codec{}.EncodeRequest(decode(t, []byte(body)), wire.EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := string(out.Body.Flat()); got != body {
			t.Errorf("\n%s\nwritten back as\n%s", body, got)
		}
	}
}

// Strict decoding: a member named twice, a voice object with other members, an unknown stream format.
func TestStrictDecode(t *testing.T) {
	for _, body := range []string{
		`{"model":"a","input":"x","model":"b"}`,
		`{"input":"x","voice":{"id":"v","name":"n"}}`,
		`{"input":"x","stream_format":"chunks"}`,
		`{"input":"x"} {}`,
		`{"input":[{"voice":"v"}]}`,
	} {
		if _, err := (codec{}).DecodeRequest(&wire.Inbound{Body: []byte(body)}); err == nil {
			t.Errorf("%s: decoded", body)
		}
	}
	if _, err := (codec{}).Peek(&wire.Inbound{Body: []byte(`{"model":"a","stream_format":"sse","stream_format":"audio"}`)}); err == nil {
		t.Error("stream_format named twice peeked")
	}
	p, err := codec{}.Peek(&wire.Inbound{Body: fixture(t, "request_openai_sse.json")})
	if err != nil || p.Model != "gpt-4o-mini-tts" || !p.Stream || p.Framing != neutral.FramingEvents {
		t.Errorf("peek %+v %v", p, err)
	}
}

// The events framing is not documented: a request asking for it is refused with the raw framing offered.
func TestEventsRefused(t *testing.T) {
	r := decode(t, fixture(t, "request_openai_sse.json"))
	var d wire.Diagnosis
	codec{}.CheckRequest(r, wire.EncodeOptions{}, &d)
	if len(d.Issues) != 1 || d.Issues[0].Code != "stream_unsupported" || len(d.Issues[0].Actions) != 1 {
		t.Fatalf("%+v", d.Issues)
	}
	if got := (codec{}).Framings(); !reflect.DeepEqual(got, []neutral.StreamFraming{neutral.FramingRaw}) {
		t.Errorf("framings %v", got)
	}
	dec := codec{}.NewEventDecoder(strings.NewReader("data: {}\n\n"), wire.StreamContext{Header: http.Header{"Content-Type": {"text/event-stream"}}})
	if _, err := dec.Next(); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("an events stream decoded: %v", err)
	}
}

// The dialect's rules, in a deterministic order.
func TestCheckRules(t *testing.T) {
	seed := int64(1)
	r := &neutral.SpeechRequest{Text: "hi", Turns: []neutral.SpeechTurn{{Text: "a", Speaker: "x"}},
		Voice:  &neutral.Voice{Mix: []neutral.VoiceWeight{{Voice: neutral.VoiceRef{ID: "a"}, Weight: 1}}},
		Output: neutral.AudioFormat{Container: "ogg", Codec: "vorbis"}, SSML: true, Language: "en", Seed: &seed,
		Timestamps: []string{"word"}, Deliver: neutral.DeliverURL, Deferred: true, Stream: neutral.FramingJSONArray}
	want := []string{"turns field_conflict", "turns[0].speaker field_required", "voice.mix input_unrepresentable", "output output_format_unrepresentable",
		"stream stream_unsupported", "deliver field_unrepresentable", "ssml field_unrepresentable", "language field_unrepresentable",
		"timestamps field_unrepresentable", "seed field_unrepresentable", "deferred field_unrepresentable"}
	for range 20 {
		if got := issues(r, wire.EncodeOptions{}); !reflect.DeepEqual(got, want) {
			t.Fatalf("issues\n%v\nwant\n%v", got, want)
		}
	}
	if got := issues(&neutral.SpeechRequest{}, wire.EncodeOptions{}); !reflect.DeepEqual(got, []string{"text field_required", "voice field_required"}) {
		t.Errorf("empty request: %v", got)
	}
	// a voice for no turn, a custom voice for a turn
	got := issues(&neutral.SpeechRequest{Turns: []neutral.SpeechTurn{{Text: "a", Speaker: "k"}}, Voices: []neutral.SpeakerVoice{
		{Speaker: "k", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "v", Custom: true}}},
		{Speaker: "z", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "z"}}}}}, wire.EncodeOptions{})
	if !reflect.DeepEqual(got, []string{"voices[0].voice input_unrepresentable", "voices[1] field_unrepresentable"}) {
		t.Errorf("voices: %v", got)
	}
}

// A clean request checks without allocating.
func TestCheckAllocations(t *testing.T) {
	r := &neutral.SpeechRequest{Model: "m", Text: "hello", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy"}}, Stream: neutral.FramingRaw}
	n := testing.AllocsPerRun(20, func() {
		var d wire.Diagnosis
		codec{}.CheckRequest(r, wire.EncodeOptions{}, &d)
	})
	if n > 0 {
		t.Errorf("%v allocations", n)
	}
}

// A format maps to the value whose description fits it; a catalog model's entries describe values first.
func TestFormats(t *testing.T) {
	for _, c := range []struct {
		f    neutral.AudioFormat
		want string
	}{
		{neutral.AudioFormat{Codec: "mp3"}, "mp3"},
		{neutral.AudioFormat{Container: "flac"}, "flac"},
		{neutral.AudioFormat{Codec: "pcm", SampleRate: ptr(24000)}, "pcm"},
		{neutral.AudioFormat{Codec: "opus"}, "opus"},
		{neutral.AudioFormat{Container: "ogg", Codec: "opus"}, "opus"}, // a partial fit: opus's container is not stated
		{neutral.AudioFormat{Codec: "vorbis"}, ""},
	} {
		if got := formatValue(&neutral.SpeechRequest{Output: c.f}, nil); got != c.want {
			t.Errorf("%+v: %q, want %q", c.f, got, c.want)
		}
	}
	m := &catalog.Model{ID: "m", Audio: &catalog.Audio{OutputFormats: []catalog.AudioFormatEntry{{Value: "opus", Container: "webm", Codec: "opus"}}}}
	if got := formatValue(&neutral.SpeechRequest{Output: neutral.AudioFormat{Container: "ogg", Codec: "opus"}}, m); got != "" {
		t.Errorf("with the catalog's description: %q", got)
	}
	var d wire.Diagnosis
	codec{}.CheckRequest(&neutral.SpeechRequest{Text: "a", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}}, Output: neutral.AudioFormat{Container: "ogg", Codec: "opus"}}, wire.EncodeOptions{}, &d)
	if len(d.Issues) > 0 || len(d.Notes) != 1 || d.Notes[0].Code != "output_format_partial" {
		t.Errorf("a partial fit: %+v %+v", d.Issues, d.Notes)
	}
	v, ok := fieldPaths[0].Value("pcm", nil)
	if f, isF := v.(neutral.AudioFormat); !ok || !isF || f.Codec != "pcm" || *f.SampleRate != 24000 {
		t.Errorf("response_format pcm as a neutral value: %+v %v", v, ok)
	}
}

// The reference audio goes as base64 written while the body is read.
func TestReferenceBody(t *testing.T) {
	audio := bytes.Repeat([]byte{1, 2, 3}, 1000)
	r := &neutral.SpeechRequest{Model: "m", Text: "hi", Voice: &neutral.Voice{Reference: &neutral.Media{MIMEType: "audio/wav", Data: audio}, ReferenceText: "t"}}
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	back := decode(t, out.Body.Flat())
	if !bytes.Equal(back.Voice.Reference.Data, audio) || back.Voice.ReferenceText != "t" {
		t.Errorf("read back %+v", back.Voice)
	}
	if int64(len(out.Body.Flat())) != out.Body.Len() {
		t.Error("the body's length is not what it writes")
	}
}

// A raw stream starts with the format the headers and the asked response_format state, then the audio.
func TestRawStream(t *testing.T) {
	audio := bytes.Repeat([]byte("abcdefgh"), 10000)
	req := &neutral.SpeechRequest{Text: "hi", Output: neutral.AudioFormat{Container: "none", Codec: "pcm"}, Stream: neutral.FramingRaw}
	dec := codec{}.NewEventDecoder(bytes.NewReader(audio), wire.StreamContext{Framing: neutral.FramingRaw, Request: req,
		Header: http.Header{"Content-Type": {"application/octet-stream"}}})
	e, err := dec.Next()
	if err != nil || e.Type != neutral.SpeechStart || e.Format.Codec != "pcm" || *e.Format.SampleRate != 24000 || e.Format.PCM.Endian != "little" {
		t.Fatalf("start %+v %v", e, err)
	}
	var got []byte
	for {
		e, err := dec.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if e.Type == neutral.SpeechAudio {
			got = append(got, e.Audio...)
		}
	}
	if !bytes.Equal(got, audio) {
		t.Errorf("%d bytes of audio, want %d", len(got), len(audio))
	}
	// an omitted response_format fixes nothing; the header still says mp3
	dec = codec{}.NewEventDecoder(strings.NewReader("x"), wire.StreamContext{Request: &neutral.SpeechRequest{Text: "hi"},
		Header: http.Header{"Content-Type": {"audio/mpeg"}}})
	if e, _ := dec.Next(); e.Format.Container != "mpeg_audio" || e.Format.SampleRate != nil {
		t.Errorf("mp3 start %+v", e.Format)
	}
	// OpenRouter's audio/pcm
	if f := headerFormat(http.Header{"Content-Type": {"audio/pcm"}}); f.Codec != "pcm" || f.PCM.BitDepth != 16 || f.SampleRate != nil {
		t.Errorf("audio/pcm: %+v", f)
	}
}

// The raw encoder writes audio and refuses what raw bytes cannot carry, unless allowed.
func TestRawEncoder(t *testing.T) {
	var buf bytes.Buffer
	d := wire.StreamDescriptor{Requested: neutral.FramingRaw, Resolved: neutral.FramingRaw, Format: &neutral.AudioFormat{Container: "mpeg_audio"}}
	enc := codec{}.NewEventEncoder(&buf, wire.ResponseOptions{}, d)
	if err := enc.Write(neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &neutral.AudioFormat{Container: "wav"}}); err == nil {
		t.Error("a start event contradicting the headers was written")
	}
	if err := enc.Write(neutral.SpeechEvent{Type: neutral.SpeechAudio, Audio: []byte("abc")}); err != nil || buf.String() != "abc" {
		t.Errorf("audio: %v %q", err, buf.String())
	}
	var refused *wire.Refused
	if err := enc.Write(neutral.SpeechEvent{Type: neutral.SpeechUsage, Usage: &neutral.Usage{}}); !errors.As(err, &refused) {
		t.Errorf("usage written: %v", err)
	}
	enc = codec{}.NewEventEncoder(&buf, wire.ResponseOptions{AllowLoss: []string{"usage_field"}}, d)
	if err := enc.Write(neutral.SpeechEvent{Type: neutral.SpeechUsage, Usage: &neutral.Usage{}}); err != nil {
		t.Errorf("allowed loss: %v", err)
	}
}

// A whole answer is the audio; the body reader passes it through and states the format.
func TestWholeAnswer(t *testing.T) {
	h := http.Header{"Content-Type": {"audio/mpeg"}}
	r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Headers: h, Body: []byte("ID3...")})
	if err != nil || string(r.Audio.Data) != "ID3..." || r.Format.Codec != "mp3" {
		t.Fatalf("%+v %v", r, err)
	}
	w, err := codec{}.EncodeResponse(r, wire.ResponseOptions{})
	if err != nil || w.Headers.Get("Content-Type") != "audio/mpeg" || string(w.Body) != "ID3..." {
		t.Errorf("%+v %v", w, err)
	}
	br := codec{}.NewAudioBodyReader(strings.NewReader("RIFF"), wire.StreamContext{Header: http.Header{"Content-Type": {"application/octet-stream"}},
		Request: &neutral.SpeechRequest{Output: neutral.AudioFormat{Container: "wav"}}}, wire.BodyLimits{})
	if f, _ := br.Format(); f.Container != "wav" {
		t.Errorf("body format %+v", f)
	}
	b, _ := io.ReadAll(br)
	resp, err := br.Response()
	if string(b) != "RIFF" || err != nil || resp.Audio.Data != nil || resp.Format.Container != "wav" {
		t.Errorf("%q %+v %v", b, resp, err)
	}
}

// A raw piece of a passthrough is content whose bytes are the media; no usage can be added.
func TestPassthrough(t *testing.T) {
	r := codec{}.NewRawReader(strings.NewReader("abcd"), wire.Buffers{MaxEvent: 2}, wire.StreamContext{Framing: neutral.FramingRaw})
	ev, err := r.Next()
	if err != nil || string(ev.Data) != "ab" {
		t.Fatalf("%q %v", ev.Data, err)
	}
	var sc wire.Scan
	if err := (codec{}).ScanEvent(ev, nil, &sc); err != nil || !sc.Content || sc.MediaEncoding != "raw" || sc.Media.End != 2 {
		t.Errorf("%+v %v", sc, err)
	}
	if _, err := (codec{}).PatchBody(nil, []byte("x"), nil, []patch.Member{{Name: "cost"}}); err == nil {
		t.Error("usage added to audio")
	}
}

// A turn carries its voice, not its speaker: a speaker named otherwise than its voice (or sharing a voice
// with another) is reported, and the action that names speakers by their voices makes a request that
// reads back as it is. Inline data, the only answer, is noted.
func TestSpeakersByVoice(t *testing.T) {
	r := &neutral.SpeechRequest{Model: "m",
		Turns: []neutral.SpeechTurn{{Speaker: "Joe", Text: "Hi."}, {Speaker: "Jane", Text: "Hello."}, {Speaker: "Ann", Text: "Hey."}, {Speaker: "Kore", Text: "Yo."}},
		Voices: []neutral.SpeakerVoice{{Speaker: "Joe", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "Puck"}}},
			{Speaker: "Jane", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "Kore"}}},
			{Speaker: "Ann", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "Puck"}}},
			{Speaker: "Kore", Voice: neutral.Voice{Ref: &neutral.VoiceRef{ID: "Kore"}}}},
		Deliver: neutral.DeliverData}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	var got []string
	for _, is := range d.Issues {
		got = append(got, is.Path+" "+is.Code)
	}
	want := []string{"voices[0].speaker field_unrepresentable", "voices[1].speaker field_unrepresentable", "voices[2].speaker field_unrepresentable",
		"voices[3].speaker field_unrepresentable"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("issues\n%v\nwant\n%v", got, want)
	}
	if len(d.Notes) != 1 || d.Notes[0].Path != "deliver" || d.Notes[0].Code != "as_asked" {
		t.Errorf("notes: %v", d.Notes)
	}
	fixed, err := wire.ApplyEdits(r, wire.EditsOf(wire.FirstChoice(d.Issues)))
	if err != nil {
		t.Fatal(err)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(fixed, wire.EncodeOptions{}, d)
	if len(d.Issues) != 0 {
		t.Fatalf("after the actions: %v", d.Issues)
	}
	w, err := codec{}.EncodeRequest(fixed, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(t, w.Body.Flat(), []byte(`{"model":"m","input":[{"text":"Hi.","voice":"Puck"},{"text":"Hello.","voice":"Kore"},{"text":"Hey.","voice":"Puck"},{"text":"Yo.","voice":"Kore"}]}`)) {
		t.Errorf("body %s", w.Body.Flat())
	}
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	fixed.Deliver = ""
	for i := range back.Voices {
		back.Voices[i].Voice.Ref.Origin = ""
	}
	if !reflect.DeepEqual(back.Turns, fixed.Turns) || !reflect.DeepEqual(back.Voices, fixed.Voices) {
		t.Errorf("read back\n%+v %+v\nwant\n%+v %+v", back.Turns, back.Voices, fixed.Turns, fixed.Voices)
	}
}
