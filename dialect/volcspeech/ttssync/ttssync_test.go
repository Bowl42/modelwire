package ttssync

// Fixtures: the request and answer examples of
// https://docs.volcengine.com/docs/zh/doubao-voice/http-one-timecompositenon-streaming-interface-v1-not-recommended.md
// (read 2026-11-20), with their trailing commas removed (not JSON otherwise) and the answer's
// "base64 encoded binary data" placeholder replaced by base64 audio.

import (
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const docRequest = `{
    "app": {
        "appid": "appid123",
        "token": "access_token",
        "cluster": "volcano_tts"
    },
    "user": {
        "uid": "uid123"
    },
    "audio": {
        "voice_type": "zh_male_M392_conversation_wvae_bigtts",
        "encoding": "mp3",
        "speed_ratio": 1.0
    },
    "request": {
        "reqid": "uuid",
        "text": "字节跳动语音合成",
        "operation": "query"
    }
}`

const docAnswer = `{
        "reqid": "reqid",
        "code": 3000,
        "operation": "query",
        "message": "Success",
        "sequence": -1,
        "data": "UklGRg==",
        "addition": {
                "duration": "1960"
        }
}`

func TestRequests(t *testing.T) {
	r, err := codec{}.DecodeRequest(&wire.Inbound{Method: "POST", Path: Path, Body: []byte(docRequest)})
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "字节跳动语音合成" || r.User != "uid123" || r.Voice.Ref.ID != "zh_male_M392_conversation_wvae_bigtts" || *r.Speed != 1 || r.Output.Codec != "mp3" {
		t.Fatalf("%+v", r)
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 || len(d.Notes) > 0 {
		t.Fatal(d.Issues, d.Notes)
	}
	out, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "request", []byte(docRequest), out.Body.Flat())
	br := 128000
	r = &neutral.SpeechRequest{Model: "seed-tts-1.1", Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}}, User: "u",
		Output: neutral.AudioFormat{Codec: "mp3", Bitrate: &br}, SSML: true}
	r.Extra.Set(Name, "app", []byte(`{"appid":"a","token":"t","cluster":"volcano_tts"}`))
	SetRequestID(r, "id1")
	out, _ = codec{}.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "encode", []byte(`{"app":{"appid":"a","token":"t","cluster":"volcano_tts"},"user":{"uid":"u"},"audio":{"voice_type":"v","encoding":"mp3","bitrate":128},"request":{"reqid":"id1","text":"x","text_type":"ssml","model":"seed-tts-1.1","operation":"query"}}`), out.Body.Flat())
	if p, _ := (codec{}).Peek(out.Inbound()); p.Model != "seed-tts-1.1" {
		t.Error(p)
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.SpeechRequest{Text: "x", Timestamps: []string{"word"}}, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"extra[" + Name + "][app]", "field_required"}, {"extra[" + Name + "][@reqid]", "field_required"},
		{"user", "field_required"}, {"voice", "field_required"}, {"timestamps", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
}

func TestResponse(t *testing.T) {
	r, err := TTSSync.DecodeResponse(http.Header{}, []byte(docAnswer))
	if err != nil || string(r.Audio.Data) != "RIFF" || *r.Seconds != "1.96" {
		t.Fatal(err, r)
	}
	b, losses, err := TTSSync.EncodeResponse(http.Header{}, r)
	if err != nil || len(losses) > 0 {
		t.Fatal(err, losses)
	}
	jsontest.Same(t, "answer", []byte(docAnswer), b)
	_, err = TTSSync.DecodeResponse(http.Header{}, []byte(`{"reqid":"r","code":3003,"message":"quota exceeded for types: concurrency"}`))
	var e *neutral.Error
	if !errors.As(err, &e) || e.Kind != neutral.ErrRateLimit || e.Code != "3003" {
		t.Error(err)
	}
	w := codec{}.EncodeError(e)
	if w.Status != 429 || string(w.Body) != `{"code":3003,"message":"quota exceeded for types: concurrency","reqid":"r"}` {
		t.Error(w.Status, string(w.Body))
	}
	ab := codec{}.NewAudioBodyReader(stringsReader(docAnswer), wire.StreamContext{Request: &neutral.SpeechRequest{}}, wire.BodyLimits{})
	f, _ := ab.Format()
	buf := make([]byte, 10)
	n, _ := ab.Read(buf)
	resp, err := ab.Response()
	if err != nil || string(buf[:n]) != "RIFF" || f.Codec != "pcm" || *f.SampleRate != 24000 || resp.Audio.Data != nil || *resp.Seconds != "1.96" {
		t.Error(err, string(buf[:n]), f, resp)
	}
}

type sr struct {
	s string
	i int
}

func (r *sr) Read(p []byte) (int, error) {
	if r.i >= len(r.s) {
		return 0, io.EOF
	}
	n := copy(p, r.s[r.i:])
	r.i += n
	return n, nil
}

func stringsReader(s string) io.Reader { return &sr{s: s} }
