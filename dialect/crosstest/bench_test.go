package crosstest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	rtdebug "runtime/debug"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// Benchmarks of the paths a gateway takes, with budgets that fail a test when a change makes them
// allocate more:
//   - same dialect, raw bytes: io.Copy (the floor), a passthrough without and with a patch, a patched body;
//   - across dialects: request, response and stream, decoded once and encoded once;
//   - routing: Peek and Inbound on a 20 MB request of base64 images;
//   - the gateway's per-call helpers: Meta, NewRequest, Check (per routing candidate) and Check, Apply and
//     NewRequest together.
// Run with go test -bench . -benchmem ./dialect/crosstest/.

func rawEventsOf(t testing.TB, p wire.Patcher, stream []byte) []wire.RawEvent {
	r := p.NewRawReader(bytes.NewReader(stream), wire.Buffers{}, wire.StreamContext{})
	var out []wire.RawEvent
	for {
		ev, err := r.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, wire.RawEvent{Name: ev.Name, ID: bytes.Clone(ev.ID), Comment: ev.Comment, Data: bytes.Clone(ev.Data)})
	}
}

// lengthen repeats a stream's middle events until it has n.
func lengthen(t testing.TB, p wire.Patcher, stream []byte, n int) []byte {
	evs := rawEventsOf(t, p, stream)
	if len(evs) < 4 {
		return stream
	}
	head, mid, tail := evs[:1], evs[1:len(evs)-2], evs[len(evs)-2:]
	out := append([]wire.RawEvent(nil), head...)
	for len(out)+len(tail) < n {
		out = append(out, mid...)
	}
	out = append(out, tail...)
	var buf bytes.Buffer
	w := p.NewRawWriter(&buf)
	for _, ev := range out {
		if err := w.Write(ev); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

// benchPatch renames the model; charge is the member added to the final usage.
var (
	benchPatch = patch.New(patch.Model("served-model"))
	charge     = patch.Member{Name: "charge", Value: []byte(`{"amount":"0.01"}`)}
)

func chatAPI(t testing.TB, name string) *dialect.Chat {
	a, err := dialect.Lookup[*dialect.Chat](name)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// upstream is a 200 answer with a body, as an http.Client returns it.
func upstream(body []byte) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body))}
}

// replay is an upstream answer whose body is read again from its start for every run, so that a
// benchmark measures the library, not the making of responses.
type replay struct {
	resp http.Response
	body rewind
}

func newReplay(body []byte) *replay {
	r := &replay{body: rewind{b: body}}
	r.resp = http.Response{StatusCode: 200, Header: http.Header{}, Body: &r.body, ContentLength: int64(len(body))}
	return r
}

func (r *replay) next() *http.Response {
	r.body.off = 0
	return &r.resp
}

// passthrough forwards a stream to io.Discard, with a patch and the charge added to the final usage when
// p is set.
func passthrough(a *dialect.Chat, up *replay, p *patch.Patch) error {
	raw := a.ReadRaw(up.next(), dialect.WithPatch(p))
	w := a.NewRawWriter(io.Discard)
	for raw.Next() {
		if p != nil && raw.Facts().FinalUsage {
			if err := raw.AddUsage(charge); err != nil {
				return err
			}
		}
		if err := w.Write(raw.Event()); err != nil {
			return err
		}
	}
	return raw.Err()
}

// observing forwards a stream as a gateway's flush loop does: every event's facts read (the model the
// upstream named, its error), and Ready asked after each write.
func observing(a *dialect.Chat, up *replay, p *patch.Patch) (models, flushes int, err error) {
	raw := a.ReadRaw(up.next(), dialect.WithPatch(p))
	w := a.NewRawWriter(io.Discard)
	for raw.Next() {
		f := raw.Facts()
		if f.Error != nil {
			return models, flushes, f.Error
		}
		if f.Model != nil {
			models++
		}
		if p != nil && f.FinalUsage {
			if err := raw.AddUsage(charge); err != nil {
				return models, flushes, err
			}
		}
		if err := w.Write(raw.Event()); err != nil {
			return models, flushes, err
		}
		if !raw.Ready() {
			flushes++
		}
	}
	return models, flushes, raw.Err()
}

func BenchmarkStreams(b *testing.B) {
	for _, d := range chats(&testing.T{}) {
		if len(d.chatDialect.streams) == 0 {
			continue
		}
		c := d.c.(wire.Codec)
		p := c.(wire.Patcher)
		a := chatAPI(b, d.name)
		stream := lengthen(b, p, streamBytes(&testing.T{}, d.chatDialect.streams[0]), 2000)
		up := newReplay(stream)
		b.Run(d.name+"/copy", func(b *testing.B) {
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				// a reader that is only a reader, as a connection is: io.Copy then copies through a buffer
				_, _ = io.Copy(io.Discard, io.LimitReader(bytes.NewReader(stream), int64(len(stream))))
			}
		})
		b.Run(d.name+"/passthrough", func(b *testing.B) {
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if err := passthrough(a, up, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(d.name+"/patched", func(b *testing.B) {
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if err := passthrough(a, up, benchPatch); err != nil {
					b.Fatal(err)
				}
			}
		})
		// each event in its own read, as an upstream that writes and flushes one event at a time sends it
		if paced := newPacedReplay(b, p, stream); paced != nil {
			b.Run(d.name+"/passthrough-per-read", func(b *testing.B) {
				b.SetBytes(int64(len(stream)))
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					if err := passthrough(a, paced, nil); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run(d.name+"/patched-per-read", func(b *testing.B) {
				b.SetBytes(int64(len(stream)))
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					if err := passthrough(a, paced, benchPatch); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
		b.Run(d.name+"/decode", func(b *testing.B) {
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				dec := c.NewEventDecoder(bytes.NewReader(stream), wire.StreamContext{})
				for {
					if _, err := dec.Next(); err != nil {
						break
					}
				}
			}
		})
	}
}

func BenchmarkPatchedBodies(b *testing.B) {
	for _, d := range chats(&testing.T{}) {
		body := read(&testing.T{}, d.responses[0])
		p := d.c.(wire.BodyPatcher)
		add := []patch.Member{charge}
		b.Run(d.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := p.ScanBody(body); err != nil {
					b.Fatal(err)
				}
				if _, err := p.PatchBody(nil, body, benchPatch, add); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// crossPairs are the dialects a gateway converts between most.
var crossPairs = []string{"anthropic.messages", "openai.chat_completions", "openai.responses", "google.generate_content"}

func byName(t testing.TB, name string) chat {
	for _, c := range chats(&testing.T{}) {
		if c.name == name {
			return c
		}
	}
	t.Fatalf("no chat dialect %s", name)
	return chat{}
}

func BenchmarkCrossDialect(b *testing.B) {
	for _, from := range crossPairs {
		f := byName(b, from)
		req := f.chatDialect.requests[0]
		reqBody := read(&testing.T{}, req.file)
		respBody := read(&testing.T{}, f.responses[0])
		stream := streamBytes(&testing.T{}, f.chatDialect.streams[0])
		for _, to := range crossPairs {
			if to == from {
				continue
			}
			t := byName(b, to)
			b.Run("request/"+from+"->"+to, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					r, err := f.c.DecodeRequest(&wire.Inbound{Method: "POST", Path: req.path, Headers: req.headers, Body: reqBody})
					if err != nil {
						b.Fatal(err)
					}
					if r.MaxOutputTokens == nil {
						n := 1024 // the Messages API requires it
						r.MaxOutputTokens = &n
					}
					if _, err := t.c.EncodeRequest(r, wire.EncodeOptions{}); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("response/"+from+"->"+to, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					r, err := f.c.DecodeResponse(wire.JSONResponse(respBody))
					if err != nil {
						b.Fatal(err)
					}
					if _, err := t.c.EncodeResponse(r, wire.ResponseOptions{}); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("stream/"+from+"->"+to, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					dec := f.streams.NewEventDecoder(bytes.NewReader(stream), wire.StreamContext{})
					enc := t.streams.NewEventEncoder(io.Discard, wire.ResponseOptions{}, wire.Events)
					for {
						e, err := dec.Next()
						if err == io.EOF {
							break
						}
						if err != nil {
							b.Fatal(err)
						}
						if err := enc.Write(e); err != nil {
							b.Fatal(err)
						}
					}
					_ = enc.Close()
				}
			})
		}
	}
}

// bigRequest is a Chat Completions request of n base64 images of size bytes each, with the model and the
// stream flag after them.
func bigRequest(n, size int) []byte {
	img := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xA5}, size))
	var parts []string
	for i := 0; i < n; i++ {
		parts = append(parts, `{"type":"image_url","image_url":{"url":"data:image/png;base64,`+img+`"}}`)
	}
	return []byte(`{"messages":[{"role":"user","content":[` + strings.Join(parts, ",") + `]}],"model":"gpt-5","stream":true}`)
}

func BenchmarkPeek20MB(b *testing.B) {
	body := bigRequest(20, 750_000) // 20 MB of base64
	for _, name := range []string{"openai.chat_completions", "anthropic.messages", "openai.responses"} {
		c := byName(b, name)
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				p, err := c.c.Peek(&wire.Inbound{Method: "POST", Body: body})
				if err != nil || p.Model != "gpt-5" || !p.Stream {
					b.Fatal(p, err)
				}
			}
		})
	}
	b.Run("json.Unmarshal (the former Peek)", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var p struct {
				Model  string `json:"model"`
				Stream bool   `json:"stream"`
			}
			if err := json.Unmarshal(body, &p); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// rewind is a request body read again from its start for every run.
type rewind struct {
	b   []byte
	off int
	// cuts, where set, are where the body's events end: a read gives one event at most, as a connection
	// that delivers each event in its own packet does
	cuts []int
}

func (r *rewind) Read(p []byte) (int, error) {
	if r.off >= len(r.b) {
		return 0, io.EOF
	}
	end := len(r.b)
	if len(r.cuts) > 0 {
		i := sort.SearchInts(r.cuts, r.off+1)
		if i < len(r.cuts) {
			end = r.cuts[i]
		}
	}
	n := copy(p, r.b[r.off:end])
	r.off += n
	return n, nil
}

// newPacedReplay is a replay whose body gives one event per read: cut after each blank line that ends a
// server-sent event, else at the ends of its events' frames where they rebuild it; nil where neither.
func newPacedReplay(t testing.TB, p wire.Patcher, body []byte) *replay {
	var cuts []int
	if bytes.Contains(body, []byte("\n\n")) {
		for at := 0; ; {
			i := bytes.Index(body[at:], []byte("\n\n"))
			if i < 0 {
				break
			}
			at += i + 2
			cuts = append(cuts, at)
		}
	} else {
		at := 0
		for _, ev := range rawEventsOf(t, p, body) {
			if len(ev.Frame) == 0 || at+len(ev.Frame) > len(body) || !bytes.Equal(body[at:at+len(ev.Frame)], ev.Frame) {
				return nil
			}
			at += len(ev.Frame)
			cuts = append(cuts, at)
		}
		if at != len(body) {
			return nil
		}
	}
	r := newReplay(body)
	r.body.cuts = cuts
	return r
}

func (r *rewind) Close() error { return nil }

// inboundRequest is a caller's request of body to a chat dialect's path, read again on every Inbound.
func inboundRequest(path string, body []byte) (*http.Request, *rewind) {
	rb := &rewind{b: body}
	r := httptest.NewRequest("POST", path, nil)
	r.Body, r.ContentLength = rb, int64(len(body))
	r.Header.Set("Authorization", "Bearer sk-caller")
	return r, rb
}

var inboundPaths = map[string]string{"openai.chat_completions": "/v1/chat/completions", "anthropic.messages": "/v1/messages",
	"openai.responses": "/v1/responses"}

func BenchmarkInbound20MB(b *testing.B) {
	body := bigRequest(20, 750_000)
	for _, name := range []string{"openai.chat_completions", "anthropic.messages", "openai.responses"} {
		a := chatAPI(b, name)
		r, rb := inboundRequest(inboundPaths[name], body)
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				rb.off = 0
				in, err := a.Inbound(r)
				if err != nil || in.Model() != "gpt-5" || !in.Stream() {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkSession reads a session from a 20 MB body (the scan of its top level) and the headers.
func BenchmarkSession20MB(b *testing.B) {
	body := bigRequest(20, 750_000)
	for _, name := range []string{"openai.chat_completions", "anthropic.messages"} {
		a := chatAPI(b, name)
		r, rb := inboundRequest(inboundPaths[name], body)
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				rb.off = 0
				in, err := a.Inbound(r)
				if err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				in.Session()
			}
		})
	}
}

func BenchmarkMeta(b *testing.B) {
	a := chatAPI(b, "openai.chat_completions")
	plain := http.Header{"X-Request-Id": {"req_1"}, "Content-Type": {"application/json"}, "Date": {"Wed, 18 Nov 2026 10:00:00 GMT"}}
	limited := plain.Clone()
	for k, v := range map[string]string{"X-Ratelimit-Limit-Requests": "60", "X-Ratelimit-Remaining-Requests": "59",
		"X-Ratelimit-Reset-Requests": "1s", "X-Ratelimit-Limit-Tokens": "150000", "X-Ratelimit-Remaining-Tokens": "149984",
		"X-Ratelimit-Reset-Tokens": "6m0s", "Retry-After": "2"} {
		limited.Set(k, v)
	}
	for name, h := range map[string]http.Header{"plain": plain, "rate-limits": limited} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = a.Meta(h)
			}
		})
	}
}

// newRequestFixture is a chat request with an image of size bytes.
func newRequestFixture(size int) *neutral.Request {
	max := 1024
	return &neutral.Request{Model: "m", MaxOutputTokens: &max, Messages: []neutral.Message{{Role: neutral.RoleUser, Parts: []neutral.Part{
		{Type: neutral.PartText, Text: "Describe it."},
		{Type: neutral.PartImage, Media: &neutral.Media{MIMEType: "image/png", Data: bytes.Repeat([]byte{0xA5}, size)}}}}}}
}

func BenchmarkNewRequest(b *testing.B) {
	for _, name := range crossPairs {
		a := chatAPI(b, name)
		req := newRequestFixture(1 << 20)
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, _, err := a.NewRequest(context.Background(), req, dialect.WithBaseURL("https://upstream.example/v1")); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// checkTargets are a model of each cross pair's dialect, as a gateway's routing candidates name them.
var checkTargets = map[string]string{"anthropic.messages": "claude-opus-5-5", "openai.chat_completions": "gpt-6-sol",
	"openai.responses": "gpt-6-sol", "google.generate_content": "gemini-4-carbon"}

// BenchmarkCheck checks the fixture request (a 1 MB image) for each cross pair's dialect and model, from
// one snapshot: what a gateway pays per routing candidate.
func BenchmarkCheck(b *testing.B) {
	snap := dialect.NewSnapshot(newRequestFixture(1 << 20))
	for _, name := range crossPairs {
		a := chatAPI(b, name)
		m := dialect.WithModel(model(b, checkTargets[name], name))
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := a.Check(snap, m); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkCheckApplyNewRequest is the whole path of a request a gateway sends: checked for the target,
// the first action of every issue applied, rendered.
func BenchmarkCheckApplyNewRequest(b *testing.B) {
	req := newRequestFixture(1 << 20)
	for _, name := range crossPairs {
		a := chatAPI(b, name)
		m := dialect.WithModel(model(b, checkTargets[name], name))
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				checkApplyNewRequest(b, a, req, m)
			}
		})
	}
}

func checkApplyNewRequest(t testing.TB, a *dialect.Chat, req *neutral.Request, m dialect.ModelOption) {
	c, err := a.Check(dialect.NewSnapshot(req), m)
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := c.Apply(dialect.FirstActions(c.Issues())...)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.NewRequest(context.Background(), fixed, m, dialect.WithBaseURL("https://upstream.example/v1")); err != nil {
		t.Fatal(err)
	}
}

// finalUsageEvent is the event of a stream that carries the final usage, copied.
func finalUsageEvent(t testing.TB, a *dialect.Chat, stream []byte) (wire.RawEvent, bool) {
	raw := a.ReadRaw(upstream(stream))
	for raw.Next() {
		if raw.Facts().FinalUsage {
			ev := *raw.Event()
			ev.Data, ev.Frame = append([]byte(nil), ev.Data...), append([]byte(nil), ev.Frame...)
			return wire.RawEvent(ev), true
		}
	}
	return wire.RawEvent{}, false
}

// BenchmarkAddUsage splices a member into the usage of the event carrying a stream's final usage.
func BenchmarkAddUsage(b *testing.B) {
	for _, d := range chats(&testing.T{}) {
		if len(d.chatDialect.streams) == 0 {
			continue
		}
		p := d.c.(wire.Patcher)
		ev, ok := finalUsageEvent(b, chatAPI(b, d.name), streamBytes(&testing.T{}, d.chatDialect.streams[0]))
		if !ok {
			continue
		}
		add := []patch.Member{charge}
		b.Run(d.name, func(b *testing.B) {
			var dst []byte
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				out, err := p.PatchEvent(dst[:0], ev, nil, add, nil)
				if err != nil {
					b.Fatal(err)
				}
				dst = out.Data[:0]
			}
		})
	}
}

// Budgets: the performance gates. A regression past one fails the test. Allocation counts are exact
// measures and gated as such; times are gated as ratios of two paths measured in turn, each the fastest
// of several runs, so that a busy machine slows both alike.
func TestBudgets(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("budgets measure allocations and time (and the race detector changes both)")
	}
	t.Run("inbound", budgetInbound)
	t.Run("meta", budgetMeta)
	t.Run("new request", budgetNewRequest)
	t.Run("check", budgetCheck)
	t.Run("kind checks", budgetKindChecks)
	t.Run("streams", budgetStreams)
	t.Run("delta streams", budgetDeltaStreams)
	t.Run("stream memory", budgetStreamMemory)
	t.Run("add usage", budgetAddUsage)
	t.Run("scan response", budgetScanResponse)
	t.Run("decode", budgetDecode)
}

// Inbound reads a 20 MB body into one buffer and scans its top level at the speed of the bare scan
// (60 GB/s and more); Session, Betas and Credential allocate nothing when absent, one value when present.
func budgetInbound(t *testing.T) {
	body := bigRequest(20, 750_000)
	for _, name := range []string{"openai.chat_completions", "anthropic.messages", "openai.responses"} {
		c := byName(t, name)
		peek := func() { _, _ = c.c.Peek(&wire.Inbound{Method: "POST", Body: body}) }
		if n := testing.AllocsPerRun(5, peek); n > 1 {
			t.Errorf("the top-level scan of a 20 MB %s request: %v allocations; budget 1", name, n)
		}
		// 60 GB/s; on a machine busy with other tests, at least 0.6 of the speed of a bare byte search of
		// the same body, measured in turn
		// the round where the scan comes closest to its budget, as for the ratios
		var gbs, ref float64
		for range budgetRounds {
			scan, search, _ := fastest3(peek, func() { _ = bytes.IndexByte(body, 0) }, func() {})
			g, r := float64(len(body))/scan.Seconds()/1e9, float64(len(body))/search.Seconds()/1e9
			if gbs == 0 || g/min(60, 0.6*r) > gbs/min(60, 0.6*ref) {
				gbs, ref = g, r
			}
			if gbs >= min(60, 0.6*ref) {
				break
			}
		}
		if budget := min(60, 0.6*ref); gbs < budget {
			t.Errorf("the top-level scan of a 20 MB %s request runs at %.0f GB/s (a byte search at %.0f); budget %.0f", name, gbs, ref, budget)
		}
		a := chatAPI(t, name)
		r, rb := inboundRequest(inboundPaths[name], body)
		if allocs := testing.AllocsPerRun(5, func() { rb.off = 0; _, _ = a.Inbound(r) }); allocs > 2 {
			t.Errorf("Inbound of a 20 MB %s request: %.0f allocations per op; budget 2 (the body and the Inbound)", name, allocs)
		}
		rb.off = 0
		in, err := a.Inbound(r)
		if err != nil {
			t.Fatal(err)
		}
		for what, f := range map[string]func(){"Session": func() { in.Session() }, "Betas": func() { in.Betas() }} {
			if n := testing.AllocsPerRun(5, f); n != 0 {
				t.Errorf("%s of %s, absent: %v allocations; budget 0", what, name, n)
			}
		}
		if n := testing.AllocsPerRun(5, func() { in.Credential() }); n > 1 {
			t.Errorf("Credential of %s (a bearer token): %v allocations; budget 1 (the list, once)", name, n)
		}
		if n := testing.AllocsPerRun(5, func() { in.SessionCandidates() }); n > 1 {
			t.Errorf("SessionCandidates of %s, absent: %v allocations; budget 1 (the empty list, once)", name, n)
		}
	}
	am := chatAPI(t, "anthropic.messages")
	sessBodyPlain := []byte(`{"model":"m","messages":[]}`)
	// a credential present: one allocation, the list (the value is the header's own string)
	cr, crb := inboundRequest("/v1/messages", sessBodyPlain)
	cr.Header.Del("Authorization")
	cr.Header.Set("X-Api-Key", "sk-1")
	if n := testing.AllocsPerRun(10, func() {
		crb.off = 0
		in, _ := am.Inbound(cr)
		if c, ok := in.Credential(); !ok || c.Value != "sk-1" {
			t.Fatalf("%+v", c)
		}
	}); n > 3 {
		t.Errorf("Inbound and Credential of a request with a key: %v allocations; budget 3 (body, Inbound, list)", n)
	}
	// a session present takes one allocation, the id
	sessBody := []byte(`{"model":"m","metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"a\",\"session_id\":\"0f0e9c1e-5d3b-4b6c-9a4e-1f2a3b4c5d6e\"}"},"messages":[]}`)
	sr, srb := inboundRequest("/v1/messages", sessBody)
	if n := testing.AllocsPerRun(10, func() {
		srb.off = 0
		in, _ := am.Inbound(sr)
		if s, ok := in.Session(); !ok || s.ID != "0f0e9c1e-5d3b-4b6c-9a4e-1f2a3b4c5d6e" {
			t.Fatalf("%+v", s)
		}
	}); n > 3 {
		t.Errorf("Inbound and Session of a request with a session: %v allocations; budget 3 (body, Inbound, id)", n)
	}
}

// Meta allocates nothing without rate-limit headers, and one slice with them.
func budgetMeta(t *testing.T) {
	oc := chatAPI(t, "openai.chat_completions")
	plain := http.Header{"X-Request-Id": {"req_1"}, "Retry-After": {"2"}}
	if n := testing.AllocsPerRun(100, func() { _ = oc.Meta(plain) }); n != 0 {
		t.Errorf("Meta without rate limits: %v allocations; budget 0", n)
	}
	limited := http.Header{"X-Ratelimit-Limit-Requests": {"60"}, "X-Ratelimit-Remaining-Requests": {"59"},
		"X-Ratelimit-Limit-Tokens": {"150000"}, "X-Ratelimit-Remaining-Tokens": {"149984"}}
	m := oc.Meta(limited)
	if n := testing.AllocsPerRun(100, func() { _ = oc.Meta(limited) }); n > float64(1+len(m.RateLimits)) {
		t.Errorf("Meta with %d rate limits: %v allocations; budget %d", len(m.RateLimits), n, 1+len(m.RateLimits))
	}
}

// NewRequest renders the body once: GetBody reads the encoder's buffer, no copy of it.
func budgetNewRequest(t *testing.T) {
	big := newRequestFixture(4 << 20)
	enc := chatAPI(t, "anthropic.messages")
	c, err := wire.CodecOf[wire.Codec]("anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	w, err := c.EncodeRequest(big, wire.EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// one call's allocated bytes, with the collector off so the encoder's pooled buffers stay pooled
	// between calls: the measure is then the same on every run, whatever the tests before it left
	defer rtdebug.SetGCPercent(rtdebug.SetGCPercent(-1))
	runtime.GC()
	perOp := func(f func()) float64 {
		f()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		f()
		runtime.ReadMemStats(&after)
		return float64(after.TotalAlloc - before.TotalAlloc)
	}
	encodeBytes := perOp(func() { _, _ = c.EncodeRequest(big, wire.EncodeOptions{}) })
	requestBytes := perOp(func() {
		_, _, _ = enc.NewRequest(context.Background(), big, dialect.WithBaseURL("https://upstream.example"))
	})
	if extra := requestBytes - encodeBytes; extra > 64<<10 {
		t.Errorf("NewRequest allocates %.0f bytes beyond the encoding's, with a body of %d; budget 64 KB: the body is copied",
			extra, w.Body.Len())
	}
}

// Check is cheap enough to run for every routing candidate: it encodes nothing (of a request with a 4 MB
// image it allocates less than 64 KB, the body none of it), and checking, applying every first action and
// rendering takes at most 5% more than rendering alone. NewRequest of a request without issues does no
// checking work beyond the walk its dialect's rules take: it allocates at most 2 more times than the
// encoding and the *http.Request do (the diagnosis, and the request's options).
func budgetCheck(t *testing.T) {
	big := newRequestFixture(4 << 20)
	snap := dialect.NewSnapshot(big)
	for _, name := range crossPairs {
		a := chatAPI(t, name)
		m := dialect.WithModel(model(t, checkTargets[name], name))
		r := testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, _ = a.Check(snap, m)
			}
		})
		if n := r.AllocedBytesPerOp(); n > 64<<10 {
			t.Errorf("%s: a check of a request with a 4 MB image allocates %d bytes; budget 64 KB", name, n)
		}
		req := newRequestFixture(1 << 20)
		c, err := a.Check(dialect.NewSnapshot(req), m)
		if err != nil {
			t.Fatal(err)
		}
		fixed, err := c.Apply(dialect.FirstActions(c.Issues())...)
		if err != nil {
			t.Fatal(err)
		}
		base := dialect.WithBaseURL("https://upstream.example/v1")
		var x ratio
		for range budgetRounds {
			// the paths take milliseconds a megabyte's encoding dominates, and the collector's pauses
			// vary by as much as what the check adds: the fastest of more runs
			b := fastestAll(41, func() { checkApplyNewRequest(t, a, req, m) },
				func() { _, _, _ = a.NewRequest(context.Background(), fixed, m, base) })
			x.take(b[0], b[1])
			if x.r <= 1.05 {
				break
			}
		}
		if x.r > 1.05 {
			t.Errorf("%s: Check, Apply and NewRequest take %.3f of NewRequest's time (%v, %v); budget 1.05", name, x.r, x.a, x.b)
		}
		cd := byName(t, name)
		plainAllocs := testing.AllocsPerRun(20, func() { _, _, _ = a.NewRequest(context.Background(), fixed, m, base) })
		encAllocs := testing.AllocsPerRun(20, func() {
			w, _ := cd.c.EncodeRequest(fixed, wire.EncodeOptions{Model: model(t, checkTargets[name], name)})
			_, _ = http.NewRequestWithContext(context.Background(), "POST", "https://upstream.example/v1/"+w.Path, bytes.NewReader(w.Body.Flat()))
		})
		if plainAllocs > encAllocs+2 {
			t.Errorf("%s: NewRequest allocates %v times, the encoding and the *http.Request %v; budget 2 more", name, plainAllocs, encAllocs)
		}
	}
}

// A passthrough reads, scans and writes each wire event in buffers it reuses, and takes an event of the
// shape of one before for what it was: per stream it allocates at most 5 times and once per 100 events
// (the reader, its buffer, the stream, the writer, the usage; and once more where an event outgrows the
// reader's 1 KB starting buffer, or the usage holds a reported count by key, a cache write of no stated
// lifetime), it takes at most 0.35 of the time decoding
// the stream takes, and a patch (the model, and a member added to the final usage) adds at most 30%.
func budgetStreams(t *testing.T) {
	const (
		allocsPerStream = 5.0
		eventsPerAlloc  = 100.0
		passVsDecode    = 0.35
		patchedVsPass   = 1.3
	)
	for _, d := range chats(t) {
		if len(d.chatDialect.streams) == 0 {
			continue
		}
		c := d.c.(wire.Codec)
		p := c.(wire.Patcher)
		a := chatAPI(t, d.name)
		stream := lengthen(t, p, streamBytes(t, d.chatDialect.streams[0]), 2000)
		up := newReplay(stream)
		events := len(rawEventsOf(t, p, stream))
		if events < 100 {
			continue // a sample too short to lengthen: fixed costs are all there is to measure
		}
		budget := allocsPerStream + float64(events)/eventsPerAlloc
		for i, pt := range []*patch.Patch{nil, benchPatch} {
			if err := passthrough(a, up, pt); err != nil {
				t.Fatal(err)
			}
			if n := testing.AllocsPerRun(5, func() { _ = passthrough(a, up, pt) }); n > budget {
				t.Errorf("%s (patch %v): %.0f allocations for %d events; budget %.0f", d.name, i == 1, n, events, budget)
			}
			// reading every event's facts (the upstream's model) and asking Ready after each costs nothing
			if n := testing.AllocsPerRun(5, func() { _, _, _ = observing(a, up, pt) }); n > budget {
				t.Errorf("%s (patch %v), observed: %.0f allocations for %d events; budget %.0f", d.name, i == 1, n, events, budget)
			}
		}
		decode := func() {
			dec := c.NewEventDecoder(bytes.NewReader(stream), wire.StreamContext{})
			for {
				if _, err := dec.Next(); err != nil {
					return
				}
			}
		}
		var passDec, patchPass ratio
		for range budgetRounds {
			pass, patched, dec := fastest3(func() { _ = passthrough(a, up, nil) }, func() { _ = passthrough(a, up, benchPatch) }, decode)
			passDec.take(pass, dec)
			patchPass.take(patched, pass)
			if passDec.r <= passVsDecode && patchPass.r <= patchedVsPass {
				break
			}
		}
		if passDec.r > passVsDecode {
			t.Errorf("%s: a passthrough takes %.2f of the decode's time (%v, %v); budget %.2f", d.name, passDec.r, passDec.a, passDec.b, passVsDecode)
		}
		if patchPass.r > patchedVsPass {
			t.Errorf("%s: a patched passthrough takes %.2f of the passthrough's time (%v, %v); budget %.2f", d.name, patchPass.r, patchPass.a, patchPass.b, patchedVsPass)
		}
	}
}

// A 2000-event chat stream read through RawStream, patched, holds at most 16 KB of buffers once read.
func budgetStreamMemory(t *testing.T) {
	const held = 16 << 10
	for _, name := range []string{"anthropic.messages", "openai.chat_completions", "openai.responses"} {
		d := byName(t, name)
		a := chatAPI(t, name)
		stream := lengthen(t, d.c.(wire.Patcher), streamBytes(t, d.chatDialect.streams[0]), 2000)
		// a stream read before, so that what the library keeps across streams (pools, caches) is there
		if _, _, _, err := rawRead(a, stream, benchPatch); err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		raw := a.ReadRaw(upstream(stream), dialect.WithPatch(benchPatch))
		n := 0
		for n < 1900 && raw.Next() {
			n++
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		if raw.Err() != nil {
			t.Fatal(raw.Err())
		}
		h := int64(after.HeapAlloc) - int64(before.HeapAlloc)
		if h > held {
			t.Errorf("%s: a stream read %d events in holds %d bytes; budget %d", name, n, h, held)
		}
		t.Logf("%s: a stream read %d events in holds %d bytes", name, n, h)
		runtime.KeepAlive(raw)
	}
}

// ScanResponse of a body the caller holds costs the dialect's usage decode and the RawResponse, no more:
// the model it names is a subslice of the body.
func budgetScanResponse(t *testing.T) {
	for _, d := range chats(t) {
		p, ok := d.c.(wire.BodyPatcher)
		if !ok || len(d.responses) == 0 {
			continue
		}
		a := chatAPI(t, d.name)
		body := read(t, d.responses[0])
		usage := testing.AllocsPerRun(20, func() { _, _ = p.ScanBody(body) })
		if n := testing.AllocsPerRun(20, func() { _, _ = a.ScanResponse(body) }); n > usage+1 {
			t.Errorf("ScanResponse of %s: %v allocations; budget %v (the usage, the RawResponse)", d.name, n, usage+1)
		}
	}
}

// AddUsage splices members into the event in one copy into a buffer the stream reuses: no allocation.
func budgetAddUsage(t *testing.T) {
	for _, d := range chats(t) {
		if len(d.chatDialect.streams) == 0 {
			continue
		}
		p := d.c.(wire.Patcher)
		ev, ok := finalUsageEvent(t, chatAPI(t, d.name), streamBytes(t, d.chatDialect.streams[0]))
		if !ok {
			continue
		}
		add := []patch.Member{charge}
		dst := make([]byte, 0, 4*len(ev.Data)+1024)
		if n := testing.AllocsPerRun(100, func() { _, _ = p.PatchEvent(dst[:0], ev, nil, add, nil) }); n != 0 {
			t.Errorf("%s: AddUsage allocates %v times; budget 0", d.name, n)
		}
	}
}

// Decoding a DashScope stream takes about what decoding the other dialects' streams takes, per event (it
// once accumulated each text in full on every event).
func budgetDecode(t *testing.T) {
	refs := []string{"openai.chat_completions", "anthropic.messages", "google.generate_content"}
	checked := []string{"dashscope.text_generation", "dashscope.multimodal_generation"}
	var runs []func()
	var events []int
	for _, name := range append(append([]string(nil), refs...), checked...) {
		d := byName(t, name)
		c := d.c.(wire.Codec)
		stream := lengthen(t, c.(wire.Patcher), streamBytes(t, d.chatDialect.streams[0]), 2000)
		events = append(events, len(rawEventsOf(t, c.(wire.Patcher), stream)))
		runs = append(runs, func() {
			dec := c.NewEventDecoder(bytes.NewReader(stream), wire.StreamContext{})
			for {
				if _, err := dec.Next(); err != nil {
					return
				}
			}
		})
	}
	// every decode measured in turn, so that what slows the machine slows each alike
	worst := make([]ratio, len(checked))
	for range budgetRounds {
		best := fastestAll(7, runs...)
		perEvent := make([]time.Duration, len(best))
		for i := range best {
			perEvent[i] = best[i] / time.Duration(events[i])
		}
		ref := slices.Max(perEvent[:len(refs)])
		over := false
		for i := range checked {
			worst[i].take(perEvent[len(refs)+i], ref)
			over = over || worst[i].r > 2
		}
		if !over {
			break
		}
	}
	for i, name := range checked {
		if worst[i].r > 2 {
			t.Errorf("%s decodes an event in %v, the others in %v at most; budget twice that", name, worst[i].a, worst[i].b)
		}
	}
}

// budgetRounds is how many times a time budget is measured before it fails: a ratio of two paths is
// taken at its best of the rounds, as one round's on a machine busy with other work may be off while
// a regression is off in every round.
const budgetRounds = 3

// ratio is the best ratio a/b of the rounds measured, with its times; the zero value has none.
type ratio struct {
	r    float64
	a, b time.Duration
}

func (x *ratio) take(a, b time.Duration) {
	if r := a.Seconds() / b.Seconds(); x.a == 0 || r < x.r {
		x.r, x.a, x.b = r, a, b
	}
}

// fastestAll is the shortest of n runs of each function, the functions run in turn, so that what slows
// the machine slows each alike: the time each takes when nothing else interferes.
func fastestAll(n int, fs ...func()) []time.Duration {
	best := make([]time.Duration, len(fs))
	for i, f := range fs {
		f() // warm up
		best[i] = 1 << 62
	}
	for range n {
		for i, f := range fs {
			start := time.Now()
			f()
			best[i] = min(best[i], time.Since(start))
		}
	}
	return best
}

// fastest3 is fastestAll of three functions, fifteen runs each.
func fastest3(f, g, h func()) (time.Duration, time.Duration, time.Duration) {
	b := fastestAll(15, f, g, h)
	return b[0], b[1], b[2]
}

// BenchmarkStreamWriter writes the events of each cross pair's stream sample through the caller's API's
// StreamWriter, as a gateway answers in another dialect: what it pays per stream to know, before
// writing each event, what of it the caller's dialect loses (here every loss is allowed).
func BenchmarkStreamWriter(b *testing.B) {
	for _, from := range crossPairs {
		f := byName(b, from)
		es, err := events(f.streams.NewEventDecoder(bytes.NewReader(streamBytes(&testing.T{}, f.chatDialect.streams[0])), wire.StreamContext{}))
		if err != nil {
			b.Fatal(err)
		}
		for _, to := range crossPairs {
			if to == from {
				continue
			}
			a := chatAPI(b, to)
			b.Run(from+"->"+to, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					sw := a.NewStreamWriter(io.Discard, wire.Events, allLoss)
					for _, e := range es {
						if err := sw.Write(e); err != nil {
							b.Fatal(err)
						}
					}
					_ = sw.Close()
				}
			})
		}
	}
}

// allLoss allows every loss a response writer reports (the codes of internal/wire and the codecs).
var allLoss = dialect.WithResponseLoss("response_field", "usage_field", "usage_unread", "usage_unstated", "foreign_field", "stop_reason", "stop_detail", "citations",
	"signature", "encrypted_reasoning", "reasoning_text", "reasoning_summary", "part_refusal", "part_tool_call", "part_reasoning",
	"part_image", "part_audio", "part_video", "part_document", "part_file", "part_opaque", "part_server_tool_call",
	"part_server_tool_result", "text_joined", "reasoning_joined", "not_read_back", "tool_call_name", "tool_arguments")
