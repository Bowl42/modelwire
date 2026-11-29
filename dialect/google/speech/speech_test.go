package speech

import (
	"bytes"
	"encoding/base64"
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

// Fixtures (testdata): request_single.json, request_multi.json and request_l16.json are the REST request
// bodies of https://aistudio.google.com/docs/speech-generation.md?generate-content=true (single-speaker,
// multi-speaker with the shell quote of "How's" undone, and the AUDIO_L16 output format example), read
// 2026-11-20. No page shows an answer: the answers and streams below are built from the reference's
// GenerateContentResponse members (https://aistudio.google.com/api-reference/generate-content/generate-content.md:
// candidates[].content.parts[].inlineData {mimeType, data}, finishReason, usageMetadata, modelVersion,
// responseId), with the guide's audio/l16 and audio/wav media types and short audio bytes; testdata/
// response.json is the answer below.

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

const unary = "v1beta/models/gemini-3.8-flash-tts:generateContent"

func decodeAt(t *testing.T, path string, body []byte) *neutral.SpeechRequest {
	t.Helper()
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: path, Body: body})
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

// The guide's requests decode to what they say, check clean, and encode back to the same JSON (in the
// reference's member names); the encoding reads back the same request.
func TestDocumentedRequests(t *testing.T) {
	for _, name := range []string{"request_single.json", "request_multi.json", "request_l16.json"} {
		body := fixture(t, name)
		r := decodeAt(t, unary, body)
		if is := issues(r, wire.EncodeOptions{}); len(is) > 0 {
			t.Errorf("%s: %v", name, is)
		}
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if out.Path != unary {
			t.Errorf("%s: path %s", name, out.Path)
		}
		want := bytes.ReplaceAll(body, []byte("speech_metadata"), []byte("speechMetadata"))
		if !jsonEqual(t, want, out.Body.Flat()) {
			t.Errorf("%s written back as %s", name, out.Body.Flat())
		}
		again, err := codec{}.DecodeRequest(out.Inbound())
		if err != nil || !reflect.DeepEqual(again, r) {
			t.Errorf("%s: read back %+v, %v; want %+v", name, again, err, r)
		}
		if is, err := (codec{}).DecodeStrict(&wire.Inbound{Path: unary, Body: body}); err != nil || len(is) > 0 {
			t.Errorf("%s: strict %v %v", name, is, err)
		}
	}
}

func TestRequestMeaning(t *testing.T) {
	r := decodeAt(t, unary, fixture(t, "request_single.json"))
	if r.Model != "gemini-3.8-flash-tts" || r.Text != "Have a wonderful day!" || r.Instructions != "cheerful and friendly" ||
		r.Voice == nil || r.Voice.Ref.ID != "Kore" || r.Voice.Ref.Custom || r.Stream != neutral.FramingNone {
		t.Errorf("%+v", r)
	}
	r = decodeAt(t, unary, fixture(t, "request_multi.json"))
	if len(r.Turns) != 2 || r.Turns[0].Speaker != "Joe" || r.Turns[1].Style != "calm and relaxed" || len(r.Voices) != 2 ||
		r.Voices[0].Speaker != "Joe" || r.Voices[0].Voice.Ref.ID != "Puck" || r.Voices[1].Voice.Ref.ID != "Kore" {
		t.Errorf("turns %+v voices %+v", r.Turns, r.Voices)
	}
	r = decodeAt(t, "v1beta/models/gemini-3.8-flash-lite-tts:streamGenerateContent", fixture(t, "request_l16.json"))
	if r.Stream != neutral.FramingJSONArray || r.Output.Codec != "pcm" || r.Output.Container != "none" || r.Output.PCM.Endian != "little" ||
		*r.Output.SampleRate != 24000 {
		t.Errorf("%+v %+v", r, r.Output)
	}
	custom := decodeAt(t, unary, []byte(`{"contents":[{"parts":[{"text":"hi"}]}],"generationConfig":{"responseModalities":["AUDIO"],"speechConfig":{"voiceConfig":{"voice":"voicekey_1"}}}}`))
	if !custom.Voice.Ref.Custom || custom.Voice.Ref.ID != "voicekey_1" {
		t.Errorf("custom voice %+v", custom.Voice.Ref)
	}
}

// A compact body in the encoder's order round-trips byte for byte, its unknown members included.
func TestByteRoundTrip(t *testing.T) {
	for _, body := range []string{
		`{"contents":[{"role":"user","parts":[{"text":"hi","speechMetadata":{"style":"calm","x":1},"y":2}],"z":3}],"generationConfig":{"responseModalities":["AUDIO"],"responseFormat":{"audio":{"mimeType":"AUDIO_MP3","delivery":"URI","sampleRate":44100,"bitRate":128000,"q":1}},"speechConfig":{"voiceConfig":{"voice":"voice_abc","w":1},"languageCode":"en-US","v":2},"seed":7,"temperature":1},"labels":{"a":"b"},"serviceTier":"flex"}`,
		`{"contents":[{"parts":[{"text":"a","speechMetadata":{"speaker":"A"}},{"text":"b","speechMetadata":{"speaker":"B","style":"s"}}]}],"generationConfig":{"responseModalities":["AUDIO"],"speechConfig":{"multiSpeakerVoiceConfig":{"speakerVoiceConfigs":[{"speaker":"A","voiceConfig":{"prebuiltVoiceConfig":{"voiceName":"Puck"}}},{"speaker":"B","voiceConfig":{"voice":"Kore"}}]}}}}`,
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"x"}]}}`,
	} {
		out, err := codec{}.EncodeRequest(decodeAt(t, unary, []byte(body)), wire.EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := string(out.Body.Flat()); got != body {
			t.Errorf("\n%s\nwritten back as\n%s", body, got)
		}
	}
}

func TestDecodeErrors(t *testing.T) {
	for _, body := range []string{
		`{"contents":[{"parts":[{"text":"a"}]}],"contents":[]}`,
		`{"contents":[{"parts":[{"text":"a","speech_metadata":{},"speechMetadata":{}}]}]}`,
		`{"contents":[{"parts":[{"text":"a"}]},{"parts":[{"text":"b"}]}]}`,
		`{"contents":[{"role":"model","parts":[{"text":"a"}]}]}`,
		`{"contents":[{"parts":[{"inlineData":{"mimeType":"audio/wav","data":""}}]}]}`,
		`{"contents":[{"parts":[{"text":"a"}]}],"generationConfig":{"seed":"x"}}`,
		`{"contents":[{"parts":[{"text":"a"}]}]} {}`,
	} {
		if _, err := (codec{}).DecodeRequest(&wire.Inbound{Path: unary, Body: []byte(body)}); err == nil {
			t.Errorf("%s read", body)
		}
	}
}

// The strict reading names every member the view has no place for, in the body's order.
func TestStrict(t *testing.T) {
	body := `{"systemInstruction":{"parts":[{"text":"x"}]},"contents":[{"role":"user","parts":[{"text":"a"},{"thought":true,"text":"t"}]},{"role":"model","parts":[{"text":"b"}]}],` +
		`"tools":[],"generationConfig":{"temperature":1,"responseModalities":["AUDIO","TEXT"],"responseFormat":{"text":{"mimeType":"TEXT_PLAIN"}},"speechConfig":{"voiceConfig":{"voice":"Kore"},"future":1}},"store":true}`
	is, err := codec{}.DecodeStrict(&wire.Inbound{Path: unary, Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, i := range is {
		if i.Kind != wire.Unrepresentable || i.Scope != wire.ScopeDialect {
			t.Errorf("%+v", i)
		}
		got = append(got, i.Path)
	}
	want := []string{"systemInstruction", "contents[0].parts[1].thought", "contents[1]", "tools", "generationConfig.temperature",
		"generationConfig.responseModalities", "generationConfig.responseFormat.text"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	is, err = codec{}.DecodeStrict(&wire.Inbound{Path: unary, Body: []byte(`{"contents":[{"parts":[{"text":"a"}]}]}`)})
	if err != nil || len(is) != 1 || is[0].Path != "generationConfig" {
		t.Errorf("no modalities: %+v %v", is, err)
	}
	if _, err := (codec{}).DecodeStrict(&wire.Inbound{Path: unary, Body: []byte(`[1]`)}); err == nil {
		t.Error("an array read")
	}
}

func TestPaths(t *testing.T) {
	for _, c := range []struct {
		path  string
		model string
		fr    neutral.StreamFraming
	}{
		{"v1beta/models/m:generateContent", "m", ""},
		{"v1beta/models/m:streamGenerateContent?alt=sse", "m", neutral.FramingEvents},
		{"/v1beta/models/m:streamGenerateContent", "m", neutral.FramingJSONArray},
		{"v1beta/tunedModels/t:generateContent", "tunedModels/t", ""},
	} {
		p, err := codec{}.Peek(&wire.Inbound{Path: c.path, Body: []byte(`{}`)})
		if err != nil || p.Model != c.model || p.Framing != c.fr || p.Stream != (c.fr != "") {
			t.Errorf("%s: %+v %v", c.path, p, err)
		}
		if c.model == "m" && path(c.model, c.fr) != strings.TrimPrefix(c.path, "/") {
			t.Errorf("%s written as %s", c.path, path(c.model, c.fr))
		}
	}
	if _, err := (codec{}).Peek(&wire.Inbound{Body: []byte(`{"model":"a","model":"b"}`)}); err == nil {
		t.Error("model named twice")
	}
}

func TestCheckRules(t *testing.T) {
	speed := 1.5
	r := &neutral.SpeechRequest{Model: "m", Text: "a", Turns: []neutral.SpeechTurn{{Text: "b", Speaker: "B"}}, SSML: true, Speed: &speed,
		Instructions: "calm", Voice: &neutral.Voice{Reference: &neutral.Media{Data: []byte("x")}}, Voices: []neutral.SpeakerVoice{{Speaker: "B"}},
		Output: neutral.AudioFormat{Codec: "flac"}, Stream: neutral.FramingRaw, Timestamps: []string{"word"}, User: "u", Deferred: true}
	got := issues(r, wire.EncodeOptions{})
	want := []string{"turns field_conflict", "instructions field_unrepresentable", "ssml field_unrepresentable", "voices field_conflict",
		"voice input_unrepresentable", "voices[0].voice field_required", "output output_format_unrepresentable", "stream stream_unsupported",
		"speed field_unrepresentable", "timestamps field_unrepresentable", "deferred field_unrepresentable", "user field_unrepresentable"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	if is := issues(&neutral.SpeechRequest{}, wire.EncodeOptions{}); !reflect.DeepEqual(is, []string{"model field_required", "text field_required"}) {
		t.Error(is)
	}
	one := 1
	if is := issues(&neutral.SpeechRequest{Model: "m", Text: "a", Output: neutral.AudioFormat{Channels: &one}}, wire.EncodeOptions{}); !reflect.DeepEqual(is, []string{"output.channels output_format_unrepresentable"}) {
		t.Error(is)
	}
}

func TestCheckAllocations(t *testing.T) {
	rate := 16000
	r := &neutral.SpeechRequest{Model: "m", Text: "hello", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "Kore"}},
		Output: neutral.AudioFormat{Container: "none", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}, SampleRate: &rate},
		Stream: neutral.FramingEvents}
	n := testing.AllocsPerRun(20, func() {
		var d wire.Diagnosis
		codec{}.CheckRequest(r, wire.EncodeOptions{}, &d)
		if len(d.Issues)+len(d.Notes) > 0 {
			t.Fatal(d)
		}
	})
	if n > 0 {
		t.Errorf("%v allocations", n)
	}
}

// The format asked for picks the mimeType by its description; a catalog model's entries describe values
// first, and only values the dialect defines are sent.
func TestFormats(t *testing.T) {
	enc := func(f neutral.AudioFormat, m *catalog.Model) string {
		out, err := codec{}.EncodeRequest(&neutral.SpeechRequest{Model: "m", Text: "a", Output: f}, wire.EncodeOptions{Model: m})
		if err != nil {
			t.Fatal(err)
		}
		return string(out.Body.Flat())
	}
	if got := enc(neutral.AudioFormat{Container: "wav"}, nil); !strings.Contains(got, `"mimeType":"AUDIO_WAV"`) {
		t.Error(got)
	}
	if got := enc(neutral.AudioFormat{Codec: "g711_alaw"}, nil); !strings.Contains(got, `"mimeType":"AUDIO_ALAW"`) {
		t.Error(got)
	}
	f, ok := formatOfMediaType("audio/L16;codec=pcm;rate=24000")
	if !ok || f.Container != "none" || f.PCM == nil || f.PCM.Endian != "little" || *f.SampleRate != 24000 {
		t.Errorf("%+v", f)
	}
	if mediaTypeFor(f) != "audio/l16;rate=24000" {
		t.Error(mediaTypeFor(f))
	}
	if f, ok := formatOfMediaType("audio/wav"); !ok || f.Container != "wav" || f.Codec != "pcm" {
		t.Errorf("%+v", f)
	}
	if _, ok := formatOfMediaType("text/plain"); ok {
		t.Error("text read as audio")
	}
	fp := codec{}.FieldPaths()
	if v, ok := fp[0].Value("AUDIO_L16", nil); !ok || v.(neutral.AudioFormat).Codec != "pcm" {
		t.Error(v)
	}
	if v, ok := fp[1].Value("24000", nil); !ok || v != 24000 {
		t.Error(v)
	}
}

const answer = `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/wav","data":"UklGRiQAAABXQVZF"}}],"role":"model"},"finishReason":"STOP","index":0}],` +
	`"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":50,"totalTokenCount":57,"promptTokensDetails":[{"modality":"TEXT","tokenCount":7}],"candidatesTokensDetails":[{"modality":"AUDIO","tokenCount":50}]},` +
	`"modelVersion":"gemini-3.8-flash-tts","responseId":"r1"}`

func TestResponse(t *testing.T) {
	resp, err := codec{}.DecodeResponse(wire.JSONResponse([]byte(answer)))
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Audio.Data) != "RIFF$\x00\x00\x00WAVE" || resp.Audio.MIMEType != "audio/wav" || resp.Format.Container != "wav" ||
		resp.Model != "gemini-3.8-flash-tts" {
		t.Errorf("%+v", resp)
	}
	u := resp.Usage
	if u.InputTokens != 7 || u.OutputTokens != 50 || u.OutputByModality["audio"] != 50 || u.Reported != neutral.UsageInputTokens|neutral.UsageOutputTokens ||
		!bytes.HasPrefix(u.Raw, []byte(`{"promptTokenCount"`)) {
		t.Errorf("%+v", u)
	}
	out, err := codec{}.EncodeResponse(resp, wire.ResponseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Body) != answer {
		t.Errorf("\n%s\nwritten back as\n%s", answer, out.Body)
	}
	// an answer of another dialect: its format names the media type, a finish reason is written, what has
	// no member is a loss
	sec := neutral.Decimal("1.5")
	var d wire.Diagnosis
	rate := 16000
	other := &neutral.SpeechResponse{Audio: neutral.Media{Data: []byte{1, 2}}, Seconds: &sec,
		Format: neutral.AudioFormat{Container: "none", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}, SampleRate: &rate}}
	out, err = codec{}.EncodeResponse(other, wire.ResponseOptions{Diag: &d})
	if err != nil || !strings.Contains(string(out.Body), `"mimeType":"audio/l16;rate=16000","data":"AQI="`) || !strings.Contains(string(out.Body), `"finishReason":"STOP"`) {
		t.Errorf("%s %v", out.Body, err)
	}
	if len(d.Issues) != 1 || d.Issues[0].Path != "seconds" {
		t.Errorf("%+v", d.Issues)
	}
	for _, body := range []string{
		`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/wav","data":"AA=="}},{"inlineData":{"mimeType":"audio/wav","data":"AA=="}}]}}]}`,
		`{"candidates":[{"content":{"parts":[{"text":"hi"}]}}]}`,
		`{"candidates":[{},{}]}`,
	} {
		if _, err := (codec{}).DecodeResponse(wire.JSONResponse([]byte(body))); err == nil {
			t.Errorf("%s read", body)
		}
	}
}

func TestErrors(t *testing.T) {
	// the error body of https://aistudio.google.com/docs/api-errors.md?generate-content=true
	body := `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT"}}`
	e := codec{}.DecodeError(&wire.Response{Status: 400, Body: []byte(body)})
	if e.Kind != neutral.ErrInvalidRequest || e.Type != "INVALID_ARGUMENT" || e.Origin != Name {
		t.Errorf("%+v", e)
	}
	if out := (codec{}).EncodeError(e); out.Status != 400 || !jsonEqual(t, out.Body, []byte(body)) {
		t.Errorf("%d %s", out.Status, out.Body)
	}
}

func audioChunk(mime, data string) string {
	return `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"` + mime + `","data":"` + data + `"}}],"role":"model"}}],"modelVersion":"gemini-3.8-flash-lite-tts","responseId":"r2"}`
}

const last = `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/L16;codec=pcm;rate=24000","data":"BQY="}}],"role":"model"},"finishReason":"STOP"}],` +
	`"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":25,"totalTokenCount":31},"modelVersion":"gemini-3.8-flash-lite-tts","responseId":"r2"}`

func sseStream() string {
	return "data: " + audioChunk("audio/L16;codec=pcm;rate=24000", "AQID") + "\r\n\r\n" + ": ping\r\n\r\n" +
		"data: " + audioChunk("audio/L16;codec=pcm;rate=24000", "BA==") + "\r\n\r\n" + "data: " + last + "\r\n\r\n"
}

func arrayStream() string {
	return "[" + audioChunk("audio/L16;codec=pcm;rate=24000", "AQID") + ",\r\n" + audioChunk("audio/L16;codec=pcm;rate=24000", "BA==") + ",\r\n" + last + "]"
}

func events(t *testing.T, s string, ctx wire.StreamContext) []neutral.SpeechEvent {
	t.Helper()
	dec := codec{}.NewEventDecoder(strings.NewReader(s), ctx)
	var out []neutral.SpeechEvent
	for {
		e, err := dec.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if e.Audio != nil {
			e.Audio = append([]byte(nil), e.Audio...)
		}
		out = append(out, e)
	}
}

func TestStream(t *testing.T) {
	for _, s := range []string{sseStream(), arrayStream()} {
		es := events(t, s, wire.StreamContext{})
		var types []string
		var audio []byte
		for _, e := range es {
			types = append(types, string(e.Type))
			audio = append(audio, e.Audio...)
		}
		want := "start,audio,audio,audio,end"
		if strings.HasPrefix(s, "data") {
			want = "start,audio,heartbeat,audio,audio,end"
		}
		if strings.Join(types, ",") != want || !bytes.Equal(audio, []byte{1, 2, 3, 4, 5, 6}) {
			t.Errorf("%v %v", types, audio)
		}
		f := es[0].Format
		if es[0].Model != "gemini-3.8-flash-lite-tts" || f.Codec != "pcm" || f.PCM.Endian != "little" || *f.SampleRate != 24000 {
			t.Errorf("%+v %+v", es[0], f)
		}
		end := es[len(es)-1]
		if end.Usage == nil || end.Usage.InputTokens != 6 || end.Usage.OutputTokens != 25 || string(end.Response.Extra[Name]["responseId"]) != `"r2"` {
			t.Errorf("%+v", end.Response)
		}
	}
	// the asked format fills what the media type leaves open
	asked := &neutral.SpeechRequest{Output: neutral.AudioFormat{Codec: "g711_ulaw"}}
	s := "data: " + audioChunk("audio/basic", "AA==") + "\n\ndata: " + strings.Replace(last, "audio/L16;codec=pcm;rate=24000", "audio/basic", 1) + "\n\n"
	es := events(t, s, wire.StreamContext{Request: asked})
	if es[0].Format.Codec != "g711_ulaw" {
		t.Errorf("%+v", es[0].Format)
	}
	// cut short: before the finish reason, inside a chunk
	for _, cut := range []string{"data: " + audioChunk("audio/wav", "AA==") + "\n\n", sseStream()[:40], arrayStream()[:len(arrayStream())-30]} {
		dec := codec{}.NewEventDecoder(strings.NewReader(cut), wire.StreamContext{})
		var err error
		for err == nil {
			_, err = dec.Next()
		}
		if !errors.Is(err, wire.ErrTruncated) {
			t.Errorf("%q: %v", cut, err)
		}
	}
	// an error chunk ends the stream
	es = events(t, `data: {"error":{"code":503,"message":"overloaded","status":"UNAVAILABLE"}}`+"\n\n", wire.StreamContext{})
	if len(es) != 1 || es[0].Type != neutral.SpeechError || es[0].Error.Kind != neutral.ErrOverloaded {
		t.Errorf("%+v", es)
	}
}

// Events written in either framing read back as the same events.
func TestStreamRoundTrip(t *testing.T) {
	es := events(t, sseStream(), wire.StreamContext{})
	for _, fr := range []neutral.StreamFraming{neutral.FramingEvents, neutral.FramingJSONArray} {
		var buf bytes.Buffer
		enc := codec{}.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.StreamDescriptor{Requested: fr, Resolved: fr})
		for _, e := range es {
			if err := enc.Write(e); err != nil {
				t.Fatal(err)
			}
		}
		if err := enc.Close(); err != nil {
			t.Fatal(err)
		}
		again := events(t, buf.String(), wire.StreamContext{})
		want := es
		if fr == neutral.FramingJSONArray { // a heartbeat is white space between elements
			want = nil
			for _, e := range es {
				if e.Type != neutral.SpeechHeartbeat {
					want = append(want, e)
				}
			}
		}
		if !reflect.DeepEqual(again, want) {
			t.Errorf("%s:\n%s\nread back %+v\nwant %+v", fr, buf.String(), again, es)
		}
		if fr == neutral.FramingJSONArray && !json.Valid(buf.Bytes()) {
			t.Errorf("not one JSON array: %s", buf.String())
		}
	}
	// timings are refused before anything is written; an unknown format is refused at the first audio
	var buf bytes.Buffer
	enc := codec{}.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	if err := enc.Write(neutral.SpeechEvent{Type: neutral.SpeechTiming, Words: []neutral.Word{{Text: "a"}}}); err == nil || buf.Len() > 0 {
		t.Error("timings written")
	}
	if err := enc.Write(neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &neutral.AudioFormat{Codec: "opus"}}); err != nil {
		t.Fatal(err)
	}
	if err := enc.Write(neutral.SpeechEvent{Type: neutral.SpeechAudio, Audio: []byte{1}}); err == nil || buf.Len() > 0 {
		t.Error("audio of an unknown format written")
	}
	// a start event that contradicts the descriptor
	pcm := neutral.AudioFormat{Codec: "pcm"}
	enc = codec{}.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.StreamDescriptor{Resolved: neutral.FramingEvents, Format: &pcm})
	if err := enc.Write(neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &neutral.AudioFormat{Codec: "mp3"}}); err == nil {
		t.Error("contradicting start accepted")
	}
}

func TestStart(t *testing.T) {
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sseStream()))}
	s := Speech.ReadStream(resp)
	start, err := s.Start()
	if err != nil || start.Type != neutral.SpeechStart || start.Format.Codec != "pcm" {
		t.Fatalf("%+v %v", start, err)
	}
	var acc neutral.SpeechAccumulator
	for s.Next() {
		if err := acc.Add(s.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	r, _ := acc.Response()
	if !bytes.Equal(r.Audio.Data, []byte{1, 2, 3, 4, 5, 6}) || r.Usage.OutputTokens != 25 {
		t.Errorf("%+v", r)
	}
}

func TestAudioBody(t *testing.T) {
	long := bytes.Repeat([]byte{0xde, 0xad, 0xbe, 0xef, 0x01}, 40000)
	body := strings.Replace(answer, "UklGRiQAAABXQVZF", base64.StdEncoding.EncodeToString(long), 1)
	read := func(body string, n int, ctx wire.StreamContext) ([]byte, *neutral.SpeechResponse, neutral.AudioFormat, error) {
		b := codec{}.NewAudioBodyReader(strings.NewReader(body), ctx, wire.BodyLimits{})
		f, err := b.Format()
		if err != nil {
			return nil, nil, f, err
		}
		var got []byte
		buf := make([]byte, n)
		for {
			k, err := b.Read(buf)
			got = append(got, buf[:k]...)
			if err == io.EOF {
				break
			}
			if err != nil {
				return got, nil, f, err
			}
		}
		resp, err := b.Response()
		return got, resp, f, err
	}
	for _, n := range []int{1, 7, 4096, 1 << 20} {
		got, resp, f, err := read(body, n, wire.StreamContext{})
		if err != nil || !bytes.Equal(got, long) {
			t.Fatalf("%d: %v %d", n, err, len(got))
		}
		if f.Container != "wav" || resp.Audio.Data != nil || resp.Usage.OutputTokens != 50 || resp.Model != "gemini-3.8-flash-tts" || resp.Audio.MIMEType != "audio/wav" {
			t.Errorf("%+v %+v", f, resp)
		}
	}
	// escaped slashes in the base64, the data before the media type (Format then has the asked format only:
	// pcm, the first value of the table it fits, L16)
	esc := `{"candidates":[{"content":{"parts":[{"inlineData":{"data":"AQ\/\/","mimeType":"audio/wav"}}]}}]}`
	asked := &neutral.SpeechRequest{Output: neutral.AudioFormat{Codec: "pcm"}}
	got, resp, f, err := read(esc, 2, wire.StreamContext{Request: asked})
	if err != nil || !bytes.Equal(got, []byte{1, 15, 0xff}) || f.Container != "none" || resp.Format.Container != "wav" {
		t.Errorf("%v %v %+v %+v", err, got, f, resp)
	}
	// Response alone passes the audio over
	b := codec{}.NewAudioBodyReader(strings.NewReader(body), wire.StreamContext{}, wire.BodyLimits{})
	if resp, err := b.Response(); err != nil || resp.Usage.InputTokens != 7 {
		t.Errorf("%+v %v", resp, err)
	}
	if _, _, _, err := read(body[:len(body)/2], 512, wire.StreamContext{}); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("cut: %v", err)
	}
	two := `{"candidates":[{"content":{"parts":[{"inlineData":{"data":"AA=="}},{"inlineData":{"data":"AA=="}}]}}]}`
	if _, _, _, err := read(two, 512, wire.StreamContext{}); err == nil {
		t.Error("two audio parts read")
	}
	lim := codec{}.NewAudioBodyReader(strings.NewReader(body), wire.StreamContext{}, wire.BodyLimits{Rest: 16})
	if _, err := lim.Response(); !errors.Is(err, wire.ErrBodyTooLarge) {
		t.Error(err)
	}
}

func TestPassthrough(t *testing.T) {
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sseStream()))}
	s := Speech.ReadRaw(resp)
	var out bytes.Buffer
	w := Speech.NewRawWriter(&out)
	var media []string
	final := false
	for s.Next() {
		f := s.Facts()
		ev := s.Event()
		if f.MediaEncoding == "base64" {
			media = append(media, string(ev.Data[f.Media.Start:f.Media.End]))
		}
		if f.FinalUsage {
			final = true
			if !bytes.HasPrefix(f.RawUsage, []byte(`{"promptTokenCount"`)) || !f.Complete {
				t.Errorf("%+v", f)
			}
			if err := s.AddUsage(patch.Member{Name: "cost", Value: []byte(`1`)}); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Write(ev); err != nil {
			t.Fatal(err)
		}
	}
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	if strings.Join(media, ",") != "AQID,BA==,BQY=" || !final {
		t.Errorf("%v %v", media, final)
	}
	if !strings.Contains(out.String(), `"totalTokenCount":31,"cost":1}`) {
		t.Error(out.String())
	}
	rr, err := Speech.ScanResponse([]byte(answer))
	if err != nil || rr.Usage().OutputTokens != 50 || !bytes.HasPrefix(rr.RawUsage(), []byte("{")) {
		t.Fatal(err, rr)
	}
}
