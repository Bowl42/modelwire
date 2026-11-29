package minimaxspeech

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

// Samples, from https://help.aliyun.com/zh/model-studio/minimax-synchronous-speech-synthesis-api:
// request.json is the page's request body (non-streaming and streaming alike); response.json its
// non-streaming response, with "<hex编码的audio>" replaced by four bytes of hex (a minimal edit).
// stream.txt is the page's streaming response (the event of status 2), framed as DashScope frames a stream
// (id, event, :HTTP_STATUS), its audio replaced by the same four bytes, with two events of status 1 before
// it carrying those bytes in two chunks, without extra_info and usage (minimal edits of it, as the page's
// stream_options describes the chunks).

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
	body := read(t, "request.json")
	r, err := c.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "MiniMax/speech-2.8-hd" || r.Text == "" || r.Voice.Ref.ID != "male-qn-qingse" || *r.Speed != 1 ||
		r.Output.Codec != "mp3" || *r.Output.SampleRate != 32000 || *r.Output.Bitrate != 128000 || *r.Output.Channels != 1 {
		t.Fatalf("%+v", r)
	}
	w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
	again, err := c.DecodeRequest(w.Inbound())
	if err != nil {
		t.Fatal(err)
	}
	w2, _ := c.EncodeRequest(again, wire.EncodeOptions{})
	if !bytes.Equal(w.Body.Flat(), w2.Body.Flat()) {
		t.Errorf("round trip not byte-equal:\n%s\n%s", w.Body.Flat(), w2.Body.Flat())
	}
	if w.Headers.Get("X-Dashscope-Sse") != "" {
		t.Error("a whole answer asked with SSE")
	}

	// stream, a mix, numbers as written, output_format
	in := []byte(`{"model":"MiniMax/speech-02-turbo","input":{"text":"x","voice_setting":{"voice_id":"","speed":1.0,"vol":2},"timbre_weights":[{"voice_id":"a","weight":30},{"voice_id":"b","weight":70}],"output_format":"hex","stream_options":{"exclude_aggregated_audio":true}}}`)
	r, err = c.DecodeRequest(&wire.Inbound{Path: Path, Body: in, Headers: http.Header{"X-Dashscope-Sse": {"enable"}}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Stream != neutral.FramingEvents || len(r.Voice.Mix) != 2 || r.Voice.Mix[1].Weight != 70 || r.Deliver != neutral.DeliverData {
		t.Fatalf("%+v", r)
	}
	d = &wire.Diagnosis{}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	w, err = c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "stream request", in, w.Body.Flat())
	if !strings.Contains(string(w.Body.Flat()), `"speed":1.0`) || w.Headers.Get("X-Dashscope-Sse") != "enable" {
		t.Errorf("%s %v", w.Body.Flat(), w.Headers)
	}
	p, err := c.Peek(w.Inbound())
	if err != nil || p.Model != "MiniMax/speech-02-turbo" || !p.Stream {
		t.Errorf("%+v %v", p, err)
	}

	// a format the page does not list stays in Extra
	odd := []byte(`{"model":"m","input":{"text":"x","voice_setting":{"voice_id":"v"},"audio_setting":{"format":"opus"}}}`)
	r, err = c.DecodeRequest(&wire.Inbound{Path: Path, Body: odd})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Output.IsZero() {
		t.Fatalf("%+v", r.Output)
	}
	w, _ = c.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "odd", odd, w.Body.Flat())

	if _, err := c.DecodeRequest(&wire.Inbound{Path: Path, Body: []byte(`{"model":"a","input":{"text":"x","text":"y"}}`)}); err == nil {
		t.Error("text named twice decoded")
	}
}

func TestCheck(t *testing.T) {
	r := &neutral.SpeechRequest{Model: "MiniMax/speech-2.8-hd", Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}},
		Output: neutral.AudioFormat{Container: "flac"}, Stream: neutral.FramingEvents}
	d := &wire.Diagnosis{}
	c.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	if n := testing.AllocsPerRun(100, func() { c.CheckRequest(r, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean check allocates %v times", n)
	}
	bad := &neutral.SpeechRequest{Voice: &neutral.Voice{Reference: &neutral.Media{URL: "u"}}, Output: neutral.AudioFormat{Container: "ogg"},
		Timestamps: []string{"sentence"}, Stream: neutral.FramingRaw, Deliver: neutral.DeliverURL, Language: "en", Seed: new(int64)}
	d = &wire.Diagnosis{}
	c.CheckRequest(bad, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"text", "field_required"}, {"voice.reference", "input_unrepresentable"},
		{"output", "output_format_unrepresentable"}, {"timestamps", "field_unrepresentable"}, {"stream", "stream_unsupported"},
		{"deliver", "field_unrepresentable"}, {"language", "field_unrepresentable"}, {"seed", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
	d = &wire.Diagnosis{}
	c.CheckRequest(&neutral.SpeechRequest{Text: "x"}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "voice", "field_required") {
		t.Error(d.Issues)
	}
}

func TestResponse(t *testing.T) {
	body := read(t, "response.json")
	r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.Audio.Data, []byte{0xff, 0xfb, 0x90, 0x64}) || r.Format.Codec != "mp3" || *r.Format.SampleRate != 32000 ||
		*r.Format.Channels != 1 || *r.Format.Bitrate != 128000 || *r.Seconds != "4.536" || r.Usage.Units["text_in_characters"] != "34" {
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
	if _, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body[:len(body)/2]}); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("a cut answer: %v", err)
	}

	// an error inside a 200 answer, and a DashScope error body
	in200 := []byte(`{"output":{"base_resp":{"status_code":1002,"status_msg":"rate limited"}},"request_id":"r"}`)
	if _, err := c.DecodeResponse(&wire.Response{Status: 200, Body: in200}); err == nil {
		t.Error("an error answer decoded")
	} else if e, ok := err.(*neutral.Error); !ok || e.Kind != neutral.ErrRateLimit || e.Code != "1002" {
		t.Errorf("%+v", err)
	}
	e := c.DecodeError(&wire.Response{Status: 401, Body: []byte(`{"request_id":"r","code":"InvalidApiKey","message":"Invalid API-key provided."}`)})
	if e == nil || e.Kind != neutral.ErrAuthentication {
		t.Errorf("%+v", e)
	}

	// passthrough usage
	sc, err := c.ScanBody(body)
	if err != nil || sc.Usage == nil || sc.Usage.Units["text_in_characters"] != "34" {
		t.Errorf("%+v %v", sc, err)
	}

	// audio bodies: the hex decoded while read, the format from extra_info and the request
	ctx := wire.StreamContext{Request: &neutral.SpeechRequest{Text: "x"}}
	ab := c.NewAudioBodyReader(bytes.NewReader(body), ctx, wire.BodyLimits{})
	f, err := ab.Format()
	if err != nil || f.Codec != "mp3" || *f.SampleRate != 32000 || *f.Channels != 1 {
		t.Errorf("%+v %v", f, err)
	}
	audio, err := io.ReadAll(ab)
	if err != nil || !bytes.Equal(audio, []byte{0xff, 0xfb, 0x90, 0x64}) {
		t.Errorf("%x %v", audio, err)
	}
	rest, err := ab.Response()
	if err != nil || rest.Audio.Data != nil || *rest.Seconds != "4.536" || rest.Usage.Units["text_in_characters"] != "34" {
		t.Errorf("%+v %v", rest, err)
	}
	ab = c.NewAudioBodyReader(bytes.NewReader(body[:len(body)/2]), ctx, wire.BodyLimits{})
	if _, err := ab.Response(); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("a cut body: %v", err)
	}
	ab = c.NewAudioBodyReader(bytes.NewReader(body), ctx, wire.BodyLimits{Rest: 10})
	if _, err := ab.Response(); !errors.Is(err, wire.ErrBodyTooLarge) {
		t.Errorf("past the bound: %v", err)
	}
}

func events(t *testing.T, stream []byte, ctx wire.StreamContext) ([]neutral.SpeechEvent, error) {
	t.Helper()
	dec := c.NewEventDecoder(bytes.NewReader(stream), ctx)
	if cl, ok := dec.(interface{ Close() }); ok {
		defer cl.Close()
	}
	var es []neutral.SpeechEvent
	for {
		e, err := dec.Next()
		if err == io.EOF {
			return es, nil
		}
		if err != nil {
			return es, err
		}
		if e.Audio != nil {
			e.Audio = append([]byte(nil), e.Audio...)
		}
		es = append(es, e)
	}
}

func TestStream(t *testing.T) {
	stream := read(t, "stream.txt")
	sr := 24000
	ctx := wire.StreamContext{Request: &neutral.SpeechRequest{Output: neutral.AudioFormat{SampleRate: &sr}}}
	es, err := events(t, stream, ctx)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range es {
		types = append(types, string(e.Type))
	}
	if got := strings.Join(types, " "); got != "start audio audio end" {
		t.Fatalf("events %s", got)
	}
	if f := es[0].Format; f.Codec != "mp3" || *f.SampleRate != 24000 || *f.Bitrate != DefaultBitrate || *f.Channels != 1 {
		t.Errorf("start %+v", f)
	}
	end := es[3]
	if end.Usage.Units["text_in_characters"] != "34" || *end.Response.Seconds != "4.003" || *end.Response.Format.SampleRate != 32000 {
		t.Errorf("end %+v %+v", end, end.Response)
	}
	var acc neutral.SpeechAccumulator
	for _, e := range es {
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	resp, _ := acc.Response()
	if !bytes.Equal(resp.Audio.Data, []byte{0xff, 0xfb, 0x90, 0x64}) {
		t.Errorf("audio %x", resp.Audio.Data)
	}

	// written as the dialect writes it (refusing the aggregate unless allowed), and read again
	var buf bytes.Buffer
	enc := c.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	var werr error
	for _, e := range es {
		if werr = enc.Write(e); werr != nil {
			break
		}
	}
	if werr == nil {
		t.Fatal("the aggregate's loss was not refused")
	}
	buf.Reset()
	enc = c.NewEventEncoder(&buf, wire.ResponseOptions{AllowLoss: []string{"aggregated_audio"}}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	back, err := events(t, buf.Bytes(), ctx)
	if err != nil {
		t.Fatalf("%v\n%s", err, buf.Bytes())
	}
	var acc2 neutral.SpeechAccumulator
	for _, e := range back {
		if err := acc2.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	r2, _ := acc2.Response()
	if !bytes.Equal(r2.Audio.Data, resp.Audio.Data) || r2.Usage.Units["text_in_characters"] != "34" || *r2.Seconds != "4.003" {
		t.Errorf("read back %+v\n%s", r2, buf.Bytes())
	}

	// cut short
	if _, err := events(t, stream[:bytes.Index(stream, []byte("id:3"))], ctx); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("cut stream: %v", err)
	}
	// an error inside an event
	errStream := []byte("id:1\nevent:result\n:HTTP_STATUS/200\ndata:{\"output\":{\"base_resp\":{\"status_code\":1004,\"status_msg\":\"auth\"}}}\n\n")
	es, err = events(t, errStream, ctx)
	if err != nil || len(es) != 1 || es[0].Type != neutral.SpeechError || es[0].Error.Kind != neutral.ErrAuthentication {
		t.Errorf("%+v %v", es, err)
	}
}

// TestAPI drives the codec through its dialect.API: a stream read, described and written; a passthrough.
func TestAPI(t *testing.T) {
	stream := read(t, "stream.txt")
	req := &neutral.SpeechRequest{Model: "MiniMax/speech-2.8-hd", Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}}, Stream: neutral.FramingEvents}
	resp := func(ct string, b []byte) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(bytes.NewReader(b))}
	}
	s := MiniMaxSpeech.ReadStream(resp("text/event-stream", stream), dialect.ForRequest(req))
	start, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	if start.Format.Codec != "mp3" || *start.Format.SampleRate != 32000 {
		t.Fatalf("%+v", start.Format)
	}
	n := 0
	for s.Next() {
		n++
	}
	if err := s.Err(); err != nil || n != 4 {
		t.Fatal(n, err)
	}

	raw := MiniMaxSpeech.ReadRaw(resp("text/event-stream", stream), dialect.ForRequest(req))
	media := 0
	for raw.Next() {
		if raw.Facts().MediaEncoding == "hex" {
			media++
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	if u := raw.Usage(); media != 2 || u.Units["text_in_characters"] != "34" {
		t.Errorf("media %d usage %+v", media, u)
	}

	b, err := MiniMaxSpeech.ReadAudio(resp("application/json", read(t, "response.json")), dialect.ForRequest(&neutral.SpeechRequest{Text: "x"}))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	audio, err := io.ReadAll(b)
	if err != nil || len(audio) != 4 {
		t.Errorf("%x %v", audio, err)
	}
}
