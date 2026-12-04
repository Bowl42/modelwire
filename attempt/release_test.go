package attempt_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
)

// Attempts released one after the other, of every kind and dialect and with limits that run out, each
// read as an attempt made anew reads it: what one held is not another's.
func TestReleaseReuses(t *testing.T) {
	chatT := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("k") {
		case "whole":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, chatBody)
		case "error":
			w.WriteHeader(500)
			io.WriteString(w, `{"error":{"message":"down","type":"server_error"}}`)
		case "slow":
			sse(w)
			<-r.Context().Done()
		default:
			sse(w, chatStream)
		}
	})
	anthT := serve(t, anthropicName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, "event: message_start\n"+
			`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[],"stop_reason":null,"usage":{"input_tokens":5,"output_tokens":1}}}`+"\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	type want struct {
		out           attempt.Outcome
		events, in    int
		streamed      bool
		model, status string
	}
	run := func(tg attempt.Target, r attempt.Request, l attempt.Limits) want {
		a := attempt.Send(context.Background(), tg, r, l)
		n := 0
		for a.Next() {
			n++
		}
		rec := a.Close()
		w := want{rec.Outcome, n, rec.Usage.InputTokens, rec.Streamed, string(rec.Model), ""}
		if rec.Error != nil {
			w.status = rec.Error.Message
		}
		a.Release()
		return w
	}
	cases := []struct {
		tg   attempt.Target
		r    attempt.Request
		l    attempt.Limits
		want want
	}{
		{chatT, streamReq, attempt.Limits{Idle: time.Minute}, want{attempt.Completed, 4, 3, true, "gpt-x", ""}},
		{chatT, attempt.Request{Path: "chat/completions?k=whole", Body: []byte(`{}`)}, attempt.Limits{Whole: time.Minute}, want{attempt.Completed, 0, 1, false, "gpt-x", ""}},
		{anthT, attempt.Request{Path: "messages", Body: []byte(`{"stream":true}`), Stream: true}, attempt.Limits{}, want{attempt.Completed, 2, 5, true, "claude-x", ""}},
		{chatT, attempt.Request{Path: "chat/completions?k=error", Body: []byte(`{}`), Stream: true}, attempt.Limits{}, want{attempt.HTTPError, 0, 0, false, "", "down"}},
		{chatT, attempt.Request{Path: "chat/completions?k=slow", Body: []byte(`{}`), Stream: true}, attempt.Limits{FirstEvent: 20 * time.Millisecond}, want{attempt.FirstEventTimeout, 0, 0, false, "", ""}}, // before the headers
		{chatT, attempt.Request{Path: "chat/completions?k=whole", Body: []byte(`{}`), ReadAs: attempt.ReadWholeByContentType}, attempt.Limits{}, want{attempt.Completed, 0, 1, false, "gpt-x", ""}},
	}
	for round := range 3 {
		for i, tc := range cases {
			if got := run(tc.tg, tc.r, tc.l); got != tc.want {
				t.Fatalf("round %d case %d: %+v, want %+v", round, i, got, tc.want)
			}
		}
	}
}

// Release closes an attempt not closed, and twice is once.
func TestReleaseCloses(t *testing.T) {
	c := newStepClock()
	tg, body := drained(c, step{0, chatStream})
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Clock: c})
	a.Next()
	a.Release()
	a.Release()
	if (*body).closed != 1 {
		t.Fatalf("closed %d", (*body).closed)
	}
}

// Streams that park between their events, released and sent again at once, many times: the reaper of
// parked streams' buffers may still look at one released, which is then not read into (-race tells).
func TestReleaseParkedStreams(t *testing.T) {
	// deltas of one shape at once, remembered, then a wait the stream parks holding them through
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, roleOnly+strings.Repeat("data: "+chatChunk+"\n\n", 8))
		time.Sleep(3 * time.Millisecond)
		more(w, chatStream)
	})
	for i := range 60 {
		a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Idle: time.Minute})
		n := 0
		for a.Next() {
			n++
		}
		if rec := a.Close(); rec.Outcome != attempt.Completed || n != 13 || rec.Usage.OutputTokens != 1 {
			t.Fatalf("%d: %s %v %d events", i, rec.Outcome, rec.Cause, n)
		}
		a.Release()
	}
}
