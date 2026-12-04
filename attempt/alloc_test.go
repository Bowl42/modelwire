package attempt_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/upstream"
)

// memBody is a response body read from memory, reusable.
type memBody struct{ strings.Reader }

func (*memBody) Close() error { return nil }

type nopStore struct{}

func (nopStore) Spill() (io.WriteCloser, uint64, error) { return nil, 0, io.ErrUnexpectedEOF }
func (nopStore) Open(uint64) (io.ReadCloser, error)     { return nil, io.ErrUnexpectedEOF }

// benchAttempt sends one request built by the caller and reads its answer, as a gateway does: limits,
// a drain, read options apart for a stream and a whole answer, a writer of the events.
func benchAttempt(b *testing.B, stream bool) { benchMode(b, stream, stream, false) }

// benchMode is benchAttempt where the answer may come otherwise than asked: a stream for a whole answer
// asked for (collected).
func benchMode(b *testing.B, stream, streamed, release bool) {
	answer, ct := chatBody, "application/json"
	if streamed {
		answer, ct = chatStream, "text/event-stream"
	}
	body := &memBody{}
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, ContentLength: -1, Body: body}
	tg := attempt.Target{
		Client: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			body.Reset(answer)
			resp.Body, resp.Request = body, r // the attempt wraps the body it is given
			return resp, nil
		})},
		Dialect:   &upstream.Dialect{Name: chatName, BaseURL: "http://upstream.invalid/v1"},
		Redirects: attempt.ClientRedirects,
	}
	reqBody := strings.NewReader(`{"model":"m","messages":[]}`)
	req := attempt.Request{Stream: stream, ReadAs: attempt.ReadWholeByContentType,
		Build: func(ctx context.Context) (*http.Request, error) {
			reqBody.Seek(0, io.SeekStart)
			return http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.invalid/v1/chat/completions", reqBody)
		},
		StreamOpts: []dialect.ReadOption{dialect.WithMaxEvent(1 << 20), dialect.WithLargeEvents(nopStore{}, 1<<20, 64<<10)},
		WholeOpts:  []dialect.ReadOption{dialect.WithMaxBody(32 << 20), dialect.WithLargeEvents(nopStore{}, 1<<20, 64<<10)},
	}
	lim := attempt.Limits{FirstEvent: time.Minute, Think: time.Minute, Idle: time.Minute, KeepFirst: true, IdleFromFirstEvent: true,
		StreamIdleOnly: true, ManualAnswer: true, FinishBuffered: true, DrainBytes: 64 << 10, DrainWait: 100 * time.Millisecond}
	if !stream {
		lim.FirstEvent, lim.Whole = 0, time.Minute
	}
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		a := attempt.Send(ctx, tg, req, lim)
		if streamed {
			w := chat.Completions.NewRawWriter(io.Discard)
			for a.Next() {
				w.Write(a.Stream().Event())
			}
		}
		if rec := a.Close(); rec.Outcome != attempt.Completed {
			b.Fatal(rec.Outcome, rec.Cause)
		}
		if release {
			a.Release()
		}
	}
}

func BenchmarkAttemptStream(b *testing.B) { benchAttempt(b, true) }
func BenchmarkAttemptWhole(b *testing.B)  { benchAttempt(b, false) }

// BenchmarkAttemptCollect: a whole answer asked for, a stream come (ReadWholeByContentType).
func BenchmarkAttemptCollect(b *testing.B) { benchMode(b, false, true, false) }

// The same, each attempt released for the next (Release).
func BenchmarkAttemptStreamReleased(b *testing.B)  { benchMode(b, true, true, true) }
func BenchmarkAttemptWholeReleased(b *testing.B)   { benchMode(b, false, false, true) }
func BenchmarkAttemptCollectReleased(b *testing.B) { benchMode(b, false, true, true) }

// An attempt allocates no more than it did when last measured: net/http's request and client (9 of
// them, the benchmark's request body included), the attempt, its context and timer, the dialect's
// reader and its usage. A change that adds
// to it is a change to look at, not a number to raise.
func TestAttemptAllocs(t *testing.T) {
	if testing.Short() || raceOn {
		t.Skip()
	}
	for _, tc := range []struct {
		stream, streamed, release bool
		max                       float64
	}{
		{true, true, false, 16}, {false, false, false, 16}, {false, true, false, 16},
		// released, an attempt has again its timer, stream reader and body buffer
		{true, true, true, 12}, {false, false, true, 12}, {false, true, true, 12},
	} {
		r := testing.Benchmark(func(b *testing.B) { benchMode(b, tc.stream, tc.streamed, tc.release) })
		if got := float64(r.AllocsPerOp()); got > tc.max {
			t.Errorf("stream %v streamed %v released %v: %v allocs per attempt, more than %v", tc.stream, tc.streamed, tc.release, got, tc.max)
		}
	}
	// an error status with a small body: read and decoded in three (the response, the error, its message)
	for _, tc := range []struct {
		release bool
		max     float64
	}{{false, 18}, {true, 14}} {
		r := testing.Benchmark(func(b *testing.B) { benchError(b, tc.release) })
		if got := float64(r.AllocsPerOp()); got > tc.max {
			t.Errorf("error released %v: %v allocs per attempt, more than %v", tc.release, got, tc.max)
		}
	}
}

// benchError sends one request whose answer is a rate limit with a small error body of known length.
func benchError(b *testing.B, release bool) {
	const answer = `{"error":{"message":"rate limit"}}`
	body := &memBody{}
	resp := &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {"application/json"}}, ContentLength: int64(len(answer))}
	tg := attempt.Target{
		Client: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			body.Reset(answer)
			resp.Body, resp.Request = body, r
			return resp, nil
		})},
		Dialect:   &upstream.Dialect{Name: chatName, BaseURL: "http://upstream.invalid/v1"},
		Redirects: attempt.ClientRedirects,
	}
	reqBody := strings.NewReader(`{"model":"m","messages":[]}`)
	req := attempt.Request{Stream: true, Build: func(ctx context.Context) (*http.Request, error) {
		reqBody.Seek(0, io.SeekStart)
		return http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.invalid/v1/chat/completions", reqBody)
	}}
	lim := attempt.Limits{FirstEvent: time.Minute, KeepFirst: true, StreamIdleOnly: true}
	b.ReportAllocs()
	for b.Loop() {
		a := attempt.Send(context.Background(), tg, req, lim)
		if rec := a.Close(); rec.Outcome != attempt.HTTPError || rec.Error.Message != "rate limit" {
			b.Fatal(rec.Outcome, rec.Cause)
		}
		if release {
			a.Release()
		}
	}
}

func BenchmarkAttemptError(b *testing.B)         { benchError(b, false) }
func BenchmarkAttemptErrorReleased(b *testing.B) { benchError(b, true) }
