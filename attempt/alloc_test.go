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
func benchAttempt(b *testing.B, stream bool) {
	answer, ct := chatBody, "application/json"
	if stream {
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
		if stream {
			w := chat.Completions.NewRawWriter(io.Discard)
			for a.Next() {
				w.Write(a.Stream().Event())
			}
		}
		if rec := a.Close(); rec.Outcome != attempt.Completed {
			b.Fatal(rec.Outcome, rec.Cause)
		}
	}
}

func BenchmarkAttemptStream(b *testing.B) { benchAttempt(b, true) }
func BenchmarkAttemptWhole(b *testing.B)  { benchAttempt(b, false) }

// An attempt allocates no more than it did when last measured: net/http's request and client (8 of a
// stream's), the attempt, its context and timer, the dialect's reader and its usage. A change that adds
// to it is a change to look at, not a number to raise.
func TestAttemptAllocs(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	for _, tc := range []struct {
		stream bool
		max    float64
	}{{true, 26}, {false, 25}} {
		r := testing.Benchmark(func(b *testing.B) { benchAttempt(b, tc.stream) })
		if got := float64(r.AllocsPerOp()); got > tc.max {
			t.Errorf("stream %v: %v allocs per attempt, more than %v", tc.stream, got, tc.max)
		}
	}
}
