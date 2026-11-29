package ttsasync

// Fixtures: the submit request and the two answers are the Python examples of
// https://docs.volcengine.com/docs/zh/doubao-voice/task-sub-mission.md and result-query.md (read
// 2026-11-20); the request's additions is json.dumps({}) as the example writes it.

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const docRequest = `{"user":{"uid":"123123"},"unique_id":"7c5b9f2e-3d41-4a8b-9e62-1f0a2b3c4d5e","req_params":{"text":"提交第一条合成语音","speaker":"zh_female_vv_uranus_bigtts","audio_params":{"format":"mp3","sample_rate":24000,"enable_timestamp":true},"additions":"{}"}}`

const docSubmitted = `{
    "code": 20000000,
    "data": {
        "req_text_length": 9, 
        "task_id": "e7438a29-ed47-4ef8-98a6-0a10a503d8b0", 
        "task_status": 1
    },
    "message": "ok"
}`

const docDone = `{
    "code": 20000000,
    "message": "ok",
    "data": {
        "task_id": "3c23527b-884d-4fec-940c-42086cb3f6fc",
        "task_status": 2,
        "req_text_length": 9,
        "synthesize_text_length": 9,
        "audio_url": "https://lf26-lab-speech-tt-sign.bytespeech.com/...",
        "url_expire_time": 1788354094,
        "sentences": [
            {
                "startTime": 0.365,
                "endTime": 2.215,
                "text": "提交第一条合成语音。\n",
                "words": [
                    {"word": "提", "startTime": 0.365, "endTime": 0.535, "confidence": 0.886},
                    {"word": "交", "startTime": 0.535, "endTime": 0.805, "confidence": 0.915},
                    {"word": "音。", "startTime": 1.945, "endTime": 2.215, "confidence": 0.851}
                ]
            }
        ]
    }
}`

func TestRequests(t *testing.T) {
	h := http.Header{}
	h.Set(vsapi.ResourceHeader, "seed-tts-2.0")
	h.Set(vsapi.RequestHeader, "rid")
	w := &wire.Inbound{Method: "POST", Path: SubmitPath, Headers: h, Body: []byte(docRequest)}
	r, err := codec{}.DecodeRequest(w)
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "seed-tts-2.0" || !r.Deferred || r.Voice.Ref.ID != "zh_female_vv_uranus_bigtts" || len(r.Timestamps) != 2 || r.Output.Codec != "mp3" {
		t.Fatalf("%+v", r)
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 || len(d.Notes) > 0 {
		t.Fatal(d.Issues, d.Notes)
	}
	out, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if out.Path != SubmitPath || out.Headers.Get(vsapi.ResourceHeader) != "seed-tts-2.0" || out.Headers.Get(vsapi.RequestHeader) != "rid" {
		t.Fatal(out)
	}
	jsontest.Same(t, "request", []byte(docRequest), out.Body.Flat())
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.SpeechRequest{Model: "seed-tts-2.0", Text: "x", Voice: &neutral.Voice{Ref: &neutral.VoiceRef{ID: "v"}},
		Deliver: neutral.DeliverData, Stream: neutral.FramingEvents, Output: neutral.AudioFormat{Container: "wav"}}, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"deliver", "field_unrepresentable"}, {"stream", "stream_unsupported"}, {"output", "output_format_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
}

func TestJobs(t *testing.T) {
	p := codec{}.EncodePoll(PollID("seed-tts-2.0", "3c23527b-884d-4fec-940c-42086cb3f6fc"))
	if p.Path != QueryPath || string(p.Body.Flat()) != `{"task_id":"3c23527b-884d-4fec-940c-42086cb3f6fc"}` || p.Headers.Get(vsapi.ResourceHeader) != "seed-tts-2.0" {
		t.Fatal(p)
	}
	if id, ok := (codec{}).DecodePoll(p.Inbound()); !ok || id != "seed-tts-2.0/3c23527b-884d-4fec-940c-42086cb3f6fc" {
		t.Error(id, ok)
	}
}

func TestResponses(t *testing.T) {
	r, err := TTSAsync.DecodeResponse(http.Header{}, []byte(docSubmitted))
	if err != nil || r.Job.ID != "e7438a29-ed47-4ef8-98a6-0a10a503d8b0" || r.Job.Status != neutral.JobRunning || r.Job.Detail != "1" {
		t.Fatal(err, r)
	}
	r, err = TTSAsync.DecodeResponse(http.Header{}, []byte(docDone))
	if err != nil || r.Job.Status != neutral.JobCompleted || r.Audio.URL != "https://lf26-lab-speech-tt-sign.bytespeech.com/..." || r.Job.ExpiresAt != 1788354094 ||
		len(r.Sentences) != 1 || r.Sentences[0].End != 2.215 || len(r.Words) != 3 || string(r.Words[2].Extra.Of(Name)["confidence"]) != "0.851" {
		t.Fatalf("%+v %v", r, err)
	}
	b, losses, err := TTSAsync.EncodeResponse(http.Header{}, r)
	if err != nil || len(losses) > 0 {
		t.Fatal(err, losses)
	}
	jsontest.Same(t, "done", []byte(docDone), b)
	_, err = TTSAsync.DecodeResponse(http.Header{}, []byte(`{"code":45000001,"message":"invalid","data":null}`))
	var e *neutral.Error
	if !errors.As(err, &e) || e.Kind != neutral.ErrInvalidRequest || !strings.Contains(e.Message, "invalid") {
		t.Error(err)
	}
	r, _ = TTSAsync.DecodeResponse(http.Header{}, []byte(`{"code":20000000,"message":"synthesis failed","data":{"task_id":"t","task_status":3}}`))
	if r.Job.Status != neutral.JobFailed || r.Job.Error.Message != "synthesis failed" {
		t.Error(r.Job)
	}
}
