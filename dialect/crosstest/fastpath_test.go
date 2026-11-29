package crosstest

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"testing"

	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// A RawStream takes an event of the shape of the one before it (the same bytes but for the text of its
// one text delta) for what that one was, without scanning or patching it again. These tests check that
// the shortcut changes nothing: every stream read with it and read with every event scanned in full
// (apis.FullScan) gives the same bytes, the same facts per event and the same usage, whatever the patch.

// suffixIDs maps every id by adding a suffix (a pure function of the id, as a Mapper must be).
type suffixIDs struct{}

func (suffixIDs) Map(dst, id []byte) []byte { return append(append(dst, id...), "-x"...) }

var fastPathPatches = map[string]*patch.Patch{
	"none":     nil,
	"model":    patch.New(patch.Model("served-model")),
	"standard": patch.New(patch.Standard()),
	"mirror":   patch.New(patch.MirrorReasoning()),
	"all": patch.New(patch.Model("served-model"), patch.Standard(), patch.MirrorReasoning(), patch.ID(suffixIDs{}),
		patch.Delete(patch.Response, "system_fingerprint"), patch.Set(patch.Usage, "note", []byte(`"x"`))),
}

// rawRead forwards a stream as a gateway does, adding a member to the final usage, and returns what it
// wrote, each event's facts, the usage and the error.
func rawRead(a *dialect.Chat, stream []byte, p *patch.Patch, opts ...dialect.ReadOption) ([]byte, []dialect.Facts, neutral.Usage, error) {
	var out bytes.Buffer
	var facts []dialect.Facts
	raw := a.ReadRaw(upstream(stream), append(opts, dialect.WithPatch(p))...)
	defer raw.Close()
	w := a.NewRawWriter(&out)
	for raw.Next() {
		f := raw.Facts()
		kept := *f
		kept.Model, kept.StopDetail = bytes.Clone(f.Model), bytes.Clone(f.StopDetail) // valid until the next event
		kept.RawUsage = bytes.Clone(f.RawUsage)
		facts = append(facts, kept)
		if f.FinalUsage {
			if err := raw.AddUsage(charge); err != nil {
				return nil, nil, neutral.Usage{}, err
			}
		}
		ev := raw.Event()
		for _, sp := range f.TextSpans() {
			if sp.Start < 0 || sp.End > len(ev.Data) || sp.Start >= sp.End {
				return nil, nil, neutral.Usage{}, fmt.Errorf("span %v out of the data (%d bytes)", sp, len(ev.Data))
			}
		}
		if err := w.Write(ev); err != nil {
			return nil, nil, neutral.Usage{}, err
		}
	}
	return out.Bytes(), facts, raw.Usage(), raw.Err()
}

// fastPathAgrees checks one stream of a dialect under every patch.
func fastPathAgrees(t *testing.T, a *dialect.Chat, what string, stream []byte) {
	t.Helper()
	for name, p := range fastPathPatches {
		hot, hf, hu, herr := rawRead(a, stream, p)
		cold, cf, cu, cerr := rawRead(a, stream, p, apis.FullScan())
		switch {
		case fmt.Sprint(herr) != fmt.Sprint(cerr):
			t.Errorf("%s, patch %s: error %v, scanned in full %v", what, name, herr, cerr)
		case !bytes.Equal(hot, cold):
			t.Errorf("%s, patch %s: the bytes differ\n%s\nscanned in full:\n%s", what, name, hot, cold)
		case !reflect.DeepEqual(hf, cf):
			for i := range hf {
				if i < len(cf) && !reflect.DeepEqual(hf[i], cf[i]) {
					t.Errorf("%s, patch %s: event %d: facts %+v, scanned in full %+v", what, name, i, hf[i], cf[i])
					break
				}
			}
			if len(hf) != len(cf) {
				t.Errorf("%s, patch %s: %d events, scanned in full %d", what, name, len(hf), len(cf))
			}
		case !reflect.DeepEqual(hu, cu):
			t.Errorf("%s, patch %s: usage %+v, scanned in full %+v", what, name, hu, cu)
		}
	}
}

// Every stream sample of every chat dialect, and each lengthened as the benchmarks lengthen them.
func TestFastPathAgreesOnEverySample(t *testing.T) {
	for _, d := range chats(t) {
		a := chatAPI(t, d.name)
		p, ok := d.c.(wire.Patcher)
		if !ok {
			continue
		}
		for _, s := range d.chatDialect.streams {
			b := streamBytes(t, s)
			fastPathAgrees(t, a, d.name+" "+s.file, b)
			fastPathAgrees(t, a, d.name+" "+s.file+" lengthened", lengthen(t, p, b, 300))
		}
	}
}

// Every stream the matrix writes: each sample re-encoded as every other dialect's stream (TestStreams),
// read as a passthrough of that dialect.
func TestFastPathAgreesOnTheMatrix(t *testing.T) {
	cs := chats(t)
	fixture := richResponse()
	fixture.Job = nil
	sources := map[string][]neutral.Event{"fixture": streamOf(fixture)}
	for _, from := range cs {
		for _, s := range from.chatDialect.streams {
			es, err := events(from.streams.NewEventDecoder(bytes.NewReader(streamBytes(t, s)), wire.StreamContext{}))
			if err != nil {
				t.Fatal(err)
			}
			sources[from.name+" "+s.file] = es
		}
	}
	for _, to := range cs {
		if _, ok := to.c.(wire.Patcher); !ok || to.streams == nil {
			continue
		}
		a := chatAPI(t, to.name)
		for src, es := range sources {
			var buf bytes.Buffer
			enc := to.streams.NewEventEncoder(&buf, wire.ResponseOptions{Model: model(t, to.model, to.name)}, wire.Events)
			failed := false
			for _, e := range es {
				failed = failed || enc.Write(e) != nil
			}
			if failed || enc.Close() != nil {
				continue // the pair's own test reports it
			}
			fastPathAgrees(t, a, src+" -> "+to.name, buf.Bytes())
		}
	}
}

// counting is a codec whose scans are counted.
type counting struct {
	wire.Codec
	p     wire.Patcher
	scans *int
}

func (c counting) PatchBody(dst, body []byte, p *patch.Patch, add []patch.Member) ([]byte, error) {
	return c.p.PatchBody(dst, body, p, add)
}
func (c counting) ScanBody(body []byte) (wire.BodyScan, error) { return c.p.ScanBody(body) }
func (c counting) ReportsModel() bool                          { return c.p.ReportsModel() }
func (c counting) BodyReasoning(b []byte) (bool, error)        { return c.p.BodyReasoning(b) }
func (c counting) PatchEvent(dst []byte, ev wire.RawEvent, p *patch.Patch, add []patch.Member, spans []wire.Span) (wire.Patched, error) {
	return c.p.PatchEvent(dst, ev, p, add, spans)
}
func (c counting) ScanEvent(ev wire.RawEvent, usage *neutral.Usage, info *wire.Scan) error {
	*c.scans++
	return c.p.ScanEvent(ev, usage, info)
}
func (c counting) NewRawReader(r io.Reader, buf wire.Buffers, sc wire.StreamContext) wire.RawReader {
	return c.p.NewRawReader(r, buf, sc)
}
func (c counting) NewRawWriter(w io.Writer) wire.Writer { return c.p.NewRawWriter(w) }

// The shortcut is taken: on a long stream, a passthrough scans the events that are more than a text
// delta and a few of the others, not each (a patch applied in the wrong order would make every event miss,
// silently).
func TestFastPathIsTaken(t *testing.T) {
	for _, d := range chats(t) {
		p, ok := d.c.(wire.Patcher)
		if !ok || len(d.chatDialect.streams) == 0 {
			continue
		}
		scans := 0
		a := apis.Unregistered[neutral.Request, neutral.Response, neutral.Event](counting{d.c.(wire.Codec), p, &scans})
		stream := lengthen(t, p, streamBytes(t, d.chatDialect.streams[0]), 2000)
		_, facts, _, err := rawRead(a, stream, nil, apis.FullScan())
		if err != nil {
			t.Fatal(err)
		}
		deltas := 0 // events of one text delta and nothing else
		for _, f := range facts {
			if f.Texts == 1 && !f.Usage && f.Error == nil && !f.Terminal && !f.Complete && !f.Heartbeat {
				deltas++
			}
		}
		if deltas < 100 {
			continue // a sample too short to lengthen
		}
		for pname, pt := range map[string]*patch.Patch{"none": nil, "model": benchPatch} {
			scans = 0
			if _, _, _, err := rawRead(a, stream, pt); err != nil {
				t.Fatal(err)
			}
			if others := len(facts) - deltas; scans > others+deltas/10 {
				t.Errorf("%s, patch %s: %d events scanned of %d, %d of them text deltas", d.name, pname, scans, len(facts), deltas)
			}
		}
	}
}

// A passthrough's usage (read by the scan, without the members a decoder keeps for writing usage back)
// counts what the decoded stream's usage counts, for every sample and every stream the matrix writes; the
// raw usage of the last event that carried usage (Facts.RawUsage) is the decoded usage's Raw, byte for
// byte.
func TestRawUsageCountsAsDecoded(t *testing.T) {
	cs := chats(t)
	check := func(a *dialect.Chat, c chat, what string, stream []byte) {
		t.Helper()
		_, facts, raw, err := rawRead(a, stream, nil)
		if err != nil {
			return // the passthrough tests report it
		}
		es, err := events(c.streams.NewEventDecoder(bytes.NewReader(stream), wire.StreamContext{}))
		if err != nil {
			return
		}
		r, err := accumulate(es)
		if err != nil || r.Usage == nil {
			return
		}
		want := *r.Usage
		want.Extra, raw.Extra = nil, nil
		want.Raw = nil // the passthrough's is in its facts
		if !reflect.DeepEqual(raw, want) {
			t.Errorf("%s: passthrough usage %+v, decoded %+v", what, raw, want)
		}
		var last []byte
		for _, f := range facts {
			if f.Usage {
				last = f.RawUsage
			}
		}
		if !bytes.Equal(last, r.Usage.Raw) {
			t.Errorf("%s: passthrough raw usage %s, decoded %s", what, last, r.Usage.Raw)
		}
	}
	for _, d := range cs {
		if _, ok := d.c.(wire.Patcher); !ok || d.streams == nil {
			continue
		}
		a := chatAPI(t, d.name)
		for _, s := range d.chatDialect.streams {
			check(a, d, d.name+" "+s.file, streamBytes(t, s))
		}
	}
}
