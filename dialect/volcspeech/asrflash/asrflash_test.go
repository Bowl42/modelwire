package asrflash

// Fixtures: the request is the one the page's Python demo builds (https://www.volcengine.com/docs/6561/1631584,
// read 2026-11-20; the body example there holds a comment between url and data, so the demo's form is
// used), the answer is the page's response example with its status headers.

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const docRequest = `{"user": {"uid": "{你的appKey}"}, "audio": {"url": "https://example.mp3"}, "request": {"model_name": "bigmodel"}}`

const docAnswer = `{
  "audio_info": {
    "duration": 2499
  },
  "result": {
    "additions": {
      "duration": "2499"
    },
    "text": "关闭透传。",
    "utterances": [
      {
        "end_time": 1530,
        "start_time": 450,
        "text": "关闭透传。",
        "words": [
          {
            "confidence": 0,
            "end_time": 770,
            "start_time": 450,
            "text": "关"
          },
          {
            "confidence": 0,
            "end_time": 970,
            "start_time": 770,
            "text": "闭"
          },
          {
            "confidence": 0,
            "end_time": 1210,
            "start_time": 1130,
            "text": "透"
          },
          {
            "confidence": 0,
            "end_time": 1530,
            "start_time": 1490,
            "text": "传"
          }
        ]
      }
    ]
  }
}`

func inbound(body string) *wire.Inbound {
	h := http.Header{}
	h.Set(vsapi.ResourceHeader, "volc.bigasr.auc_turbo")
	h.Set(vsapi.RequestHeader, "67ee89ba-7050-4c04-a3d7-ac61a63499b3")
	h.Set(vsapi.SequenceHeader, "-1")
	return &wire.Inbound{Method: "POST", Path: Path, Headers: h, Body: []byte(body)}
}

func TestRequests(t *testing.T) {
	data := `{"user":{"uid":"u"},"audio":{"data":"UklGRg==","format":"wav","codec":"raw","rate":16000,"bits":16,"channel":1,"language":"zh-CN"},` +
		`"request":{"model_name":"bigmodel","enable_itn":true,"enable_speaker_info":false,"show_utterances":true,"corpus":{"context":"{\"hotwords\":[{\"word\":\"热词1号\"},{\"word\":\"热词2号\"}]}"}}}`
	for _, body := range []string{docRequest, data} {
		w := inbound(body)
		r, err := codec{}.DecodeRequest(w)
		if err != nil {
			t.Fatal(err)
		}
		d := &wire.Diagnosis{}
		codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
		if len(d.Issues) > 0 || len(d.Notes) > 0 {
			t.Fatal(body, d.Issues, d.Notes)
		}
		out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
		if err != nil || out.Path != Path || out.Headers.Get(vsapi.ResourceHeader) != "volc.bigasr.auc_turbo" ||
			out.Headers.Get(vsapi.RequestHeader) != "67ee89ba-7050-4c04-a3d7-ac61a63499b3" || out.Headers.Get(vsapi.SequenceHeader) != "-1" {
			t.Fatal(err, out)
		}
		jsontest.Same(t, body, []byte(body), out.Body.Flat())
		if p, err := (codec{}).Peek(w); err != nil || p.Model != "volc.bigasr.auc_turbo" || p.Stream {
			t.Error(p, err)
		}
	}
	r, _ := codec{}.DecodeRequest(inbound(data))
	if string(r.Audio.Data) != "RIFF" || r.Input.Container != "wav" || r.Input.Codec != "pcm" || *r.Input.SampleRate != 16000 ||
		r.Input.PCM.BitDepth != 16 || *r.Input.Channels != 1 || r.Languages[0] != "zh-CN" || *r.Diarize || len(r.Keywords) != 2 ||
		r.Keywords[1].Text != "热词2号" || len(r.Timestamps) != 2 || r.User != "u" {
		t.Errorf("%+v", r)
	}
	if _, err := (codec{}).DecodeRequest(inbound(`{"audio":{"url":"a","url":"b"},"request":{}}`)); err == nil {
		t.Error("a member named twice decoded")
	}
	// the audio's bytes go as a lazy base64 segment
	r = &neutral.TranscriptionRequest{Model: "volc.bigasr.auc_turbo", Audio: neutral.Media{Data: []byte("RIFF....")},
		Input: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}}
	out, _ := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "data", []byte(`{"audio":{"data":"UklGRi4uLi4=","format":"mp3"},"request":{"model_name":"bigmodel"}}`), out.Body.Flat())
}

func TestCheck(t *testing.T) {
	w := 3
	temp := 0.5
	r := &neutral.TranscriptionRequest{Audio: neutral.Media{FileID: "f"}, Task: neutral.TaskTranslate, Languages: []string{"en-US", "zh-CN"},
		Keywords: []neutral.Keyword{{Text: "x", Weight: &w}}, Stream: neutral.FramingEvents, Temperature: &temp, Prompt: "p", Format: "srt",
		Input:    neutral.AudioFormat{Codec: "pcm", PCM: &neutral.PCMLayout{Encoding: "signed_int", BitDepth: 16, Endian: "little"}},
		Speakers: &neutral.SpeakerHints{}, Deferred: true}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"model", "field_required"}, {"audio", "media_source_unrepresentable"}, {"task", "operation_unrepresentable"},
		{"languages", "field_unrepresentable"}, {"keywords[0].weight", "field_unrepresentable"}, {"stream", "stream_unsupported"},
		{"temperature", "field_unrepresentable"}, {"prompt", "field_unrepresentable"}, {"format", "field_unrepresentable"},
		{"input.pcm", "field_unrepresentable"}, {"speakers", "field_unrepresentable"}, {"deferred", "field_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(&neutral.TranscriptionRequest{Model: "m", Audio: neutral.Media{URL: "u"}, Input: neutral.AudioFormat{Container: "flac"}}, wire.EncodeOptions{}, d)
	if !dialecttest.Has(d, "input", "value_unrepresentable") {
		t.Error(d.Issues)
	}
}

func answer(status int, code, msg, body string) *wire.Response {
	h := http.Header{"Content-Type": {"application/json"}}
	if code != "" {
		h.Set(vsapi.StatusHeader, code)
		h.Set(vsapi.MessageHeader, msg)
		h.Set(vsapi.LogIDHeader, "202506191943547B30C313640AF5B35A86")
	}
	return &wire.Response{Status: status, Headers: h, Body: []byte(body)}
}

func TestResponse(t *testing.T) {
	r, err := codec{}.DecodeResponse(answer(200, "20000000", "OK", docAnswer))
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "关闭透传。" || *r.Seconds != "2.499" || len(r.Segments) != 1 || r.Segments[0].Start != 0.45 || r.Segments[0].End != 1.53 ||
		len(r.Words) != 4 || r.Words[2].Start != 1.13 || r.Words[2].SegmentID != "s0" || string(r.Words[0].Extra.Of(Name)["confidence"]) != "0" {
		t.Fatalf("%+v", r)
	}
	h := http.Header{}
	b, losses, err := Flash.EncodeResponse(h, r)
	if err != nil || len(losses) > 0 || h.Get(vsapi.StatusHeader) != "20000000" || h.Get(vsapi.MessageHeader) != "OK" {
		t.Fatal(err, losses, h)
	}
	jsontest.Same(t, "answer", []byte(docAnswer), b)
	for _, c := range []struct {
		code, msg string
		kind      neutral.ErrorKind
	}{{"45000001", "invalid params", neutral.ErrInvalidRequest}, {"55000031", "busy", neutral.ErrOverloaded}, {"20000003", "silent", neutral.ErrOther}} {
		_, err := codec{}.DecodeResponse(answer(200, c.code, c.msg, ""))
		e, ok := err.(*neutral.Error)
		if !ok || e.Kind != c.kind || e.Code != c.code || e.Message != c.msg {
			t.Error(c.code, err)
		}
	}
	e := codec{}.DecodeError(answer(500, "55000000", "internal", ""))
	if e.Kind != neutral.ErrServer || e.Code != "55000000" {
		t.Error(e)
	}
	w := codec{}.EncodeError(e)
	if w.Status != 500 || w.Headers.Get(vsapi.StatusHeader) != "55000000" || w.Headers.Get(vsapi.MessageHeader) != "internal" {
		t.Error(w)
	}
	if b, err := (codec{}).PatchBody(nil, []byte(docAnswer), nil, nil); err != nil || !bytes.Equal(b, []byte(docAnswer)) {
		t.Error(err)
	}
}
