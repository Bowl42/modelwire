package tts

// Fixtures are the examples of https://www.volcengine.com/docs/6561/1598757 (read 2026-11-20), with
// minimal edits where they are not what they stand for: the single-voice request example has a stray
// "}," after audio_params (removed); the chunked answer's audio placeholder {{STRING}} and the
// server-sent example's "二进制音频流xxxx" ("binary audio stream") are replaced by base64 audio.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

const docRequest = `{
    "user": {
        "uid": "12345"
    },
    "req_params": {
        "text": "明朝开国皇帝朱元璋也称这本书为,万物之根",
        "speaker": "zh_female_shuangkuaisisi_moon_bigtts",
        "audio_params": {
            "format": "mp3",
            "sample_rate": 24000
        }
    }
}`

const docMixRequest = `{
    "user": {
        "uid": "12345"
    },
    "req_params": {
        "text": "明朝开国皇帝朱元璋也称这本书为万物之根",
        "speaker": "custom_mix_bigtts",
        "audio_params": {
            "format": "mp3",
            "sample_rate": 24000
        },
        "mix_speaker": {
            "speakers": [{
                "source_speaker": "zh_male_bvlazysheep",
                "mix_factor": 0.3
            }, {
                "source_speaker": "BV120_streaming",
                "mix_factor": 0.3
            }, {
                "source_speaker": "zh_male_ahu_conversation_wvae_bigtts",
                "mix_factor": 0.4
            }]
        }
    }
}`

// The sample's request (tts_http_demo.py), its additions string as the sample writes it (not valid JSON:
// it is kept as it came).
const sampleRequest = `{"user":{"uid":"123123"},"req_params":{"text":"其他人","speaker":"zh_female_cancan_mars_bigtts","audio_params":{"format":"mp3","sample_rate":24000,"enable_timestamp":true},"additions":"{\"explicit_language\":\"zh\",\"disable_markdown_filter\":true, \"enable_timestamp\":true}\"}"}}`

var audio1, audio2 = []byte{0xff, 0xf3, 0x44, 0xc4}, []byte{1, 2, 3}

var docSentence = `{
    "code": 0,
    "message": "",
    "data": null,
    "sentence": {
        "text": "其他人。",
        "words": [
            {
                "confidence": 0.8531248,
                "endTime": 0.315,
                "startTime": 0.205,
                "word": "其"
            },
            {
                "confidence": 0.9710379,
                "endTime": 0.515,
                "startTime": 0.315,
                "word": "他"
            },
            {
                "confidence": 0.9189944,
                "endTime": 0.815,
                "startTime": 0.515,
                "word": "人。"
            }
        ]
    }
}`

const docEnd = `{
    "code": 20000000,
    "message": "ok",
    "data": null,
    "usage": {"text_words":10}
}`

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// chunked is an answer of the unidirectional path: two audio objects, the sentence, the end.
var chunked = `{"code": 0, "message": "", "data" : "` + b64(audio1) + "\"}\n" +
	`{"code": 0, "message": "", "data" : "` + b64(audio2) + "\"}\n" + docSentence + "\n" + docEnd + "\n"

// docSSE is the page's server-sent example.
var docSSE = "event: 352\ndata: {\"code\":0,\"message\":\"\",\"data\":\"" + b64(audio1) + "\"}\n\n" +
	"event: 351\ndata: {\"code\":0,\"message\":\"\",\"data\":null,\"sentence\":{\"phonemes\":[],\"text\":\"音频文件能够正常播放。\",\"words\":[]}}\n\n" +
	"event: 152\ndata: {\"code\":20000000,\"message\":\"OK\",\"data\":null,\"usage\":{\"text_words\":11}}\n\n"

func inbound(path, model, body string) *wire.Inbound {
	h := http.Header{}
	if model != "" {
		h.Set(vsapi.ResourceHeader, model)
	}
	return &wire.Inbound{Method: "POST", Path: path, Headers: h, Body: []byte(body)}
}

func TestRequests(t *testing.T) {
	for _, c := range []struct{ path, body string }{{Path, docRequest}, {SSEPath, docMixRequest}, {Path, sampleRequest}} {
		w := inbound(c.path, "seed-tts-1.0", c.body)
		r, err := codec{}.DecodeRequest(w)
		if err != nil {
			t.Fatal(err)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) > 0 || len(d.Notes) > 0 {
			t.Fatal(c.body, d.Issues, d.Notes)
		}
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || out.Path != c.path || out.Headers.Get(vsapi.ResourceHeader) != "seed-tts-1.0" {
			t.Fatal(err, out)
		}
		jsontest.Same(t, c.path, []byte(c.body), out.Body.Flat())
		p, err := codec{}.Peek(w)
		if err != nil || p.Model != "seed-tts-1.0" || p.Stream != (c.path == SSEPath) || p.Framing != r.Stream {
			t.Error(p, err)
		}
	}
	r, _ := codec{}.DecodeRequest(inbound(Path, "seed-tts-1.0", docRequest))
	if r.Text == "" || r.User != "12345" || r.Voice.Ref.ID != "zh_female_shuangkuaisisi_moon_bigtts" || r.Output.Codec != "mp3" ||
		*r.Output.SampleRate != 24000 || r.Stream != neutral.FramingNone {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(inbound(SSEPath, "", docMixRequest))
	if r.Stream != neutral.FramingEvents || r.Voice.Ref.ID != "custom_mix_bigtts" || r.Extra.Of(Name)["@req_params"] == nil {
		t.Errorf("%+v", r)
	}
	r, _ = codec{}.DecodeRequest(inbound(Path, "seed-tts-1.0", sampleRequest))
	if strings.Join(r.Timestamps, ",") != "sentence,word" || r.Language != "" {
		t.Errorf("%+v", r)
	}
	if _, err := (codec{}).DecodeRequest(inbound(Path, "", `{"req_params":{"text":"a","text":"b"}}`)); err == nil {
		t.Error("a member named twice decoded")
	}
	if _, err := (codec{}).DecodeRequest(inbound("api/v1/tts", "", docRequest)); err == nil {
		t.Error("another path decoded")
	}
	// the request id and the usage header are kept and written back
	w := inbound(Path, "seed-tts-2.0", docRequest)
	w.Headers.Set(vsapi.RequestHeader, "67ee89ba-7050-4c04-a3d7-ac61a63499b3")
	w.Headers.Set(vsapi.UsageReturnHeader, "text_words")
	r, _ = codec{}.DecodeRequest(w)
	out, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if out.Headers.Get(vsapi.RequestHeader) != "67ee89ba-7050-4c04-a3d7-ac61a63499b3" || out.Headers.Get(vsapi.UsageReturnHeader) != "text_words" {
		t.Error(out.Headers)
	}
}

func TestEncode(t *testing.T) {
	speed, slow := 1.5, 0.67
	rate, br := 16000, 64000
	r := &neutral.SpeechRequest{Model: "seed-tts-2.0", Text: "你好", User: "u1",
		Voice:        &neutral.Voice{Ref: &neutral.VoiceRef{ID: "zh_female_vv_uranus_bigtts"}},
		Output:       neutral.AudioFormat{Container: "ogg", Codec: "opus", SampleRate: &rate, Bitrate: &br},
		Speed:        &speed,
		Timestamps:   []string{"word"},
		Language:     "zh-cn",
		Instructions: "你可以说慢一点吗？",
		Stream:       neutral.FramingEvents}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	on := true
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{StreamUsage: &on})
	if err != nil || out.Path != SSEPath || out.Headers.Get(vsapi.UsageReturnHeader) != "*" {
		t.Fatal(err, out)
	}
	want := `{"user":{"uid":"u1"},"req_params":{"text":"你好","speaker":"zh_female_vv_uranus_bigtts",
		"audio_params":{"format":"ogg_opus","sample_rate":16000,"bit_rate":64000,"speech_rate":50,"enable_subtitle":true},
		"additions":"{\"explicit_language\":\"zh-cn\",\"context_texts\":[\"你可以说慢一点吗？\"]}"}}`
	jsontest.Same(t, "encode", []byte(want), out.Body.Flat())
	back, err := codec{}.DecodeRequest(out.Inbound())
	if err != nil || *back.Speed != 1.5 || back.Language != "zh-cn" || back.Instructions != r.Instructions || back.Stream != neutral.FramingEvents {
		t.Fatalf("%+v %v", back, err)
	}
	again, _ := codec{}.EncodeRequest(back, wire.EncodeOptions{StreamUsage: &on})
	if !bytes.Equal(again.Body.Flat(), out.Body.Flat()) {
		t.Errorf("%s\n%s", again.Body.Flat(), out.Body.Flat())
	}
	// speed below normal, SSML, the 1.0 timestamp field, a whole answer on the unidirectional path
	r = &neutral.SpeechRequest{Model: "seed-tts-1.0", Text: "<speak>hi</speak>", SSML: true, Speed: &slow, Timestamps: []string{"sentence"},
		Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "x"}}}
	out, _ = codec{}.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "ssml", []byte(`{"req_params":{"ssml":"<speak>hi</speak>","speaker":"x","audio_params":{"speech_rate":-33,"enable_timestamp":true}}}`), out.Body.Flat())
	if out.Path != Path || out.Headers.Get(vsapi.UsageReturnHeader) != "" {
		t.Error(out.Path, out.Headers)
	}
	back, _ = codec{}.DecodeRequest(out.Inbound())
	if *back.Speed != 0.67 || !back.SSML || back.Text != r.Text {
		t.Errorf("%+v", back)
	}
}

func TestCheck(t *testing.T) {
	two := 2
	r := &neutral.SpeechRequest{Text: "", Voice: &neutral.Voice{Mix: []neutral.VoiceWeight{{Voice: neutral.VoiceRef{ID: "a"}, Weight: 1}}},
		Output: neutral.AudioFormat{Container: "flac", Channels: &two}, Stream: neutral.FramingRaw, Timestamps: []string{"phoneme"},
		Language: "crosslingual", Seed: new(int64), Turns: []neutral.SpeechTurn{{Text: "x"}}, Deliver: neutral.DeliverURL}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"model", "field_required"}, {"text", "field_required"}, {"voice.mix", "input_unrepresentable"},
		{"output.channels", "output_format_unrepresentable"}, {"output", "output_format_unrepresentable"}, {"stream", "stream_unsupported"},
		{"timestamps", "field_unrepresentable"}, {"language", "value_unrepresentable"}, {"seed", "field_unrepresentable"},
		{"turns", "field_unrepresentable"}, {"deliver", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
	// timestamps on a resource the page does not name
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.SpeechRequest{Model: "other", Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}},
		Timestamps: []string{"word"}}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "timestamps", "field_unrepresentable") {
		t.Error(d.Issues)
	}
	// a PCM layout the pcm value leaves open: sent, with a note
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.SpeechRequest{Model: "seed-tts-2.0", Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}},
		Output: neutral.AudioFormat{Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}}}, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 || len(d.Notes) != 1 || d.Notes[0].Code != "output_format_partial" {
		t.Error(d.Issues, d.Notes)
	}
}

func TestFieldPaths(t *testing.T) {
	ps := codec{}.FieldPaths()
	f, ok := ps[0].Value("mp3", nil)
	if !ok || f.(neutral.AudioFormat).Container != "mpeg_audio" {
		t.Error(f)
	}
	if v, ok := ps[1].Value(float64(24000), nil); !ok || v != 24000 {
		t.Error(v)
	}
	if v, ok := ps[2].Value(float64(0), nil); !ok || v != 1.0 {
		t.Error(v)
	}
	if v, ok := ps[2].Value(float64(100), nil); !ok || v != 2.0 {
		t.Error(v)
	}
}

func response(ct, body string) *http.Response {
	h := http.Header{}
	if ct != "" {
		h.Set("Content-Type", ct)
	}
	return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

func events(t *testing.T, ct, body string, req *neutral.SpeechRequest) ([]neutral.SpeechEvent, error) {
	t.Helper()
	var opts []dialect.ReadOption
	if req != nil {
		opts = append(opts, dialect.ForRequest(req))
	}
	s := TTS.ReadStream(response(ct, body), opts...)
	defer s.Close()
	var out []neutral.SpeechEvent
	for s.Next() {
		e := s.Event()
		e.Audio = append([]byte(nil), e.Audio...)
		out = append(out, e)
	}
	return out, s.Err()
}

func types(es []neutral.SpeechEvent) string {
	var l []string
	for _, e := range es {
		l = append(l, string(e.Type))
	}
	return strings.Join(l, ",")
}

func TestStream(t *testing.T) {
	req := &neutral.SpeechRequest{Model: "seed-tts-1.0", Text: "其他人", Stream: neutral.FramingJSONObjects}
	es, err := events(t, "", chunked, req)
	if err != nil {
		t.Fatal(err)
	}
	if types(es) != "start,audio,audio,timing,end" {
		t.Fatal(types(es))
	}
	if f := es[0].Format; !f.IsZero() { // the format's default is disputed between the pages: unknown
		t.Errorf("%+v", f)
	}
	seg := es[3].Sentences[0]
	if seg.ID != "s0" || seg.Text != "其他人。" || seg.Start != 0.205 || seg.End != 0.815 || len(es[3].Words) != 3 ||
		es[3].Words[2].Text != "人。" || string(es[3].Words[0].Extra.Of(Name)["confidence"]) != "0.8531248" {
		t.Errorf("%+v %+v", seg, es[3].Words)
	}
	var acc neutral.SpeechAccumulator
	for _, e := range es {
		if err := acc.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	resp, _ := acc.Response()
	if !bytes.Equal(resp.Audio.Data, append(append([]byte{}, audio1...), audio2...)) || resp.Usage.Units["text_in_characters"] != "10" ||
		string(resp.Usage.Raw) != `{"text_words":10}` {
		t.Fatalf("%+v", resp)
	}
	// the page's server-sent example; the framing told by the Content-Type, then by the first byte
	for _, ct := range []string{"text/event-stream", ""} {
		es, err = events(t, ct, docSSE, nil)
		if err != nil || types(es) != "start,audio,timing,end" || !es[0].Format.IsZero() || es[2].Sentences[0].Text != "音频文件能够正常播放。" ||
			string(es[2].Sentences[0].Extra.Of(Name)["phonemes"]) != "[]" || es[3].Usage.Units["text_in_characters"] != "11" {
			t.Fatal(ct, types(es), err)
		}
	}
	// a 24 kHz default only where the request leaves the rate open; pcm's layout stays open
	rate := 16000
	es, _ = events(t, "", chunked, &neutral.SpeechRequest{Output: neutral.AudioFormat{Codec: "pcm", SampleRate: &rate}})
	if f := es[0].Format; f.Container != "none" || f.PCM != nil || *f.SampleRate != 16000 {
		t.Errorf("%+v", f)
	}
	// cut before the end object
	_, err = events(t, "", chunked[:strings.LastIndex(chunked, "{")], req)
	if !errors.Is(err, wire.ErrTruncated) {
		t.Error(err)
	}
	// an error object
	for _, body := range []string{`{"code":45000000,"message":"quota exceeded for types: concurrency","data":null}` + "\n",
		"event: 153\ndata: {\"code\":45000000,\"message\":\"quota exceeded for types: concurrency\",\"data\":null}\n\n"} {
		es, err = events(t, "", body, nil)
		if len(es) != 1 || es[0].Type != neutral.SpeechError || es[0].Error.Kind != neutral.ErrRateLimit || es[0].Error.Code != "45000000" {
			t.Error(es, err)
		}
	}
	es, _ = events(t, "", `{"code":45000000,"message":"speaker permission denied: get resource id: access denied","data":null}`, req)
	if es[0].Error.Kind != neutral.ErrPermission {
		t.Error(es[0].Error)
	}
	// Start reads one object
	s := TTS.ReadStream(response("", chunked), dialect.ForRequest(req))
	if e, err := s.Start(); err != nil || e.Type != neutral.SpeechStart {
		t.Fatal(e, err)
	}
	s.Close()
}

func TestStreamWriter(t *testing.T) {
	req := &neutral.SpeechRequest{Model: "seed-tts-1.0", Text: "其他人"}
	src, _ := events(t, "", chunked, &neutral.SpeechRequest{Model: "seed-tts-1.0", Text: "其他人", Stream: neutral.FramingJSONObjects})
	for _, f := range []neutral.StreamFraming{neutral.FramingJSONObjects, neutral.FramingEvents} {
		req.Stream = f
		desc, err := TTS.DescribeStream(req, &src[0])
		if err != nil {
			t.Fatal(err)
		}
		h := http.Header{}
		TTS.ResponseHeader(h, desc)
		var buf bytes.Buffer
		w := TTS.NewStreamWriter(&buf, desc)
		for _, e := range src {
			if err := w.Write(e); err != nil {
				t.Fatal(f, err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		back, err := events(t, h.Get("Content-Type"), buf.String(), req)
		if err != nil || types(back) != types(src) || back[3].Sentences[0].End != 0.815 || back[4].Usage.Units["text_in_characters"] != "10" {
			t.Fatal(f, types(back), err, buf.String())
		}
		if f == neutral.FramingEvents && !strings.Contains(buf.String(), "event: 352\n") || f == neutral.FramingJSONObjects && h.Get("Content-Type") != "application/json" {
			t.Error(buf.String(), h)
		}
	}
	req.Stream = neutral.FramingJSONObjects
	desc, _ := TTS.DescribeStream(req, &src[0])
	var buf bytes.Buffer
	w := TTS.NewStreamWriter(&buf, desc)
	_ = w.Write(src[0])
	if err := w.Write(neutral.SpeechEvent{Type: neutral.SpeechEnd, Usage: &neutral.Usage{InputTokens: 3, Reported: neutral.UsageInputTokens}}); err == nil {
		t.Error("tokens written as billed characters")
	}
	seg := neutral.Segment{ID: "s0", Text: "x", Start: 1, End: 2, Speaker: "A"}
	if err := w.Write(neutral.SpeechEvent{Type: neutral.SpeechTiming, Sentences: []neutral.Segment{seg}}); err == nil {
		t.Error("a speaker written")
	}
	if strings.Contains(buf.String(), "sentence") {
		t.Error(buf.String())
	}
	// an error event
	buf.Reset()
	w = TTS.NewStreamWriter(&buf, desc)
	_ = w.Write(src[0])
	if err := w.Write(neutral.SpeechEvent{Type: neutral.SpeechError, Error: &neutral.Error{Kind: neutral.ErrOverloaded, Message: "busy"}}); err != nil ||
		buf.String() != `{"code":55000031,"message":"busy","data":null}`+"\n" {
		t.Error(err, buf.String())
	}
}

func TestWholeResponse(t *testing.T) {
	r, err := TTS.DecodeResponse(http.Header{}, []byte(chunked))
	if err != nil || !bytes.Equal(r.Audio.Data, append(append([]byte{}, audio1...), audio2...)) || len(r.Sentences) != 1 || len(r.Words) != 3 ||
		r.Usage.Units["text_in_characters"] != "10" {
		t.Fatalf("%+v %v", r, err)
	}
	h := http.Header{}
	b, losses, err := TTS.EncodeResponse(h, r)
	if err != nil || len(losses) > 0 {
		t.Fatal(err, losses)
	}
	back, err := TTS.DecodeResponse(h, b)
	if err != nil || !bytes.Equal(back.Audio.Data, r.Audio.Data) || back.Words[2].End != 0.815 {
		t.Fatal(err, string(b))
	}
	if _, err := TTS.DecodeResponse(http.Header{}, []byte(chunked[:strings.LastIndex(chunked, "{")])); !errors.Is(err, wire.ErrTruncated) {
		t.Error(err)
	}
	if _, err := TTS.DecodeResponse(http.Header{}, []byte(`{"code":40402003,"message":"TTSExceededTextLimit:exceed max limit"}`)); err == nil {
		t.Error("an error object decoded as an answer")
	}
	e := codec{}.DecodeError(&wire.Response{Status: 400, Headers: http.Header{}, Body: []byte(`{"code":40402003,"message":"TTSExceededTextLimit:exceed max limit","data":null}`)})
	if e.Kind != neutral.ErrInvalidRequest || e.Code != "40402003" || e.Message != "TTSExceededTextLimit:exceed max limit" {
		t.Error(e)
	}
	w := codec{}.EncodeError(e)
	if w.Status != 400 || string(w.Body) != `{"code":40402003,"message":"TTSExceededTextLimit:exceed max limit","data":null}` {
		t.Error(w.Status, string(w.Body))
	}
}

func TestAudioBody(t *testing.T) {
	b, err := TTS.ReadAudio(response("", chunked), dialect.ForRequest(&neutral.SpeechRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	f, _ := b.Format()
	got, _ := io.ReadAll(io.LimitReader(b, 5))
	r, err := b.Response()
	if err != nil || !f.IsZero() || !bytes.Equal(got, append(append([]byte{}, audio1...), audio2[0])) || r.Audio.Data != nil ||
		len(r.Sentences) != 1 || r.Usage.Units["text_in_characters"] != "10" {
		t.Fatal(f, got, r, err)
	}
	b.Close()
	b, _ = TTS.ReadAudio(response("", chunked[:strings.LastIndex(chunked, "{")]))
	if _, err := io.ReadAll(b); !errors.Is(err, wire.ErrTruncated) {
		t.Error(err)
	}
}

func TestPassthrough(t *testing.T) {
	for _, c := range []struct{ ct, body, media string }{{"", chunked, b64(audio1) + "," + b64(audio2)}, {"text/event-stream", docSSE, b64(audio1)}} {
		s := TTS.ReadRaw(response(c.ct, c.body))
		var out bytes.Buffer
		w := TTS.NewRawWriter(&out)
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
		if s.Err() != nil || !final {
			t.Fatal(s.Err(), final)
		}
		if strings.Join(media, ",") != c.media {
			t.Error(media)
		}
		if !strings.Contains(out.String(), `"text_words":`) || !strings.Contains(out.String(), `,"cost":1}`) {
			t.Error(out.String())
		}
		back, err := events(t, c.ct, out.String(), nil)
		if err != nil || back[len(back)-1].Type != neutral.SpeechEnd {
			t.Error(types(back), err)
		}
	}
	rr, err := TTS.ScanResponse([]byte(chunked))
	if err != nil || rr.Usage().Units["text_in_characters"] != "10" {
		t.Fatal(err, rr)
	}
	b, err := codec{}.PatchBody(nil, []byte(chunked), nil, []patch.Member{{Name: "cost", Value: []byte("2")}})
	if err != nil || !strings.HasSuffix(string(b), "{\"text_words\":10,\"cost\":2}\n}\n") {
		t.Error(err, string(b))
	}
}

// An asked format fixes the start event's format, with the documented rate where the request leaves it.
func TestStreamAskedFormat(t *testing.T) {
	req := &neutral.SpeechRequest{Model: "seed-tts-1.0", Text: "其他人", Stream: neutral.FramingJSONObjects,
		Output: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}}
	es, err := events(t, "", chunked, req)
	if err != nil {
		t.Fatal(err)
	}
	if f := es[0].Format; f.Container != "mpeg_audio" || f.Codec != "mp3" || f.SampleRate == nil || *f.SampleRate != 24000 {
		t.Errorf("%+v", f)
	}
}
