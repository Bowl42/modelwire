package crosstest

import (
	"bytes"
	"io"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/patch"
)

// eventReader gives a stream one wire event per Read, as a network delivers events one by one: a stream
// reading it waits for every event (Ready is false after each).
type eventReader struct {
	rest   []byte
	onRead func() // called as the stream asks for more
}

func (r *eventReader) Read(p []byte) (int, error) {
	if r.onRead != nil {
		r.onRead()
	}
	if len(r.rest) == 0 {
		return 0, io.EOF
	}
	n := bytes.Index(r.rest, []byte("\n\n")) + 2
	if n < 2 {
		n = len(r.rest)
	}
	n = copy(p, r.rest[:min(n, len(r.rest))])
	r.rest = r.rest[n:]
	return n, nil
}

// The buffers patched events are built in come from the caller's pool and go back to it while the
// stream waits for each event and at its end: a stream fed one event per read borrows one per event,
// gives each back, and forwards what a stream without a pool does (the pool overwrites what comes back,
// so a byte read after it went back would show).
func TestBuildBuffersPooled(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	stream := gatewayStream(t, 300)
	want, _, _, err := rawRead(a, stream, benchPatch)
	if err != nil {
		t.Fatal(err)
	}
	p := &countingPool{out: map[*byte]bool{}}
	waiting := 0 // the most buffers out while the stream waits: its read buffer alone
	er := &eventReader{rest: stream, onRead: func() { waiting = max(waiting, len(p.out)) }}
	raw := a.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(er)},
		dialect.WithPatch(benchPatch), dialect.WithBufferPool(p))
	var out bytes.Buffer
	w := a.NewRawWriter(&out)
	events := 0
	for raw.Next() {
		events++
		if raw.Facts().FinalUsage {
			if err := raw.AddUsage(charge); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Write(raw.Event()); err != nil {
			t.Fatal(err)
		}
	}
	if raw.Err() != nil {
		t.Fatal(raw.Err())
	}
	_ = raw.Close()
	if !bytes.Equal(out.Bytes(), want) {
		t.Error("the stream read with pooled build buffers differs")
	}
	// the reader's buffers, and a build buffer for the events the patch changed, each given back; none
	// out but the read buffer while the stream waits
	if p.gets < 3 || p.gets != p.puts || len(p.out) > 0 || waiting != 1 {
		t.Errorf("%d events: %d got, %d put, %d out, %d out while waiting", events, p.gets, p.puts, len(p.out), waiting)
	}
}

// The shapes a stream remembers go back to the library's pool at its end and serve the next stream, of
// any dialect: streams read one after another, and many at once, forward and observe what a full scan
// does.
func TestShapesReused(t *testing.T) {
	type sample struct {
		a           *dialect.Chat
		stream      []byte
		want        []byte
		wantVisible []bool
	}
	var samples []sample
	for _, name := range []string{"anthropic.messages", "openai.chat_completions", "openai.responses", "google.generate_content"} {
		d := byName(t, name)
		a := chatAPI(t, name)
		stream := lengthen(t, d.c.(wire.Patcher), streamBytes(t, d.chatDialect.streams[0]), 300)
		want, facts, _, err := rawRead(a, stream, benchPatch, apis.FullScan())
		if err != nil {
			t.Fatal(err)
		}
		vis := make([]bool, len(facts))
		for i, f := range facts {
			vis[i] = f.Visible
		}
		samples = append(samples, sample{a, stream, want, vis})
	}
	check := func(s sample) {
		got, facts, _, err := rawRead(s.a, s.stream, benchPatch)
		if err != nil || !bytes.Equal(got, s.want) || len(facts) != len(s.wantVisible) {
			t.Errorf("%s: a stream after others differs (%v)", s.a.Name(), err)
			return
		}
		for i, f := range facts {
			if f.Visible != s.wantVisible[i] {
				t.Errorf("%s: event %d visible %v", s.a.Name(), i, f.Visible)
				return
			}
		}
	}
	for range 3 {
		for _, s := range samples {
			check(s)
		}
	}
	// one stream after another of the same dialect under another patch: nothing of the first's shapes
	// (patched by its patch) serves the second
	other := patch.New(patch.Model("another-model-name-entirely"))
	for _, s := range samples {
		want, _, _, err := rawRead(s.a, s.stream, other, apis.FullScan())
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, _, _, err := rawRead(s.a, s.stream, benchPatch); err != nil {
				t.Fatal(err)
			}
			if got, _, _, err := rawRead(s.a, s.stream, other); err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s: a stream after one under another patch differs (%v)", s.a.Name(), err)
			}
		}
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			check(samples[i%len(samples)])
		}()
	}
	wg.Wait()
}

// The memory a stream holds while it waits for its upstream, mid-stream: its read buffer, the shapes it
// remembers, its state; no buffer to build events in (given back while it waits). Each stream is patched
// (the model renamed, which a Chat Completions stream names in every chunk).
func TestIdleStreamMemory(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("measures the heap")
	}
	const streams, before = 200, 300
	for _, name := range []string{"anthropic.messages", "openai.chat_completions"} {
		d := byName(t, name)
		a := chatAPI(t, name)
		stream := lengthen(t, d.c.(wire.Patcher), streamBytes(t, d.chatDialect.streams[0]), 400)
		// the events up to the 300th: then the upstream says nothing more for a while
		cut := 0
		for range before {
			cut += bytes.Index(stream[cut:], []byte("\n\n")) + 2
		}
		measure := func(n int) uint64 {
			var read atomic.Int64
			var wg sync.WaitGroup
			writers := make([]*io.PipeWriter, n)
			raws := make([]*dialect.RawStream, n)
			for i := range n {
				pr, pw := io.Pipe()
				writers[i] = pw
				raws[i] = a.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{}, Body: pr}, dialect.WithPatch(benchPatch))
				go func() {
					_, _ = pw.Write(stream[:cut])
				}()
				wg.Add(1)
				go func() {
					defer wg.Done()
					for raws[i].Next() {
						read.Add(1)
					}
				}()
			}
			for read.Load() < int64(n*before) {
				time.Sleep(time.Millisecond)
			}
			time.Sleep(20 * time.Millisecond) // each waits in its next read
			var ms runtime.MemStats
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&ms)
			for i := range n {
				_ = writers[i].Close()
			}
			wg.Wait()
			for i := range n {
				_ = raws[i].Close()
			}
			return ms.HeapAlloc
		}
		base := measure(1)
		all := measure(streams + 1)
		per := (int64(all) - int64(base)) / streams
		t.Logf("%s: a stream waiting mid-stream holds %d bytes of heap", name, per)
		if per > 12<<10 {
			t.Errorf("%s: a stream waiting mid-stream holds %d bytes; budget 12 KB", name, per)
		}
	}
}

// A patch far larger than the event outgrows the buffer it is built in, even one lent at the exact size
// asked for: the event is built in a buffer of its own, the lent one goes back to the pool (once, and no
// other buffer goes to it), and what is forwarded is what a stream without a pool forwards. Members added
// to the final usage (AddUsage) larger than the event alike.
func TestPatchOutgrowsBuffer(t *testing.T) {
	big := []byte(`"` + string(bytes.Repeat([]byte("x"), 8<<10)) + `"`)
	members := patch.Member{Name: "receipt", Value: big}
	for _, name := range []string{"anthropic.messages", "openai.chat_completions", "openai.responses", "bedrock.converse"} {
		d := byName(t, name)
		a := chatAPI(t, name)
		stream := streamBytes(t, d.chatDialect.streams[0])
		for _, p := range []*patch.Patch{
			patch.New(patch.Model("m"), patch.Set(patch.Response, "padding", big)),
			patch.New(patch.Set(patch.Usage, "padding", big)),
		} {
			read := func(opts ...dialect.ReadOption) ([]byte, error) {
				raw := a.ReadRaw(upstream(stream), append(opts, dialect.WithPatch(p))...)
				defer raw.Close()
				var out bytes.Buffer
				w := a.NewRawWriter(&out)
				for raw.Next() {
					if raw.Facts().FinalUsage {
						if err := raw.AddUsage(members); err != nil {
							return nil, err
						}
					}
					if err := w.Write(raw.Event()); err != nil {
						return nil, err
					}
				}
				return out.Bytes(), raw.Err()
			}
			want, err := read()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(want, big[1:len(big)-1]) {
				t.Fatalf("%s: the patch wrote nothing", name)
			}
			pool := &countingPool{out: map[*byte]bool{}} // lends buffers of the exact size asked for
			got, err := read(dialect.WithBufferPool(pool))
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s: with an exact-size pool: %v", name, err)
			}
			if pool.gets == 0 || pool.gets != pool.puts || len(pool.out) > 0 {
				t.Errorf("%s: %d lent, %d back, %d out", name, pool.gets, pool.puts, len(pool.out))
			}
		}
	}
}
