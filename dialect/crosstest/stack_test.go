package crosstest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	rdebug "runtime/debug"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/patch"
)

// A gateway runs each stream on a goroutine of a small stack, much of it used before it calls Scan: what
// Scan needs beyond must fit in what is left, or the stack doubles and stays doubled while the stream is
// parked. Scan's stack peak is measured on every dialect's stream samples (their deepest events among
// them: Anthropic's message_start with usage.cache_creation, Responses' response.completed with its
// usage's details), patched (the model, ids, the members the codec does not read) and the final usage
// given a member, in a process of its own: a goroutine of at most 16 KB of stack (debug.SetMaxStack)
// uses all of it but free bytes before it scans, and dies of a stack overflow if Scan needs more.

// scanStack is the stack Scan must fit in, beyond what its caller used.
const scanStack = 5 << 10

// stackCase is a dialect's stream sample.
type stackCase struct {
	dialect string
	sample  streamSample
}

// stackCases are the stream samples of every dialect that forwards streams.
func stackCases(t testing.TB) []stackCase {
	var out []stackCase
	for _, d := range chatDialects {
		for _, s := range d.streams {
			out = append(out, stackCase{d.name, s})
		}
	}
	for _, ds := range [][]mediaDialect{imageDialects, speechDialects, transcriptionDialects} {
		for _, d := range ds {
			for _, s := range streamSamples(&testing.T{}, d.pkg) {
				out = append(out, stackCase{d.name, s})
			}
		}
	}
	var kept []stackCase
	for _, c := range out {
		if a, err := dialect.Lookup[rawReading](c.dialect); err == nil {
			if _, err := a.NewEventScanner(); err == nil {
				kept = append(kept, c)
			}
		}
	}
	return kept
}

// stackPatch is the patch that walks most of an event: the model, the ids, and the members the codec
// does not read.
var stackPatch = patch.New(patch.Model("served-model"), patch.ID(prefixIDs{}), patch.Standard())

// scanFits runs case c in a process of its own, Scan given free bytes of stack: whether it fit.
func scanFits(t testing.TB, i, free int) bool {
	cmd := exec.Command(os.Args[0], "-test.run=^TestScanStackChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "AW_STACK_CASE="+strconv.Itoa(i), "AW_STACK_FREE="+strconv.Itoa(free))
	out, err := cmd.CombinedOutput()
	switch {
	case err == nil && bytes.Contains(out, []byte("scanned")):
		return true
	case bytes.Contains(out, []byte("stack overflow")) || bytes.Contains(out, []byte("stack exceeds")):
		return false
	}
	t.Fatalf("case %d: %v: %s", i, err, out)
	return false
}

// Scan fits in scanStack bytes of stack, whatever the dialect and the event.
func TestScanStack(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("measures the stack")
	}
	for i, c := range stackCases(t) {
		if !scanFits(t, i, scanStack) {
			t.Errorf("%s (%s): Scan needs more than %d bytes of stack", c.dialect, filepath.Base(c.sample.file), scanStack)
		}
	}
}

// TestScanStackPeaks reports each case's stack peak (AW_STACK_REPORT set): the least free stack it fits
// in, to 64 bytes.
func TestScanStackPeaks(t *testing.T) {
	if os.Getenv("AW_STACK_REPORT") == "" {
		t.Skip("AW_STACK_REPORT reports the peaks")
	}
	for i, c := range stackCases(t) {
		lo, hi := 512, 15<<10 // fails at lo, fits at hi
		if !scanFits(t, i, hi) {
			t.Errorf("%s (%s): does not fit in %d", c.dialect, filepath.Base(c.sample.file), hi)
			continue
		}
		for hi-lo > 64 {
			mid := (lo + hi) / 2
			if scanFits(t, i, mid) {
				hi = mid
			} else {
				lo = mid
			}
		}
		t.Logf("%-36s %-40s %5d", c.dialect, filepath.Base(c.sample.file), hi)
	}
}

// TestScanStackChild scans case AW_STACK_CASE with AW_STACK_FREE bytes of stack left, in the process
// scanFits starts.
func TestScanStackChild(t *testing.T) {
	v := os.Getenv("AW_STACK_CASE")
	if v == "" {
		t.Skip("run by TestScanStack")
	}
	i, _ := strconv.Atoi(v)
	free, _ := strconv.Atoi(os.Getenv("AW_STACK_FREE"))
	c := stackCases(t)[i]
	a, err := dialect.Lookup[rawReading](c.dialect)
	if err != nil {
		t.Fatal(err)
	}
	raw := a.NewRawStream(bytes.NewReader(streamBytes(t, c.sample)))
	var events []dialect.RawEvent
	for raw.Next() {
		ev := *raw.Event()
		events = append(events, dialect.RawEvent{Name: ev.Name, Data: bytes.Clone(ev.Data), Frame: bytes.Clone(ev.Frame), Comment: ev.Comment})
	}
	raw.Close()
	// what a process builds once, on its first stream of the dialect (the specs built on first use, the
	// shapes' summaries), built first: a stream's Scan is what is measured
	if err := scanEvents(a, events); err != nil {
		t.Fatal(err)
	}
	rdebug.SetGCPercent(-1) // no collection shrinks the stack grown below
	rdebug.SetMaxStack(16 << 10)
	done := make(chan error)
	go func() {
		levels(110, func() {}) // the stack grown to its most (16 KB) at once: no copy moves it after
		entry := sp()
		var err error
		consume(entry-uintptr(16<<10-free), func() { err = scanEvents(a, events) })
		done <- err
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	fmt.Println("scanned")
}

// scanEvents scans a stream's events through a new scanner, the final usage given a member.
func scanEvents(a rawReading, events []dialect.RawEvent) error {
	for _, p := range []*patch.Patch{nil, stackPatch} {
		s, err := a.NewEventScanner(dialect.WithPatch(p))
		if err != nil {
			return err
		}
		for _, ev := range events {
			if _, err := s.Scan(ev); err != nil && !strings.Contains(err.Error(), "malformed") {
				return err
			}
			if s.Facts().FinalUsage {
				_ = s.AddUsage(charge)
			}
		}
		s.Release()
	}
	return nil
}

// sp is the stack pointer of its caller, near enough.
//
//go:noinline
func sp() uintptr {
	var x byte
	return uintptr(unsafe.Pointer(&x))
}

// consume calls f once the stack pointer is below until.
//
//go:noinline
func consume(until uintptr, f func()) {
	var pad [64]byte
	if sp() > until {
		consume(until, f)
	} else {
		f()
	}
	runtime.KeepAlive(&pad)
}

// levels calls f n frames of consume's size deep.
//
//go:noinline
func levels(n int, f func()) {
	var pad [64]byte
	if n > 0 {
		levels(n-1, f)
	} else {
		f()
	}
	runtime.KeepAlive(&pad)
}
