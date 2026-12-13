package crosstest

import (
	"math"
	rdebug "runtime/debug"
	"strings"
	"testing"
)

// The buffer policy's budgets (design §5.3, as settled by P-2), for the five stream shapes: the most live
// heap at an event boundary < 4L + 16 KB (the transient inside a growth is the readers' own tests'); live
// after the end or Close <= 16 KB; allocations no more than the same stream with its large events made
// small, plus the reader's ceil(log2(L / 1 KB)) growths (it starts with 1 KB) and one for the shape memo's
// copy of a large text event; and no regrowth: a stream alternating large and small events allocates as
// one of large events only.
func TestBufferPolicyBudgets(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("budgets measure allocations and memory")
	}
	a := chatAPI(t, "openai.chat_completions")
	streams := policyStreams()
	shrunk := func(s []byte, large int) []byte {
		return []byte(strings.ReplaceAll(string(s), strings.Repeat("x", large), "x"))
	}
	allocs := func(s []byte, closeAfter int) float64 {
		// A GC can clear sync.Pool caches after warm-up. Forcing one there raised both
		// steady and alternating counts from 6 to 8 allocations per run (18, 6, 6, 6, 6):
		// the pools rebuilt their state. The read buffer never shrank and regrew.
		// SetGCPercent is process-wide. Keep this test sequential and restore the setting on return.
		defer rdebug.SetGCPercent(rdebug.SetGCPercent(-1))
		return testing.AllocsPerRun(5, func() { policyRun(a, s, closeAfter, false) })
	}
	growths := func(l int) float64 { return math.Ceil(math.Log2(float64(l) / float64(1<<10))) }
	for _, c := range []struct {
		name       string
		closeAfter int
		large      int
	}{
		{"steady_100KB", 0, 100 << 10}, {"alternating", 0, 100 << 10}, {"alternating_end_large_at_EOF", 0, 100 << 10},
		{"alternating", 2, 100 << 10}, {"chat_1MB_among_2000", 0, 1 << 20},
	} {
		s := streams[c.name]
		l := c.large + len(chatChunk(""))
		policyRun(a, s, c.closeAfter, false) // what the library keeps across streams is there before measuring
		// the least of three runs: what other goroutines of the test binary allocate meanwhile only adds
		peak, retained := policyRun(a, s, c.closeAfter, true)
		for range 2 {
			p, r := policyRun(a, s, c.closeAfter, true)
			peak, retained = min(peak, p), min(retained, r)
		}
		n, base := allocs(s, c.closeAfter), allocs(shrunk(s, c.large), c.closeAfter)
		if c.name == "chat_1MB_among_2000" {
			base = allocs([]byte(strings.ReplaceAll(string(s), strings.Repeat("y", c.large), "word ")), 0)
		}
		budget := base + growths(l) + 1
		t.Logf("%s (close after %d): L %d, live at events %d (budget %d), retained %d, allocations %.0f (small events %.0f, budget %.0f)",
			c.name, c.closeAfter, l, peak, 4*l+16<<10, retained, n, base, budget)
		if peak >= int64(4*l+16<<10) {
			t.Errorf("%s: %d live at an event boundary; budget under %d", c.name, peak, 4*l+16<<10)
		}
		if retained > 16<<10 {
			t.Errorf("%s: %d bytes live after the stream; budget 16 KB", c.name, retained)
		}
		if n > budget {
			t.Errorf("%s: %.0f allocations; budget %.0f", c.name, n, budget)
		}
	}
	if s, alt := allocs(streams["steady_100KB"], 0), allocs(streams["alternating"], 0); alt > s {
		t.Errorf("alternating large and small events allocates %.0f times, large ones only %.0f: the buffer regrows", alt, s)
	}
}
