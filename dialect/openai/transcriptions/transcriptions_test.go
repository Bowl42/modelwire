package transcriptions

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// Fixtures (testdata):
//   - response_*.json and stream_openai.sse are the examples of
//     https://developers.openai.com/api/reference/resources/audio/subresources/transcriptions/methods/create
//     (the stream's last event given the blank line that ends a server-sent event);
//   - translation_response.json is the example of
//     https://developers.openai.com/api/reference/resources/audio/subresources/translations/methods/create;
//   - zhipu_response.json is the response example of https://docs.bigmodel.cn/api-reference/模型-api/语音转文本;
//     zhipu_stream.sse is built from that page's stream schema (id, created, model, type, delta) and its
//     data: [DONE] terminator, with the page's placeholder values;
//   - openrouter_request.json and openrouter_response.json are the JSON request and the response examples
//     of POST /audio/transcriptions in https://openrouter.ai/openapi.json (the request's base64, cut short
//     with "..." in the spec, ends before the dots).
//
// The multipart requests are the reference's curl examples, built with mime/multipart.

func fixture(t testing.TB, name string) []byte {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type field struct{ name, value, filename, ctype string }

// formBody builds a multipart body of fields in order (a field with a file name is a file).
func formBody(t testing.TB, fields ...field) *wire.Inbound {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, f := range fields {
		if f.filename != "" {
			h := textproto.MIMEHeader{}
			h.Set("Content-Disposition", `form-data; name="`+f.name+`"; filename="`+f.filename+`"`)
			h.Set("Content-Type", f.ctype)
			p, err := w.CreatePart(h)
			if err != nil {
				t.Fatal(err)
			}
			p.Write([]byte(f.value))
			continue
		}
		if err := w.WriteField(f.name, f.value); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	return &wire.Inbound{Method: "POST", Headers: http.Header{"Content-Type": {w.FormDataContentType()}}, Body: buf.Bytes()}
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

func check(c codec, r *neutral.TranscriptionRequest) []string {
	var d wire.Diagnosis
	c.CheckRequest(r, wire.EncodeOptions{}, &d)
	var out []string
	for _, is := range d.Issues {
		out = append(out, is.Path+" "+is.Code)
	}
	return out
}

// roundTrip decodes a request, checks it clean, encodes it, and reads the encoding back to the same request.
func roundTrip(t *testing.T, c codec, in *wire.Inbound) *neutral.TranscriptionRequest {
	t.Helper()
	r, err := c.DecodeRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	if is := check(c, r); len(is) > 0 {
		t.Errorf("issues %v", is)
	}
	out, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	back, err := c.DecodeRequest(out.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, r) {
		t.Errorf("read back\n%+v\nwant\n%+v", back, r)
	}
	return r
}

// The reference's requests read as what they ask for and round-trip.
func TestDocumentedRequests(t *testing.T) {
	audio := "ID3\x00audio"
	r := roundTrip(t, codec{}, formBody(t, field{"file", audio, "audio.mp3", "audio/mpeg"}, field{name: "model", value: "gpt-transcribe"}))
	if r.Model != "gpt-transcribe" || string(r.Audio.Data) != audio || r.Audio.Filename != "audio.mp3" || r.Audio.MIMEType != "audio/mpeg" {
		t.Errorf("%+v", r)
	}
	r = roundTrip(t, codec{}, formBody(t, field{"file", audio, "meeting.wav", "audio/wav"}, field{name: "model", value: "gpt-4o-transcribe-diarize"},
		field{name: "response_format", value: "diarized_json"}, field{name: "chunking_strategy", value: "auto"},
		field{name: "known_speaker_names[]", value: "agent"}, field{name: "known_speaker_references[]", value: "data:audio/wav;base64,AAAA"}))
	if r.Format != "json" || r.Diarize == nil || !*r.Diarize || len(r.Speakers.Known) != 1 || r.Speakers.Known[0].Name != "agent" ||
		r.Speakers.Known[0].Reference.MIMEType != "audio/wav" || string(r.Extra.Of(Name)["chunking_strategy"]) != `"auto"` {
		t.Errorf("diarization %+v", r)
	}
	r = roundTrip(t, codec{}, formBody(t, field{"file", audio, "audio.mp3", "audio/mpeg"}, field{name: "include[]", value: "logprobs"},
		field{name: "model", value: "gpt-4o-transcribe"}, field{name: "response_format", value: "json"}))
	if string(r.Extra.Of(Name)["include[]"]) != `["logprobs"]` {
		t.Errorf("include %s", r.Extra.Of(Name)["include[]"])
	}
	r = roundTrip(t, codec{}, formBody(t, field{"file", audio, "audio.mp3", "audio/mpeg"}, field{name: "timestamp_granularities[]", value: "word"},
		field{name: "model", value: "whisper-1"}, field{name: "response_format", value: "verbose_json"}))
	if r.Format != "json" || !reflect.DeepEqual(r.Timestamps, []string{"word"}) {
		t.Errorf("timestamps %+v", r)
	}
	if out, _ := (codec{}).EncodeRequest(r, wire.EncodeOptions{}); !bytes.Contains(out.Body.Flat(), []byte("verbose_json")) {
		t.Errorf("timestamps written without verbose_json:\n%s", out.Body.Flat())
	}
	r = roundTrip(t, codec{}, formBody(t, field{"file", audio, "audio.mp3", "audio/mpeg"}, field{name: "model", value: "gpt-transcribe"},
		field{name: "stream", value: "true"}, field{name: "languages[]", value: "en"}, field{name: "languages[]", value: "fr"},
		field{name: "keywords[]", value: "OpenAI"}))
	if r.Stream != neutral.FramingEvents || !reflect.DeepEqual(r.Languages, []string{"en", "fr"}) || r.Keywords[0].Text != "OpenAI" {
		t.Errorf("stream %+v", r)
	}
	tr := roundTrip(t, codec{translate: true}, formBody(t, field{"file", audio, "german.m4a", "audio/mp4"}, field{name: "model", value: "whisper-1"}))
	if tr.Task != neutral.TaskTranslate {
		t.Errorf("translation %+v", tr)
	}
}

// Strict reading: a field given twice that is not a list field is an error; Peek reads model and stream.
func TestStrictForm(t *testing.T) {
	f := field{"file", "x", "a.wav", "audio/wav"}
	if _, err := (codec{}).DecodeRequest(formBody(t, f, field{name: "model", value: "a"}, field{name: "model", value: "b"})); !errors.Is(err, form.ErrDuplicate) {
		t.Errorf("model twice: %v", err)
	}
	if _, err := (codec{translate: true}).DecodeRequest(formBody(t, f, field{name: "languages[]", value: "a"}, field{name: "languages[]", value: "b"})); !errors.Is(err, form.ErrDuplicate) {
		t.Errorf("a list field the translations form does not have, twice: %v", err)
	}
	if _, err := (codec{}).DecodeRequest(formBody(t, f, field{"other", "y", "b.wav", "audio/wav"})); err == nil {
		t.Error("an unexpected file read")
	}
	p, err := codec{}.Peek(formBody(t, f, field{name: "model", value: "gpt-transcribe"}, field{name: "stream", value: "true"}))
	if err != nil || p.Model != "gpt-transcribe" || !p.Stream {
		t.Errorf("peek %+v %v", p, err)
	}
	if _, err := (codec{}).DecodeRequest(&wire.Inbound{Headers: http.Header{"Content-Type": {"application/json"}},
		Body: []byte(`{"model":"a","input_audio":{"url":"https://x/a.mp3"},"model":"b"}`)}); err == nil {
		t.Error("a JSON member named twice read")
	}
}

// Zhipu's form: file_base64, hotwords, request_id and user_id, written back as they came.
func TestZhipuForm(t *testing.T) {
	in := formBody(t, field{name: "model", value: "glm-asr-2512"}, field{name: "file_base64", value: "UklGRiQA"},
		field{name: "hotwords", value: "人名"}, field{name: "hotwords", value: "地名"}, field{name: "stream", value: "false"},
		field{name: "request_id", value: "req-000001"}, field{name: "user_id", value: "user-000001"})
	r := roundTrip(t, codec{}, in)
	if string(r.Audio.Data[:4]) != "RIFF" || len(r.Keywords) != 2 || r.Keywords[1].Text != "地名" || r.User != "user-000001" ||
		string(r.Extra.Of(Name)["request_id"]) != `"req-000001"` || r.Stream != neutral.FramingNone {
		t.Errorf("%+v", r)
	}
	out, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	parts, err := form.Scan(nil, out.Headers.Get("Content-Type"), out.Body.Flat(), transcribeForm)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range parts {
		names = append(names, string(p.Name)+"="+string(p.Value))
	}
	want := "file_base64=UklGRiQA model=glm-asr-2512 hotwords=人名 hotwords=地名 stream=false user_id=user-000001 request_id=\"req-000001\""
	if got := strings.Join(names, " "); strings.ReplaceAll(got, `"`, ``) != strings.ReplaceAll(want, `"`, ``) {
		t.Errorf("fields %s\nwant %s", got, want)
	}
}

// OpenRouter's JSON form reads and writes back as JSON, its audio as base64 written lazily.
func TestOpenRouterJSON(t *testing.T) {
	body := fixture(t, "openrouter_request.json")
	in := &wire.Inbound{Headers: http.Header{"Content-Type": {"application/json"}}, Body: body}
	r := roundTrip(t, codec{}, in)
	if string(r.Audio.Data[:4]) != "RIFF" || r.Languages[0] != "en" || r.Model != "openai/whisper-large-v3" {
		t.Errorf("%+v", r)
	}
	out, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if !jsonEqual(t, body, out.Body.Flat()) || out.Headers.Get("Content-Type") != "application/json" {
		t.Errorf("written back as %s", out.Body.Flat())
	}
	if p, err := (codec{}).Peek(in); err != nil || p.Model != "openai/whisper-large-v3" || p.Stream {
		t.Errorf("peek %+v %v", p, err)
	}
	// keyterms and diarize, as the spec names them
	in = &wire.Inbound{Headers: http.Header{"Content-Type": {"application/json"}},
		Body: []byte(`{"model":"m","input_audio":{"url":"https://example.com/meeting.mp3","format":"mp3"},"response_format":"verbose_json","keyterms":["OpenRouter","Scribe"],"diarize":true,"session_id":"s"}`)}
	r = roundTrip(t, codec{}, in)
	out, _ = codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if !jsonEqual(t, in.Body, out.Body.Flat()) {
		t.Errorf("written back as %s", out.Body.Flat())
	}
}

// The dialect's rules.
func TestCheckRules(t *testing.T) {
	two := 2
	w := 3
	r := &neutral.TranscriptionRequest{Task: neutral.TaskTranslate, Target: "fr", Input: neutral.AudioFormat{Codec: "pcm"},
		Keywords: []neutral.Keyword{{Text: "a", Weight: &w}}, Timestamps: []string{"word", "char"}, Format: "text",
		Speakers: &neutral.SpeakerHints{Count: &two}, Stream: neutral.FramingRaw, Deferred: true}
	want := []string{"task operation_unrepresentable", "target field_unrepresentable", "input field_unrepresentable", "audio field_required",
		"keywords[0].weight field_unrepresentable", "timestamps[1] value_unrepresentable", "format timestamps_need_format",
		"speakers.count field_unrepresentable", "stream stream_unsupported", "deferred field_unrepresentable"}
	for range 10 {
		if got := check(codec{}, r); !reflect.DeepEqual(got, want) {
			t.Fatalf("\n%v\nwant\n%v", got, want)
		}
	}
	got := check(codec{translate: true}, &neutral.TranscriptionRequest{Audio: neutral.Media{URL: "https://x/a.mp3"}, Languages: []string{"de"}, Stream: neutral.FramingEvents})
	want = []string{"task operation_unrepresentable", "audio media_source_unrepresentable", "languages field_unrepresentable", "stream stream_unsupported"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("translations\n%v\nwant\n%v", got, want)
	}
}

// A clean request checks without allocating.
func TestCheckAllocations(t *testing.T) {
	r := &neutral.TranscriptionRequest{Model: "m", Audio: neutral.Media{Data: []byte("x"), MIMEType: "audio/wav"}, Languages: []string{"en"},
		Format: "json", Timestamps: []string{"word"}, Stream: neutral.FramingEvents}
	n := testing.AllocsPerRun(20, func() {
		var d wire.Diagnosis
		codec{}.CheckRequest(r, wire.EncodeOptions{}, &d)
	})
	if n > 0 {
		t.Errorf("%v allocations", n)
	}
}

// The documented answers read as what they say and write back as the same JSON.
func TestDocumentedResponses(t *testing.T) {
	for _, c := range []struct {
		c    codec
		name string
	}{{codec{}, "response_json.json"}, {codec{}, "response_diarized.json"}, {codec{}, "response_logprobs.json"},
		{codec{}, "response_verbose_segments.json"}, {codec{}, "response_verbose_words.json"}, {codec{}, "zhipu_response.json"},
		{codec{}, "openrouter_response.json"}, {codec{translate: true}, "translation_response.json"}} {
		body := fixture(t, c.name)
		r, err := c.c.DecodeResponse(wire.JSONResponse(body))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var d wire.Diagnosis
		w, err := c.c.EncodeResponse(r, wire.ResponseOptions{Diag: &d})
		if err != nil {
			t.Fatal(err)
		}
		if !jsonEqual(t, body, w.Body) {
			t.Errorf("%s written back as %s", c.name, w.Body)
		}
		if len(d.Issues) > 0 {
			t.Errorf("%s: losses %+v", c.name, d.Issues)
		}
	}
	r, _ := codec{}.DecodeResponse(wire.JSONResponse(fixture(t, "response_diarized.json")))
	if string(*r.Seconds) != "27.4" || string(r.Usage.Units[UnitAudioIn]) != "27" || r.Usage.Reported != 0 || len(r.Segments) != 3 ||
		r.Segments[1].Speaker != "A" || r.Segments[1].ID != "seg_002" || r.Segments[1].End != 11.8 {
		t.Errorf("diarized %+v", r)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(fixture(t, "response_json.json")))
	if u := r.Usage; u.InputTokens != 14 || u.OutputTokens != 45 || u.InputByModality["audio"] != 14 || u.Reported != neutral.UsageInputTokens|neutral.UsageOutputTokens || u.Extra != nil {
		t.Errorf("usage %+v", u)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(fixture(t, "response_verbose_words.json")))
	if r.Languages[0] != "english" || r.Words[0].Text != "Hello" || r.Words[0].End != 0.5 {
		t.Errorf("verbose %+v", r)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(fixture(t, "openrouter_response.json")))
	if u := r.Usage; string(u.Units[UnitAudioIn]) != "9.2" || u.Cost.Amount != "0.000508" || u.Cost.Currency != "USD" || u.InputTokens != 83 {
		t.Errorf("openrouter usage %+v", u)
	}
	r, _ = codec{}.DecodeResponse(wire.JSONResponse(fixture(t, "zhipu_response.json")))
	if r.Model != "<string>" || r.Text != "<string>" {
		t.Errorf("zhipu %+v", r)
	}
	// a text answer is its body
	h := http.Header{"Content-Type": {"text/plain; charset=utf-8"}}
	r, err := codec{}.DecodeResponse(&wire.Response{Status: 200, Headers: h, Body: []byte("1\n00:00:00,000 --> 00:00:01,000\nHi\n")})
	if err != nil || !strings.HasPrefix(r.Text, "1\n") {
		t.Fatalf("%+v %v", r, err)
	}
	if w, _ := (codec{}).EncodeResponse(r, wire.ResponseOptions{}); string(w.Body) != r.Text || !strings.HasPrefix(w.Headers.Get("Content-Type"), "text/plain") {
		t.Errorf("text answer written as %q", w.Body)
	}
}

func events(t *testing.T, c transcriber, body []byte, ctx wire.StreamContext) []neutral.TranscriptionEvent {
	t.Helper()
	dec := c.NewEventDecoder(bytes.NewReader(body), ctx)
	var out []neutral.TranscriptionEvent
	for {
		e, err := dec.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
}

// The documented stream: a start naming the text channel, the deltas, the done event with the text and
// usage; written back byte for byte.
func TestDocumentedStream(t *testing.T) {
	body := fixture(t, "stream_openai.sse")
	evs := events(t, transcriber{}, body, wire.StreamContext{Request: &neutral.TranscriptionRequest{Model: "gpt-transcribe"}})
	if evs[0].Type != neutral.TranscriptStart || evs[0].TextSource != neutral.TextFromText || evs[0].Model != "gpt-transcribe" {
		t.Errorf("start %+v", evs[0])
	}
	var acc neutral.TranscriptionAccumulator
	for _, e := range evs {
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	resp, _ := acc.Response()
	if !strings.HasPrefix(resp.Text, "I see skies of blue") || resp.Usage.InputTokens != 14 || resp.Languages[0] != "en" {
		t.Errorf("accumulated %+v", resp)
	}
	var out bytes.Buffer
	enc := transcriber{}.NewEventEncoder(&out, wire.ResponseOptions{}, wire.Events)
	for _, e := range evs {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if out.String() != string(body) {
		t.Errorf("written back as\n%s\nwant\n%s", out.String(), body)
	}
	// cut short: truncated
	cut := body[:len(body)/2]
	dec := transcriber{}.NewEventDecoder(bytes.NewReader(cut), wire.StreamContext{})
	var err error
	for err == nil {
		_, err = dec.Next()
	}
	if !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("a stream cut short: %v", err)
	}
}

// Zhipu's stream: the model from its events, a done event stating no text (the fold is the transcript),
// then [DONE].
func TestZhipuStream(t *testing.T) {
	evs := events(t, transcriber{}, fixture(t, "zhipu_stream.sse"), wire.StreamContext{})
	if len(evs) != 3 || evs[0].Model != "glm-asr-2512" || evs[1].Text != "<string>" || evs[2].Type != neutral.TranscriptEnd || evs[2].Response != nil {
		t.Fatalf("%+v", evs)
	}
	var acc neutral.TranscriptionAccumulator
	for _, e := range evs {
		acc.Add(e)
	}
	if r, _ := acc.Response(); r.Text != "<string>" {
		t.Errorf("text %q", r.Text)
	}
	// a [DONE] with no done event before it ends the stream too
	evs = events(t, transcriber{}, []byte("data: {\"type\":\"transcript.text.delta\",\"delta\":\"a\"}\n\ndata: [DONE]\n\n"), wire.StreamContext{})
	if len(evs) != 3 || evs[2].Type != neutral.TranscriptEnd {
		t.Errorf("%+v", evs)
	}
}

// Diarized deltas name their segment; segment events are final annotations, written back as such.
func TestSegments(t *testing.T) {
	body := "data: {\"type\":\"transcript.text.delta\",\"delta\":\"Hi\",\"segment_id\":\"seg_002\"}\n\n" +
		"data: {\"type\":\"transcript.text.segment\",\"id\":\"seg_002\",\"start\":5.2,\"end\":12.8,\"text\":\"Hi, I need help with diarization.\",\"speaker\":\"A\"}\n\n" +
		"data: {\"type\":\"transcript.text.done\",\"text\":\"Hi\"}\n\n"
	evs := events(t, transcriber{}, []byte(body), wire.StreamContext{})
	if evs[1].Segment.ID != "seg_002" || evs[2].Segment.Speaker != "A" || !evs[2].Segment.Final || evs[2].Segment.Start != 5.2 {
		t.Fatalf("%+v %+v", evs[1], evs[2])
	}
	var out bytes.Buffer
	enc := transcriber{}.NewEventEncoder(&out, wire.ResponseOptions{}, wire.Events)
	for _, e := range evs {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	enc.Close()
	if out.String() != body {
		t.Errorf("written back as\n%s\nwant\n%s", out.String(), body)
	}
	// duration usage has no place in the done event: refused unless allowed
	var refused *wire.Refused
	enc = transcriber{}.NewEventEncoder(io.Discard, wire.ResponseOptions{}, wire.Events)
	enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, TextSource: neutral.TextFromText})
	err := enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Response: &neutral.TranscriptionResponse{Text: "x",
		Usage: &neutral.Usage{Units: map[string]neutral.Decimal{UnitAudioIn: "3"}}}})
	if !errors.As(err, &refused) {
		t.Errorf("duration usage written: %v", err)
	}
}

// The passthrough's facts: delta text spans, the done event's final usage, the model a Zhipu event names;
// usage members added to a JSON answer, a text answer passed as it came.
func TestPassthrough(t *testing.T) {
	r := transcriber{}.NewRawReader(bytes.NewReader(fixture(t, "stream_openai.sse")), wire.Buffers{}, wire.StreamContext{})
	var texts []string
	var final *neutral.Usage
	for {
		ev, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var sc wire.Scan
		if err := (transcriber{}).ScanEvent(ev, nil, &sc); err != nil {
			t.Fatal(err)
		}
		for _, sp := range sc.TextSpans() {
			texts = append(texts, string(ev.Data[sp.Start:sp.End]))
		}
		if sc.FinalUsage {
			final = sc.Usage
			if !sc.Terminal || string(ev.Data[sc.UsageAt.Start:sc.UsageAt.End])[0] != '{' {
				t.Errorf("done facts %+v", sc)
			}
		}
	}
	if strings.Join(texts, "") != "I see skies of blue and clouds of white, the bright blessed days, the dark sacred nights, and I think to myself, what a wonderful world." {
		t.Errorf("texts %q", texts)
	}
	if final == nil || final.InputTokens != 14 {
		t.Errorf("final usage %+v", final)
	}
	var sc wire.Scan
	ev := wire.RawEvent{Data: []byte(`{"id":"x","created":1,"model":"glm-asr-2512","type":"transcript.text.delta","delta":"a"}`)}
	transcriber{}.ScanEvent(ev, nil, &sc)
	if string(ev.Data[sc.ModelAt.Start:sc.ModelAt.End]) != "glm-asr-2512" {
		t.Errorf("model %+v", sc.ModelAt)
	}
	body := fixture(t, "response_json.json")
	out, err := codec{}.PatchBody(nil, body, &patch.Patch{}, []patch.Member{{Name: "cost", Value: json.RawMessage("1")}})
	if err != nil || !bytes.Contains(out, []byte(`"cost":1`)) {
		t.Errorf("patched %s %v", out, err)
	}
	if s, err := (codec{}).ScanBody(body); err != nil || s.Usage == nil || s.Usage.InputTokens != 14 {
		t.Errorf("scan %+v %v", s, err)
	}
	if out, err := (codec{}).PatchBody(nil, []byte("plain"), &patch.Patch{}, nil); err != nil || string(out) != "plain" {
		t.Errorf("text answer %q %v", out, err)
	}
}

// OpenAI's form has no diarization field: Diarize true with no format (or another than json) asks for
// json, which is diarized_json; Diarize false is what any other response_format gives, noted. OpenRouter's
// diarize member carries either.
func TestCheckDiarize(t *testing.T) {
	no, yes := false, true
	audio := neutral.Media{Data: []byte("x"), MIMEType: "audio/wav"}
	d := &wire.Diagnosis{}
	r := &neutral.TranscriptionRequest{Audio: audio, Diarize: &yes}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || d.Issues[0].Path != "diarize" || d.Issues[0].Code != "field_conflict" {
		t.Fatalf("issues: %v", d.Issues)
	}
	fixed, err := wire.ApplyEdits(r, wire.EditsOf(wire.FirstChoice(d.Issues)))
	if err != nil {
		t.Fatal(err)
	}
	w, err := codec{}.EncodeRequest(fixed, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	back, err := codec{}.DecodeRequest(w.Inbound())
	if err != nil || back.Format != "json" || back.Diarize == nil || !*back.Diarize {
		t.Errorf("read back %+v %v", back, err)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Audio: audio, Diarize: &no}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 0 || len(d.Notes) != 1 || d.Notes[0].Path != "diarize" || d.Notes[0].Code != "as_asked" {
		t.Errorf("issues %v notes %v", d.Issues, d.Notes)
	}
	x := neutral.Extra{}
	x.Set(Name, "@"+markDiarize, []byte(`"field"`))
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Audio: audio, Diarize: &no, Extra: x}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 0 || len(d.Notes) != 0 {
		t.Errorf("diarize field: issues %v notes %v", d.Issues, d.Notes)
	}
}
