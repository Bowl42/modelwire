package attempt_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
	"github.com/Bowl42/modelwire/upstream"
)

// drainBody is a stepBody that tells how far it was read, and whether the request's context had ended
// when it was closed.
type drainBody struct {
	stepBody
	read           int
	eof            bool
	closed         int
	canceledAtShut bool
	onTail         func() // called at the read of the last step, before it is read
}

func (b *drainBody) Read(p []byte) (int, error) {
	if len(b.steps) == 1 && b.r.Len() == 0 && b.onTail != nil {
		b.onTail()
	}
	n, err := b.stepBody.Read(p)
	b.read += n
	if err == io.EOF {
		b.eof = true
	}
	return n, err
}

func (b *drainBody) Close() error {
	b.closed++
	b.canceledAtShut = b.ctx.Err() != nil
	return nil
}

// drained is a stream target whose body is steps, and the body it answered with.
func drained(c *stepClock, steps ...step) (attempt.Target, **drainBody) {
	var body *drainBody
	return attempt.Target{
		Client: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			body = &drainBody{stepBody: stepBody{ctx: r.Context(), c: c, steps: steps}}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, ContentLength: -1,
				Body: body, Request: r}, nil
		})},
		Dialect: &upstream.Dialect{Name: chatName, BaseURL: "http://upstream.invalid/v1"},
	}, &body
}

const tail = ": after the end\n\n"

// A completed stream's body is read to its end, bounded, before the attempt's context ends and the body
// closes; ended by Next or by Close after the terminal event alike.
func TestDrainAfterTerminal(t *testing.T) {
	for _, closeAtTerminal := range []bool{false, true} {
		c := newStepClock()
		tg, body := drained(c, step{0, chatStream}, step{time.Millisecond, tail})
		a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Clock: c, DrainBytes: 64 << 10, DrainWait: 100 * time.Millisecond})
		for a.Next() {
			if closeAtTerminal && a.Stream().Facts().Terminal {
				break
			}
		}
		end := c.now
		rec := a.Close()
		b := *body
		if rec.Outcome != attempt.Completed || rec.Cause != nil || !b.eof || b.canceledAtShut || b.closed != 1 || b.read != len(chatStream)+len(tail) {
			t.Fatalf("close at terminal %v: %s %v body %+v", closeAtTerminal, rec.Outcome, rec.Cause, b)
		}
		if !rec.End.Before(c.now) || rec.End.After(end) {
			t.Fatalf("End %v is not the terminal event's read (%v), before the drain (%v)", rec.End, end, c.now)
		}
	}
}

// The drain stops at its bytes, at its time, at a failing read or at the caller's context ending, and
// the record stays complete.
func TestDrainBounded(t *testing.T) {
	long := strings.Repeat(": pad\n\n", 100)
	lim := func(c *stepClock) attempt.Limits {
		return attempt.Limits{Clock: c, DrainBytes: 64, DrainWait: 100 * time.Millisecond, Idle: 10 * time.Millisecond}
	}
	for _, tc := range []struct {
		name   string
		steps  []step
		cancel bool
		read   int
		eof    bool
	}{
		{"bytes", []step{{0, chatStream}, {0, long}}, false, len(chatStream) + 64, false},
		{"time", []step{{0, chatStream}, {time.Second, tail}}, false, len(chatStream), false},
		{"caller", []step{{0, chatStream}, {0, tail}}, true, len(chatStream), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newStepClock()
			tg, body := drained(c, tc.steps...)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a := attempt.Send(ctx, tg, streamReq, lim(c))
			for a.Next() {
				if tc.cancel && a.Stream().Facts().Terminal {
					(*body).onTail = cancel
				}
			}
			rec := a.Close()
			b := *body
			if rec.Outcome != attempt.Completed || rec.Cause != nil || b.read != tc.read || b.eof != tc.eof || b.closed != 1 {
				t.Fatalf("%s %v body %+v", rec.Outcome, rec.Cause, b)
			}
		})
	}
}

// Without both limits, or for a stream that did not complete, nothing is drained; the body is closed
// before the attempt's context ends all the same.
func TestNoDrain(t *testing.T) {
	errEvent := `data: {"error":{"message":"down","type":"server_error"}}` + "\n\n"
	for _, tc := range []struct {
		name  string
		first string
		lim   attempt.Limits
		early bool
	}{
		{"no limits", chatStream, attempt.Limits{}, false},
		{"bytes only", chatStream, attempt.Limits{DrainBytes: 64 << 10}, false},
		{"error event", errEvent, attempt.Limits{DrainBytes: 64 << 10, DrainWait: time.Second}, false},
		{"closed early", "data: " + chatChunk + "\n\n", attempt.Limits{DrainBytes: 64 << 10, DrainWait: time.Second}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newStepClock()
			tg, body := drained(c, step{0, tc.first}, step{0, tail})
			tc.lim.Clock = c
			a := attempt.Send(context.Background(), tg, streamReq, tc.lim)
			for a.Next() {
				if tc.early {
					break
				}
			}
			a.Close()
			if b := *body; b.eof || b.read != len(tc.first) || b.canceledAtShut || b.closed != 1 {
				t.Fatalf("drained: %+v", b)
			}
		})
	}
}
