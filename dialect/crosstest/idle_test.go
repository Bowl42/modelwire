package crosstest

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// BenchmarkEventScanner scans a 1000-delta stream's events through an EventScanner, as a gateway that
// frames its streams itself does.
func BenchmarkEventScanner(b *testing.B) {
	for _, d := range deltaStreams {
		a := chatAPI(b, d.dialect)
		p, err := wire.CodecOf[wire.Patcher](d.dialect)
		if err != nil {
			b.Fatal(err)
		}
		evs := rawEventsOf(b, p, deltaStream(d.name, 1000))
		b.Run(d.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				s, err := a.NewEventScanner(dialect.WithPatch(benchPatch))
				if err != nil {
					b.Fatal(err)
				}
				for _, ev := range evs {
					if _, err := s.Scan(dialect.RawEvent(ev)); err != nil {
						b.Fatal(err)
					}
				}
				s.Release()
			}
		})
	}
}

// scanAll scans a stream's events through an EventScanner, the final usage's event given the charge,
// and returns what it wrote, the facts of each event and the stream's usage; between events, between
// is called with the scanner (Idle, and the reaper's looks).
func scanAll(t *testing.T, a *dialect.Chat, evs []wire.RawEvent, p *patch.Patch, between func(*dialect.EventScanner)) ([]byte, []dialect.Facts, neutral.Usage) {
	t.Helper()
	s, err := a.NewEventScanner(dialect.WithPatch(p))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Release()
	var out bytes.Buffer
	var facts []dialect.Facts
	w := a.NewRawWriter(&out)
	for i, ev := range evs {
		if i > 0 && between != nil {
			between(s)
		}
		e, err := s.Scan(dialect.RawEvent(ev))
		if err != nil {
			t.Fatal(err)
		}
		f := s.Facts()
		if f.FinalUsage {
			if err := s.AddUsage(charge); err != nil {
				t.Fatal(err)
			}
		}
		kept := *f
		kept.Model, kept.RawUsage, kept.StopDetail = bytes.Clone(f.Model), bytes.Clone(f.RawUsage), bytes.Clone(f.StopDetail)
		facts = append(facts, kept)
		if err := w.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes(), facts, s.Usage()
}

// A scanner told to go idle between every event (its buffers given back, its shapes lent to the reaper,
// or taken back by it) writes the same bytes and observes the same facts and usage as one never idle:
// every chat dialect's stream samples, lengthened to remember shapes, with and without a patch.
func TestIdleEveryEventChangesNothing(t *testing.T) {
	apis.SetReapManual(true)
	defer apis.SetReapManual(false)
	n := 0
	for _, d := range chatDialects {
		a := chatAPI(t, d.name)
		pa, err := wire.CodecOf[wire.Patcher](d.name)
		if err != nil {
			continue // forwards no streams
		}
		for _, sm := range d.streams {
			evs := rawEventsOf(t, pa, lengthen(t, pa, streamBytes(t, sm), 60))
			for _, p := range []*patch.Patch{nil, benchPatch} {
				want, wantFacts, wantUsage := scanAll(t, a, evs, p, nil)
				for name, between := range map[string]func(*dialect.EventScanner){
					"idle":         func(s *dialect.EventScanner) { s.Idle() },
					"idle twice":   func(s *dialect.EventScanner) { s.Idle(); s.Idle() },
					"idle, reaped": func(s *dialect.EventScanner) { s.Idle(); apis.Reap(); apis.Reap() },
				} {
					got, facts, usage := scanAll(t, a, evs, p, between)
					what := fmt.Sprintf("%s (%s, patch %v, %s)", d.name, sm.file, p != nil, name)
					if !bytes.Equal(got, want) {
						t.Errorf("%s: written otherwise", what)
					}
					if !reflect.DeepEqual(facts, wantFacts) {
						for i := range facts {
							if i < len(wantFacts) && !reflect.DeepEqual(facts[i], wantFacts[i]) {
								t.Errorf("%s: event %d: facts %+v, want %+v", what, i, facts[i], wantFacts[i])
								break
							}
						}
					}
					if !reflect.DeepEqual(usage, wantUsage) {
						t.Errorf("%s: usage %+v, want %+v", what, usage, wantUsage)
					}
					n++
				}
			}
		}
	}
	t.Logf("%d streams compared", n)
}
