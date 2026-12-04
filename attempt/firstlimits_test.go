package attempt_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
	"github.com/Bowl42/modelwire/upstream"
)

// stepClock is a test's time that moves only when told (advance), running the timers due on the way in
// order, on the test's goroutine.
type stepClock struct {
	now    time.Time
	timers []*stepTimer
}

type stepTimer struct {
	c   *stepClock
	due time.Time
	f   func()
	on  bool
}

func newStepClock() *stepClock { return &stepClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)} }

func (c *stepClock) Now() time.Time { return c.now }

func (c *stepClock) AfterFunc(d time.Duration, f func()) attempt.Timer {
	t := &stepTimer{c: c, due: c.now.Add(d), f: f, on: true}
	c.timers = append(c.timers, t)
	return t
}

func (t *stepTimer) Stop() bool { on := t.on; t.on = false; return on }

func (t *stepTimer) Reset(d time.Duration) bool {
	on := t.on
	t.on, t.due = true, t.c.now.Add(d)
	return on
}

func (c *stepClock) advance(d time.Duration) {
	end := c.now.Add(d)
	for {
		var next *stepTimer
		for _, t := range c.timers {
			if t.on && !t.due.After(end) && (next == nil || t.due.Before(next.due)) {
				next = t
			}
		}
		if next == nil {
			break
		}
		c.now, next.on = next.due, false
		next.f()
	}
	c.now = end
}

// step is a part of a body that comes after a wait.
type step struct {
	wait time.Duration
	text string
}

// stepBody is a body whose parts come as the clock moves; a read after the request's context ended
// fails as a transport's does.
type stepBody struct {
	ctx   context.Context
	c     *stepClock
	steps []step
	r     strings.Reader
}

func (b *stepBody) Read(p []byte) (int, error) {
	for b.r.Len() == 0 {
		if len(b.steps) == 0 {
			return 0, io.EOF
		}
		b.c.advance(b.steps[0].wait)
		b.r.Reset(b.steps[0].text)
		b.steps = b.steps[1:]
	}
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	return b.r.Read(p)
}

func (*stepBody) Close() error { return nil }

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// stepped is a target whose upstream answers status with Content-Type ct at once, its body's parts
// coming as steps say.
func stepped(c *stepClock, status int, ct string, steps ...step) attempt.Target {
	return attempt.Target{
		Client: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {ct}}, ContentLength: -1,
				Body: &stepBody{ctx: r.Context(), c: c, steps: steps}, Request: r}, nil
		})},
		Dialect: &upstream.Dialect{Name: chatName, BaseURL: "http://upstream.invalid/v1"},
	}
}

var wholeReq = attempt.Request{Path: "chat/completions", Body: []byte(`{"model":"m"}`)}

// Without the switches, Think and Idle run from a stream's headers and Idle over a whole body, and the
// first limits stop at the headers; with them, the limit of what was asked bounds the start of what came.
func TestFirstLimitsLifecycle(t *testing.T) {
	sec := time.Second
	byType := func(r attempt.Request) attempt.Request { r.ReadAs = attempt.ReadByContentType; return r }
	for _, tc := range []struct {
		name   string
		req    attempt.Request
		status int
		ct     string
		steps  []step
		lim    attempt.Limits
		want   attempt.Outcome
	}{
		{"think from the headers", streamReq, 200, "text/event-stream", []step{{3 * sec, chatStream}},
			attempt.Limits{FirstEvent: 10 * sec, Think: 2 * sec, Idle: sec}, attempt.IdleTimeout},
		{"think from the first event", streamReq, 200, "text/event-stream", []step{{3 * sec, chatStream}},
			attempt.Limits{FirstEvent: 10 * sec, Think: 2 * sec, Idle: sec, IdleFromFirstEvent: true}, attempt.Completed},
		{"think after the first event", streamReq, 200, "text/event-stream", []step{{3 * sec, roleOnly}, {3 * sec, chatStream}},
			attempt.Limits{FirstEvent: 10 * sec, Think: 2 * sec, Idle: sec, IdleFromFirstEvent: true}, attempt.IdleTimeout},
		{"no first limit, no limit before the first event", streamReq, 200, "text/event-stream", []step{{time.Hour, chatStream}},
			attempt.Limits{Think: 2 * sec, Idle: sec, IdleFromFirstEvent: true}, attempt.Completed},

		{"idle over a whole body", wholeReq, 200, "application/json", []step{{3 * sec, chatBody}},
			attempt.Limits{Whole: 10 * sec, Idle: 2 * sec}, attempt.IdleTimeout},
		{"no idle over a whole body", wholeReq, 200, "application/json", []step{{3 * sec, chatBody}},
			attempt.Limits{Whole: 10 * sec, Idle: 2 * sec, StreamIdleOnly: true}, attempt.Completed},
		{"stream idle kept", streamReq, 200, "text/event-stream", []step{{0, roleOnly}, {3 * sec, chatStream}},
			attempt.Limits{Idle: 2 * sec, StreamIdleOnly: true}, attempt.IdleTimeout},

		{"stream asked, whole came: first event stops at the headers", byType(streamReq), 200, "application/json", []step{{3 * sec, chatBody}},
			attempt.Limits{FirstEvent: 2 * sec}, attempt.Completed},
		{"stream asked, whole came: first event kept", byType(streamReq), 200, "application/json", []step{{3 * sec, chatBody}},
			attempt.Limits{FirstEvent: 2 * sec, KeepFirst: true}, attempt.FirstEventTimeout},
		{"stream asked, whole came in time", byType(streamReq), 200, "application/json", []step{{sec, chatBody}},
			attempt.Limits{FirstEvent: 2 * sec, KeepFirst: true}, attempt.Completed},
		{"whole asked, stream came: whole stops at the headers", byType(wholeReq), 200, "text/event-stream", []step{{3 * sec, chatStream}},
			attempt.Limits{Whole: 2 * sec}, attempt.Completed},
		{"whole asked, stream came: whole kept", byType(wholeReq), 200, "text/event-stream", []step{{3 * sec, chatStream}},
			attempt.Limits{Whole: 2 * sec, KeepFirst: true}, attempt.WholeTimeout},
		{"whole asked, stream came: first event in time", byType(wholeReq), 200, "text/event-stream", []step{{3 * sec, chatStream}},
			attempt.Limits{Whole: 10 * sec, KeepFirst: true, Think: 10 * sec, Idle: 10 * sec, IdleFromFirstEvent: true}, attempt.Completed},
		{"whole kept ends at the first event", byType(wholeReq), 200, "text/event-stream", []step{{sec, roleOnly}, {5 * sec, chatStream}},
			attempt.Limits{Whole: 4 * sec, KeepFirst: true, Idle: 10 * sec}, attempt.Completed},

		{"error body: first event stops at the headers", streamReq, 500, "application/json", []step{{3 * sec, `{"error":{"message":"down","type":"server_error"}}`}},
			attempt.Limits{FirstEvent: 2 * sec}, attempt.HTTPError},
		{"error body: first event kept", streamReq, 500, "application/json", []step{{3 * sec, `{"error":{"message":"down","type":"server_error"}}`}},
			attempt.Limits{FirstEvent: 2 * sec, KeepFirst: true}, attempt.FirstEventTimeout},
		{"error body: no idle", streamReq, 500, "application/json", []step{{3 * sec, `{"error":{"message":"down","type":"server_error"}}`}},
			attempt.Limits{Idle: sec, StreamIdleOnly: true}, attempt.HTTPError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newStepClock()
			tc.lim.Clock = c
			rec := drain(attempt.Send(context.Background(), stepped(c, tc.status, tc.ct, tc.steps...), tc.req, tc.lim))
			if rec.Outcome != tc.want {
				t.Fatalf("%s %v", rec.Outcome, rec.Cause)
			}
		})
	}
}

// With IdleFromFirstEvent, an answer the caller said started before the first event is bounded by Idle
// from that event, not Think.
func TestIdleFromFirstEventAnswered(t *testing.T) {
	c := newStepClock()
	lim := attempt.Limits{Think: 10 * time.Second, Idle: time.Second, IdleFromFirstEvent: true, ManualAnswer: true, Clock: c}
	a := attempt.Send(context.Background(), stepped(c, 200, "text/event-stream", step{0, roleOnly}, step{2 * time.Second, chatStream}), streamReq, lim)
	a.Answered()
	rec := drain(a)
	if rec.Outcome != attempt.IdleTimeout || !errors.Is(rec.Cause, attempt.ErrIdleTimeout) || rec.Events != 1 {
		t.Fatalf("%s %v %d", rec.Outcome, rec.Cause, rec.Events)
	}
}
