package asrfile

// Fixtures: the request and the answer are the examples of https://www.volcengine.com/docs/6561/1354868
// (read 2026-11-20), the answer as the page gives it (it names audio_info twice), with the status headers
// the page's table names.

import (
	"context"
	"github.com/Bowl42/modelwire/dialect"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/dialecttest"
	"github.com/Bowl42/modelwire/internal/jsontest"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

const docRequest = `{
    "user": {
        "uid": "388808087185088"
    },
    "audio": {
        "format": "mp3",
        "url": "http://xxx.com/obj/sample.mp3"
    },
    "request": {
        "model_name": "bigmodel",
        "enable_itn": true
    }
}`

const docAnswer = `{
  "audio_info": {"duration": 10000},
  "result": {
      "text": "这是字节跳动， 今日头条母公司。",
      "utterances": [
        {
          "definite": true,
          "end_time": 1705,
          "start_time": 0,
          "text": "这是字节跳动，",
          "words": [
            {
              "blank_duration": 0,
              "end_time": 860,
              "start_time": 740,
              "text": "这"
            },
            {
              "blank_duration": 0,
              "end_time": 1020,
              "start_time": 860,
              "text": "是"
            }
          ]
        },
        {
          "definite": true,
          "end_time": 3696,
          "start_time": 2110,
          "text": "今日头条母公司。",
          "words": [
            {
              "blank_duration": 0,
              "end_time": 3070,
              "start_time": 2910,
              "text": "今"
            }
          ]
        }
      ]
   },
  "audio_info": {
    "duration": 3696
  }
}`

const taskID = "67ee89ba-7050-4c04-a3d7-ac61a63499b3"

func TestRequests(t *testing.T) {
	h := http.Header{}
	h.Set(vsapi.ResourceHeader, "volc.seedasr.auc")
	h.Set(vsapi.RequestHeader, taskID)
	h.Set(vsapi.SequenceHeader, "-1")
	w := &wire.Inbound{Method: "POST", Path: SubmitPath, Headers: h, Body: []byte(docRequest)}
	r, err := codec{}.DecodeRequest(w)
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "volc.seedasr.auc" || r.Audio.URL != "http://xxx.com/obj/sample.mp3" || r.Input.Container != "mpeg_audio" || !r.Deferred ||
		JobID(r) != "volc.seedasr.auc/"+taskID || r.User != "388808087185088" {
		t.Fatalf("%+v", r)
	}
	d := &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 || len(d.Notes) > 0 {
		t.Fatal(d.Issues, d.Notes)
	}
	out, err := codec{}.EncodeRequest(r, wire.EncodeOptions{})
	if err != nil || out.Path != SubmitPath || out.Headers.Get(vsapi.RequestHeader) != taskID || out.Headers.Get(vsapi.ResourceHeader) != "volc.seedasr.auc" ||
		out.Headers.Get(vsapi.SequenceHeader) != "-1" {
		t.Fatal(err, out)
	}
	jsontest.Same(t, "request", []byte(docRequest), out.Body.Flat())
	if p, err := (codec{}).Peek(w); err != nil || p.Model != "volc.seedasr.auc" {
		t.Error(p, err)
	}

	// the task id and the container are required; the audio goes by URL
	r = &neutral.TranscriptionRequest{Model: "volc.bigasr.auc", Audio: neutral.Media{Data: []byte("x")}}
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	for _, want := range [][2]string{{"extra[" + Name + "][@request_id]", "field_required"}, {"input.container", "field_required"},
		{"audio", "media_source_unrepresentable"}} {
		if !dialecttest.Has(d, want[0], want[1]) {
			t.Errorf("no %s at %s: %v", want[1], want[0], d.Issues)
		}
	}
	r = &neutral.TranscriptionRequest{Model: "volc.bigasr.auc", Audio: neutral.Media{URL: "https://x/a.wav"}, Input: neutral.AudioFormat{Container: "wav"},
		Timestamps: []string{"word"}}
	SetRequestID(r, taskID)
	d = &wire.Diagnosis{}
	codec{}.CheckRequest(r, wire.EncodeOptions{}, d)
	if len(d.Issues) > 0 {
		t.Fatal(d.Issues)
	}
	out, _ = codec{}.EncodeRequest(r, wire.EncodeOptions{})
	jsontest.Same(t, "encode", []byte(`{"audio":{"url":"https://x/a.wav","format":"wav"},"request":{"model_name":"bigmodel","show_utterances":true}}`), out.Body.Flat())
}

func TestJobs(t *testing.T) {
	p := codec{}.EncodePoll("volc.seedasr.auc/" + taskID)
	if p.Path != QueryPath || p.Method != "POST" || string(p.Body.Flat()) != "{}" || p.Headers.Get(vsapi.ResourceHeader) != "volc.seedasr.auc" ||
		p.Headers.Get(vsapi.RequestHeader) != taskID {
		t.Fatal(p)
	}
	if id, ok := (codec{}).DecodePoll(p.Inbound()); !ok || id != "volc.seedasr.auc/"+taskID {
		t.Error(id, ok)
	}
	if _, ok := (codec{}).DecodePoll(&wire.Inbound{Method: "POST", Path: SubmitPath, Headers: p.Headers}); ok {
		t.Error("a submit read as a poll")
	}
}

func answer(code, msg, body string) *wire.Response {
	h := http.Header{}
	h.Set(vsapi.StatusHeader, code)
	h.Set(vsapi.MessageHeader, msg)
	h.Set(vsapi.LogIDHeader, "202407261553070FACFE6D19421815D605")
	return &wire.Response{Status: 200, Headers: h, Body: []byte(body)}
}

func TestResponses(t *testing.T) {
	for _, c := range []struct {
		code, msg, body string
		status          neutral.JobStatus
	}{{"20000000", "OK", "", neutral.JobPending}, {"20000001", "", "", neutral.JobRunning}, {"20000002", "", "", neutral.JobPending},
		{"20000000", "OK", docAnswer, neutral.JobCompleted}, {"45000001", "invalid", "", neutral.JobFailed}} {
		r, err := codec{}.DecodeResponse(answer(c.code, c.msg, c.body))
		if err != nil || r.Job.Status != c.status || r.Job.Detail != c.code {
			t.Fatal(c.code, err, r)
		}
		h := http.Header{}
		b, losses, err := FileRecognition.EncodeResponse(h, r)
		if err != nil || len(losses) > 0 || h.Get(vsapi.StatusHeader) != c.code || (c.body == "") != (len(b) == 0) {
			t.Fatal(c.code, err, losses, h, string(b))
		}
		switch c.status {
		case neutral.JobCompleted:
			if r.Text != "这是字节跳动， 今日头条母公司。" || *r.Seconds != "3.696" || len(r.Segments) != 2 || r.Segments[1].Start != 2.11 || len(r.Words) != 3 ||
				string(r.Segments[0].Extra.Of(Name)["definite"]) != "true" || string(r.Words[0].Extra.Of(Name)["blank_duration"]) != "0" {
				t.Errorf("%+v", r)
			}
		case neutral.JobFailed:
			if e := r.Job.Error; e.Kind != neutral.ErrInvalidRequest || e.Code != "45000001" || e.Message != "invalid" || h.Get(vsapi.MessageHeader) != "invalid" {
				t.Error(e, h)
			}
		}
	}
	// a job of another dialect: its status, and the id the answer does not carry, reported
	h := http.Header{}
	_, _, err := FileRecognition.EncodeResponse(h, &neutral.TranscriptionResponse{Job: &neutral.Job{ID: "x", Status: neutral.JobRunning}})
	if err == nil || !strings.Contains(err.Error(), "job.id") {
		t.Error(err)
	}
	if _, err := (codec{}).DecodeResponse(&wire.Response{Status: 200, Headers: http.Header{}}); err == nil {
		t.Error("an answer without a status decoded")
	}
	if e := (codec{}).DecodeError(answer("45000132", "too large", "")); e.Kind != neutral.ErrTooLarge {
		t.Error(e)
	}
}

// The off-peak edition is another base URL, not other paths: a request for its resource id renders the
// same paths, so a caller sending to the endpoint the catalog serves the id at
// (https://openspeech.bytedance.com/api/v3/auc/bigmodel/idle) reaches .../idle/submit and .../idle/query
// (https://www.volcengine.com/docs/6561/2608618, /2608619).
func TestIdleEndpoint(t *testing.T) {
	r := &neutral.TranscriptionRequest{Model: "volc.bigasr.auc_idle", Audio: neutral.Media{URL: "https://example.com/a.mp3"},
		Input: neutral.AudioFormat{Container: "mpeg_audio", Codec: "mp3"}, Deferred: true}
	SetRequestID(r, taskID)
	const idle = "https://openspeech.bytedance.com/api/v3/auc/bigmodel/idle"
	hr, _, err := FileRecognition.NewRequest(context.Background(), r, dialect.WithBaseURL(idle))
	if err != nil || hr.URL.String() != idle+"/submit" || hr.Header.Get(vsapi.ResourceHeader) != "volc.bigasr.auc_idle" {
		t.Fatalf("%v %v", hr, err)
	}
	p, err := FileRecognition.NewPoll(context.Background(), "volc.bigasr.auc_idle/"+taskID, dialect.WithBaseURL(idle))
	if err != nil || p.URL.String() != idle+"/query" {
		t.Fatalf("%v %v", p, err)
	}
	// a gateway mounting the dialect at either base routes both
	routes := strings.Join(FileRecognition.Routes(), "\n")
	if !strings.Contains(routes, "request POST /submit") || !strings.Contains(routes, "poll POST /query") {
		t.Errorf("%s", routes)
	}
}
