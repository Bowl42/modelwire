package crosstest

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	rdebug "runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/patch"
)

// parkedReader gives its bytes, then blocks in Read until released: an upstream that has sent some
// events and says nothing more for a while.
type parkedReader struct {
	rest    []byte
	gap     time.Duration // with a gap, one event per read, each after the gap (events written slowly)
	release chan struct{}
	parked  *atomic.Int64
}

func (r *parkedReader) Read(p []byte) (int, error) {
	if len(r.rest) > 0 {
		n := len(r.rest)
		if r.gap > 0 {
			time.Sleep(r.gap)
			n = strings.Index(string(r.rest), "\n\n") + 2
		}
		n = copy(p, r.rest[:n])
		r.rest = r.rest[n:]
		return n, nil
	}
	r.parked.Add(1)
	<-r.release
	return 0, io.EOF
}

// parkedStreams are the scenarios of streams parked on their upstream: delivering (five text deltas
// read, the sixth awaited), stalled at the opening (an empty thinking block's start, then pings), each
// event after a gap as a model writes them; and twenty deltas come at once, then a wait.
var parkedStreams = []struct {
	name, stream string
	gap          time.Duration
	dialect      string // "": anthropic.messages
}{
	{"delivering", strings.Split(string(gatewayStream(nil, 5)), "event: content_block_stop")[0], 2 * time.Millisecond, ""},
	{"burst, then a wait", strings.Split(string(gatewayStream(nil, 20)), "event: content_block_stop")[0], 0, ""},
	{"opening stall", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_01S\",\"type\":\"message\"," +
		"\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null," +
		"\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n" +
		strings.Repeat("event: ping\ndata: {\"type\": \"ping\"}\n\n", 12), 2 * time.Millisecond, ""},
	// the gateway's case: an opening, then five text deltas of one shape at once, then silence: the
	// stream remembers their shape, and must give it back while it waits
	{"five deltas, then silence", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_01S\",\"type\":\"message\"," +
		"\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"stop_reason\":null,\"stop_sequence\":null," +
		"\"usage\":{\"input_tokens\":25,\"output_tokens\":1}}}\n\n" +
		"event: ping\ndata: {\"type\": \"ping\"}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		strings.Repeat("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"word \"}}\n\n", 5), 0, ""},
	// raw audio as a model speaks it: pieces after gaps, then a pause
	{"raw audio, idle", strings.Repeat(strings.Repeat("\xff\xf3", 30)+"\n\n", 12), 2 * time.Millisecond, "openai.audio_speech"},
}

// rawReading is any API that forwards its streams (ReadRaw).
type rawReading interface {
	ReadRaw(resp *http.Response, opts ...dialect.ReadOption) *dialect.RawStream
	NewRawStream(r io.Reader, opts ...dialect.ReadOption) *dialect.RawStream
	NewEventScanner(opts ...dialect.ReadOption) (*dialect.EventScanner, error)
}

// parked is what n streams parked on their upstream hold, each in its goroutine blocked in a read, beyond
// n goroutines blocked in a read of the same reader with no stream: heap and stack per stream, measured
// once the shapes reaper has looked at the parked streams twice (the looks a stream parked holding shapes
// gives them back at); and the shape memos the streams held as they parked and then, by the pool's
// accounting (apis.MemosHeld). The measure is the same whatever the scheduler does: the reaper looks only
// when asked (apis.SetReapManual), not on its timer while the streams are still parking; automatic
// collections are off, the heap measured after explicit ones; and a first round, not measured, fills the
// pools and caches the second finds filled.
//
// With scanner, each stream is an EventScanner the goroutine gives the stream's events, framed before
// (as a gateway that frames and spools its streams does: its framing is its own), calling Idle before each
// wait: between events after a gap, and once all are scanned.
func parked(n int, name, stream string, gap time.Duration, p *patch.Patch, scanner bool) (heap, stack, memosParked, memosLater int64) {
	if name == "" {
		name = "anthropic.messages"
	}
	a, err := dialect.Lookup[rawReading](name)
	if err != nil {
		panic(err)
	}
	var events []dialect.RawEvent
	if scanner {
		raw := a.NewRawStream(strings.NewReader(stream))
		for raw.Next() {
			ev := *raw.Event()
			events = append(events, dialect.RawEvent{Name: ev.Name, Data: bytes.Clone(ev.Data), Comment: ev.Comment})
		}
		raw.Close()
		if len(events) == 0 {
			panic("no events framed")
		}
	}
	defer rdebug.SetGCPercent(rdebug.SetGCPercent(-1))
	apis.SetReapManual(true)
	defer apis.SetReapManual(false)
	measure := func(withStream bool) (uint64, uint64) {
		runtime.GC() // the stacks of the goroutines measured before go back to the heap
		runtime.GC()
		release := make(chan struct{})
		var parkedN, read atomic.Int64
		var wg sync.WaitGroup
		raws := make([]*dialect.RawStream, n)
		for i := range n {
			r := &parkedReader{rest: []byte(stream), gap: gap, release: release, parked: &parkedN}
			wg.Add(1)
			if !withStream {
				// the baseline: a goroutine parked with its reader, read by no stream
				go func() {
					defer wg.Done()
					parkedN.Add(1)
					<-release
					runtime.KeepAlive(r)
				}()
				continue
			}
			if scanner {
				go func() {
					defer wg.Done()
					sc, err := a.NewEventScanner(dialect.WithPatch(p))
					if err != nil {
						panic(err)
					}
					for j, ev := range events {
						if gap > 0 && j > 0 {
							sc.Idle() // the next event comes after a wait
							time.Sleep(gap)
						}
						if _, err := sc.Scan(ev); err != nil {
							panic(err)
						}
						read.Add(1)
					}
					sc.Idle()
					parkedN.Add(1)
					<-release
					sc.Release()
					runtime.KeepAlive(r)
				}()
				continue
			}
			raws[i] = a.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"audio/mpeg"}}, Body: io.NopCloser(r)}, dialect.WithPatch(p))
			go func() {
				defer wg.Done()
				for raws[i].Next() {
					read.Add(1)
				}
			}()
		}
		for parkedN.Load() < int64(n) {
			time.Sleep(time.Millisecond)
		}
		if withStream {
			memosParked = apis.MemosHeld()
			apis.Reap() // each parked stream seen parked
			apis.Reap() // and seen again in the same read: its shapes taken back
			memosLater = apis.MemosHeld()
		}
		var ms runtime.MemStats
		for range 4 { // a collection shrinks a parked goroutine's stack by half at most
			runtime.GC()
		}
		runtime.ReadMemStats(&ms)
		close(release)
		wg.Wait()
		for _, r := range raws {
			if r != nil {
				_ = r.Close()
			}
		}
		runtime.KeepAlive(raws)
		return ms.HeapAlloc, ms.StackInuse
	}
	measure(true) // the warm-up: pools, caches and the reaper's list grown as the measure finds them
	h0, s0 := measure(false)
	h1, s1 := measure(true)
	return (int64(h1) - int64(h0)) / int64(n), (int64(s1) - int64(s0)) / int64(n), memosParked, memosLater
}

// A stream parked on its upstream holds little: its state and the bytes of a frame it read in part, no
// buffer lent and no shapes (the reaper takes back those of a stream parked after a burst, which the
// pool's accounting tells); and its goroutine's stack, blocked in the read in Next's frame, is a few
// frames deep. Each scenario is measured in a process of its own: the stacks of goroutines that have
// exited stay counted for a while.
func TestParkedStreamMemory(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("measures the heap and the stacks")
	}
	for i, s := range parkedStreams {
		heap, stack, memosParked, memosLater := parkedApart(t, i, false)
		t.Logf("%s: a parked stream holds %d bytes of heap and %d of stack; %d memos held as they parked, %d after",
			s.name, heap, stack, memosParked, memosLater)
		if memosLater != 0 {
			t.Errorf("%s: %d parked streams hold shape memos", s.name, memosLater)
		}
		if s.name == "five deltas, then silence" && memosParked == 0 {
			t.Errorf("%s: no stream remembered shapes: the scenario does not reproduce the case", s.name)
		}
		budget := int64(3 << 10)
		if heap > budget || stack > 5<<10 {
			t.Errorf("%s: a parked stream holds %d bytes of heap and %d of stack; budget %d and 5 KB", s.name, heap, stack, budget)
		}
	}
}

// An EventScanner whose caller frames the stream and calls Idle before each wait holds, parked, what a
// RawStream does: no build buffer, and no shapes once the reaper has looked twice; its heap per stream at
// most a RawStream's (whose reader's state it has not), measured alike (parked, the manual reaper).
func TestParkedScannerMemory(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("measures the heap and the stacks")
	}
	for i, s := range parkedStreams {
		heap, stack, memosParked, memosLater := parkedApart(t, i, true)
		rawHeap, _, _, _ := parkedApart(t, i, false)
		t.Logf("%s: a parked scanner holds %d bytes of heap (a RawStream %d) and %d of stack; %d memos held as it parked, %d after",
			s.name, heap, rawHeap, stack, memosParked, memosLater)
		if memosLater != 0 {
			t.Errorf("%s: %d idle scanners hold shape memos", s.name, memosLater)
		}
		if s.name == "five deltas, then silence" && memosParked == 0 {
			t.Errorf("%s: no scanner remembered shapes: the scenario does not reproduce the case", s.name)
		}
		if heap > rawHeap || heap > 3<<10 {
			t.Errorf("%s: an idle scanner holds %d bytes of heap; a parked RawStream %d, budget 3 KB", s.name, heap, rawHeap)
		}
	}
}

// parkedApart measures scenario i in a process of its own (TestParkedScenario), of RawStreams or of
// EventScanners (scanner).
func parkedApart(t testing.TB, i int, scanner bool) (heap, stack, memosParked, memosLater int64) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestParkedScenario$", "-test.count=1")
	cmd.Env = append(os.Environ(), "AW_PARKED_SCENARIO="+strconv.Itoa(i))
	if scanner {
		cmd.Env = append(cmd.Env, "AW_PARKED_SCANNER=1")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if _, err := fmt.Sscanf(line, "parked %d %d %d %d", &heap, &stack, &memosParked, &memosLater); err == nil {
			return heap, stack, memosParked, memosLater
		}
	}
	t.Fatalf("no measure in %s", out)
	return 0, 0, 0, 0
}

// TestParkedScenario measures one scenario of parked streams, in the process TestParkedStreamMemory
// starts for it.
func TestParkedScenario(t *testing.T) {
	v := os.Getenv("AW_PARKED_SCENARIO")
	if v == "" {
		t.Skip("run by TestParkedStreamMemory")
	}
	i, _ := strconv.Atoi(v)
	s := parkedStreams[i]
	heap, stack, memosParked, memosLater := parked(1000, s.dialect, s.stream, s.gap, benchPatch, os.Getenv("AW_PARKED_SCANNER") != "")
	fmt.Printf("parked %d %d %d %d\n", heap, stack, memosParked, memosLater)
}

// BenchmarkParkedStreams reports what a stream parked on its upstream holds, per stream.
func BenchmarkParkedStreams(b *testing.B) {
	for i, s := range parkedStreams {
		b.Run(s.name, func(b *testing.B) {
			var heap, stack int64
			for range b.N {
				heap, stack, _, _ = parkedApart(b, i, false)
			}
			b.ReportMetric(float64(heap), "heap-B/stream")
			b.ReportMetric(float64(stack), "stack-B/stream")
		})
	}
}

// pausing gives its bytes up to the pause at once, then the rest once released.
type pausing struct {
	before, after []byte
	release       chan struct{}
	paused        atomic.Bool
}

func (p *pausing) Read(b []byte) (int, error) {
	if len(p.before) > 0 {
		n := copy(b, p.before)
		p.before = p.before[n:]
		return n, nil
	}
	if !p.paused.Load() {
		p.paused.Store(true)
		<-p.release
	}
	if len(p.after) == 0 {
		return 0, io.EOF
	}
	n := copy(b, p.after)
	p.after = p.after[n:]
	return n, nil
}

// A stream whose shapes the reaper took back while it waited reads on as one that kept them: the same
// bytes forwarded and facts observed, the shapes given back during the pause (the pool's accounting), and
// remembered again in the burst after it.
func TestReapedStreamReadsOn(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	stream := gatewayStream(t, 60)
	cut := 0
	for range 23 { // the opening and twenty deltas
		cut += bytes.Index(stream[cut:], []byte("\n\n")) + 2
	}
	want, wantFacts, wantUsage, err := rawRead(a, stream, benchPatch)
	if err != nil {
		t.Fatal(err)
	}
	up := &pausing{before: stream[:cut], after: stream[cut:], release: make(chan struct{})}
	raw := a.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(up)}, dialect.WithPatch(benchPatch))
	var out bytes.Buffer
	var facts []dialect.Facts
	done := make(chan error, 1)
	go func() {
		w := a.NewRawWriter(&out)
		for raw.Next() {
			f := *raw.Facts()
			f.Model, f.RawUsage, f.StopDetail = bytes.Clone(f.Model), bytes.Clone(f.RawUsage), bytes.Clone(f.StopDetail)
			facts = append(facts, f)
			if raw.Facts().FinalUsage {
				if err := raw.AddUsage(charge); err != nil {
					done <- err
					return
				}
			}
			if err := w.Write(raw.Event()); err != nil {
				done <- err
				return
			}
		}
		done <- raw.Err()
	}()
	for !up.paused.Load() {
		time.Sleep(time.Millisecond)
	}
	held := apis.MemosHeld()
	time.Sleep(100 * time.Millisecond)
	reaped := apis.MemosHeld()
	close(up.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if held < 1 || reaped != held-1 {
		t.Errorf("memos held: %d as it paused, %d after", held, reaped)
	}
	if !bytes.Equal(out.Bytes(), want) || !reflect.DeepEqual(raw.Usage(), wantUsage) {
		t.Error("the stream read on after the reaper differs from one read straight")
	}
	sameFacts(t, "reaped", facts, wantFacts)
}

// stages gives its parts a read at a time (a read gives of one part only), pausing where a part is nil
// until released.
type stages struct {
	parts   [][]byte
	release chan struct{}
	pauses  atomic.Int32 // the pauses reached
}

func (p *stages) Read(b []byte) (int, error) {
	for len(p.parts) > 0 && p.parts[0] == nil {
		p.parts = p.parts[1:]
		p.pauses.Add(1)
		<-p.release
	}
	if len(p.parts) == 0 {
		return 0, io.EOF
	}
	n := copy(b, p.parts[0])
	if p.parts[0] = p.parts[0][n:]; len(p.parts[0]) == 0 {
		p.parts = p.parts[1:]
	}
	return n, nil
}

// A stream the reaper takes shapes back from cannot run again before the reaper has let go of it: had
// it resumed in between, remembered shapes in a burst and parked again, it would have found itself
// still listed, not listed itself anew, and kept those shapes through its wait once the reaper let go.
// The reaper is held in that window (apis.SetReapPause) for the stream to try.
func TestReapedStreamListsAgain(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	stream := gatewayStream(t, 60)
	cuts := []int{0}
	for range 34 {
		cuts = append(cuts, cuts[len(cuts)-1]+bytes.Index(stream[cuts[len(cuts)-1]:], []byte("\n\n"))+2)
	}
	// the opening and twenty deltas; a pause; a delta, which the read that waited gives; ten more at once
	// (shapes remembered again, the read before not having waited); a pause; the rest
	up := &stages{parts: [][]byte{stream[:cuts[23]], nil, stream[cuts[23]:cuts[24]], stream[cuts[24]:cuts[34]], nil,
		stream[cuts[34]:]},
		release: make(chan struct{})}
	var once sync.Once
	apis.SetReapPause(func() {
		once.Do(func() {
			up.release <- struct{}{} // the first pause over: the stream may now read its second burst
			for deadline := time.Now().Add(200 * time.Millisecond); up.pauses.Load() < 2 && time.Now().Before(deadline); {
				time.Sleep(time.Millisecond)
			}
		})
	})
	defer apis.SetReapPause(nil)
	raw := a.ReadRaw(&http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(up)}, dialect.WithPatch(benchPatch))
	done := make(chan error, 1)
	go func() {
		for raw.Next() {
		}
		done <- raw.Err()
	}()
	for up.pauses.Load() < 1 {
		time.Sleep(time.Millisecond)
	}
	held := apis.MemosHeld()
	for up.pauses.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // the second wait: the reaper's next looks but one
	parked := apis.MemosHeld()
	close(up.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if held < 1 || parked != held-1 {
		t.Errorf("memos held: %d at the first wait, %d through the second", held, parked)
	}
}
