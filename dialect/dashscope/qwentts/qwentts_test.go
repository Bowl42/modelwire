package qwentts

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples, from https://www.alibabacloud.com/help/en/model-studio/qwen-tts-api: request.json is the
// non-streaming curl body; response.json the Qwen3-TTS-Flash response object. stream.txt frames that
// object as the DashScope stream frames events, as the page describes the stream ("streaming and
// non-streaming formats are identical"; intermediate chunks carry base64 audio and no url): its first
// event is the object with finish_reason "null", four bytes of audio and no url (a minimal edit), its
// second the object as shown.

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequest(t *testing.T) {
	body := read(t, "request.json")
	r, err := theCodec.DecodeRequest(&wire.Inbound{Path: Path, Body: body, Headers: http.Header{"X-Dashscope-Sse": {"enable"}}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Language != "en" || r.Voice.Ref.ID != "Cherry" || r.Stream != neutral.FramingEvents {
		t.Fatalf("%+v", r)
	}
	w, d := dialecttest.Encode(t, theCodec, r, wire.EncodeOptions{})
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
	if w.Headers.Get("X-Dashscope-Sse") != "enable" {
		t.Error("no SSE header")
	}
	r2, _ := theCodec.DecodeRequest(&wire.Inbound{Path: Path, Body: []byte(`{"model":"qwen3-tts-flash","input":{"text":"x","voice":"Cherry","language_type":"Auto"}}`)})
	if r2.Language != "" || string(r2.Extra[Name]["input"]) != `{"language_type":"Auto"}` {
		t.Errorf("%+v", r2)
	}
	d = &wire.Diagnosis{}
	speed := 1.2
	theCodec.CheckRequest(&neutral.SpeechRequest{Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "Cherry"}}, Language: "nl", Speed: &speed,
		Output: neutral.AudioFormat{Container: "wav"}}, wire.EncodeOptions{}, d)
	for _, p := range []string{"language", "speed", "output"} {
		if !dialecttest.Has(d, p, "") {
			t.Errorf("no issue at %s: %v", p, d.Issues)
		}
	}
	clean := &neutral.SpeechRequest{Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "Cherry"}}, Language: "zh"}
	if n := testing.AllocsPerRun(100, func() { theCodec.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean check allocates %v times", n)
	}
}

func TestResponse(t *testing.T) {
	body := read(t, "response.json")
	r, err := theCodec.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Audio.URL == "" || r.Usage.Units["text_in_characters"] != "195" || !r.Usage.Reported.Has(neutral.UsageInputTokens|neutral.UsageOutputTokens) {
		t.Fatalf("%+v", r)
	}
	d := &wire.Diagnosis{}
	w, err := theCodec.EncodeResponse(r, wire.ResponseOptions{Diag: d})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "response", body, w.Body)
	if len(d.Issues) > 0 {
		t.Error(d.Issues)
	}
	sc, err := theCodec.ScanBody(body)
	if err != nil || sc.Usage == nil || sc.Usage.Units["text_in_characters"] != "195" {
		t.Errorf("%+v %v", sc, err)
	}
}

func TestStream(t *testing.T) {
	stream := read(t, "stream.txt")
	one := 24000
	m := &catalog.Model{Audio: &catalog.Audio{OutputFormats: []catalog.AudioFormatEntry{{Value: "pcm", Format: "pcm_s16le", SampleRate: &one}}}}
	d := theCodec.NewEventDecoder(bytes.NewReader(stream), wire.StreamContext{Model: m})
	var types []string
	var audio []byte
	var start *neutral.AudioFormat
	for {
		e, err := d.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, string(e.Type))
		audio = append(audio, e.Audio...)
		if e.Type == neutral.SpeechStart {
			start = e.Format
		}
	}
	if got := strings.Join(types, " "); got != "start audio usage end" {
		t.Fatalf("events %s", got)
	}
	if !bytes.Equal(audio, []byte{0, 1, 2, 3}) || start.Codec != "pcm" || *start.SampleRate != 24000 {
		t.Errorf("%v %+v", audio, start)
	}
	var buf bytes.Buffer
	enc := theCodec.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	_ = enc.Write(neutral.SpeechEvent{Type: neutral.SpeechStart})
	if err := enc.Write(neutral.SpeechEvent{Type: neutral.SpeechTiming, Words: []neutral.Word{{Text: "a"}}}); err == nil {
		t.Error("timings written")
	}
}

// Delivery has no request field: data in a whole answer is unrepresentable (it gives a URL); data in a
// stream, and a URL either way, are what the API answers, noted.
func TestDeliver(t *testing.T) {
	for _, tc := range []struct {
		deliver neutral.Delivery
		stream  neutral.StreamFraming
		issue   bool
	}{
		{neutral.DeliverData, neutral.FramingNone, true},
		{neutral.DeliverData, neutral.FramingEvents, false},
		{neutral.DeliverURL, neutral.FramingNone, false},
		{neutral.DeliverURL, neutral.FramingEvents, false},
	} {
		r := &neutral.SpeechRequest{Model: "m", Text: "hi", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}}, Deliver: tc.deliver, Stream: tc.stream}
		d := &wire.Diagnosis{}
		theCodec.CheckRequest(r, wire.EncodeOptions{}, d)
		noted := len(d.Notes) == 1 && d.Notes[0].Path == "deliver" && d.Notes[0].Code == "as_asked"
		if got := dialecttest.Has(d, "deliver", "field_unrepresentable"); got != tc.issue || noted == tc.issue || len(d.Issues) > 1 {
			t.Errorf("%s %s: issues %v notes %v", tc.deliver, tc.stream, d.Issues, d.Notes)
		}
	}
}
