package attempt_test

import (
	"context"
	"errors"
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
