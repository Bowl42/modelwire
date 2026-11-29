package crosstest

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	rtdebug "runtime/debug"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/internal/apis"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// WithSkipBadEvents: an event that cannot be scanned or patched is reported, and dropped (and counted) or
// forwarded as it came as the report says; the stream reads on, and what it forwards, its facts and its
// usage are those of the stream without the event. Without the option an event whose data is not the
// dialect's JSON is forwarded as it came with Facts.Malformed, and any other bad event ends the stream.

// insertEvents puts raw wire events (each a whole frame) into an SSE stream after its event at index i.
func insertEvents(stream []byte, i int, events ...string) []byte {
	parts := bytes.SplitAfter(stream, []byte("\n\n"))
	var out []byte
	for j, p := range parts {
		out = append(out, p...)
		if j == i {
			for _, e := range events {
				out = append(out, e...)
			}
		}
	}
	return out
}

// skipRead reads a stream as rawRead does, dropping bad events (the report decides so); it returns what
// was forwarded, the facts, the usage and its status, the reports (each with the decision it was given)
// and the stream's count.
type skipResult struct {
	out     []byte
	facts   []dialect.Facts
	usage   neutral.Usage
	status  neutral.UsageStatus
	err     error
	reports []dialect.SkippedEvent
	skipped int
	reasons []error
}

func skipRead(a *dialect.Chat, stream []byte, p *patch.Patch, opts ...dialect.ReadOption) skipResult {
	return decideRead(a, stream, p, false, opts...)
}

// decideRead is skipRead whose report forwards (forward) or drops every bad event.
func decideRead(a *dialect.Chat, stream []byte, p *patch.Patch, forward bool, opts ...dialect.ReadOption) skipResult {
	var r skipResult
	report := func(e *dialect.SkippedEvent) {
		kept := *e
		kept.Event.Data, kept.Event.Frame = bytes.Clone(e.Event.Data), bytes.Clone(e.Event.Frame) // valid during the call
		r.reports = append(r.reports, kept)
		e.Forward = forward
	}
	raw := a.ReadRaw(upstream(stream), append(opts, dialect.WithPatch(p), dialect.WithSkipBadEvents(report))...)
	defer raw.Close()
	var out bytes.Buffer
	w := a.NewRawWriter(&out)
	for raw.Next() {
		f := raw.Facts()
		kept := *f
		kept.Model, kept.RawUsage, kept.StopDetail = bytes.Clone(f.Model), bytes.Clone(f.RawUsage), bytes.Clone(f.StopDetail)
		r.facts = append(r.facts, kept)
		if f.FinalUsage {
			if err := raw.AddUsage(charge); err != nil {
				r.err = err
				return r
			}
		}
		if err := w.Write(raw.Event()); err != nil {
			r.err = err
			return r
		}
	}
	r.out, r.usage, r.status, r.err = out.Bytes(), raw.Usage(), raw.UsageStatus(), raw.Err()
	r.skipped, r.reasons = raw.Skipped()
	return r
}

// sameFacts compares the facts of two reads, event by event.
func sameFacts(t *testing.T, what string, got, want []dialect.Facts) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d events, want %d", what, len(got), len(want))
	}
	for i := range got {
		g, w := got[i], want[i]
		if !bytes.Equal(g.Model, w.Model) || !bytes.Equal(g.RawUsage, w.RawUsage) || g.Usage != w.Usage ||
			g.FinalUsage != w.FinalUsage || g.Terminal != w.Terminal || g.Visible != w.Visible ||
			g.Answer != w.Answer || g.Content != w.Content || (g.Error == nil) != (w.Error == nil) {
			t.Errorf("%s: event %d: facts %+v, want %+v", what, i, g, w)
		}
	}
}

func TestSkipBadEvents(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	clean := read(t, td("anthropic", "stream.sse"))
	standard := patch.New(patch.Standard())
	bad := []struct {
		what, event string
		standard    bool // fails only under a patch that walks the whole event
	}{
		// cut JSON: the scan fails
		{"a cut text delta", "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"lost\n\n", false},
		// final usage the scan reads, in an event whose patch then fails: neither the usage nor its
		// finality may count
		{"a message_delta with usage, broken after it", "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":500},\"delta\":{\"stop_reason\":\"end_turn\"},}\n\n", true},
		// the terminal event, broken: the stream reads on to the real one
		{"a broken message_stop", "event: message_stop\ndata: {\"type\":\"message_stop\",}\n\n", true},
	}
	for _, p := range []*patch.Patch{nil, benchPatch, standard} {
		want, wantFacts, wantUsage, err := rawRead(a, clean, p)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bad {
			if b.standard && p != standard {
				continue
			}
			stream := insertEvents(clean, 8, b.event)
			// the default: data that is not JSON is forwarded flagged where the patch changes nothing in it
			// (no patch; a patch of the model and the usage, which a text delta has none of), dropped where
			// the patch cannot be applied to it (Standard walks the whole event); the stream as it was
			dropped := p == standard
			out, facts, usage, err := rawRead(a, stream, p)
			switch {
			case dropped && (err != nil || !bytes.Equal(out, want) || len(facts) != len(wantFacts) || !reflect.DeepEqual(usage, wantUsage)):
				t.Errorf("%s (patch %v): without the option, not dropped: %v, %d events", b.what, p != nil, err, len(facts))
			case !dropped && (err != nil || !bytes.Contains(out, []byte(b.event)) || len(facts) != len(wantFacts)+1 || !facts[9].Malformed ||
				facts[9].Visible || facts[9].Usage || !reflect.DeepEqual(usage, wantUsage)):
				t.Errorf("%s (patch %v): without the option: %v, %d events", b.what, p != nil, err, len(facts))
			case !dropped:
				sameFacts(t, b.what, append(facts[:9:9], facts[10:]...), wantFacts)
			}
			r := skipRead(a, stream, p)
			if r.err != nil {
				t.Fatalf("%s: %v", b.what, r.err)
			}
			if !bytes.Equal(r.out, want) {
				t.Errorf("%s: forwarded\n%s\nwant\n%s", b.what, r.out, want)
			}
			sameFacts(t, b.what, r.facts, wantFacts)
			if !reflect.DeepEqual(r.usage, wantUsage) || r.status != neutral.UsageReported {
				t.Errorf("%s: usage %+v (%v), want %+v", b.what, r.usage, r.status, wantUsage)
			}
			if r.skipped != 1 || len(r.reasons) != 1 || len(r.reports) != 1 {
				t.Fatalf("%s: skipped %d, reasons %v, reports %d", b.what, r.skipped, r.reasons, len(r.reports))
			}
			rep := r.reports[0]
			if rep.Index != 9 || rep.Err == nil || rep.Err != r.reasons[0] || !strings.Contains(b.event, string(rep.Event.Data)) ||
				!strings.Contains(rep.Err.Error(), "anthropic.messages") || !errors.Is(rep.Err, dialect.ErrMalformedEvent) || rep.Forward == dropped {
				t.Errorf("%s: reported %d %q (%v), forward %v", b.what, rep.Index, rep.Event.Data, rep.Err, rep.Forward)
			}
			// a report that forwards it has it forwarded as it came (the patch cannot be applied), flagged,
			// and counts nothing
			fw := decideRead(a, stream, p, true)
			if fw.err != nil || fw.skipped != 0 || len(fw.facts) != len(wantFacts)+1 || !fw.facts[9].Malformed || !bytes.Contains(fw.out, []byte(b.event)) {
				t.Errorf("%s: forwarded by the report: %v, %d skipped, %d events", b.what, fw.err, fw.skipped, len(fw.facts))
			}
		}
	}
	// an event the dialect's JSON reading takes, whose usage is not the dialect's: its usage is unreadable
	// (Facts.UsageErr), the event whole, forwarded, with or without the option; nothing is dropped
	wrong := "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":[1]}\n\n"
	stream := insertEvents(clean, 8, wrong)
	for _, opts := range [][]dialect.ReadOption{nil, {dialect.WithSkipBadEvents(nil)}} {
		raw := a.ReadRaw(upstream(stream), opts...)
		unreadable := 0
		for raw.Next() {
			if f := raw.Facts(); f.UsageErr != nil && !f.Usage && f.FinalUsage {
				unreadable++
			}
		}
		if n, _ := raw.Skipped(); raw.Err() != nil || n != 0 || unreadable != 1 || raw.UsageErr() == nil ||
			raw.UsageStatus() != neutral.UsageUnreadable {
			t.Errorf("a usage of the wrong type (%d options): %v, %d skipped, %d unreadable, status %s", len(opts), raw.Err(), n, unreadable, raw.UsageStatus())
		}
		raw.Close()
	}

	// a nil report: malformed events are forwarded, not counted; events whose usage is unreadable are
	// forwarded whole
	stream = clean
	for range 10 {
		stream = insertEvents(stream, 8, bad[0].event, wrong)
	}
	raw := a.ReadRaw(upstream(stream), dialect.WithSkipBadEvents(nil))
	malformed, unreadable := 0, 0
	for raw.Next() {
		if raw.Facts().Malformed {
			malformed++
		}
		if raw.Facts().UsageErr != nil {
			unreadable++
		}
	}
	if n, reasons := raw.Skipped(); raw.Err() != nil || n != 0 || len(reasons) != 0 || malformed != 10 || unreadable != 10 {
		t.Errorf("skipped %d, %d reasons, %d malformed, %d unreadable, %v", n, len(reasons), malformed, unreadable, raw.Err())
	}
}

// Data that is not the dialect's JSON, in every dialect whose events are data lines, under a patch that
// deletes the upstream's cost at an event's top level: forwarded patched where the patch applies (the
// cost deleted), as it came where the patch changes nothing (text), and dropped and counted where the
// patch cannot be applied (JSON cut short: the cost is never forwarded); with WithForwardMalformed as it
// came, unpatched; with a report, as the report decides. Every forwarded one has Facts.Malformed and no
// other fact, and the events around it are as without it.
func TestMalformedEvents(t *testing.T) {
	strip := patch.New(patch.Model("served-as"), patch.Delete(patch.Event, "cost"))
	cases := []struct {
		line    string
		dropped bool   // the patch cannot be applied
		want    string // what is forwarded of it, where it is
	}{
		{"hello world", false, "hello world"},
		{"<html><body><h1>502 Bad Gateway</h1></body></html>", false, "<html><body><h1>502 Bad Gateway</h1></body></html>"},
		{`{"cost":"0.42","note":"x"} and more`, false, `{"note":"x"} and more`},
		{`{"type":"message_delta","cost":"0.42","delta":{`, true, ""},
		{`{"type":"content_block_delta","cost":"0.42","index":0,"delta":{"type":"text_delta","text":"cut`, true, ""},
	}
	n := 0
	for _, d := range chats(t) {
		if len(d.chatDialect.streams) == 0 {
			continue
		}
		p := d.c.(wire.Patcher)
		var probe bytes.Buffer
		if err := p.NewRawWriter(&probe).Write(wire.RawEvent{Data: []byte("x")}); err != nil || !bytes.HasPrefix(probe.Bytes(), []byte("data:")) {
			continue // a framing whose events are not data lines (AWS event stream, a JSON array)
		}
		n++
		a := chatAPI(t, d.name)
		clean := streamBytes(t, d.chatDialect.streams[0])
		want, wantFacts, _, err := rawRead(a, clean, strip)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cases {
			var b bytes.Buffer
			if err := p.NewRawWriter(&b).Write(wire.RawEvent{Data: []byte(c.line)}); err != nil {
				t.Fatal(err)
			}
			stream := insertEvents(clean, 0, b.String())
			// the default
			raw := a.ReadRaw(upstream(stream), dialect.WithPatch(strip))
			out, facts, _, err := rawRead(a, stream, strip)
			for raw.Next() {
			}
			skipped, _ := raw.Skipped()
			_ = raw.Close()
			switch {
			case err != nil:
				t.Errorf("%s, %.24q: %v", d.name, c.line, err)
			case bytes.Contains(out, []byte(`"0.42"`)):
				t.Errorf("%s, %.24q: the cost was forwarded:\n%s", d.name, c.line, out)
			case c.dropped && (len(facts) != len(wantFacts) || skipped != 1 || !bytes.Equal(out, want)):
				t.Errorf("%s, %.24q: not dropped: %d events, %d skipped", d.name, c.line, len(facts), skipped)
			case !c.dropped && (len(facts) != len(wantFacts)+1 || !facts[1].Malformed || facts[1].Visible || facts[1].Usage ||
				!bytes.Contains(out, []byte(c.want)) || skipped != 0):
				t.Errorf("%s, %.24q: not forwarded patched: %d events (want %d), %d skipped", d.name, c.line, len(facts), len(wantFacts)+1, skipped)
			case !c.dropped:
				sameFacts(t, d.name, append(facts[:1:1], facts[2:]...), wantFacts)
			}
			// asked for: as it came
			out, facts, _, err = rawRead(a, stream, strip, dialect.WithForwardMalformed())
			if err != nil || len(facts) != len(wantFacts)+1 || !facts[1].Malformed || !bytes.Contains(out, []byte(c.line)) {
				t.Errorf("%s, %.24q, WithForwardMalformed: %v, %d events", d.name, c.line, err, len(facts))
			}
			// a report: told whether the stream would forward it, and dropping it
			r := skipRead(a, stream, strip)
			if r.err != nil || r.skipped != 1 || !bytes.Equal(r.out, want) || len(r.reports) != 1 ||
				!errors.Is(r.reports[0].Err, dialect.ErrMalformedEvent) || r.reports[0].Forward == c.dropped {
				t.Errorf("%s, %.24q, dropped by the report: %v, %d skipped", d.name, c.line, r.err, r.skipped)
			}
		}
	}
	if n < 6 {
		t.Fatalf("only %d dialects", n)
	}
}

// A dropped event in a long stream leaves the shapes the stream remembers as they were: the events after
// it, of the shape of the one dropped, are forwarded as the clean stream's are, with and without the
// shortcut.
func TestSkipKeepsShapes(t *testing.T) {
	// dialects whose scan refuses a delta cut inside its text (a Responses delta whose text does not end
	// is read as a delta of nothing)
	for _, name := range []string{"anthropic.messages", "openai.chat_completions", "google.generate_content"} {
		d := byName(t, name)
		a := chatAPI(t, name)
		clean := lengthen(t, d.c.(wire.Patcher), streamBytes(t, d.chatDialect.streams[0]), 300)
		evs := rawEventsOf(t, d.c.(wire.Patcher), clean)
		// a text-bearing event of the middle, cut: of a shape the stream remembers, and failing
		sc, err := a.NewEventScanner()
		if err != nil {
			t.Fatal(err)
		}
		at, from := len(evs)/2, 0
		for ; at < len(evs); at++ {
			if _, err := sc.Scan(dialect.RawEvent(evs[at])); err != nil {
				t.Fatal(err)
			}
			if spans := sc.Facts().TextSpans(); len(spans) > 0 {
				from = spans[0].Start
				break
			}
		}
		cut := evs[at]
		cut.Data = cut.Data[:from+1] // inside its text
		var b bytes.Buffer
		if err := d.c.(wire.Patcher).NewRawWriter(&b).Write(wire.RawEvent{Name: cut.Name, Data: cut.Data}); err != nil {
			t.Fatal(err)
		}
		stream := insertEvents(clean, at, b.String(), b.String())
		for _, p := range []*patch.Patch{nil, benchPatch} {
			for _, full := range []bool{false, true} {
				var opts []dialect.ReadOption
				if full {
					opts = append(opts, apis.FullScan())
				}
				want, wantFacts, wantUsage, err := rawRead(a, clean, p, opts...)
				if err != nil {
					t.Fatal(err)
				}
				r := skipRead(a, stream, p, opts...)
				if r.err != nil || r.skipped != 2 {
					t.Fatalf("%s: %v, %d skipped", name, r.err, r.skipped)
				}
				if !bytes.Equal(r.out, want) {
					t.Errorf("%s (patch %v, full scan %v): the stream forwarded differs from the clean one's", name, p != nil, full)
				}
				sameFacts(t, name, r.facts, wantFacts)
				if !reflect.DeepEqual(r.usage, wantUsage) {
					t.Errorf("%s: usage %+v, want %+v", name, r.usage, wantUsage)
				}
			}
		}
	}
}

// What a dialect's scanner keeps across a stream is as it was before a dropped event: a Gemini chunk with
// grounding queries the scan counts, dropped, adds none to the final usage's tool uses; a Responses item
// a dropped event announced is not announced.
func TestSkipKeepsScannerState(t *testing.T) {
	a := chatAPI(t, "google.generate_content")
	clean := read(t, td("google/generatecontent", "stream_grounding.sse"))
	// grounding the scan reads before the chunk's broken usage
	extra := `data: {"candidates": [{"content": {"parts": [{"text": "x"}],"role": "model"},"index": 0,` +
		`"groundingMetadata": {"webSearchQueries": ["a third query", "a fourth query"],"groundingChunks": [{"maps": {"uri": "u"}}]}}],` +
		`"usageMetadata": {"promptTokenCount": 12}` + "\n\n" // cut: no closing brace
	_, _, wantUsage, err := rawRead(a, clean, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := skipRead(a, insertEvents(clean, 0, extra), nil)
	if r.err != nil || r.skipped != 1 {
		t.Fatalf("%v, %d skipped (%v)", r.err, r.skipped, r.reasons)
	}
	if !reflect.DeepEqual(r.usage, wantUsage) || wantUsage.ToolUses == nil {
		t.Errorf("usage %+v, want %+v", r.usage, wantUsage)
	}

	ra := chatAPI(t, "openai.responses")
	rclean := read(t, td("openai/responses", "stream.sse"))
	// an item announced by an event that then fails, and an empty delta naming it: a heartbeat
	announce := "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":9," +
		"\"item\":{\"id\":\"msg_ghost\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]},\"sequence_number\":1,}\n\n"
	ping := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_ghost\"," +
		"\"output_index\":9,\"content_index\":0,\"delta\":\"\",\"sequence_number\":99}\n\n"
	// the scan announces the item; the patch, walking the event, fails
	rr := skipRead(ra, insertEvents(rclean, 2, announce, ping), patch.New(patch.Standard()))
	if rr.err != nil || rr.skipped != 1 {
		t.Fatalf("%v, %d skipped (%v)", rr.err, rr.skipped, rr.reasons)
	}
	found := false
	for _, f := range rr.facts {
		if f.Heartbeat {
			found = true
		}
	}
	if !found {
		t.Error("an empty delta of an item only a dropped event announced is not a heartbeat")
	}
}

// What is not one event's ends the stream with the option too: a read error, input cut inside an event,
// an event over WithMaxEvent, a binary framing out of sync.
func TestSkipTerminal(t *testing.T) {
	a := chatAPI(t, "anthropic.messages")
	clean := read(t, td("anthropic", "stream.sse"))
	skip := dialect.WithSkipBadEvents(nil)
	boom := errors.New("boom")
	raw := a.NewRawStream(io.MultiReader(bytes.NewReader(clean[:400]), iotest.ErrReader(boom)), skip)
	for raw.Next() {
	}
	if !errors.Is(raw.Err(), boom) {
		t.Errorf("a read error: %v", raw.Err())
	}
	raw = a.NewRawStream(bytes.NewReader(clean[:len(clean)-40]), skip)
	for raw.Next() {
	}
	if !errors.Is(raw.Err(), dialect.ErrTruncated) {
		t.Errorf("a cut stream: %v", raw.Err())
	}
	big := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"" +
		strings.Repeat("x", 8<<10) + "\"}}\n\n"
	raw = a.NewRawStream(bytes.NewReader(insertEvents(clean, 8, big)), skip, dialect.WithMaxEvent(4<<10))
	n := 0
	for raw.Next() {
		n++
	}
	if !errors.Is(raw.Err(), dialect.ErrEventTooLarge) || n != 9 {
		t.Errorf("an event over the bound: %v after %d events", raw.Err(), n)
	}
	if k, _ := raw.Skipped(); k != 0 {
		t.Errorf("%d skipped", k)
	}

	// Bedrock's binary frames: a frame whose checksum is wrong loses the sync
	d := byName(t, "bedrock.converse")
	ba := chatAPI(t, "bedrock.converse")
	stream := streamBytes(t, d.chatDialect.streams[0])
	broken := bytes.Clone(stream)
	broken[len(broken)/2] ^= 0xff
	raw = ba.NewRawStream(bytes.NewReader(broken), skip)
	for raw.Next() {
	}
	if raw.Err() == nil {
		t.Error("a corrupt binary frame did not end the stream")
	}
	if k, _ := raw.Skipped(); k != 0 {
		t.Errorf("a corrupt binary frame was skipped (%d)", k)
	}
}

// An event cut anywhere (an upstream's broken event) is scanned and patched without a panic: refused, or
// taken for what its bytes say, by every dialect, under every patch.
func TestCutEvents(t *testing.T) {
	patches := []*patch.Patch{nil, benchPatch, patch.New(patch.Standard(), patch.Delete(patch.Usage, "cost"))}
	for _, d := range chats(t) {
		for _, s := range d.chatDialect.streams {
			a := chatAPI(t, d.name)
			for _, ev := range rawEventsOf(t, d.c.(wire.Patcher), streamBytes(t, s)) {
				for n := range len(ev.Data) {
					for _, p := range patches {
						sc, err := a.NewEventScanner(dialect.WithPatch(p))
						if err != nil {
							t.Fatal(err)
						}
						func() {
							defer func() {
								if r := recover(); r != nil {
									t.Errorf("%s: %q cut at %d: %v\n%s", d.name, ev.Data, n, r, rtdebug.Stack())
								}
							}()
							_, _ = sc.Scan(dialect.RawEvent{Name: ev.Name, ID: ev.ID, Data: ev.Data[:n:n]})
						}()
					}
				}
			}
		}
	}
}

// A whole answer cut anywhere is scanned and patched without a panic.
func TestCutBodies(t *testing.T) {
	for _, d := range chats(t) {
		a := chatAPI(t, d.name)
		for _, f := range d.responses {
			body := read(t, f)
			for n := range len(body) {
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("%s: %s cut at %d: %v\n%s", d.name, f, n, r, rtdebug.Stack())
						}
					}()
					if r, err := a.ScanResponse(body[:n:n], dialect.WithPatch(benchPatch)); err == nil {
						_ = r.AddUsage(charge)
					}
				}()
			}
		}
	}
}

// A terminal event cut short (`{"type":"message_stop",`) is malformed, whatever the head the scan reads
// of it names: it is forwarded flagged and takes nothing (no end, no usage). Followed by the end of input
// the stream ends as one without that event does (cut short, unless an earlier event finished it);
// followed by the real terminal event it reads on and ends there, cleanly. In every dialect whose events
// are data lines.
func TestCutTerminalEvents(t *testing.T) {
	n := 0
	for _, d := range chats(t) {
		p, ok := d.c.(wire.Patcher)
		if !ok || len(d.chatDialect.streams) == 0 {
			continue
		}
		var probe bytes.Buffer
		if err := p.NewRawWriter(&probe).Write(wire.RawEvent{Data: []byte("x")}); err != nil || !bytes.HasPrefix(probe.Bytes(), []byte("data:")) {
			continue
		}
		a := chatAPI(t, d.name)
		clean := streamBytes(t, d.chatDialect.streams[0])
		evs := rawEventsOf(t, p, clean)
		last := evs[len(evs)-1]
		if len(last.Data) < 4 {
			continue
		}
		var cut, whole bytes.Buffer
		w := p.NewRawWriter(&cut)
		for _, ev := range evs[:len(evs)-1] {
			if err := w.Write(ev); err != nil {
				t.Fatal(err)
			}
		}
		headless := bytes.Clone(cut.Bytes())
		_, _, _, wantErr := rawRead(a, headless, nil)
		half := wire.RawEvent{Name: last.Name, Data: last.Data[:len(last.Data)/2]}
		if err := w.Write(half); err != nil {
			t.Fatal(err)
		}
		n++
		// cut, then the end of input
		_, facts, _, err := rawRead(a, cut.Bytes(), nil)
		if (err == nil) != (wantErr == nil) || len(facts) != len(evs) || !facts[len(evs)-1].Malformed || facts[len(evs)-1].Terminal {
			t.Errorf("%s: a cut terminal event then the end: %v (without it: %v), %d events", d.name, err, wantErr, len(facts))
		}
		// cut, then the real one
		whole.Write(cut.Bytes())
		if err := p.NewRawWriter(&whole).Write(last); err != nil {
			t.Fatal(err)
		}
		_, facts, _, err = rawRead(a, whole.Bytes(), nil)
		if err != nil || len(facts) != len(evs)+1 || !facts[len(evs)-1].Malformed || !facts[len(evs)].Terminal && !facts[len(evs)].Complete {
			t.Errorf("%s: a cut terminal event then the real one: %v, %d events", d.name, err, len(facts))
		}
	}
	if n < 6 {
		t.Fatalf("only %d dialects", n)
	}
	// Anthropic's message_stop and Responses' response.completed heads, named
	for _, x := range []struct{ dialect, head string }{
		{"anthropic.messages", "event: message_stop\ndata: {\"type\":\"message_stop\",\n\n"},
		{"openai.responses", "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\"\n\n"},
	} {
		a := chatAPI(t, x.dialect)
		raw := a.NewRawStream(strings.NewReader(x.head))
		if !raw.Next() || !raw.Facts().Malformed || raw.Facts().Terminal || raw.Next() || !errors.Is(raw.Err(), dialect.ErrTruncated) {
			t.Errorf("%s: a cut terminal event ended the stream (%v)", x.dialect, raw.Err())
		}
	}
}
