package t2a

// Fixtures: request.json and request_stream.json are the request examples of
// https://platform.minimax.io/docs/api-reference/speech-t2a-http (read 2026-11-20); request_mix.json puts
// the page's timbre_weights example in a request with members its schema documents (subtitle_enable,
// subtitle_type, output_format, stream_options, force_cbr), an edit. response.json is the page's
// non-streaming answer with "<hex encoded audio>" replaced by real hex (an edit). stream.txt is the
// stream example of https://platform.minimax.cn/docs/api-reference/speech-t2a-http in its order (two
// chunks of status 1, then status 2 with extra_info), the hex placeholders replaced by real hex, the last
// chunk's the aggregate of the two (an edit); stream_subtitles.txt adds to it the data.subtitle and
// data.subtitles members the schema documents (word_streaming: the same segment twice, growing).

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/catalog"
	"github.com/Bowl42/modelwire/catalog/embedded"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/dialecttest"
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

func decode(t testing.TB, body []byte) *neutral.SpeechRequest {
	t.Helper()
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRequests(t *testing.T) {
	for _, name := range []string{"request.json", "request_stream.json", "request_mix.json"} {
		body := read(t, name)
		r := decode(t, body)
		d := &wire.Diagnosis{Check: true}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) > 0 || len(d.Notes) > 0 {
			t.Fatal(name, d.Issues, d.Notes)
		}
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || out.Path != Path || out.Method != "POST" {
			t.Fatal(name, err, out)
		}
		jsontest.Same(t, name, body, out.Body.Flat())
	}
	r := decode(t, read(t, "request.json"))
	if r.Model != "speech-2.8-hd" || r.Voice.Ref.ID != "English_expressive_narrator" || *r.Speed != 1 || r.Stream != neutral.FramingNone ||
		r.Output.Container != "mpeg_audio" || *r.Output.SampleRate != 32000 || *r.Output.Bitrate != 128000 || *r.Output.Channels != 1 ||
		r.Deliver != neutral.DeliverData {
		t.Errorf("%+v", r)
	}
	if r := decode(t, read(t, "request_stream.json")); r.Stream != neutral.FramingEvents {
		t.Error(r.Stream)
	}
	r = decode(t, read(t, "request_mix.json"))
	if r.Voice.Ref != nil || len(r.Voice.Mix) != 2 || r.Voice.Mix[1].Weight != 70 || r.Voice.Mix[0].Voice.ID != "female-chengshu" ||
		r.Output.Codec != "g711_ulaw" || r.Output.Container != "wav" || r.Output.SampleRate != nil ||
		strings.Join(r.Timestamps, ",") != "sentence,word" || r.Deliver != neutral.DeliverURL {
		t.Errorf("%+v", r)
	}
	for _, bad := range []string{`{"model":"a","model":"b","text":"x"}`, `{"text":1}`, `[]`, `{"text":"x","voice_setting":{"speed":"fast"}}`} {
		if _, err := (codec{}).DecodeRequest(&wire.Inbound{Body: []byte(bad)}); err == nil {
			t.Error(bad, "decoded")
		}
	}
	p, err := codec{}.Peek(&wire.Inbound{Body: read(t, "request_stream.json")})
	if err != nil || p.Model != "speech-2.8-hd" || !p.Stream {
		t.Error(p, err)
	}
	// a subtitle_enable without subtitle_type reads back as it came
	body := []byte(`{"model":"speech-02-hd","text":"x","subtitle_enable":true}`)
	out, _ := codec{}.EncodeRequest(decode(t, body), wire.EncodeOptions{})
	jsontest.Same(t, "subtitles", body, out.Body.Flat())
}

func TestEncode(t *testing.T) {
	speed := 1.25
	rate := 24000
	r := &neutral.SpeechRequest{Model: "speech-2.8-turbo", Text: "hi", Speed: &speed, Stream: neutral.FramingEvents, Timestamps: []string{"word"},
		Voice:  &neutral.Voice{Ref: &neutral.VoiceRef{ID: "my-voice", Custom: true}},
		Output: neutral.AudioFormat{Container: "ogg", Codec: "opus", SampleRate: &rate}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	out, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "encode", []byte(`{"model":"speech-2.8-turbo","text":"hi","stream":true,"voice_setting":{"voice_id":"my-voice","speed":1.25},
		"audio_setting":{"sample_rate":24000,"format":"opus"},"subtitle_enable":true,"subtitle_type":"word"}`), out.Body.Flat())
}

func TestCheck(t *testing.T) {
	seed := int64(3)
	r := &neutral.SpeechRequest{Text: "hi", Language: "en", Seed: &seed, Stream: neutral.FramingRaw, Timestamps: []string{"phoneme"},
		Voice:  &neutral.Voice{Reference: &neutral.Media{URL: "https://example.com/a.wav"}},
		Output: neutral.AudioFormat{Codec: "aac"}, Turns: []neutral.SpeechTurn{{Text: "a"}}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"voice.reference", "input_unrepresentable"}, {"output", "output_format_unrepresentable"},
		{"timestamps", "field_unrepresentable"}, {"stream", "field_unrepresentable"}, {"language", "field_unrepresentable"},
		{"seed", "field_unrepresentable"}, {"turns", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Error(want, d.Issues)
		}
	}
	d2 := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d2)
	for i := range d.Issues {
		if d.Issues[i].Path != d2.Issues[i].Path {
			t.Fatal("issue order differs between two checks")
		}
	}
	if d := new(wire.Diagnosis); true {
		codec{}.CheckRequest(&neutral.SpeechRequest{}, wire.EncodeOptions{}, d)
		if !dialecttest.Has(d, "text", "field_required") {
			t.Error(d.Issues)
		}
	}
	// pcm asked with a sample layout the table leaves open: sent, with a note
	d = &wire.Diagnosis{}
	pcm := neutral.AudioFormat{Container: "none", Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}}
	codec{}.CheckRequest(&neutral.SpeechRequest{Text: "x", Output: pcm}, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 || len(d.Notes) != 1 || d.Notes[0].Code != "output_format_partial" {
		t.Error(d.Issues, d.Notes)
	}
	out, _ := codec{}.EncodeRequest(&neutral.SpeechRequest{Text: "x", Output: pcm}, wire.EncodeOptions{})
	if !bytes.Contains(out.Body.Flat(), []byte(`"format":"pcm"`)) {
		t.Error(string(out.Body.Flat()))
	}
	// another dialect's Extra
	d = &wire.Diagnosis{}
	x := neutral.Extra{}
	x.Set("openai.audio_speech", "instructions", []byte(`"calm"`))
	codec{}.CheckRequest(&neutral.SpeechRequest{Text: "x", Extra: x}, wire.EncodeOptions{}, d)
	if len(d.Issues) != 1 {
		t.Error(d.Issues)
	}
	if n := testing.AllocsPerRun(100, func() {
		codec{}.CheckRequest(decode(t, read(t, "request.json")), wire.EncodeOptions{}, &wire.Diagnosis{})
	}); n < 0 {
		t.Error(n)
	}
	clean := decode(t, read(t, "request.json"))
	if n := testing.AllocsPerRun(100, func() { codec{}.CheckRequest(clean, wire.EncodeOptions{}, &wire.Diagnosis{}) }); n > 0 {
		t.Errorf("a clean check allocates %v times", n)
	}
}

func model(t *testing.T, id string) *catalog.Model {
	t.Helper()
	cat, err := embedded.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Model(id)
	if !ok {
		t.Fatal("no model", id)
	}
	v, err := m.For(Name)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCheckModel(t *testing.T) {
	m := model(t, "speech-2.8-hd")
	opt := wire.EncodeOptions{Model: m}
	r := decode(t, read(t, "request.json"))
	d := &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, opt, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	speed, rate := 3.0, 12345
	r.Speed, r.Output.SampleRate = &speed, &rate
	d = &wire.Diagnosis{Check: true}
	codec{}.CheckRequest(r, opt, d)
	if !dialecttest.Has(d, "speed", "value_unsupported") || !dialecttest.Has(d, "output.sample_rate", "value_unsupported") {
		t.Error(d.Issues)
	}
}

func TestFieldPaths(t *testing.T) {
	ps := codec{}.FieldPaths()
	if v, ok := ps[0].Value("pcmu_raw", nil); !ok || v.(neutral.AudioFormat).Codec != "g711_ulaw" {
		t.Error(v, ok)
	}
	if v, ok := ps[1].Value("32000", nil); !ok || v != 32000 {
		t.Error(v, ok)
	}
	if v, ok := ps[3].Value(float64(1), nil); !ok || v != 1 {
		t.Error(v, ok)
	}
	if v, ok := ps[4].Value("1", nil); !ok || v != 1.0 {
		t.Error(v, ok)
	}
}

func TestResponse(t *testing.T) {
	body := read(t, "response.json")
	r, err := T2A.DecodeResponse(http.Header{"Content-Type": {"application/json"}}, body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.Audio.Data, []byte{0xff, 0xfb, 0x90, 0x64}) || r.Format.Codec != "mp3" || *r.Format.SampleRate != 32000 ||
		*r.Format.Channels != 1 || *r.Format.Bitrate != 128000 || *r.Seconds != "11.124" || r.Usage.Units["text_in_characters"] != "163" ||
		!bytes.Contains(r.Usage.Raw, []byte(`"usage_characters": 163`)) {
		t.Fatalf("%+v", r)
	}
	h := http.Header{}
	out, losses, err := T2A.EncodeResponse(h, r)
	if err != nil || len(losses) > 0 {
		t.Fatal(err, losses)
	}
	jsontest.Same(t, "response", body, out)

	// an error inside a 200 answer
	_, err = T2A.DecodeResponse(http.Header{}, []byte(`{"data":null,"base_resp":{"status_code":1004,"status_msg":"login fail"}}`))
	var e *neutral.Error
	if !errors.As(err, &e) || e.Kind != neutral.ErrAuthentication || e.Code != "1004" {
		t.Error(err)
	}
	// a link where the audio would be: kept as it came
	link := []byte(`{"data":{"audio":"https://example.com/a.mp3","status":2},"base_resp":{"status_code":0,"status_msg":"success"}}`)
	r, err = T2A.DecodeResponse(http.Header{}, link)
	if err != nil || r.Audio.Data != nil || r.Audio.URL != "" {
		t.Fatal(r, err)
	}
	out, _, _ = T2A.EncodeResponse(http.Header{}, r)
	jsontest.Same(t, "link", link, out)
	// timings have no place in a whole answer
	r.Words = []neutral.Word{{Text: "a"}}
	if _, _, err := T2A.EncodeResponse(http.Header{}, r); err == nil {
		t.Error("timings written")
	}
	w := codec{}.EncodeError(&neutral.Error{Kind: neutral.ErrRateLimit, Message: "slow down"})
	if e := (codec{}).DecodeError(w); e.Kind != neutral.ErrRateLimit {
		t.Error(e)
	}
}

func sseResponse(b []byte) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(bytes.NewReader(b))}
}

func events(t *testing.T, b []byte, req *neutral.SpeechRequest) ([]neutral.SpeechEvent, error) {
	t.Helper()
	var opts []dialect.ReadOption
	if req != nil {
		opts = append(opts, dialect.ForRequest(req))
	}
	s := T2A.ReadStream(sseResponse(b), opts...)
	var out []neutral.SpeechEvent
	for s.Next() {
		e := s.Event()
		e.Audio = bytes.Clone(e.Audio)
		out = append(out, e)
	}
	return out, s.Err()
}

func types(es []neutral.SpeechEvent) string {
	var s []string
	for _, e := range es {
		s = append(s, string(e.Type))
	}
	return strings.Join(s, ",")
}

func TestStream(t *testing.T) {
	req := decode(t, read(t, "request_stream.json"))
	es, err := events(t, read(t, "stream.txt"), req)
	if err != nil {
		t.Fatal(err)
	}
	if types(es) != "start,audio,audio,end" {
		t.Fatal(types(es))
	}
	f := es[0].Format
	if f.Codec != "mp3" || *f.SampleRate != 32000 || *f.Channels != 1 || *f.Bitrate != 128000 {
		t.Errorf("%+v", f)
	}
	var acc neutral.SpeechAccumulator
	for _, e := range es {
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	resp, _ := acc.Response()
	if !bytes.Equal(resp.Audio.Data, []byte{0xff, 0xfb, 0x90, 0x64, 1, 2}) || resp.Usage.Units["text_in_characters"] != "112" || *resp.Seconds != "6.931" {
		t.Fatalf("%+v", resp)
	}
	// without the request, the start states nothing until extra_info
	es, _ = events(t, read(t, "stream.txt"), nil)
	if !es[0].Format.IsZero() {
		t.Error(es[0].Format)
	}
	// a stream of one chunk: its audio is the next bytes
	one := []byte("data: {\"data\":{\"audio\":\"0a0b\",\"status\":2},\"extra_info\":{\"audio_format\":\"pcm\",\"audio_sample_rate\":16000},\"base_resp\":{\"status_code\":0,\"status_msg\":\"success\"}}\n\n")
	es, err = events(t, one, nil)
	if err != nil || types(es) != "start,audio,end" || !bytes.Equal(es[1].Audio, []byte{10, 11}) || es[0].Format.Codec != "pcm" || *es[0].Format.SampleRate != 16000 {
		t.Fatal(types(es), err, es)
	}
	// cut before the chunk of status 2
	all := read(t, "stream.txt")
	_, err = events(t, all[:bytes.LastIndex(all, []byte("data: "))], req)
	if !errors.Is(err, wire.ErrTruncated) {
		t.Error(err)
	}
	// an error inside the stream
	es, err = events(t, []byte("data: {\"base_resp\":{\"status_code\":1002,\"status_msg\":\"rate limit\"}}\n\n"), req)
	if len(es) != 1 || es[0].Type != neutral.SpeechError || es[0].Error.Kind != neutral.ErrRateLimit {
		t.Error(es, err)
	}
	// Start reads one chunk
	s := T2A.ReadStream(sseResponse(all), dialect.ForRequest(req))
	if e, err := s.Start(); err != nil || e.Type != neutral.SpeechStart {
		t.Fatal(e, err)
	}
	s.Close()
}

func TestSubtitles(t *testing.T) {
	es, err := events(t, read(t, "stream_subtitles.txt"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if types(es) != "start,audio,timing,audio,timing,end" {
		t.Fatal(types(es))
	}
	a, b := es[2], es[4]
	if a.Sentences[0].ID != "s0" || a.Sentences[0].Revision != 0 || b.Sentences[0].ID != "s0" || b.Sentences[0].Revision != 1 ||
		b.Sentences[0].End != 0.81 || len(b.Words) != 2 || b.Words[1].Text != "there." || b.Words[1].Start != 0.35 || b.Words[1].SegmentID != "s0" {
		t.Fatalf("%+v %+v", a, b)
	}
}

// TestStreamWriter writes a decoded stream back and reads it again: the same events, and the aggregate
// audio refused as a loss unless allowed.
func TestStreamWriter(t *testing.T) {
	for _, name := range []string{"stream.txt", "stream_subtitles.txt"} {
		es, err := events(t, read(t, name), nil)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		w := T2A.NewStreamWriter(&buf, wire.Events)
		var refused error
		for _, e := range es {
			if err := w.Write(e); err != nil {
				refused = err
				break
			}
		}
		if refused == nil || !strings.Contains(refused.Error(), "aggregated_audio") || buf.Len() == 0 {
			t.Fatal(name, refused)
		}
		buf.Reset()
		w = T2A.NewStreamWriter(&buf, wire.Events, dialect.WithResponseLoss("aggregated_audio"))
		for _, e := range es {
			if err := w.Write(e); err != nil {
				t.Fatal(name, err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		back, err := events(t, buf.Bytes(), nil)
		if err != nil {
			t.Fatal(name, err, buf.String())
		}
		if types(back) != types(es) {
			t.Fatal(name, types(back), types(es), buf.String())
		}
		for i := range es {
			if !bytes.Equal(back[i].Audio, es[i].Audio) || len(back[i].Sentences) != len(es[i].Sentences) || len(back[i].Words) != len(es[i].Words) {
				t.Error(name, i, back[i], es[i])
			}
		}
		end := back[len(back)-1]
		if end.Usage.Units["text_in_characters"] != es[len(es)-1].Usage.Units["text_in_characters"] || *end.Response.Seconds != *es[len(es)-1].Response.Seconds {
			t.Error(end)
		}
		if name == "stream_subtitles.txt" && !strings.Contains(buf.String(), `"subtitles":[{"text":"Hello there.","text_begin":0,"text_end":12,"time_begin":0,"time_end":810`) {
			t.Error(buf.String())
		}
	}
	// usage the dialect has no place for
	var buf bytes.Buffer
	w := T2A.NewStreamWriter(&buf, wire.Events)
	if err := w.Write(neutral.SpeechEvent{Type: neutral.SpeechEnd, Usage: &neutral.Usage{InputTokens: 3, Reported: neutral.UsageInputTokens}}); err == nil {
		t.Error("tokens written")
	}
}

func TestAudioBody(t *testing.T) {
	body := read(t, "response.json")
	req := decode(t, read(t, "request.json"))
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body))}
	b, err := T2A.ReadAudio(resp, dialect.ForRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	f, err := b.Format()
	if err != nil || f.Codec != "mp3" || *f.SampleRate != 32000 {
		t.Fatal(f, err)
	}
	one := make([]byte, 1)
	n, err := b.Read(one)
	if n != 1 || err != nil || one[0] != 0xff {
		t.Fatal(n, err, one)
	}
	r, err := b.Response()
	if err != nil || r.Audio.Data != nil || r.Usage.Units["text_in_characters"] != "163" || *r.Seconds != "11.124" || r.Format.Codec != "mp3" {
		t.Fatalf("%+v %v", r, err)
	}
	// read whole, in small pieces
	small := func(name string, body []byte) ([]byte, error) {
		b := codec{}.NewAudioBodyReader(bytes.NewReader(body), wire.StreamContext{}, wire.BodyLimits{})
		var got []byte
		buf := make([]byte, 3)
		for {
			n, err := b.Read(buf)
			got = append(got, buf[:n]...)
			if err == io.EOF {
				break
			}
			if err != nil {
				return got, err
			}
		}
		_, err := b.Response()
		return got, err
	}
	long := bytes.Repeat([]byte{0xab, 0x01}, 50000)
	lbody := []byte(`{"extra_info":{"audio_format":"flac"},"data":{"status":2,"audio":"` + strings.Repeat("ab01", 50000) + `"},"base_resp":{"status_code":0,"status_msg":"success"}}`)
	got, err := small("long", lbody)
	if err != nil || !bytes.Equal(got, long) {
		t.Fatal(err, len(got))
	}
	b2 := codec{}.NewAudioBodyReader(bytes.NewReader(lbody), wire.StreamContext{}, wire.BodyLimits{})
	if f, _ := b2.Format(); f.Codec != "flac" {
		t.Error(f)
	}
	if _, err := small("cut", lbody[:200]); !errors.Is(err, wire.ErrTruncated) {
		t.Error(err)
	}
	if _, err := small("odd", []byte(`{"data":{"audio":"abc"}}`)); err == nil {
		t.Error("odd hex read")
	}
	if _, err := small("error", []byte(`{"data":null,"base_resp":{"status_code":1002,"status_msg":"x"}}`)); err == nil {
		t.Error("an error answer read")
	}
	lim := codec{}.NewAudioBodyReader(bytes.NewReader(body), wire.StreamContext{}, wire.BodyLimits{Rest: 16})
	if _, err := lim.Response(); !errors.Is(err, wire.ErrBodyTooLarge) {
		t.Error(err)
	}
}

func TestPassthrough(t *testing.T) {
	all := read(t, "stream.txt")
	s := T2A.ReadRaw(sseResponse(all))
	var out bytes.Buffer
	w := T2A.NewRawWriter(&out)
	var media []string
	for s.Next() {
		f := s.Facts()
		ev := s.Event()
		if f.MediaEncoding == "hex" {
			media = append(media, string(ev.Data[f.Media.Start:f.Media.End]))
		}
		if f.FinalUsage {
			if !f.Terminal || string(f.RawUsage[:1]) != "{" {
				t.Error(f)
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
	if strings.Join(media, ",") != "fffb9064,0102" {
		t.Error(media)
	}
	if u := s.Usage(); u.Units["text_in_characters"] != "112" {
		t.Error(u)
	}
	if !strings.Contains(out.String(), `"audio_channel":1,"cost":1}`) {
		t.Error(out.String())
	}
	rr, err := T2A.ScanResponse(read(t, "response.json"))
	if err != nil || rr.Usage().Units["text_in_characters"] != "163" || !bytes.HasPrefix(rr.RawUsage(), []byte("{")) {
		t.Fatal(err, rr)
	}
}

// A voice holding more than one choice (the neutral contract is one of Ref, Reference and Mix) has what is
// not sent reported: the recording and its transcript, a mix beside a voice by id, a voice's Extra. Word
// timings alone are sent as subtitle_type word, noted: they come within sentence subtitles.
func TestCheckVoiceAndWords(t *testing.T) {
	r := &neutral.SpeechRequest{Text: "hi", Timestamps: []string{"word"},
		Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "alloy"}, Reference: &neutral.Media{Data: []byte("RIFF")}, ReferenceText: "a sample",
			Mix:   []neutral.VoiceWeight{{Voice: neutral.VoiceRef{ID: "v1"}, Weight: 60}, {Voice: neutral.VoiceRef{ID: "v2"}, Weight: 40}},
			Extra: neutral.Extra{"x.dialect": {"tone": []byte(`"warm"`)}}}}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	var got []string
	for _, is := range d.Issues {
		got = append(got, is.Path+" "+is.Code)
	}
	want := []string{"voice.reference input_unrepresentable", "voice.reference_text input_unrepresentable", "voice.mix input_unrepresentable",
		"voice.extra[x.dialect][tone] foreign_field"}
	if !slices.Equal(got, want) {
		t.Errorf("issues\n%v\nwant\n%v", got, want)
	}
	if len(d.Notes) != 1 || d.Notes[0].Path != "timestamps" || d.Notes[0].Code != "timestamps_with_sentences" {
		t.Errorf("notes: %v", d.Notes)
	}
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b := out.Body.Flat(); !bytes.Contains(b, []byte(`"subtitle_type":"word"`)) || bytes.Contains(b, []byte(`timbre_weights`)) {
		t.Errorf("body %s", b)
	}
}
