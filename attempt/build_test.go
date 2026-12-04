package attempt_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
)

// buildChat is a Build that makes a chat request at tg, after wait on c, with the context it is given.
func buildChat(tg attempt.Target, c *stepClock, wait time.Duration, body string) func(context.Context) (*http.Request, error) {
	return func(ctx context.Context) (*http.Request, error) {
		c.advance(wait)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, tg.Dialect.BaseURL+"/chat/completions", bytes.NewReader([]byte(body)))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Built", "yes")
		return req, nil
	}
}

// A request the caller builds is built within the limits, and sent as it is.
func TestBuild(t *testing.T) {
	c := newStepClock()
	tg := stepped(c, 200, "text/event-stream", step{0, chatStream})
	var sent *http.Request
	rt := tg.Client.Transport.(roundTrip)
	tg.Client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		sent = r
		return rt(r)
	})
	tg.Header = http.Header{"X-Target": {"t"}}
	r := attempt.Request{Build: buildChat(tg, c, time.Second, `{"model":"m","stream":true}`), Stream: true}
	rec := drain(attempt.Send(context.Background(), tg, r, attempt.Limits{FirstEvent: 2 * time.Second, Clock: c}))
	if rec.Outcome != attempt.Completed || rec.Start.Add(time.Second) != rec.Headers {
		t.Fatalf("%s %v %v", rec.Outcome, rec.Start, rec.Headers)
	}
	if sent.Header.Get("X-Built") != "yes" || sent.Header.Get("X-Target") != "" {
		t.Fatalf("not sent as built: %v", sent.Header)
	}
	if b, _ := io.ReadAll(sent.Body); string(b) != `{"model":"m","stream":true}` {
		t.Fatalf("%s", b)
	}

	// building past the first limit runs it out
	r.Build = buildChat(tg, c, 3*time.Second, `{"model":"m","stream":true}`)
	rec = drain(attempt.Send(context.Background(), tg, r, attempt.Limits{FirstEvent: 2 * time.Second, Clock: c}))
	if rec.Outcome != attempt.FirstEventTimeout || rec.Phase != attempt.PhaseBuild || rec.Local || !errors.Is(rec.Cause, attempt.ErrFirstEventTimeout) {
		t.Fatalf("%s %s %v %v", rec.Outcome, rec.Phase, rec.Local, rec.Cause)
	}
}

// Build's error is the caller's, its chain kept; but a limit that ran out while it built is the limit's.
func TestBuildFails(t *testing.T) {
	c := newStepClock()
	tg := stepped(c, 200, "text/event-stream", step{0, chatStream})
	fail := func(wait time.Duration) func(context.Context) (*http.Request, error) {
		return func(ctx context.Context) (*http.Request, error) {
			c.advance(wait)
			return nil, &storageError{"build"}
		}
	}
	rec := drain(attempt.Send(context.Background(), tg, attempt.Request{Build: fail(0), Stream: true}, attempt.Limits{Clock: c}))
	local(t, rec, attempt.RequestError, attempt.PhaseBuild, "build")

	rec = drain(attempt.Send(context.Background(), tg, attempt.Request{Build: fail(3 * time.Second), Stream: true},
		attempt.Limits{FirstEvent: 2 * time.Second, Clock: c}))
	if rec.Outcome != attempt.FirstEventTimeout || rec.Local {
		t.Fatalf("%s %v %v", rec.Outcome, rec.Local, rec.Cause)
	}

	none := func(context.Context) (*http.Request, error) { return nil, nil }
	if rec := drain(attempt.Send(context.Background(), tg, attempt.Request{Build: none}, attempt.Limits{Clock: c})); rec.Outcome != attempt.RequestError || !rec.Local {
		t.Fatalf("no request: %s %v", rec.Outcome, rec.Local)
	}
}

// A request the caller builds takes nothing else to build or sign it.
func TestBuildAlone(t *testing.T) {
	c := newStepClock()
	tg := stepped(c, 200, "text/event-stream", step{0, chatStream})
	b := buildChat(tg, c, 0, `{}`)
	called := false
	counted := func(ctx context.Context) (*http.Request, error) { called = true; return b(ctx) }
	signed := tg
	signed.Signer = failingSigner{}
	for name, tc := range map[string]struct {
		tg attempt.Target
		r  attempt.Request
	}{
		"body":   {tg, attempt.Request{Build: counted, Body: []byte(`{}`)}},
		"bodyAt": {tg, attempt.Request{Build: counted, BodyAt: bytes.NewReader(nil)}},
		"http":   {tg, attempt.Request{Build: counted, HTTP: &http.Request{}}},
		"signer": {signed, attempt.Request{Build: counted}},
	} {
		rec := attempt.Send(context.Background(), tc.tg, tc.r, attempt.Limits{Clock: c}).Close()
		if rec.Outcome != attempt.RequestError || rec.Local || rec.Phase != attempt.PhaseBuild || called {
			t.Fatalf("%s: %s %v %s %v", name, rec.Outcome, rec.Local, rec.Phase, called)
		}
	}
}
