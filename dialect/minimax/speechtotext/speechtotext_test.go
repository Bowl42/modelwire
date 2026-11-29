package speechtotext

// Fixtures are the examples of https://platform.minimax.io/docs/api-reference/speech-to-text (read
// 2026-11-20): the json and verbose_json answers, the srt body, the stream of the stream parameter's
// description, the 400 error. The page shows no request body (a multipart upload): requests are built
// in the tests with the form encoder, from the fields its schema documents.

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/form"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

func read(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var audio = []byte("RIFF\x24\x00\x00\x00WAVEfmt ")

// upload is a request built with the form encoder: fields as name, value pairs.
func upload(t testing.TB, lang string, fields ...string) *wire.Inbound {
	t.Helper()
	var f form.Form
	f.Add("model", "asr-1.0")
	f.AddFile("file", "dir/speech.wav", "audio/wav", audio)
	for i := 0; i+1 < len(fields); i += 2 {
		f.Add(fields[i], fields[i+1])
	}
	b, ct, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{wire.HeaderContentType: {ct}}
	if lang != "" {
		h.Set(LanguageHeader, lang)
	}
	return &wire.Inbound{Method: "POST", Path: Path, Headers: h, Body: b.Flat()}
}

func TestRequests(t *testing.T) {
	for _, c := range []struct {
		fields []string
		check  func(r *neutral.TranscriptionRequest) bool
	}{
		{nil, func(r *neutral.TranscriptionRequest) bool {
			return r.Format == "" && r.Diarize == nil && r.Timestamps == nil
		}},
		{[]string{"response_format", "json", "stream", "true"}, func(r *neutral.TranscriptionRequest) bool {
			return r.Format == "json" && r.Stream == neutral.FramingEvents && r.Diarize == nil
		}},
		{[]string{"response_format", "verbose_json"}, func(r *neutral.TranscriptionRequest) bool {
			return r.Format == "json" && *r.Diarize && strings.Join(r.Timestamps, ",") == "segment"
		}},
		{[]string{"response_format", "verbose_json", "timestamp_level", "word"}, func(r *neutral.TranscriptionRequest) bool {
			return r.Format == "json" && *r.Diarize && strings.Join(r.Timestamps, ",") == "word"
		}},
		{[]string{"response_format", "srt", "timestamp_level", "sentence"}, func(r *neutral.TranscriptionRequest) bool {
			return r.Format == "srt" && *r.Diarize && r.Timestamps == nil && string(r.Extra.Of(Name)["timestamp_level"]) == `"sentence"`
		}},
		{[]string{"response_format", "vtt", "timestamp_level", "word"}, func(r *neutral.TranscriptionRequest) bool {
			return r.Format == "vtt" && strings.Join(r.Timestamps, ",") == "word"
		}},
		{[]string{"response_format", "json", "timestamp_level", ""}, func(r *neutral.TranscriptionRequest) bool {
			return r.Format == "json" && r.Extra.Of(Name)["timestamp_level"] != nil
		}},
	} {
		in := upload(t, "en", c.fields...)
		r, err := codec{}.DecodeRequest(in)
		if err != nil {
			t.Fatal(c.fields, err)
		}
		if !c.check(r) || r.Model != "asr-1.0" || !bytes.Equal(r.Audio.Data, audio) || r.Audio.Filename != "speech.wav" ||
			r.Audio.MIMEType != "audio/wav" || strings.Join(r.Languages, ",") != "en" {
			t.Errorf("%v: %+v", c.fields, r)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) > 0 {
			t.Fatal(c.fields, d.Issues)
		}
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		back, err := codec{}.DecodeRequest(out.Inbound())
		if err != nil || !c.check(back) || back.Languages[0] != "en" || out.Headers.Get("Language") != "en" {
			t.Errorf("%v: %+v %v", c.fields, back, err)
		}
		if strings.Count(string(out.Body.Flat()), "Content-Disposition") != len(c.fields)/2+2 {
			t.Error(c.fields, string(out.Body.Flat()))
		}
	}
	p, err := codec{}.Peek(upload(t, "", "stream", "true"))
	if err != nil || p.Model != "asr-1.0" || !p.Stream {
		t.Error(p, err)
	}
	if _, err := (codec{}).DecodeRequest(upload(t, "", "model", "asr-1.0")); err == nil {
		t.Error("a model given twice decoded")
	}
	if _, err := (codec{}).DecodeRequest(upload(t, "", "stream", "yes")); err == nil {
		t.Error("a stream that is not a boolean decoded")
	}
}

func TestCheck(t *testing.T) {
	no := false
	r := &neutral.TranscriptionRequest{Audio: neutral.Media{URL: "https://example.com/a.wav"}, Task: neutral.TaskTranslate,
		Languages: []string{"en", "zh"}, Format: "text", Timestamps: []string{"phoneme"}, Diarize: &no, Prompt: "x",
		Stream: neutral.FramingEvents}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"audio", "media_source_unrepresentable"}, {"task", "operation_unrepresentable"},
		{"languages", "field_unrepresentable"}, {"format", "value_unrepresentable"}, {"timestamps", "field_unrepresentable"},
		{"diarize", "field_unrepresentable"}, {"stream", "field_conflict"}, {"prompt", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Error(want, d.Issues)
		}
	}
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, _ := cat.Model("asr-1.0")
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	r, _ = codec{}.DecodeRequest(upload(t, "xx"))
	d = &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, wire.EncodeOptions{Model: v}, d)
	if !dialecttest.Has(d, "languages", "value_unsupported") {
		t.Error(d.Issues)
	}
}

func TestResponses(t *testing.T) {
	for _, name := range []string{"response_json.json", "response_verbose.json"} {
		body := read(t, name)
		r, err := SpeechToText.DecodeResponse(http.Header{"Content-Type": {"application/json"}}, body)
		if err != nil {
			t.Fatal(err)
		}
		if r.Usage.Units["audio_in_duration"] != *r.Seconds || r.Usage.Raw != nil {
			t.Error(r.Usage)
		}
		out, losses, err := SpeechToText.EncodeResponse(http.Header{}, r)
		if err != nil || len(losses) > 0 {
			t.Fatal(err, losses)
		}
		jsontest.Same(t, name, body, out)
	}
	r, _ := SpeechToText.DecodeResponse(http.Header{"Content-Type": {"application/json"}}, read(t, "response_verbose.json"))
	if *r.Seconds != "12.744" || len(r.Segments) != 2 || r.Segments[1].ID != "1" || r.Segments[1].Speaker != "S2" || r.Segments[1].Start != 2 ||
		!r.Segments[0].Final || r.Text != "Hello everyone. Let me check the question." {
		t.Errorf("%+v", r)
	}
	srt := read(t, "response.srt")
	r, err := SpeechToText.DecodeResponse(http.Header{"Content-Type": {"text/plain; charset=utf-8"}}, srt)
	if err != nil || r.Text != string(srt) {
		t.Fatal(r, err)
	}
	h := http.Header{}
	out, _, err := SpeechToText.EncodeResponse(h, r)
	if err != nil || !bytes.Equal(out, srt) || h.Get("Content-Type") != "text/plain" {
		t.Error(err, string(out), h)
	}
	e := codec{}.DecodeError(&wire.Response{Status: 400, Headers: http.Header{}, Body: read(t, "error_400.json")})
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "2013" || e.Type != "bad_request_error" {
		t.Errorf("%+v", e)
	}
	w := codec{}.EncodeError(e)
	jsontest.Same(t, "error", read(t, "error_400.json"), w.Body)
	if w.Status != 400 {
		t.Error(w.Status)
	}
}

func sseResponse(b []byte) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(bytes.NewReader(b))}
}

func events(t *testing.T, b []byte) ([]neutral.TranscriptionEvent, error) {
	t.Helper()
	s := SpeechToText.ReadStream(sseResponse(b), dialect.ForRequest(&neutral.TranscriptionRequest{Model: "asr-1.0"}))
	var out []neutral.TranscriptionEvent
	for s.Next() {
		out = append(out, s.Event())
	}
	return out, s.Err()
}

func TestStream(t *testing.T) {
	es, err := events(t, read(t, "stream.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range es {
		types = append(types, string(e.Type))
	}
	if strings.Join(types, ",") != "start,delta,delta,end" || es[0].Model != "asr-1.0" || es[0].TextSource != neutral.TextFromText {
		t.Fatal(types, es[0])
	}
	var acc neutral.TranscriptionAccumulator
	for _, e := range es {
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	r, _ := acc.Response()
	if r.Text != "Hello everyone" || r.Usage.Units["audio_in_duration"] != "26.325" {
		t.Fatalf("%+v", r)
	}
	all := read(t, "stream.txt")
	if _, err := events(t, all[:bytes.LastIndex(all, []byte("data:"))]); !errors.Is(err, wire.ErrTruncated) {
		t.Error(err)
	}
	// written back as it came
	var buf bytes.Buffer
	w := SpeechToText.NewStreamWriter(&buf, wire.Events)
	for _, e := range es {
		if err := w.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	jsontest.SameEvents(t, all, buf.Bytes())
	// what the stream has no place for
	w = SpeechToText.NewStreamWriter(&buf, wire.Events)
	_ = w.Write(es[0])
	if err := w.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptLanguage, Languages: []string{"en"}}); err == nil {
		t.Error("a language written")
	}
	w = SpeechToText.NewStreamWriter(&buf, wire.Events)
	_ = w.Write(es[0])
	if err := w.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptSegment, Segment: &neutral.Segment{ID: "s0", Text: "a", Final: true}}); err == nil {
		t.Error("a segment written")
	}
}

func TestPassthrough(t *testing.T) {
	all := read(t, "stream.txt")
	s := SpeechToText.ReadRaw(sseResponse(all))
	var texts []string
	for s.Next() {
		f := s.Facts()
		for _, sp := range f.TextSpans() {
			texts = append(texts, string(s.Event().Data[sp.Start:sp.End]))
		}
		if f.Terminal && !f.FinalUsage {
			t.Error(f)
		}
	}
	if s.Err() != nil || strings.Join(texts, "|") != "Hello| everyone" || s.Usage().Units["audio_in_duration"] != "26.325" {
		t.Fatal(s.Err(), texts, s.Usage())
	}
	rr, err := SpeechToText.ScanResponse(read(t, "response_verbose.json"))
	if err != nil || rr.Usage().Units["audio_in_duration"] != "12.744" {
		t.Fatal(err, rr)
	}
	if err := rr.AddUsage(patch.Member{Name: "x", Value: []byte("1")}); err == nil {
		t.Error("a usage member added")
	}
	if rr, err := SpeechToText.ScanResponse(read(t, "response.srt")); err != nil || rr.Usage().Units != nil {
		t.Error(err)
	}
}

func TestFieldPaths(t *testing.T) {
	ps := codec{}.FieldPaths()
	if v, ok := ps[0].Value("json", nil); !ok || v != "json" {
		t.Error(v, ok)
	}
	if _, ok := ps[0].Value("verbose_json", nil); ok {
		t.Error("verbose_json read as one format")
	}
}

// timestamp_level word gives words (characters for Chinese) in place of segments: segment timings beside
// word timings are reported, character timings (asked as word) noted.
func TestCheckLevels(t *testing.T) {
	for _, tc := range []struct {
		ts            []string
		issues, notes []string
	}{
		{[]string{"segment"}, nil, nil},
		{[]string{"word"}, nil, nil},
		{[]string{"word", "segment"}, []string{"timestamps[1]"}, nil},
		{[]string{"segment", "character"}, []string{"timestamps[0]"}, []string{"timestamps[1]"}},
		{[]string{"word", "character"}, nil, []string{"timestamps[1]"}},
	} {
		r := &neutral.TranscriptionRequest{Audio: neutral.Media{Data: []byte("RIFF")}, Format: "json", Timestamps: tc.ts}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		var is, ns []string
		for _, x := range d.Issues {
			is = append(is, x.Path)
		}
		for _, x := range d.Notes {
			ns = append(ns, x.Path)
		}
		if !slices.Equal(is, tc.issues) || !slices.Equal(ns, tc.notes) {
			t.Errorf("%v: issues %v notes %v", tc.ts, d.Issues, d.Notes)
		}
	}
}
