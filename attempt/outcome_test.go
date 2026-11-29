package attempt_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/attempt"
	"github.com/Bowl42/modelwire/dialect"
	_ "github.com/Bowl42/modelwire/dialect/all"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
	"github.com/Bowl42/modelwire/upstream"
)

const (
	chatName      = "openai.chat_completions"
	anthropicName = "anthropic.messages"
)

const chatChunk = `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"role":"assistant","content":"Hi"},"finish_reason":null}]}`

const chatStream = "data: " + chatChunk + "\n\n" +
	`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
	`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}` + "\n\n" +
	"data: [DONE]\n\n"

const chatBody = `{"id":"c","object":"chat.completion","created":1,"model":"gpt-x","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`

// serve runs h as the upstream and returns a target of the dialect at it.
func serve(t *testing.T, name string, h http.HandlerFunc) attempt.Target {
	t.Helper()
	// the body read, the server sees the client go (it watches the connection only then)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return attempt.Target{Client: srv.Client(), Dialect: &upstream.Dialect{Name: name, BaseURL: srv.URL + "/v1"}}
}

// sse writes the parts of a stream, flushing each.
func sse(w http.ResponseWriter, parts ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	for _, p := range parts {
		io.WriteString(w, p)
		w.(http.Flusher).Flush()
	}
}

var streamReq = attempt.Request{Path: "chat/completions", Body: []byte(`{"model":"m","stream":true}`), Stream: true}

// drain reads an attempt to its end and closes it.
func drain(a *attempt.Attempt) *attempt.Record {
	for a.Next() {
	}
	return a.Close()
}

func TestStreamCompleted(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, chatStream) })
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}))
	if rec.Outcome != attempt.Completed || rec.Class != "" || rec.Cause != nil {
		t.Fatalf("outcome %q class %q cause %v", rec.Outcome, rec.Class, rec.Cause)
	}
	if rec.Status != 200 || rec.Events != 4 || !rec.Visible || rec.Stop != neutral.StopEnd || string(rec.Model) != "gpt-x" {
		t.Fatalf("status %d events %d visible %v stop %q model %q", rec.Status, rec.Events, rec.Visible, rec.Stop, rec.Model)
	}
	if rec.Usage.InputTokens != 3 || rec.Usage.OutputTokens != 1 {
		t.Fatalf("usage %+v", rec.Usage)
	}
	for _, ts := range []time.Time{rec.Start, rec.Headers, rec.FirstEvent, rec.FirstContent, rec.End} {
		if ts.IsZero() {
			t.Fatalf("a time is missing: %+v", rec)
		}
	}
	if rec.End.Before(rec.FirstContent) || rec.FirstContent.Before(rec.Start) {
		t.Fatalf("times out of order: %+v", rec)
	}
}

func TestStreamCut(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w, "data: "+chatChunk+"\n\n") })
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}))
	if rec.Outcome != attempt.Cut || rec.Class != attempt.ClassCut || rec.Retry != attempt.RetryCan || !rec.Visible {
		t.Fatalf("%+v", rec)
	}
	if !errors.Is(rec.Cause, dialect.ErrTruncated) {
		t.Fatalf("cause %v", rec.Cause)
	}
}

func TestStreamNoEventIsBadResponse(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { sse(w) })
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}))
	if rec.Outcome != attempt.BadResponse || rec.Class != attempt.ClassBadResponse {
		t.Fatalf("%+v", rec)
	}
}

func TestStreamErrorEventEndsTheAttempt(t *testing.T) {
	tg := serve(t, anthropicName, func(w http.ResponseWriter, r *http.Request) {
		sse(w, "event: message_start\n"+
			`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[],"stop_reason":null,"usage":{"input_tokens":5,"output_tokens":1}}}`+"\n\n",
			"event: error\n"+`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`+"\n\n",
			"event: ping\ndata: {\"type\":\"ping\"}\n\n")
	})
	req := attempt.Request{Path: "messages", Body: []byte(`{"model":"m","stream":true}`), Stream: true}
	a := attempt.Send(context.Background(), tg, req, attempt.Limits{})
	n := 0
	for a.Next() {
		n++
	}
	rec := a.Close()
	if n != 2 || rec.Outcome != attempt.StreamError || rec.Error == nil || rec.Class != attempt.ClassOverloaded {
		t.Fatalf("events %d, %+v", n, rec)
	}
	if rec.Usage.InputTokens != 5 || rec.Status != 200 {
		t.Fatalf("%+v", rec)
	}
}

func TestHTTPError(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit_error"}}`)
	})
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}))
	if rec.Outcome != attempt.HTTPError || rec.Status != 429 || rec.Error == nil || rec.Class != attempt.ClassRateLimit {
		t.Fatalf("%+v", rec)
	}
	if rec.Retry != attempt.RetryLater || rec.RetryAfter != 7*time.Second || rec.Meta.RetryAfter != 7*time.Second {
		t.Fatalf("retry %q after %v", rec.Retry, rec.RetryAfter)
	}
	if a := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}); a.Stream() != nil || a.Next() {
		t.Fatal("an error status has no stream")
	}
}

func TestHTTPErrorBodyBounded(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, strings.Repeat("x", 100))
	})
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{MaxErrorBody: 10}))
	if rec.Outcome != attempt.HTTPError || rec.Class != attempt.ClassServer || len(rec.Error.Raw) != 10 || !rec.Error.RawTruncated {
		t.Fatalf("%+v %+v", rec, rec.Error)
	}
}

func TestWholeCompleted(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "req-1")
		io.WriteString(w, chatBody)
	})
	a := attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions", Body: []byte(`{"model":"m"}`)}, attempt.Limits{Idle: time.Minute})
	rec := a.Close()
	if rec.Outcome != attempt.Completed || a.Response() == nil || string(a.Response().Body()) != chatBody {
		t.Fatalf("%+v", rec)
	}
	if rec.Usage.OutputTokens != 2 || rec.Stop != neutral.StopEnd || string(rec.Model) != "gpt-x" || rec.FirstContent.IsZero() {
		t.Fatalf("%+v", rec)
	}
	if rec.Meta.RequestID != "req-1" {
		t.Fatalf("request id %q", rec.Meta.RequestID)
	}
}

func TestWholeErrorObjectIn2xx(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"error":{"message":"bad model","type":"invalid_request_error","code":"invalid_value"}}`)
	})
	rec := attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions", Body: []byte(`{}`)}, attempt.Limits{}).Close()
	if rec.Outcome != attempt.ResponseError || rec.Status != 200 || rec.Error == nil || rec.Error.Message != "bad model" {
		t.Fatalf("%+v", rec)
	}
	if rec.Class != attempt.ClassInvalidRequest || rec.Basis != attempt.BasisCode {
		t.Fatalf("class %q basis %q", rec.Class, rec.Basis)
	}
}

func TestWholeNotTheDialects(t *testing.T) {
	for _, body := range []string{`<html>bad gateway</html>`, `{"foo":1}`, ``} {
		tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
		rec := attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions", Body: []byte(`{}`)}, attempt.Limits{}).Close()
		if rec.Outcome != attempt.BadResponse || rec.Class != attempt.ClassBadResponse || rec.Cause == nil {
			t.Fatalf("%q: %+v", body, rec)
		}
	}
}

func TestRedirectRefused(t *testing.T) {
	followed := false
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed = true
			return
		}
		http.Redirect(w, r, "/elsewhere?key=secret", http.StatusFound)
	})
	rec := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}).Close()
	if followed || rec.Outcome != attempt.RequestError || rec.Class != attempt.ClassRedirectRefused || rec.Status != 302 {
		t.Fatalf("followed %v, %+v", followed, rec)
	}
	if tg.Client.CheckRedirect != nil {
		t.Fatal("the caller's client was changed")
	}
}

// A 3xx that is no redirect is an answer like any status that is not 2xx.
func TestOther3xx(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(300) })
	rec := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}).Close()
	if rec.Outcome != attempt.HTTPError || rec.Status != 300 || rec.Class != attempt.ClassOther {
		t.Fatalf("%+v", rec)
	}
}

func TestConnectError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	tg := attempt.Target{Dialect: &upstream.Dialect{Name: chatName, BaseURL: srv.URL}}
	rec := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}).Close()
	if rec.Outcome != attempt.ConnectError || rec.Class != attempt.ClassNetwork || rec.Status != 0 || rec.Cause == nil {
		t.Fatalf("%+v", rec)
	}
}

func TestRequestErrors(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) { t.Error("sent") })
	hr, _ := http.NewRequest("POST", "http://x", nil)
	for name, c := range map[string]struct {
		tg  attempt.Target
		req attempt.Request
	}{
		"unknown dialect":   {attempt.Target{Dialect: &upstream.Dialect{Name: "nope"}}, streamReq},
		"no dialect":        {attempt.Target{}, streamReq},
		"patch and request": {tg, attempt.Request{HTTP: hr, Patch: patch.New(patch.Model("x"))}},
		"not an object":     {tg, attempt.Request{Path: "chat/completions", Body: []byte(`[1]`), Patch: patch.New(patch.Model("x"))}},
		"does not stream":   {attempt.Target{Dialect: &upstream.Dialect{Name: "openai.embeddings"}}, attempt.Request{Stream: true}},
		"bad answer patch":  {tg, streamReq},
	} {
		var opts []dialect.ReadOption
		if name == "bad answer patch" {
			opts = append(opts, dialect.WithPatch(patch.New(patch.Set(patch.Response, "x", []byte("{")))))
		}
		rec := attempt.Send(context.Background(), c.tg, c.req, attempt.Limits{}, opts...).Close()
		if rec.Outcome != attempt.RequestError || rec.Class != attempt.ClassRequestBuild || rec.Fault != attempt.FaultCaller || rec.Cause == nil {
			t.Errorf("%s: %+v", name, rec)
		}
	}
}

func TestRequestPatchedAndHeaders(t *testing.T) {
	var got []byte
	var hdr http.Header
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		hdr = r.Header
		sse(w, chatStream)
	})
	tg.Dialect.Headers = http.Header{"X-Vendor": {"v"}, "X-Both": {"vendor"}}
	tg.Header = http.Header{"x-both": {"caller"}, "Accept-Encoding": {"br"}, "Connection": {"Upgrade, x-hop"}, "Upgrade": {"h2c"},
		"X-Hop": {"1"}, "Authorization": {"Bearer gateway-key"}, "Content-Encoding": {"gzip"}, "X-Kept": {"k"}}
	tg.Signer = signer{}
	req := streamReq
	req.Patch = patch.New(patch.Model("upstream-model"))
	rec := drain(attempt.Send(context.Background(), tg, req, attempt.Limits{}))
	if string(got) != `{"model":"upstream-model","stream":true}` {
		t.Fatalf("sent %s", got)
	}
	if hdr.Get("Upgrade") != "" || hdr.Get("Accept-Encoding") == "br" || hdr.Get("X-Hop") != "" ||
		hdr.Get("Authorization") != "" || hdr.Get("Content-Encoding") != "" || hdr.Get("X-Kept") != "k" {
		t.Fatalf("connection headers forwarded: %v", hdr)
	}
	if hdr.Get("X-Vendor") != "v" || len(hdr["X-Both"]) != 1 || hdr.Get("X-Both") != "caller" || hdr.Get("Content-Type") != "application/json" || hdr.Get("X-Signed") != "yes" {
		t.Fatalf("headers %v", hdr)
	}
	if len(rec.Changes) != 1 || rec.Changes[0].Op != "model" {
		t.Fatalf("changes %+v", rec.Changes)
	}
}

func TestRequestGivenAsHTTP(t *testing.T) {
	var path string
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		sse(w, chatStream)
	})
	tg.Signer = signer{}
	hr, _ := http.NewRequest("POST", tg.Dialect.BaseURL+"/chat/completions", strings.NewReader(`{}`))
	rec := drain(attempt.Send(context.Background(), tg, attempt.Request{HTTP: hr, Stream: true}, attempt.Limits{}))
	if rec.Outcome != attempt.Completed || path != "/v1/chat/completions" {
		t.Fatalf("%s %+v", path, rec)
	}
	if hr.Header.Get("X-Signed") != "" {
		t.Fatal("the caller's request was signed in place")
	}
}

type signer struct{}

func (signer) Sign(r *http.Request) error {
	r.Header.Set("X-Signed", "yes")
	return nil
}
