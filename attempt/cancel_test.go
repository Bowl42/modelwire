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

// errLate is a caller's own deadline running out.
var errLate = errors.New("first content late")

// Cancel, from another goroutine, ends a stream waiting on its upstream at its next step: aborted, the
// caller's cause its Cause.
func TestCancelStream(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, roleOnly)
		<-r.Context().Done()
	})
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Idle: time.Minute})
	if !a.Next() {
		t.Fatal(a.Record())
	}
	time.AfterFunc(20*time.Millisecond, func() { a.Cancel(errLate) })
	for a.Next() {
	}
	rec := a.Close()
	if rec.Outcome != attempt.Aborted || !errors.Is(rec.Cause, errLate) || rec.Fault != attempt.FaultCaller || rec.Events != 1 {
		t.Fatalf("%s %v %s %d", rec.Outcome, rec.Cause, rec.Fault, rec.Events)
	}
}

// Cancel with no cause ends the attempt with ErrCanceled; on an attempt over, it does nothing.
func TestCancelNoCauseAndOver(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{})
	time.AfterFunc(20*time.Millisecond, func() { a.Cancel(nil) })
	if rec := drain(a); rec.Outcome != attempt.Aborted || !errors.Is(rec.Cause, attempt.ErrCanceled) {
		t.Fatalf("%s %v", rec.Outcome, rec.Cause)
	}

	ok := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	b := attempt.Send(context.Background(), ok, streamReq, attempt.Limits{})
	rec := drain(b)
	b.Cancel(errLate)
	if rec.Outcome != attempt.Completed || rec.Cause != nil {
		t.Fatalf("%s %v", rec.Outcome, rec.Cause)
	}
}

// A limit that ran out before the caller cancelled is the attempt's end.
func TestCancelAfterLimit(t *testing.T) {
	c := newStepClock()
	tg, _ := drained(c, step{0, roleOnly}, step{2 * time.Second, chatStream})
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Clock: c, Idle: time.Second, HeldCounts: true})
	a.Next()
	c.advance(2 * time.Second)
	a.Cancel(errLate)
	for a.Next() {
	}
	if rec := a.Close(); rec.Outcome != attempt.IdleTimeout {
		t.Fatalf("%s %v", rec.Outcome, rec.Cause)
	}
}

// Close after Cancel, before the next step, records the caller's cause.
func TestCancelThenClose(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, roleOnly)
		<-r.Context().Done()
	})
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{})
	a.Next()
	a.Cancel(errLate)
	if rec := a.Close(); rec.Outcome != attempt.Aborted || !errors.Is(rec.Cause, errLate) {
		t.Fatalf("%s %v", rec.Outcome, rec.Cause)
	}
}

// OnStart gives the cancel before the request is built: cancelled while it is built, while the headers
// are awaited, or while an error's body is read, the attempt ends there, aborted, the caller's cause its
// Cause, and its status what had come by then.
func TestOnStartCancel(t *testing.T) {
	wait := make(chan struct{})
	t.Cleanup(func() { close(wait) })
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("k") {
		case "headers":
			select {
			case <-r.Context().Done():
			case <-wait:
			}
		case "body":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "73")
			w.WriteHeader(429)
			io.WriteString(w, `{"error":`)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	})
	late := func(cancel context.CancelCauseFunc) { time.AfterFunc(30*time.Millisecond, func() { cancel(errLate) }) }
	for _, tc := range []struct {
		name   string
		r      attempt.Request
		status int
		phase  attempt.Phase
	}{
		{"build", attempt.Request{Stream: true, OnStart: late, Build: func(ctx context.Context) (*http.Request, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}, 0, attempt.PhaseBuild},
		{"headers", attempt.Request{Path: "chat/completions?k=headers", Body: []byte(`{}`), Stream: true, OnStart: late}, 0, attempt.PhaseSend},
		{"error body", attempt.Request{Path: "chat/completions?k=body", Body: []byte(`{}`), Stream: true, OnStart: late}, 429, attempt.PhaseRead},
	} {
		rec := drain(attempt.Send(context.Background(), tg, tc.r, attempt.Limits{}))
		if rec.Outcome != attempt.Aborted || !errors.Is(rec.Cause, errLate) || rec.Status != tc.status || rec.Phase != tc.phase || rec.Local {
			t.Errorf("%s: %s %v status %d phase %s local %v", tc.name, rec.Outcome, rec.Cause, rec.Status, rec.Phase, rec.Local)
		}
	}
}

// OnStart's cancel stays the cancel of its own attempt: called after the attempt was released and used
// again, it cancels nothing of the attempt after.
func TestOnStartCancelAfterRelease(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	var old context.CancelCauseFunc
	r := streamReq
	r.OnStart = func(c context.CancelCauseFunc) { old = c }
	a := attempt.Send(context.Background(), tg, r, attempt.Limits{})
	drain(a)
	a.Release()
	for range 20 {
		b := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{})
		if !b.Next() {
			t.Fatal(b.Record())
		}
		old(errLate)
		if rec := drain(b); rec.Outcome != attempt.Completed {
			t.Fatalf("%s %v", rec.Outcome, rec.Cause)
		}
		b.Release()
	}
}
