package speechsynthesizer

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples: request.json and response.json are the request and non-streaming answer of
// https://help.aliyun.com/en/model-studio/qwen-audio-tts-http-api; stream.txt holds that page's
// streaming intermediate (sentence-begin) and final results framed as the DashScope stream frames
// them (id, event, :HTTP_STATUS), with two events added between them by minimal edits of the
// intermediate one: a sentence-synthesis event carrying four bytes of base64 audio, and a sentence-end
// event carrying one word (the page lists the words' fields but shows no word).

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
	r, err := theCodec.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Text == "" || r.Voice.Ref.ID != "longanhuan_v3.6" || r.Output.Container != "wav" || *r.Output.SampleRate != 24000 {
		t.Fatalf("%+v", r)
	}
	w, d := dialecttest.Encode(t, theCodec, r, wire.EncodeOptions{})
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
	again, err := theCodec.DecodeRequest(w.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	w2, _ := theCodec.EncodeRequest(again, wire.EncodeOptions{})
	if !bytes.Equal(w.Body.Flat(), w2.Body.Flat()) {
		t.Errorf("round trip not byte-equal:\n%s\n%s", w.Body.Flat(), w2.Body.Flat())
	}
	if w.Headers.Get("X-Dashscope-Sse") != "" {
		t.Error("a whole answer asked with SSE")
	}

	// stream, extra fields, numbers kept as written
	in := []byte(`{"model":"cosyvoice-v3-plus","input":{"text":"x","voice":"longanyang","rate":1.0,"volume":60,"word_timestamp_enabled":true,"language_hints":["en"],"enable_ssml":false}}`)
	r, err = theCodec.DecodeRequest(&wire.Inbound{Path: Path, Body: in, Headers: http.Header{"X-Dashscope-Sse": {"enable"}}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Stream != neutral.FramingEvents || r.Language != "en" || len(r.Timestamps) != 1 || *r.Speed != 1 {
		t.Fatalf("%+v", r)
	}
	w, err = theCodec.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "stream request", in, w.Body.Flat())
	if !strings.Contains(string(w.Body.Flat()), `"rate":1.0`) || w.Headers.Get("X-Dashscope-Sse") != "enable" {
		t.Errorf("%s %v", w.Body.Flat(), w.Headers)
	}
	p, err := theCodec.Peek(w.Inbound())
	if err != nil || p.Model != "cosyvoice-v3-plus" || !p.Stream {
		t.Errorf("%+v %v", p, err)
	}

	if _, err := theCodec.DecodeRequest(&wire.Inbound{Path: Path, Body: []byte(`{"model":"a","model":"b","input":{}}`)}); err == nil {
		t.Error("model named twice decoded")
	}
}

func TestCheck(t *testing.T) {
	br := 64000
	r := &neutral.SpeechRequest{Model: "cosyvoice-v2", Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}},
		Output: neutral.AudioFormat{Codec: "opus", Bitrate: &br}, Stream: neutral.FramingEvents, Timestamps: []string{"word"}}
	d := &wire.Diagnosis{}
	theCodec.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	w, err := theCodec.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "opus", []byte(`{"model":"cosyvoice-v2","input":{"text":"x","voice":"v","format":"opus","bit_rate":64,"word_timestamp_enabled":true}}`), w.Body.Flat())
	if n := testing.AllocsPerRun(100, func() { theCodec.CheckRequest(r, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean check allocates %v times", n)
	}

	bad := &neutral.SpeechRequest{Voice: &neutral.Voice{Reference: &neutral.Media{URL: "u"}}, Output: neutral.AudioFormat{Container: "ogg"},
		Timestamps: []string{"sentence"}, Stream: neutral.FramingRaw, Deliver: neutral.DeliverData, Turns: []neutral.SpeechTurn{{Text: "a"}}}
	d = &wire.Diagnosis{}
	theCodec.CheckRequest(bad, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"text", "field_required"}, {"turns", "field_unrepresentable"}, {"voice.reference", "input_unrepresentable"},
		{"output", "output_format_unrepresentable"}, {"timestamps", "field_unrepresentable"}, {"stream", "stream_unsupported"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
}

func TestResponse(t *testing.T) {
	body := read(t, "response.json")
	r, err := theCodec.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.SplitN(r.Audio.URL, "?", 2)[0], ".wav") || r.Audio.Data != nil || r.Usage.Units["text_in_characters"] != "15" {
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
	if _, err := theCodec.DecodeResponse(&wire.Response{Status: 200, Body: body[:len(body)/2]}); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("a cut answer: %v", err)
	}

	// audio bodies: the format from the request, the rest from the body
	sr := 24000
	ctx := wire.StreamContext{Request: &neutral.SpeechRequest{Output: neutral.AudioFormat{Container: "wav", SampleRate: &sr}}}
	ab := theCodec.NewAudioBodyReader(bytes.NewReader(body), ctx, wire.BodyLimits{})
	f, _ := ab.Format()
	if f.Container != "wav" || *f.SampleRate != 24000 {
		t.Errorf("%+v", f)
	}
	if n, err := io.Copy(io.Discard, ab); n != 0 || err != nil {
		t.Errorf("%d %v", n, err)
	}
	rest, err := ab.Response()
	if err != nil || rest.Audio.URL == "" {
		t.Errorf("%+v %v", rest, err)
	}
	ab = theCodec.NewAudioBodyReader(bytes.NewReader(body), ctx, wire.BodyLimits{Rest: 10})
	if _, err := ab.Response(); !errors.Is(err, wire.ErrBodyTooLarge) {
		t.Errorf("past the bound: %v", err)
	}
}

func events(t *testing.T, stream []byte, ctx wire.StreamContext) []neutral.SpeechEvent {
	t.Helper()
	d := theCodec.NewEventDecoder(bytes.NewReader(stream), ctx)
	var out []neutral.SpeechEvent
	for {
		e, err := d.Next()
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
	stream := read(t, "stream.txt")
	es := events(t, stream, wire.StreamContext{Request: &neutral.SpeechRequest{}})
	var types []string
	for _, e := range es {
		types = append(types, string(e.Type))
	}
	if got := strings.Join(types, " "); got != "start usage audio timing end" {
		t.Fatalf("events %s", got)
	}
	if f := es[0].Format; f.Container != "mpeg_audio" || *f.SampleRate != 22050 {
		t.Errorf("default start format %+v", f)
	}
	if string(es[2].Audio) != "RIFF" {
		t.Errorf("audio %q", es[2].Audio)
	}
	if tm := es[3]; len(tm.Words) != 1 || tm.Words[0].End != 0.32 || tm.Sentences[0].Text != "There is a very large garden behind my house." {
		t.Errorf("timing %+v", tm)
	}
	if end := es[4]; end.Response.Audio.URL == "" || end.Usage.Units["text_in_characters"] != "15" {
		t.Errorf("end %+v", end)
	}

	// write and read back
	var buf bytes.Buffer
	enc := theCodec.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	back := events(t, buf.Bytes(), wire.StreamContext{})
	var acc, acc2 neutral.SpeechAccumulator
	for _, e := range es {
		_ = acc.Add(e)
	}
	for _, e := range back {
		_ = acc2.Add(e)
	}
	a, _ := acc.Response()
	b, _ := acc2.Response()
	if string(a.Audio.Data) != string(b.Audio.Data) || a.Audio.URL != b.Audio.URL || len(b.Words) != 1 || b.Usage.Units["text_in_characters"] != "15" {
		t.Errorf("read back %+v\nwant %+v", b, a)
	}

	// truncated
	cut := stream[:bytes.LastIndex(stream, []byte("id:4"))]
	d := theCodec.NewEventDecoder(bytes.NewReader(cut), wire.StreamContext{})
	var err error
	for err == nil {
		_, err = d.Next()
	}
	if !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("cut stream: %v", err)
	}

	// passthrough facts
	rr := theCodec.NewRawReader(bytes.NewReader(stream), wire.Buffers{}, wire.StreamContext{})
	var media, terminal int
	for {
		ev, err := rr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var sc wire.Scan
		if err := theCodec.ScanEvent(ev, nil, &sc); err != nil {
			t.Fatal(err)
		}
		if sc.MediaEncoding == "base64" {
			media++
			if string(ev.Data[sc.Media.Start:sc.Media.End]) != "UklGRg==" {
				t.Errorf("media span %q", ev.Data[sc.Media.Start:sc.Media.End])
			}
		}
		if sc.Terminal {
			terminal++
			if !sc.FinalUsage || sc.Usage.Units["text_in_characters"] != "15" {
				t.Errorf("final usage %+v", sc.Usage)
			}
		}
	}
	if media != 1 || terminal != 1 {
		t.Errorf("media %d terminal %d", media, terminal)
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
