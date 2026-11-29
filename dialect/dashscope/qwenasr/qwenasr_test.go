package qwenasr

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

// Samples, from https://www.alibabacloud.com/help/en/model-studio/qwen-asr-api-reference ("DashScope
// synchronous"): request.json (Code 1), stream_request.json (the streaming cURL body), response.json (the
// response example). The page shows no streamed event: stream.txt is the response example split into
// three events framed as DashScope streams are, by minimal edits (finish_reason "null" and the text's
// first piece, then its second piece, then finish_reason "stop" with no content), as incremental_output
// describes the stream.

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequests(t *testing.T) {
	c := codec{}
	for _, tc := range []struct {
		file   string
		header http.Header
	}{{"request.json", nil}, {"stream_request.json", http.Header{"X-Dashscope-Sse": {"enable"}}}} {
		body := read(t, tc.file)
		r, err := c.DecodeRequest(&wire.Inbound{Path: Path, Body: body, Headers: tc.header})
		if err != nil {
			t.Fatal(tc.file, err)
		}
		if r.Audio.URL != "{YOUR_AUDIO_URL}" {
			t.Fatalf("%+v", r)
		}
		w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(d.Issues)
		}
		jsontest.Same(t, tc.file, body, w.Body.Flat())
	}
	// inline audio goes as a lazy base64 data: URL
	r := &neutral.TranscriptionRequest{Model: "qwen3-asr-flash", Audio: neutral.Media{MIMEType: "audio/mpeg", Data: []byte("ID3")}, Languages: []string{"en"}}
	w, err := c.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	jsontest.Same(t, "inline", []byte(`{"model":"qwen3-asr-flash","input":{"messages":[{"content":[{"audio":"data:audio/mpeg;base64,SUQz"}],"role":"user"}]},"parameters":{"asr_options":{"language":"en"}}}`), w.Body.Flat())
	back, err := c.DecodeRequest(w.Inbound())
	if err != nil || string(back.Audio.Data) != "ID3" || back.Languages[0] != "en" {
		t.Errorf("%+v %v", back, err)
	}
	clean := &neutral.TranscriptionRequest{Model: "qwen3-asr-flash", Audio: neutral.Media{URL: "u"}}
	if n := testing.AllocsPerRun(100, func() { c.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n != 0 {
		t.Errorf("a clean check allocates %v times", n)
	}
}

func TestResponse(t *testing.T) {
	c := codec{}
	body := read(t, "response.json")
	r, err := c.DecodeResponse(&wire.Response{Status: 200, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "Welcome to Alibaba Cloud." || r.Languages[0] != "zh" || r.Usage.Units["audio_in_duration"] != "1" {
		t.Fatalf("%+v", r)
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
}

func decode(t *testing.T, stream []byte, ctx wire.StreamContext) ([]neutral.TranscriptionEvent, error) {
	t.Helper()
	dec := c().NewEventDecoder(bytes.NewReader(stream), ctx)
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

func c() codec { return codec{} }

func TestStream(t *testing.T) {
	stream := read(t, "stream.txt")
	es, err := decode(t, stream, wire.StreamContext{Request: &neutral.TranscriptionRequest{Model: "qwen3-asr-flash"}})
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
	if got := strings.Join(types, " "); got != "start delta language delta end" {
		t.Fatalf("events %s", got)
	}
	resp, _ := acc.Response()
	if resp.Text != "Welcome to Alibaba Cloud." || resp.Model != "qwen3-asr-flash" || resp.Usage.Units["audio_in_duration"] != "1" {
		t.Errorf("%+v", resp)
	}

	// written back and read again
	var buf bytes.Buffer
	enc := c().NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range es {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	back, err := decode(t, buf.Bytes(), wire.StreamContext{})
	if err != nil {
		t.Fatal(err)
	}
	var acc2 neutral.TranscriptionAccumulator
	for _, e := range back {
		_ = acc2.Add(e)
	}
	r2, _ := acc2.Response()
	if r2.Text != resp.Text || r2.Languages[0] != "zh" || r2.Usage.Units["audio_in_duration"] != "1" {
		t.Errorf("read back %+v", r2)
	}

	// snapshots where incremental_output is false
	req := &neutral.TranscriptionRequest{Extra: neutral.Extra{Name: {"parameters": []byte(`{"incremental_output":false}`)}}}
	snap := bytes.Replace(stream, []byte(`" to Alibaba Cloud."`), []byte(`"Welcome to Alibaba Cloud."`), 1)
	es, err = decode(t, snap, wire.StreamContext{Request: req})
	if err != nil {
		t.Fatal(err)
	}
	if es[1].Type != neutral.TranscriptSnapshot || es[3].Text != "Welcome to Alibaba Cloud." {
		t.Errorf("%+v", es)
	}

	// truncated
	if _, err := decode(t, stream[:bytes.LastIndex(stream, []byte("id:3"))], wire.StreamContext{}); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("cut: %v", err)
	}

	// passthrough facts
	rr := c().NewRawReader(bytes.NewReader(stream), wire.Buffers{}, wire.StreamContext{})
	var texts []string
	final := false
	for {
		ev, err := rr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var sc wire.Scan
		if err := c().ScanEvent(ev, nil, &sc); err != nil {
			t.Fatal(err)
		}
		for _, sp := range sc.TextSpans() {
			texts = append(texts, string(ev.Data[sp.Start:sp.End]))
		}
		final = final || sc.Terminal && sc.FinalUsage
	}
	if strings.Join(texts, "|") != "Welcome| to Alibaba Cloud." || !final {
		t.Errorf("%q %v", texts, final)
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
