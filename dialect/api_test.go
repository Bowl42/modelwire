package dialect_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/apis"
	ibody "github.com/Bowl42/modelwire/internal/body"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// repeater is a codec whose stream repeats its cumulative usage on every event: data {"u":N} carries usage
// N, final where "f" is set too, {"t":"x"} text, [DONE] ends the stream.
type repeater struct{}

func (repeater) Name() string            { return "test.repeater" }
func (repeater) RequestIDHeader() string { return "" }

func (repeater) CheckRequest(*neutral.Request, wire.EncodeOptions, *wire.Diagnosis) {}
func (repeater) EncodeRequest(*neutral.Request, wire.EncodeOptions) (*wire.Outbound, error) {
	return &wire.Outbound{Method: "POST", Path: "generate", Body: ibody.Bytes([]byte(`{}`))}, nil
}
func (repeater) DecodeRequest(*wire.Inbound) (*neutral.Request, error) {
	return &neutral.Request{}, nil
}
func (repeater) Peek(*wire.Inbound) (wire.Peek, error) { return wire.Peek{}, nil }
func (repeater) EncodeResponse(*neutral.Response, wire.ResponseOptions) (*wire.Response, error) {
	return wire.JSONResponse([]byte(`{}`)), nil
}
func (repeater) DecodeResponse(*wire.Response) (*neutral.Response, error) {
	return &neutral.Response{}, nil
}
func (repeater) DecodeError(w *wire.Response) *neutral.Error {
	return &neutral.Error{Kind: wire.KindOfStatus(w.Status), Message: string(w.Body)}
}
func (repeater) EncodeError(e *neutral.Error) *wire.Response {
	return wire.JSONError(500, []byte(`{"error":"`+e.Message+`"}`))
}
func (repeater) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return body, nil
}
func (repeater) ScanBody([]byte) (wire.BodyScan, error) { return wire.BodyScan{}, nil }
func (repeater) ReportsModel() bool                     { return false }
func (repeater) BodyReasoning([]byte) (bool, error)     { return false, nil }

// PatchEvent adds members by appending them to the event's object.
func (repeater) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	if len(add) == 0 {
		return wire.Patched{}, nil
	}
	out := append(dst, ev.Data[:len(ev.Data)-1]...)
	for _, m := range add {
		out = append(append(append(append(out, `,"`...), m.Name...), `":`...), m.Value...)
	}
	return wire.Patched{Data: append(out, '}')}, nil
}
func (repeater) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	s := info
	if string(ev.Data) == "[DONE]" {
		s.Terminal = true
		return nil
	}
	if v, ok := jsonscan.Find(ev.Data, "u"); ok {
		var n int
		fmt.Sscan(string(v), &n)
		s.Usage = &neutral.Usage{OutputTokens: n}
		_, s.FinalUsage = jsonscan.Find(ev.Data, "f")
	}
	if _, ok := jsonscan.Find(ev.Data, "t"); ok {
		s.Content, s.Answer = true, true
	}
	return nil
}
func (repeater) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return sse.NewRawEvents(r, buf, nil)
}
func (repeater) NewRawWriter(w io.Writer) wire.Writer { return sse.NewRawWriter(w) }

func respond(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

// Usage repeated on every event merges into the stream's; the members land on the event marked final,
// spliced into its frame; the stream ends at its terminal event.
func TestRawStreamFinalUsage(t *testing.T) {
	a := apis.Unregistered[neutral.Request, neutral.Response, neutral.Event](repeater{})
	in := "data: {\"t\":\"a\",\"u\":1}\n\ndata: {\"t\":\"b\",\"u\":2}\n\ndata: {\"u\":3,\"f\":1}\n\ndata: [DONE]\n\n"
	raw := a.ReadRaw(respond(in))
	var out bytes.Buffer
	w := a.NewRawWriter(&out)
	var finals, answers []int
	n := 0
	for raw.Next() {
		n++
		if raw.Facts().FinalUsage {
			finals = append(finals, n)
			if err := raw.AddUsage(patch.Member{Name: "x", Value: []byte(`1`)}); err != nil {
				t.Fatal(err)
			}
		}
		if raw.Facts().Answer {
			answers = append(answers, n)
		}
		if err := w.Write(raw.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(finals) != "[3]" || fmt.Sprint(answers) != "[1]" || raw.Usage().OutputTokens != 3 {
		t.Fatalf("finals %v answers %v usage %+v", finals, answers, raw.Usage())
	}
	if !strings.Contains(out.String(), "data: {\"u\":3,\"f\":1,\"x\":1}\n\n") || strings.Count(out.String(), `"x"`) != 1 {
		t.Fatalf("%s", out.String())
	}
	if err := raw.AddUsage(); err == nil {
		t.Fatal("AddUsage after the end")
	}
}

// A stream that ends before its terminal event is truncated; one that ends at it does not read on.
func TestRawStreamEnds(t *testing.T) {
	a := apis.Unregistered[neutral.Request, neutral.Response, neutral.Event](repeater{})
	raw := a.ReadRaw(respond("data: {\"t\":\"a\"}\n\n"))
	for raw.Next() {
	}
	if !errors.Is(raw.Err(), dialect.ErrTruncated) {
		t.Fatalf("%v", raw.Err())
	}
	body := &countingBody{r: strings.NewReader("data: {\"t\":\"a\"}\n\ndata: [DONE]\n\n")}
	raw = a.ReadRaw(&http.Response{StatusCode: 200, Body: body})
	for raw.Next() {
	}
	if raw.Err() != nil || body.eof {
		t.Fatalf("%v; read to EOF: %v", raw.Err(), body.eof)
	}
	errResp := &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"3"}}, Body: io.NopCloser(strings.NewReader("slow down"))}
	raw = a.ReadRaw(errResp)
	var ne *neutral.Error
	if raw.Next() || !errors.As(raw.Err(), &ne) || ne.Status != 429 || ne.Meta.RetryAfter != 3*time.Second {
		t.Fatalf("%v", raw.Err())
	}
}

// countingBody tells whether its reader was read to the end.
type countingBody struct {
	r   io.Reader
	eof bool
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF {
		b.eof = true
	}
	return n, err
}
func (b *countingBody) Close() error { return nil }

// Merge takes the larger of cumulative counts, and keeps cache writes by lifetime to their total.
func TestMergeUsage(t *testing.T) {
	// InputTokens holds the cache writes: 10 uncached and 22732 written
	start := &neutral.Usage{InputTokens: 22742, OutputTokens: 1, CacheWriteTokens: map[string]int{"5m": 22732}}
	delta := &neutral.Usage{InputTokens: 22742, OutputTokens: 40, CacheWriteTokens: map[string]int{"": 22732}}
	u := neutral.Merge(start, delta)
	if u.InputTokens != 22742 || u.OutputTokens != 40 || len(u.CacheWriteTokens) != 1 || u.CacheWriteTokens["5m"] != 22732 {
		t.Fatalf("%+v", u)
	}
	u = neutral.Merge(&neutral.Usage{CacheWriteTokens: map[string]int{"5m": 100}}, &neutral.Usage{CacheWriteTokens: map[string]int{"": 150}})
	if u.CacheWriteTokens["5m"] != 100 || u.CacheWriteTokens[""] != 50 {
		t.Fatalf("%+v", u.CacheWriteTokens)
	}
	if neutral.Merge(nil, nil) != nil || neutral.Merge(nil, delta).OutputTokens != 40 {
		t.Fatal("nil")
	}
}

// Meta reads the request id and Retry-After, and the rate limits a publisher documents, allocating
// nothing when there are none.
func TestMeta(t *testing.T) {
	oc, err := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{"X-Request-Id": {"req_1"}, "Retry-After": {"2"}, "Content-Type": {"application/json"}}
	if n := testing.AllocsPerRun(100, func() { _ = oc.Meta(h) }); n != 0 {
		t.Errorf("Meta allocates %v times", n)
	}
	m := oc.Meta(h)
	if m.RequestID != "req_1" || m.RetryAfter != 2*time.Second || m.RateLimits != nil {
		t.Fatalf("%+v", m)
	}
	h.Set("X-Ratelimit-Limit-Requests", "60")
	h.Set("X-Ratelimit-Remaining-Requests", "59")
	h.Set("X-Ratelimit-Reset-Requests", "1s")
	h.Set("X-Ratelimit-Remaining-Tokens", "149984")
	h.Set("X-Ratelimit-Reset-Tokens", "6m0s")
	m = oc.Meta(h)
	want := []neutral.RateLimit{{Name: "requests", Limit: 60, Remaining: 59, Reset: time.Second},
		{Name: "tokens", Limit: -1, Remaining: 149984, Reset: 6 * time.Minute}}
	if fmt.Sprint(m.RateLimits) != fmt.Sprint(want) {
		t.Fatalf("%+v", m.RateLimits)
	}
	if n := testing.AllocsPerRun(100, func() { _ = oc.Meta(h) }); n > 1 {
		t.Errorf("Meta allocates %v times", n)
	}
	an, _ := dialect.Lookup[*dialect.Chat]("anthropic.messages")
	ah := http.Header{"Request-Id": {"req_a"}, "Date": {"Wed, 18 Nov 2026 10:00:00 GMT"},
		"Anthropic-Ratelimit-Tokens-Remaining": {"0"}, "Anthropic-Ratelimit-Tokens-Reset": {"2026-11-18T10:00:20Z"}}
	if m := an.Meta(ah); m.RequestID != "req_a" || len(m.RateLimits) != 1 || m.RateLimits[0].Reset != 20*time.Second {
		t.Fatalf("%+v", m)
	}
	out := http.Header{}
	an.WriteMeta(out, neutral.Meta{RequestID: "gw_1", RetryAfter: 1500 * time.Millisecond})
	if out.Get("Request-Id") != "gw_1" || out.Get("Retry-After") != "2" {
		t.Fatalf("%v", out)
	}
	fal, _ := dialect.Lookup[*dialect.Videos]("fal.queue_videos")
	if m := fal.Meta(http.Header{"X-Fal-Needs-Retry": {"0"}}); m.Retryable != neutral.RetryCannot {
		t.Fatalf("%+v", m)
	}
}

// Every request id header constant is canonical, so a lookup does not allocate.
func TestRequestIDHeadersAreCanonical(t *testing.T) {
	for _, n := range dialect.Names() {
		d, _ := dialect.Lookup[dialect.Dialect](n)
		if h := d.RequestIDHeader(); h != http.CanonicalHeaderKey(h) {
			t.Errorf("%s: %q", n, h)
		}
	}
}

// A request body patch renames the model and edits the top-level object, never writing into the body.
func TestPatchRequest(t *testing.T) {
	a, _ := dialect.Lookup[*dialect.Chat]("openai.chat_completions")
	body := []byte(`{"model":"gpt-x","messages":[],"user":"u","metadata":{"a":1}}`)
	orig := append([]byte(nil), body...)
	p := patch.New(patch.Model("gpt-y"), patch.Delete(patch.Request, "user"), patch.Rename(patch.Request, "metadata", "meta"),
		patch.Set(patch.Request, "store", []byte(`false`)))
	sp, err := p.Request(a, "application/json", body)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(sp.Reader())
	if flat, err := sp.AppendTo(nil); string(out) != `{"model":"gpt-y","messages":[],"meta":{"a":1},"store":false}` ||
		sp.Len() != int64(len(out)) || err != nil || string(flat) != string(out) {
		t.Fatalf("%s", out)
	}
	if !bytes.Equal(body, orig) {
		t.Fatal("the body was written")
	}
	for in, want := range map[string]string{
		`{"user":"u","model":"m"}`:            `{"model":"gpt-y","store":false}`,
		`{"user":"u"}`:                        `{"store":false}`,
		`{ "a" : 1 , "user" : 2 , "b" : 3 }`:  `{ "a" : 1 , "b" : 3 ,"store":false}`,
		`{"model":"gpt-y","metadata":{}}`:     `{"model":"gpt-y","meta":{},"store":false}`,
		`{"store":true,"user":1,"model":"x"}`: `{"store":false,"model":"gpt-y"}`,
	} {
		sp, err := p.Request(a, "application/json", []byte(in))
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got, err := sp.AppendTo(nil); err != nil || string(got) != want {
			t.Errorf("%s: %s %v, want %s", in, got, err, want)
		}
	}
	if _, err := p.Request(a, "application/json", []byte(`{"model":"a","model":"b"}`)); err == nil {
		t.Fatal("a body naming the model twice was patched")
	}
	// a model rename is three segments: the body's bytes are not copied
	big := append([]byte(`{"model":"gpt-x","messages":"`), append(bytes.Repeat([]byte("x"), 1<<20), `"}`...)...)
	if n := testing.AllocsPerRun(10, func() { _, _ = patch.New(patch.Model("m")).Request(a, "application/json", big) }); n > 8 {
		t.Errorf("a model rename of a 1 MB body: %v allocations", n)
	}
}

// A request is rendered with its body as GetBody's, the base URL joined, the options' headers and the
// codec's.
func TestNewRequest(t *testing.T) {
	a, _ := dialect.Lookup[*dialect.Chat]("anthropic.messages")
	max := 16
	r := &neutral.Request{Model: "m", MaxOutputTokens: &max, Messages: []neutral.Message{{Role: neutral.RoleUser,
		Parts: []neutral.Part{{Type: neutral.PartText, Text: "Hi"}}}}}
	if _, _, err := a.NewRequest(t.Context(), r); err == nil {
		t.Fatal("no base URL taken")
	}
	hr, _, err := a.NewRequest(t.Context(), r, dialect.WithBaseURL("https://api.anthropic.com/"), dialect.WithHeader("X-Trace", "t1"))
	if err != nil {
		t.Fatal(err)
	}
	if hr.URL.String() != "https://api.anthropic.com/v1/messages" || hr.Header.Get("Anthropic-Version") == "" ||
		hr.Header.Get("X-Trace") != "t1" || hr.ContentLength <= 0 || hr.GetBody == nil {
		t.Fatalf("%s %v %d", hr.URL, hr.Header, hr.ContentLength)
	}
	b1, _ := io.ReadAll(hr.Body)
	rc, _ := hr.GetBody()
	b2, _ := io.ReadAll(rc)
	if !bytes.Equal(b1, b2) || int64(len(b1)) != hr.ContentLength {
		t.Fatal("GetBody differs")
	}
	if _, err := a.NewPoll(t.Context(), "x", dialect.WithBaseURL("https://api.anthropic.com")); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("%v", err)
	}
}
