package audioasr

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

// Samples, from https://www.alibabacloud.com/help/en/model-studio/qwen-audio-asr-http-api: request.json
// (non-streaming), context_request.json (with context), hotwords_request.json (inline hotwords),
// response.json (non-streaming response) and stream.txt (the streaming example response), as the page
// shows them. stream_partial.txt puts before that event one of the same sentence not yet ended (a
// minimal edit of it: sentence_end false, no end_time, the first word only, not fixed, no usage), as the
// page's "SSE streaming result processing logic" describes.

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
	for _, f := range []string{"request.json", "context_request.json", "hotwords_request.json"} {
		body := read(t, f)
		r, err := c.DecodeRequest(&wire.Inbound{Path: Path, Body: body, Headers: http.Header{"X-Dashscope-Sse": {"disable"}}})
		if err != nil {
			t.Fatal(f, err)
		}
		if r.Audio.URL != "{YOUR_AUDIO_URL}" || r.Input.Container != "wav" || *r.Input.SampleRate != 16000 || r.Stream != neutral.FramingNone {
			t.Fatalf("%s: %+v", f, r)
		}
		w, d := dialecttest.Encode(t, c, r, wire.EncodeOptions{})
		if len(d.Issues) > 0 {
			t.Fatal(f, d.Issues)
		}
		jsontest.Same(t, f, body, w.Body.Flat())
	}
	d := &wire.Diagnosis{}
	c.CheckRequest(&neutral.TranscriptionRequest{Audio: neutral.Media{URL: "u"}}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "input", "field_required") {
		t.Errorf("no format: %v", d.Issues)
	}
	d = &wire.Diagnosis{}
	c.CheckRequest(&neutral.TranscriptionRequest{Audio: neutral.Media{URL: "u"}, Input: neutral.AudioFormat{Container: "flac"}}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "input", "field_unrepresentable") {
		t.Errorf("flac: %v", d.Issues)
	}
	clean := &neutral.TranscriptionRequest{Audio: neutral.Media{URL: "u"}, Input: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}}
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
	if r.Text != "Hello World, this is Alibaba Speech Lab." || len(r.Segments) != 1 || len(r.Words) != 6 || r.Usage.Units["audio_in_duration"] != "4" {
		t.Fatalf("%+v", r)
	}
	if s := r.Segments[0]; s.ID != "1" || !s.Final || s.End != 3.8 || *s.Channel != 0 {
		t.Errorf("%+v", s)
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

func decode(t *testing.T, stream []byte) ([]neutral.TranscriptionEvent, error) {
	t.Helper()
	dec := codec{}.NewEventDecoder(bytes.NewReader(stream), wire.StreamContext{Request: &neutral.TranscriptionRequest{Model: "qwen-audio-3.1-asr-flash"}})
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

func accumulate(t *testing.T, es []neutral.TranscriptionEvent) *neutral.TranscriptionResponse {
	t.Helper()
	var acc neutral.TranscriptionAccumulator
	for _, e := range es {
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	r, _ := acc.Response()
	return r
}

func TestStream(t *testing.T) {
	es, err := decode(t, read(t, "stream_partial.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range es {
		types = append(types, string(e.Type))
	}
	if got := strings.Join(types, " "); got != "start snapshot segment snapshot segment usage end" {
		t.Fatalf("events %s", got)
	}
	if es[1].Stable != 0 || es[3].Stable != len(es[3].Text) || es[2].Segment.Final || !es[4].Segment.Final || es[4].Segment.Revision != 1 {
		t.Errorf("%+v", es)
	}
	resp := accumulate(t, es)
	if resp.Text != "Hello World, this is Alibaba Speech Lab." || len(resp.Segments) != 1 || resp.Usage.Units["audio_in_duration"] != "4" {
		t.Errorf("%+v", resp)
	}

	// written as the dialect writes it, and read again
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
	r2 := accumulate(t, back)
	if r2.Text != resp.Text || r2.Usage.Units["audio_in_duration"] != "4" || len(r2.Segments) != 1 || !r2.Segments[0].Final || len(r2.Words) != 6 {
		t.Errorf("read back %+v\n%s", r2, buf.Bytes())
	}

	// deltas only: the end writes one sentence holding the text
	buf.Reset()
	enc = codec{}.NewEventEncoder(&buf, wire.ResponseOptions{}, wire.Events)
	for _, e := range []neutral.TranscriptionEvent{{Type: neutral.TranscriptStart, TextSource: neutral.TextFromText},
		{Type: neutral.TranscriptDelta, Text: "Hello"}, {Type: neutral.TranscriptDelta, Text: " world"}, {Type: neutral.TranscriptEnd}} {
		if err := enc.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	back, err = decode(t, buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if r := accumulate(t, back); r.Text != "Hello world" {
		t.Errorf("%+v", r)
	}

	// an open segment at the end is a loss, refused unless allowed
	buf.Reset()
	d := &wire.Diagnosis{}
	enc = codec{}.NewEventEncoder(&buf, wire.ResponseOptions{Diag: d}, wire.Events)
	_ = enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptStart})
	_ = enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptSegment, Segment: &neutral.Segment{ID: "1", Text: "a"}})
	var refused *wire.Refused
	if err := enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptEnd}); !errors.As(err, &refused) {
		t.Errorf("open segment at the end: %v", err)
	}

	// truncated: the input ends after a sentence not ended
	partial := read(t, "stream_partial.txt")
	if _, err := decode(t, partial[:bytes.LastIndex(partial, []byte("id:2"))]); !errors.Is(err, wire.ErrTruncated) {
		t.Errorf("cut: %v", err)
	}

	// passthrough facts
	rr := codec{}.NewRawReader(bytes.NewReader(partial), wire.Buffers{}, wire.StreamContext{})
	var complete []bool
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
		if sc.Texts != 1 {
			t.Errorf("text spans %d", sc.Texts)
		}
		complete = append(complete, sc.Complete)
	}
	if len(complete) != 2 || complete[0] || !complete[1] {
		t.Errorf("%v", complete)
	}
}
