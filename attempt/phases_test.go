package attempt_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
)

const roleOnly = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}` + "\n\n"

// paced writes a stream's parts with gap between them: an opening that is no answer, the answer's
// first content, the rest.
func paced(gap time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sse(w, roleOnly)
		time.Sleep(gap)
		more(w, "data: "+chatChunk+"\n\n")
		time.Sleep(gap)
		more(w, chatStream)
	}
}

// more writes the next part of a stream sse started, flushing it.
func more(w http.ResponseWriter, p string) {
	io.WriteString(w, p)
	w.(http.Flusher).Flush()
}

func TestFirstEventTimeout(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{FirstEvent: 50 * time.Millisecond}))
	if rec.Outcome != attempt.FirstEventTimeout || !errors.Is(rec.Cause, attempt.ErrFirstEventTimeout) || rec.Phase != attempt.PhaseRead {
		t.Fatalf("%+v", rec)
	}
	// a heartbeat is an event
	tg = serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, ": ping\n\n")
		time.Sleep(300 * time.Millisecond)
		more(w, chatStream)
	})
	if rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{FirstEvent: 100 * time.Millisecond})); rec.Outcome != attempt.Completed {
		t.Fatalf("a heartbeat first: %+v", rec)
	}
}

// Whole bounds a whole answer from the start, Idle's renewals on its bytes notwithstanding; a stream's
// headers stop it.
func TestWholeTimeout(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for i := range chatBody {
			io.WriteString(w, chatBody[i:i+1])
			w.(http.Flusher).Flush()
			time.Sleep(5 * time.Millisecond)
		}
	})
	whole := attempt.Request{Path: "chat/completions", Body: []byte(`{"model":"m"}`)}
	rec := attempt.Send(context.Background(), tg, whole, attempt.Limits{Whole: 150 * time.Millisecond, Idle: time.Second}).Close()
	if rec.Outcome != attempt.WholeTimeout || !errors.Is(rec.Cause, attempt.ErrWholeTimeout) {
		t.Fatalf("%+v", rec)
	}
	st := serve(t, chatName, paced(150*time.Millisecond))
	if rec := drain(attempt.Send(context.Background(), st, streamReq, attempt.Limits{Whole: 100 * time.Millisecond})); rec.Outcome != attempt.Completed {
		t.Fatalf("a stream: %+v", rec)
	}
}

// Think bounds the waits before the answer starts, Idle those after.
func TestThink(t *testing.T) {
	tg := serve(t, chatName, paced(300*time.Millisecond))
	// the wait before the answer is within Think, the one after over Idle
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Think: 2 * time.Second, Idle: 100 * time.Millisecond}))
	if rec.Outcome != attempt.IdleTimeout || rec.Events != 2 {
		t.Fatalf("idle after the answer: %+v", rec)
	}
	// both within
	if rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Think: 2 * time.Second, Idle: 2 * time.Second})); rec.Outcome != attempt.Completed {
		t.Fatalf("%+v", rec)
	}
	// Think over the wait before the answer
	if rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Think: 100 * time.Millisecond, Idle: 2 * time.Second})); rec.Outcome != attempt.IdleTimeout || rec.Events != 1 {
		t.Fatalf("think: %+v", rec)
	}
}

// With ManualAnswer the answer starts only where the caller says.
func TestManualAnswer(t *testing.T) {
	tg := serve(t, chatName, paced(300*time.Millisecond))
	l := attempt.Limits{Think: 2 * time.Second, Idle: 100 * time.Millisecond, ManualAnswer: true}
	if rec := drain(attempt.Send(context.Background(), tg, streamReq, l)); rec.Outcome != attempt.Completed {
		t.Fatalf("never answered: %+v", rec)
	}
	a := attempt.Send(context.Background(), tg, streamReq, l)
	for a.Next() {
		a.Answered() // at the opening already
	}
	if rec := a.Close(); rec.Outcome != attempt.IdleTimeout || rec.Events != 1 {
		t.Fatalf("answered at the opening: %+v", rec)
	}
}

// With HeldCounts the time the caller holds an event counts.
func TestHeldCounts(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Idle: 100 * time.Millisecond, HeldCounts: true})
	for a.Next() {
		time.Sleep(300 * time.Millisecond)
	}
	if rec := a.Close(); rec.Outcome != attempt.IdleTimeout {
		t.Fatalf("%+v", rec)
	}
}

// fakeClock is a test's time: it never runs out, and tells what was asked of it.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []time.Duration
	resets []time.Duration
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) AfterFunc(d time.Duration, f func()) attempt.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timers = append(c.timers, d)
	return &fakeTimer{c}
}

// fakeTimer tells its clock what it is set for.
type fakeTimer struct{ c *fakeClock }

func (*fakeTimer) Stop() bool { return true }

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	t.c.resets = append(t.c.resets, d)
	return true
}

// The record's times and the limits' timer are the Clock's: one timer, set for the earliest limit.
func TestClock(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	c := &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{FirstByte: time.Hour, Idle: time.Minute, Clock: c}))
	if rec.Outcome != attempt.Completed || !rec.Start.Equal(c.now) || !rec.End.Equal(c.now) || !rec.FirstEvent.Equal(c.now) {
		t.Fatalf("%+v", rec)
	}
	if len(c.timers) != 1 || c.timers[0] != time.Hour || len(c.resets) == 0 || c.resets[0] != time.Minute {
		t.Errorf("timers %v, set again %v", c.timers, c.resets)
	}
}

// A stream whose terminal event was read is complete, however long the caller held it.
func TestHeldTerminalCompletes(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Idle: 100 * time.Millisecond, HeldCounts: true})
	held := false
	for a.Next() {
		if a.Stream().Facts().Terminal {
			time.Sleep(300 * time.Millisecond)
			held = true
		}
	}
	if rec := a.Close(); rec.Outcome != attempt.Completed || !held {
		t.Fatalf("held %v: %+v", held, rec)
	}
}
