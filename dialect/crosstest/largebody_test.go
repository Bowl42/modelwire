package crosstest

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/patch"
)

// largeBody is a chat completion whose message holds a long string, escaped quotes in it.
func largeBody() string {
	text := strings.Repeat(`word \"quoted\" `, 40<<10)
	return `{"id":"c","object":"chat.completion","created":1,"model":"gpt-x","choices":[{"index":0,"message":{"role":"assistant","content":"` + text +
		`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`
}

func response(body string, length int64) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: length}
}

// A whole answer over the threshold is read as a skeleton: its facts read, its long string in the store,
// written back byte for byte, patched where the patch says; the skeleton, not the body, bounded.
func TestLargeBody(t *testing.T) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	body := largeBody()
	for _, length := range []int64{int64(len(body)), -1} {
		st := &spillStore{}
		r, err := a.ReadRawResponse(response(body, length), dialect.WithLargeEvents(st, 64<<10, 1<<10), dialect.WithMaxBody(4<<10))
		if err != nil {
			t.Fatal(length, err)
		}
		l := r.Large()
		if l == nil || l.Pieces() != 1 || len(r.Body()) > 1<<10 || r.Usage().OutputTokens != 2 || string(r.Model()) != "gpt-x" {
			t.Fatalf("%d: large %v, body %d bytes, usage %+v", length, l, len(r.Body()), r.Usage())
		}
		var out bytes.Buffer
		if _, err := l.WriteTo(&out); err != nil || out.String() != body {
			t.Fatalf("%d: written back %d bytes, %v", length, out.Len(), err)
		}
	}
	// patched
	st := &spillStore{}
	r, err := a.ReadRawResponse(response(body, int64(len(body))), dialect.WithLargeEvents(st, 64<<10, 1<<10), dialect.WithPatch(patch.New(patch.Model("served"))))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := r.Large().WriteTo(&out); err != nil || out.String() != strings.Replace(body, `"model":"gpt-x"`, `"model":"served"`, 1) {
		t.Fatalf("patched: %v", err)
	}
	// a skeleton over the bound
	if _, err := a.ReadRawResponse(response(body, -1), dialect.WithLargeEvents(st, 64<<10, 1<<20), dialect.WithMaxBody(4<<10)); !errors.Is(err, dialect.ErrBodyTooLarge) {
		t.Errorf("skeleton over the bound: %v", err)
	}
}

// A body at most the threshold is read as without the option, its allocations the same.
func TestLargeBodyUnderThreshold(t *testing.T) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	body := `{"id":"c","object":"chat.completion","created":1,"model":"gpt-x","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`
	st := &spillStore{}
	large := dialect.WithLargeEvents(st, 64<<10, 1<<10)
	for _, length := range []int64{int64(len(body)), -1} {
		r, err := a.ReadRawResponse(response(body, length), large)
		if err != nil || r.Large() != nil || string(r.Body()) != body {
			t.Fatalf("%d: %v %v", length, err, r)
		}
		with := testing.AllocsPerRun(50, func() { a.ReadRawResponse(response(body, length), large) })
		without := testing.AllocsPerRun(50, func() { a.ReadRawResponse(response(body, length)) })
		if with != without {
			t.Errorf("%d: %v allocations with the option, %v without", length, with, without)
		}
	}
}

// A body shorter than its Content-Length is cut short, read whole or as a skeleton.
func TestLargeBodyShortOfItsLength(t *testing.T) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	body := largeBody()
	for _, opts := range [][]dialect.ReadOption{nil, {dialect.WithLargeEvents(&spillStore{}, 64<<10, 1<<10)}} {
		if _, err := a.ReadRawResponse(response(body, int64(len(body))+10), opts...); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%d options: %v", len(opts), err)
		}
	}
}

// failingSpill fails to keep a piece.
type failingSpill struct{}

var errSpill = errors.New("disk full")

func (failingSpill) Spill() (io.WriteCloser, uint64, error) { return nil, 0, errSpill }
func (failingSpill) Open(uint64) (io.ReadCloser, error)     { return nil, errSpill }

// The store failing is the store's error.
func TestLargeBodyStoreFails(t *testing.T) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	_, err := a.ReadRawResponse(response(largeBody(), -1), dialect.WithLargeEvents(failingSpill{}, 64<<10, 1<<10))
	if !errors.Is(err, dialect.ErrStore) || !errors.Is(err, errSpill) {
		t.Fatalf("%v", err)
	}
}

// A body that is not the dialect's, read as a skeleton, is a BodyError that writes it back whole.
func TestLargeBodyNotTheDialects(t *testing.T) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	body := `<html>"` + strings.Repeat("y", 8<<10) + `"</html>`
	_, err := a.ReadRawResponse(response(body, -1), dialect.WithLargeEvents(&spillStore{}, 1<<10, 1<<10))
	var be *dialect.BodyError
	if !errors.As(err, &be) || be.Large() == nil {
		t.Fatalf("%v", err)
	}
	var out bytes.Buffer
	if _, err := be.Large().WriteTo(&out); err != nil || out.String() != body {
		t.Fatalf("written back %d bytes, %v", out.Len(), err)
	}
}

// The threshold is at most the bound: a body of unknown length over the bound is never held whole.
func TestLargeBodyThresholdAtMostTheBound(t *testing.T) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	st := &spillStore{}
	r, err := a.ReadRawResponse(response(largeBody(), -1), dialect.WithLargeEvents(st, 0, 1<<10), dialect.WithMaxBody(4<<10))
	if err != nil || r.Large() == nil {
		t.Fatalf("%v", err)
	}
}
