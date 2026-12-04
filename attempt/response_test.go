package attempt_test

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/Bowl42/modelwire/attempt"
)

// The response's head is the record's as it came, on an answer and on an error alike.
func TestResponseHead(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Upstream", "a")
		w.Header().Add("X-Upstream", "b")
		if r.URL.Query().Get("fail") != "" {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(chatBody)))
		io.WriteString(w, chatBody)
	})
	rec := attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions", Body: []byte(`{"model":"m"}`)}, attempt.Limits{}).Close()
	if rec.Outcome != attempt.Completed || rec.Streamed || rec.Response == nil || rec.Response.Status != 200 ||
		len(rec.Response.Header.Values("X-Upstream")) != 2 || rec.Response.ContentLength != int64(len(chatBody)) {
		t.Fatalf("%+v %+v", rec, rec.Response)
	}
	rec = attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions?fail=1", Body: []byte(`{"model":"m"}`)}, attempt.Limits{}).Close()
	if rec.Outcome != attempt.HTTPError || rec.Response == nil || rec.Response.Status != 500 || rec.Response.Header.Get("X-Upstream") != "a" {
		t.Fatalf("%+v %+v", rec, rec.Response)
	}
}

// ReadByContentType reads the answer as its Content-Type says: a stream asked for that came whole, and
// a whole answer asked for that came as a stream.
func TestReadByContentType(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sse") != "" {
			sse(w, chatStream)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		io.WriteString(w, chatBody)
	})
	whole := attempt.Request{Path: "chat/completions?sse=1", Body: []byte(`{"model":"m"}`), ReadAs: attempt.ReadByContentType}
	rec := drain(attempt.Send(context.Background(), tg, whole, attempt.Limits{}))
	if rec.Outcome != attempt.Completed || !rec.Streamed || rec.Events != 4 {
		t.Fatalf("a stream not asked for: %+v", rec)
	}
	stream := attempt.Request{Path: "chat/completions", Body: []byte(`{"model":"m","stream":true}`), Stream: true, ReadAs: attempt.ReadByContentType}
	a := attempt.Send(context.Background(), tg, stream, attempt.Limits{})
	rec = drain(a)
	if rec.Outcome != attempt.Completed || rec.Streamed || a.Response() == nil || rec.Usage.OutputTokens != 2 {
		t.Fatalf("a whole answer to a stream asked for: %+v", rec)
	}
	// asked as asked: the stream flag decides
	rec = drain(attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions?sse=1", Body: []byte(`{"model":"m"}`)}, attempt.Limits{}))
	if rec.Outcome != attempt.BadResponse || rec.Streamed {
		t.Fatalf("a stream read whole: %+v", rec)
	}
}

// Target.OK narrows the answers read: a 2xx it does not take is an HTTPError, its body an error's.
func TestOnlyOK(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		io.WriteString(w, chatBody)
	})
	tg.OK = func(s int) bool { return s == 200 }
	rec := attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions", Body: []byte(`{"model":"m"}`)}, attempt.Limits{}).Close()
	if rec.Outcome != attempt.HTTPError || rec.Status != 201 || rec.Error == nil {
		t.Fatalf("%+v", rec)
	}
	tg.OK = nil
	if rec := attempt.Send(context.Background(), tg, attempt.Request{Path: "chat/completions", Body: []byte(`{"model":"m"}`)}, attempt.Limits{}).Close(); rec.Outcome != attempt.Completed {
		t.Fatalf("every 2xx: %+v", rec)
	}
}

// ClientRedirects follows a redirect as the client does.
func TestClientRedirects(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			sse(w, chatStream)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	tg.Redirects = attempt.ClientRedirects
	rec := drain(attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}))
	if rec.Outcome != attempt.Completed || rec.Status != 200 {
		t.Fatalf("%+v", rec)
	}
}

// A redirect the client's CheckRedirect refuses is a refused redirect, its response kept.
func TestClientRedirectsRefused(t *testing.T) {
	tg := serve(t, chatName, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/again", http.StatusFound)
	})
	tg.Redirects = attempt.ClientRedirects
	rec := attempt.Send(context.Background(), tg, streamReq, attempt.Limits{}).Close()
	if rec.Outcome != attempt.RequestError || rec.Class != attempt.ClassRedirectRefused || rec.Status != 302 || rec.Response == nil || rec.Cause == nil {
		t.Fatalf("%+v", rec)
	}
}
