package asrcompatible

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Samples, from https://www.alibabacloud.com/help/en/model-studio/qwen-asr-api-reference ("OpenAI
// compatible"): request.json (the cURL body for an audio URL), response.json (non-streaming output) and
// stream.txt (streaming output), as the page shows them.

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequest(t *testing.T) {
	c := codec{}
	body := testdata(t, "request.json")
	r, err := c.DecodeRequest(&wire.Inbound{Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Audio.URL != "{YOUR_AUDIO_URL}" || r.Model != "qwen3-asr-flash" || r.Stream != neutral.FramingNone {
		t.Fatalf("%+v", r)
	}
	w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	jsontest.Same(t, "request", body, w.Body.Flat())
	issues, err := c.DecodeStrict(&wire.Inbound{Path: Path, Body: body})
	if err != nil || len(issues) > 0 {
		t.Errorf("strict: %v %v", issues, err)
	}

	// a chat request is not representable as the transcription view
	chat := []byte(`{"model":"qwen3-asr-flash","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"}],"tools":[],"temperature":0.2}`)
	issues, err = c.DecodeStrict(&wire.Inbound{Path: Path, Body: chat})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, is := range issues {
		paths = append(paths, is.Path)
		if is.Scope != wire.ScopeDialect || is.Kind != wire.Unrepresentable {
			t.Errorf("%+v", is)
		}
	}
	if got := strings.Join(paths, " "); got != "messages[0].content messages[1] tools temperature" {
		t.Errorf("issues at %s", got)
	}
	if _, err := c.DecodeRequest(&wire.Inbound{Path: Path, Body: chat}); err == nil {
		t.Error("a chat conversation decoded as a transcription")
	}
	if _, err := c.DecodeStrict(&wire.Inbound{Body: []byte(`{"model":1}`)}); err == nil {
		t.Error("a model that is no string read")
	}

	// a neutral request: inline audio as a data: URL, one language, stream usage asked
	on := true
	w, err = c.EncodeRequest(&neutral.TranscriptionRequest{Model: "qwen3-asr-flash", Audio: neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFF")},
		Languages: []string{"zh"}, Stream: neutral.FramingEvents}, wire.EncodeOptions{StreamUsage: &on})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "neutral", []byte(`{"model":"qwen3-asr-flash","messages":[{"content":[{"type":"input_audio","input_audio":{"data":"data:audio/wav;base64,UklGRg=="}}],"role":"user"}],"stream":true,"stream_options":{"include_usage":true},"asr_options":{"language":"zh"}}`), w.Body.Flat())
	clean := &neutral.TranscriptionRequest{Model: "qwen3-asr-flash", Audio: neutral.Media{URL: "u"}}
	if n := testing.AllocsPerRun(100, func() { c.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean check allocates %v times", n)
	}
}

func TestResponse(t *testing.T) {
	c := codec{}
	body := testdata(t, "response.json")
	r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	u := r.Usage
	if r.Text != "Welcome to Alibaba Cloud." || r.Languages[0] != "zh" || u.InputTokens != 42 || u.InputByModality["audio"] != 42 ||
		u.OutputByModality["text"] != 12 || u.Units["audio_in_duration"] != "1" {
		t.Fatalf("%+v %+v", r, u)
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
	sc, err := c.ScanBody(body)
	if err != nil || sc.Usage.InputTokens != 42 || string(body[sc.Model.Start:sc.Model.End]) != "qwen3-asr-flash" {
		t.Errorf("%+v %v", sc, err)
	}
}

func decode(t *testing.T, stream []byte) ([]neutral.TranscriptionEvent, error) {
	t.Helper()
	dec := codec{}.NewEventDecoder(bytes.NewReader(stream), wire.StreamContext{})
	var out []neutral.TranscriptionEvent
	for {
		e, err := dec.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, e)
	}
}

func TestStream(t *testing.T) {
	stream := testdata(t, "stream.txt")
	es, err := decode(t, stream)
	if err != nil {
		t.Fatal(err)
	}
	var acc neutral.TranscriptionAccumulator
	var types []string
	for _, e := range es {
		types = append(types, string(e.Type))
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(types, " "); got != "start delta language delta delta delta delta end" {
		t.Fatalf("events %s", got)
	}
	resp, _ := acc.Response()
	if resp.Text != "Welcome to Alibaba Cloud." || resp.Model != "qwen3-asr-flash" || resp.Languages[0] != "zh" {
		t.Errorf("%+v", resp)
	}

	var buf bytes.Buffer
	enc := codec{}.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	back, err := decode(t, buf.Bytes())
	if err != nil {
		t.Fatalf("%v\n%s", err, buf.Bytes())
	}
	var acc2 neutral.TranscriptionAccumulator
	for _, e := range back {
		_ = acc2.Add(e)
	}
	r2, _ := acc2.Response()
	if r2.Text != resp.Text || r2.Model != resp.Model || r2.Languages[0] != "zh" {
		t.Errorf("read back %+v\n%s", r2, buf.Bytes())
	}

	if _, err := decode(t, stream[:bytes.Index(stream, []byte("data: [DONE]"))]); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("cut: %v", err)
	}

	rr := codec{}.NewRawReader(bytes.NewReader(stream), wire.Buffers{}, wire.StreamContext{})
	var texts []string
	terminal := false
	for {
		ev, err := rr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var sc wire.Scan
		if err := (codec{}).ScanEvent(ev, nil, &sc); err != nil {
			t.Fatal(err)
		}
		for _, sp := range sc.TextSpans() {
			texts = append(texts, string(ev.Data[sp.Start:sp.End]))
		}
		terminal = terminal || sc.Terminal
	}
	if strings.Join(texts, "") != "Welcome to Alibaba Cloud." || !terminal {
		t.Errorf("%q %v", texts, terminal)
	}
}

// The model never labels speakers: Diarize false is noted, true unrepresentable; the audio goes as a URL or
// a data: URL, with no file name.
func TestCheckDiarizeAndFilename(t *testing.T) {
	no, yes := false, true
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Audio: neutral.Media{MIMEType: "audio/wav", Data: []byte("RIFF"), Filename: "a.wav"}, Diarize: &no},
		wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "audio.filename", "media_field_unrepresentable") {
		t.Errorf("issues: %v", d.Issues)
	}
	if len(d.Notes) != 1 || d.Notes[0].Path != "diarize" || d.Notes[0].Code != "as_asked" {
		t.Errorf("notes: %v", d.Notes)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Audio: neutral.Media{URL: "https://x/a.wav"}, Diarize: &yes}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 || !dialecttest.Has(d, "diarize", "field_unrepresentable") || len(d.Notes) != 0 {
		t.Errorf("issues %v notes %v", d.Issues, d.Notes)
	}
}
