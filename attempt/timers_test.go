package attempt_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
)

const toolName = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"t1","type":"function","function":{"name":"f","arguments":""}}]},"finish_reason":null}]}` + "\n\n"

const toolArgs = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":1}"}}]},"finish_reason":null}]}` + "\n\n"

// beats keeps a stream alive with comments every d until the request ends.
func beats(w http.ResponseWriter, r *http.Request, d time.Duration) {
	for {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(d):
			io.WriteString(w, ": keep-alive\n\n")
			w.(http.Flusher).Flush()
		}
	}
}

func TestFirstByteTimeout(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	rec := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{FirstByte: 50 * time.Millisecond}).Close()
	if rec.Outcome != attempt.FirstByteTimeout || rec.Class != attempt.ClassTimeout || !errors.Is(rec.Cause, attempt.ErrFirstByteTimeout) {
		t.Fatalf("%+v", rec)
	}
	if rec.Status != 0 || !rec.Headers.IsZero() {
		t.Fatalf("%+v", rec)
	}
}

func TestFirstContentTimeoutBeforeHeaders(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	rec := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{FirstContent: 50 * time.Millisecond}).Close()
	if rec.Outcome != attempt.FirstContentTimeout || !errors.Is(rec.Cause, attempt.ErrFirstContentTimeout) {
		t.Fatalf("%+v", rec)
	}
}

func TestFirstContentTimeoutHeartbeatsOnly(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w)
		beats(w, r, 10*time.Millisecond)
	})
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{FirstContent: 100 * time.Millisecond, Idle: time.Minute}))
	if rec.Outcome != attempt.FirstContentTimeout || rec.Events == 0 || rec.Visible {
		t.Fatalf("%+v", rec)
	}
}

func TestFirstContentWaitsForArguments(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, toolName)
		beats(w, r, 10*time.Millisecond)
	})
	l := attempt.Limits{FirstContent: 100 * time.Millisecond, ContentArgs: true}
	rec := drain(attempt.Send(context.Background(), tg, streamReq, l))
	if rec.Outcome != attempt.FirstContentTimeout || !rec.Visible || !rec.FirstContent.IsZero() {
		t.Fatalf("a tool's name alone is visible but not content: %+v", rec)
	}

	tg = serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, toolName, toolArgs)
		beats(w, r, 10*time.Millisecond)
	})
	a := attempt.Send(context.Background(), tg, streamReq, l)
	for a.Next() {
		if !a.Record().FirstContent.IsZero() {
			break
		}
	}
	if rec := a.Close(); rec.FirstContent.IsZero() || rec.Outcome != attempt.Aborted || !errors.Is(rec.Cause, attempt.ErrClosed) {
		t.Fatalf("%+v", rec)
	}
}

func TestIdleOnContent(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		sse(w, "data: "+chatChunk+"\n\n")
		beats(w, r, 10*time.Millisecond)
	}
	// heartbeats do not renew an idle limit on content
	tg := serve(t, chatName, handler)
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Idle: 100 * time.Millisecond, IdleOn: attempt.Content}))
	if rec.Outcome != attempt.IdleTimeout || rec.Class != attempt.ClassTimeout || !errors.Is(rec.Cause, attempt.ErrIdleTimeout) {
		t.Fatalf("%+v", rec)
	}
	// they renew one on any event: the caller's context ends it instead
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	rec = drain(attempt.Send(ctx, tg, streamReq, attempt.Limits{Idle: 400 * time.Millisecond}))
	if rec.Outcome != attempt.Aborted || rec.Fault != attempt.FaultCaller || !errors.Is(rec.Cause, context.DeadlineExceeded) {
		t.Fatalf("%+v", rec)
	}
}

func TestIdleWholeBody(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, chatBody[:10])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	rec := attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions", Body: []byte(`{}`)}, attempt.Limits{Idle: 50 * time.Millisecond}).Close()
	if rec.Outcome != attempt.IdleTimeout {
		t.Fatalf("%+v", rec)
	}
}

func TestAbortedByCaller(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, "data: "+chatChunk+"\n\n")
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	a := attempt.Send(ctx, tg, streamReq, attempt.Limits{Idle: time.Minute})
	if !a.Next() {
		t.Fatalf("%+v", a.Record())
	}
	cancel()
	rec := drain(a)
	if rec.Outcome != attempt.Aborted || !errors.Is(rec.Cause, context.Canceled) || rec.Events != 1 {
		t.Fatalf("%+v", rec)
	}
}

func TestCloseAfterTerminalCompletes(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{})
	for i := 0; i < 4; i++ {
		if !a.Next() {
			t.Fatal(i)
		}
	}
	if rec := a.Close(); rec.Outcome != attempt.Completed || rec.Usage.OutputTokens != 1 {
		t.Fatalf("%+v", rec)
	}
}

// The limits stand still while the caller holds an event: a slow client is not the upstream's.
func TestCallerHoldingIsNotCounted(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, ": hello\n\n")
		time.Sleep(30 * time.Millisecond)
		sse(w, chatStream)
	})
	l := attempt.Limits{FirstContent: 150 * time.Millisecond, Idle: 150 * time.Millisecond, IdleOn: attempt.Content}
	a := attempt.Send(context.Background(), tg, streamReq, l)
	time.Sleep(300 * time.Millisecond) // before the first Next
	for a.Next() {
		time.Sleep(300 * time.Millisecond) // holding each event
	}
	if rec := a.Close(); rec.Outcome != attempt.Completed {
		t.Fatalf("%+v", rec)
	}
}

func TestErrorBodyIdle(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, `{"error":`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	rec := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Idle: 100 * time.Millisecond}).Close()
	if rec.Outcome != attempt.IdleTimeout || rec.Status != 500 || rec.Error == nil {
		t.Fatalf("%+v", rec)
	}
	// an error status's headers stop the first-content limit
	tg = serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.(http.Flusher).Flush()
		time.Sleep(150 * time.Millisecond)
		io.WriteString(w, `{"error":{"message":"down","type":"server_error"}}`)
	})
	rec = attempt.Send(context.Background(), tg, streamReq, attempt.Limits{FirstContent: 50 * time.Millisecond}).Close()
	if rec.Outcome != attempt.HTTPError || rec.Class != attempt.ClassServer {
		t.Fatalf("%+v", rec)
	}
}
