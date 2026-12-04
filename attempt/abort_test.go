package attempt_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
)

// Abort gives an attempt up where the caller's delivery failed: aborted with the caller's error, its
// terminal event read or not, and never drained.
func TestAbort(t *testing.T) {
	for _, atTerminal := range []bool{false, true} {
		c := newStepClock()
		tg, body := drained(c, step{0, chatStream}, step{0, tail})
		a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Clock: c, DrainBytes: 64 << 10, DrainWait: time.Second})
		for a.Next() {
			if !atTerminal || a.Stream().Facts().Terminal {
				break
			}
		}
		gone := &storageError{"write"}
		rec := a.Abort(gone)
		var se *storageError
		b := *body
		if rec.Outcome != attempt.Aborted || rec.Fault != attempt.FaultCaller || !errors.As(rec.Cause, &se) || se != gone ||
			rec.Terminal != atTerminal || b.eof || b.read != len(chatStream) || b.canceledAtShut || b.closed != 1 {
			t.Fatalf("at terminal %v: %s %v terminal %v body %+v", atTerminal, rec.Outcome, rec.Cause, rec.Terminal, b)
		}
		if rec.Usage.OutputTokens != 1 && atTerminal {
			t.Fatalf("usage %+v", rec.Usage)
		}
		// over: nothing more
		if again := a.Abort(nil); again != rec || again.Cause != rec.Cause || a.Close() != rec || (*body).closed != 1 {
			t.Fatal("not final")
		}
	}
	// nil is ErrClosed; an attempt over already is left as it is
	c := newStepClock()
	tg, _ := drained(c, step{0, chatStream})
	a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Clock: c})
	a.Next()
	if rec := a.Abort(nil); !errors.Is(rec.Cause, attempt.ErrClosed) || rec.Outcome != attempt.Aborted {
		t.Fatalf("%s %v", rec.Outcome, rec.Cause)
	}
	// an error event read is kept
	errEvent := `data: {"error":{"message":"busy","type":"server_error"}}` + "\n\n"
	tg, _ = drained(c, step{0, errEvent})
	a = attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Clock: c})
	if !a.Next() {
		t.Fatal("no error event")
	}
	if rec := a.Abort(errors.New("write")); rec.Outcome != attempt.Aborted || rec.Error == nil || rec.Error.Message != "busy" {
		t.Fatalf("%s %+v", rec.Outcome, rec.Error)
	}
	tg, _ = drained(c, step{0, chatStream})
	a = attempt.Send(context.Background(), tg, streamReq, attempt.Limits{Clock: c})
	for a.Next() {
	}
	if rec := a.Abort(errors.New("late")); rec.Outcome != attempt.Completed || rec.Cause != nil || !rec.Terminal {
		t.Fatalf("%s %v", rec.Outcome, rec.Cause)
	}
}
