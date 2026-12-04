package attempt_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
)

// With FinishBuffered, a stream whose caller's context ended yields the events it holds whole, their
// usage and terminal event counted, and reads the body no more: complete where the buffer held its end,
// undrained.
func TestFinishBuffered(t *testing.T) {
	first := "data: " + chatChunk + "\n\n"
	rest := chatStream[len(first):] // finish reason, usage, [DONE]
	for _, on := range []bool{false, true} {
		c := newStepClock()
		tg, body := drained(c, step{0, first}, step{0, rest}, step{0, tail})
		ctx, cancel := context.WithCancel(context.Background())
		lim := attempt.Limits{Clock: c, FinishBuffered: on, DrainBytes: 1 << 10, DrainWait: time.Second}
		a := attempt.Send(ctx, tg, streamReq, lim)
		if !a.Next() || !a.Next() { // the second read brings the rest whole into the buffer
			t.Fatal(a.Record())
		}
		read := (*body).read
		cancel()
		n := 0
		for a.Next() {
			n++
		}
		rec := a.Close()
		b := *body
		if b.read != read || b.closed != 1 {
			t.Fatalf("on %v: body read on: %d of %d, closed %d", on, b.read, read, b.closed)
		}
		if on && (rec.Outcome != attempt.Completed || rec.Cause != nil) || !on && (rec.Outcome != attempt.Aborted || !errors.Is(rec.Cause, context.Canceled)) {
			t.Fatalf("on %v: %s %v", on, rec.Outcome, rec.Cause)
		}
		if on && (n != 2 || !rec.Terminal || rec.Usage.OutputTokens != 1 || rec.Events != 4) {
			t.Fatalf("buffered: %d more, terminal %v, usage %+v", n, rec.Terminal, rec.Usage)
		}
		if !on && (n != 0 || rec.Terminal || rec.Usage.OutputTokens != 0) {
			t.Fatalf("not buffered: %d more, terminal %v, usage %+v", n, rec.Terminal, rec.Usage)
		}
	}
}

// What needs the body read ends it: an event cut by the buffer's end is not completed from the network.
func TestFinishBufferedIncomplete(t *testing.T) {
	first := "data: " + chatChunk + "\n\n"
	rest := chatStream[len(first):]
	half := len(rest) / 2
	c := newStepClock()
	tg, body := drained(c, step{0, first + rest[:half]}, step{0, rest[half:]})
	ctx, cancel := context.WithCancel(context.Background())
	a := attempt.Send(ctx, tg, streamReq, attempt.Limits{Clock: c, FinishBuffered: true})
	if !a.Next() {
		t.Fatal(a.Record())
	}
	read := (*body).read
	cancel()
	n := 0
	for a.Next() {
		n++
	}
	rec := a.Close()
	whole := strings.Count(rest[:half], "\n\n")
	if (*body).read != read || n != whole || rec.Outcome != attempt.Aborted || rec.Terminal || !errors.Is(rec.Cause, context.Canceled) {
		t.Fatalf("read %d of %d, %d more of %d, %s %v", (*body).read, read, n, whole, rec.Outcome, rec.Cause)
	}
}

// A limit that runs out is not the caller's leaving: the stream ends at the next Next as before.
func TestFinishBufferedNotForLimits(t *testing.T) {
	c := newStepClock()
	tg, _ := drained(c, step{0, chatStream})
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Clock: c, FinishBuffered: true, Idle: time.Second, HeldCounts: true})
	if !a.Next() {
		t.Fatal(a.Record())
	}
	c.advance(2 * time.Second)
	if a.Next() {
		t.Fatal("an event after the limit")
	}
	if rec := a.Close(); rec.Outcome != attempt.IdleTimeout || rec.Terminal {
		t.Fatalf("%s %v", rec.Outcome, rec.Cause)
	}
}

// An error event the buffer holds is given, and kept: the stream ends aborted, its error the record's.
func TestFinishBufferedErrorEvent(t *testing.T) {
	first := "data: " + chatChunk + "\n\n"
	errEvent := `data: {"error":{"message":"busy","type":"server_error"}}` + "\n\n"
	c := newStepClock()
	tg, body := drained(c, step{0, first}, step{0, first + errEvent + tail})
	ctx, cancel := context.WithCancel(context.Background())
	a := attempt.Send(ctx, tg, streamReq, attempt.Limits{Clock: c, FinishBuffered: true})
	if !a.Next() || !a.Next() {
		t.Fatal(a.Record())
	}
	cancel()
	for a.Next() {
	}
	rec := a.Close()
	if rec.Outcome != attempt.Aborted || !errors.Is(rec.Cause, context.Canceled) || rec.Error == nil || rec.Error.Message != "busy" || (*body).closed != 1 {
		t.Fatalf("%s %v %+v", rec.Outcome, rec.Cause, rec.Error)
	}
}
