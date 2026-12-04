package attempt_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/patch"
)

// storageError is a caller's own error type, for errors.As to find through the record.
type storageError struct{ op string }

func (e *storageError) Error() string { return "storage: " + e.op }

type failingSigner struct{}

func (failingSigner) Sign(*http.Request) error { return &storageError{"sign"} }

// failingAt fails every read past its first n bytes.
type failingAt struct {
	b []byte
	n int64
}

func (f failingAt) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) > f.n {
		return 0, &storageError{"read"}
	}
	return copy(p, f.b[off:]), nil
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, &storageError{"body"} }
func (failingBody) Close() error             { return nil }

// failingStore fails to open a piece.
type failingStore struct{}

func (failingStore) Spill() (io.WriteCloser, uint64, error) { return nil, 0, &storageError{"spill"} }
func (failingStore) Open(uint64) (io.ReadCloser, error)     { return nil, &storageError{"open"} }

// local checks a record of a failure in the caller's part: Local, class local, fault caller, the phase,
// and the caller's error found through Cause.
func local(t *testing.T, rec *attempt.Record, o attempt.Outcome, ph attempt.Phase, op string) {
	t.Helper()
	var se *storageError
	if rec.Outcome != o || !rec.Local || rec.Class != attempt.ClassLocal || rec.Fault != attempt.FaultCaller || rec.Phase != ph ||
		!errors.As(rec.Cause, &se) || se.op != op {
		t.Fatalf("%s: outcome %q local %v class %q fault %q phase %q cause %v", op, rec.Outcome, rec.Local, rec.Class, rec.Fault, rec.Phase, rec.Cause)
	}
}

// A part the caller gave that fails is the caller's failure, at the phase it failed in, its error kept.
func TestLocalFailures(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	body := []byte(`{"model":"m","stream":true}`)

	signed := tg
	signed.Signer = failingSigner{}
	local(t, attempt.Send(context.Background(), signed, streamReq, attempt.Limits{}).Close(), attempt.RequestError, attempt.PhaseSign, "sign")

	// read while the patch reads it
	r := attempt.Request{Path: "chat/completions", BodyAt: failingAt{body, 4}, Size: int64(len(body)), Stream: true, Patch: patch.New(patch.Model("n"))}
	local(t, attempt.Send(context.Background(), tg, r, attempt.Limits{}).Close(), attempt.RequestError, attempt.PhaseBuild, "read")

	// read while it is sent
	r.Patch = nil
	local(t, attempt.Send(context.Background(), tg, r, attempt.Limits{}).Close(), attempt.ConnectError, attempt.PhaseSend, "read")

	// a source shorter than its size
	short := attempt.Request{Path: "chat/completions", BodyAt: bytes.NewReader(body[:5]), Size: int64(len(body)), Stream: true}
	if rec := attempt.Send(context.Background(), tg, short, attempt.Limits{}).Close(); rec.Outcome != attempt.ConnectError || !rec.Local || rec.Phase != attempt.PhaseSend {
		t.Errorf("short source: %q %v %q %v", rec.Outcome, rec.Local, rec.Phase, rec.Cause)
	}

	// an *http.Request's body is the caller's reader: its error is found in Cause
	req, _ := http.NewRequest("POST", tg.Dialect.BaseURL+"/chat/completions", failingBody{})
	rec := attempt.Send(context.Background(), tg, attempt.Request{HTTP: req, Stream: true}, attempt.Limits{}).Close()
	var se *storageError
	if rec.Outcome != attempt.ConnectError || rec.Phase != attempt.PhaseSend || !errors.As(rec.Cause, &se) {
		t.Errorf("an *http.Request's body: %+v", rec)
	}

	// the store of large events
	long := strings.Repeat("x", 200)
	big := "data: " + strings.Replace(chatChunk, `"Hi"`, `"`+long+`"`, 1) + "\n\n"
	tg2 := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, big, "data: [DONE]\n\n") })
	a := attempt.Send(context.Background(), tg2, streamReq, attempt.Limits{}, dialect.WithLargeEvents(failingStore{}, 100, 50))
	rec = drain(a)
	local(t, rec, attempt.BadResponse, attempt.PhaseRead, "spill")
	if !errors.Is(rec.Cause, dialect.ErrStore) {
		t.Errorf("cause %v", rec.Cause)
	}
}

// Every attempt says where it ended; one that did not fail in the caller's part is not Local.
func TestPhases(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	if rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{})); rec.Phase != attempt.PhaseRead || rec.Local {
		t.Errorf("completed: %q %v", rec.Phase, rec.Local)
	}
	if rec := attempt.Send(context.Background(), tg, attempt.Request{Path: "x", Body: []byte(`not json`), Patch: patch.New(patch.Model("n"))}, attempt.Limits{}).Close(); rec.Phase != attempt.PhaseBuild || rec.Local || rec.Class != attempt.ClassRequestBuild {
		t.Errorf("a body the patch refuses: %q %v %q", rec.Phase, rec.Local, rec.Class)
	}
	slow := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { time.Sleep(200 * time.Millisecond); sse(w, chatStream) })
	if rec := attempt.Send(context.Background(), slow, streamReq, attempt.Limits{FirstByte: 20 * time.Millisecond}).Close(); rec.Outcome != attempt.FirstByteTimeout || rec.Phase != attempt.PhaseSend || rec.Local {
		t.Errorf("first byte: %q %q %v", rec.Outcome, rec.Phase, rec.Local)
	}
}

// slowSigner waits for the request's context, and fails with it.
type slowSigner struct{}

func (slowSigner) Sign(r *http.Request) error {
	<-r.Context().Done()
	return r.Context().Err()
}

// A part the caller gave that fails because the attempt's time ran out is the timeout, not the caller's.
func TestLocalNotForTimeouts(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	tg.Signer = slowSigner{}
	rec := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{FirstByte: 20 * time.Millisecond}).Close()
	if rec.Outcome != attempt.FirstByteTimeout || rec.Local || rec.Phase != attempt.PhaseSign {
		t.Fatalf("%q %v %q %v", rec.Outcome, rec.Local, rec.Phase, rec.Cause)
	}
}

// A whole answer read as a skeleton whose store fails is the caller's failure.
func TestLocalStoreWhole(t *testing.T) {
	long := strings.Repeat("x", 4<<10)
	body := strings.Replace(chatBody, `"hi"`, `"`+long+`"`, 1)
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	})
	rec := attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions", Body: []byte(`{"model":"m"}`)}, attempt.Limits{},
		dialect.WithLargeEvents(failingStore{}, 1<<10, 1<<10)).Close()
	local(t, rec, attempt.BadResponse, attempt.PhaseRead, "spill")
}
