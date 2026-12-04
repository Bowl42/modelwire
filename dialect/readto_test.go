package dialect_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/openai/chat"
	"github.com/Bowl42/modelwire/neutral"
)

type chatRaw struct{ r dialect.RawResponse }

type chatStreamTo struct{ s dialect.RawStream }

const (
	toBodyA = `{"id":"a","object":"chat.completion","created":1,"model":"model-a","choices":[{"index":0,"message":{"role":"assistant","content":"hello there"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	toBodyB = `{"id":"b","object":"chat.completion","created":1,"model":"b","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"length"}],"usage":{"prompt_tokens":7,"completion_tokens":1,"total_tokens":8}}`
)

func wholeResp(body string, known bool) *http.Response {
	n := int64(-1)
	if known {
		n = int64(len(body))
	}
	return &http.Response{StatusCode: 200, ContentLength: n, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body))}
}

// ReadRawResponseTo reads an answer into one read before, in its body's buffer where it is enough: the
// answer is the new one's alone.
func TestReadRawResponseTo(t *testing.T) {
	for _, known := range []bool{true, false} {
		var r = new(chatRaw)
		if err := chat.Completions.ReadRawResponseTo(&r.r, wholeResp(toBodyA, known)); err != nil {
			t.Fatal(err)
		}
		first := &r.r.Body()[0]
		if err := chat.Completions.ReadRawResponseTo(&r.r, wholeResp(toBodyB, known)); err != nil {
			t.Fatal(err)
		}
		if string(r.r.Body()) != toBodyB || string(r.r.Model()) != "b" || r.r.Stop() != "max_tokens" || r.r.Usage().InputTokens != 7 {
			t.Fatalf("known %v: %s %s %s %+v", known, r.r.Body(), r.r.Model(), r.r.Stop(), r.r.Usage())
		}
		if &r.r.Body()[0] != first {
			t.Errorf("known %v: the body's buffer is not read into again", known)
		}
		// a body that is not the dialect's
		if err := chat.Completions.ReadRawResponseTo(&r.r, wholeResp(`<html>`, known)); err == nil {
			t.Fatal("not an answer")
		}
		if err := chat.Completions.ReadRawResponseTo(&r.r, wholeResp(toBodyA, known)); err != nil || string(r.r.Model()) != "model-a" {
			t.Fatalf("%v %s", err, r.r.Model())
		}
	}
}

// ReadRawTo reads a stream into one read and closed before, its reader read with again.
func TestReadRawTo(t *testing.T) {
	streams := []string{
		`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m1","choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}` + "\n\ndata: [DONE]\n\n",
		`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m2","choices":[{"index":0,"delta":{"content":"b"},"finish_reason":null}]}` + "\n\n" +
			`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m2","choices":[],"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}` + "\n\n" + "data: [DONE]\n\n",
	}
	var s chatStreamTo
	for round := range 3 {
		for i, body := range streams {
			chat.Completions.ReadRawTo(&s.s, &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader(body))})
			n := 0
			for s.s.Next() {
				n++
			}
			if s.s.Err() != nil || n != 2+i || s.s.Usage().InputTokens != []int{3, 9}[i] {
				t.Fatalf("round %d stream %d: %d events, %v, %+v", round, i, n, s.s.Err(), s.s.Usage())
			}
			s.s.Close()
		}
	}
}

// ReadErrorTo reads an error's body into the buffer given where it is enough, and gives it back; the
// error is ReadError's.
func TestReadErrorTo(t *testing.T) {
	body := `{"error":{"message":"rate limit","type":"rate_limit_error"}}`
	for _, known := range []bool{true, false} {
		resp := func(b string) *http.Response {
			r := wholeResp(b, known)
			r.StatusCode = 429
			return r
		}
		e := new(neutral.Error)
		buf := chat.Completions.ReadErrorTo(e, nil, resp(body), 0)
		if e.Message != "rate limit" || string(e.Raw) != body || e.Status != 429 {
			t.Fatalf("%+v", e)
		}
		first := &buf[0]
		buf = chat.Completions.ReadErrorTo(e, buf, resp(`{"error":{"message":"busy"}}`), 1<<10)
		if e.Message != "busy" || &buf[0] != first {
			t.Fatalf("known %v: %+v, buffer reused %v", known, e, &buf[0] == first)
		}
		// over max: the head, truncated, as ReadError
		chat.Completions.ReadErrorTo(e, buf, resp(body), 10)
		if !e.RawTruncated || len(e.Raw) != 10 {
			t.Fatalf("known %v: %+v", known, e)
		}
	}
}

// LargeEventsOption makes WithLargeEvents's option in the caller's room, allocating nothing, read as it.
func TestLargeEventsOption(t *testing.T) {
	var o dialect.LargeEventsOption
	if n := testing.AllocsPerRun(100, func() { o.Option(nil, 1<<20, 64<<10) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
	body := `{"id":"a","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"` + strings.Repeat("x", 4<<10) + `"},"finish_reason":"stop"}]}`
	store := &memStore{}
	r, err := chat.Completions.ReadRawResponse(wholeResp(body, false), o.Option(store, 1<<10, 1<<10))
	if err != nil || r.Large() == nil || len(store.parts) != 1 {
		t.Fatalf("%v large %v parts %d", err, r.Large() != nil, len(store.parts))
	}
}

// memStore keeps spilled pieces in memory.
type memStore struct{ parts []*bytes.Buffer }

type memPiece struct{ *bytes.Buffer }

func (memPiece) Close() error { return nil }

func (s *memStore) Spill() (io.WriteCloser, uint64, error) {
	b := new(bytes.Buffer)
	s.parts = append(s.parts, b)
	return memPiece{b}, uint64(len(s.parts) - 1), nil
}

func (s *memStore) Open(ref uint64) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s.parts[ref].Bytes())), nil
}
