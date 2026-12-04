package dialect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/patchcore"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
	"github.com/Bowl42/modelwire/patch"
)

// Forwarding an answer in its own dialect: every event (or the whole body) is scanned once, from its
// bytes as they came, for what it is (Facts: content, usage, the model the upstream named, the error it
// reports, the end of the stream), and then patched (WithPatch). Facts are observations of the original
// bytes: a patch that renames the model or deletes the usage changes what is written, never what was
// observed. What to do with them (write, hold, drop, settle) is the caller's.

// releaser is implemented by readers that can give up their buffers.
type releaser interface{ Close() }

// EventScanner scans and patches the events of one stream whose framing the caller does itself (a
// gateway that spills large events, or reads a stream it stored): give it each wire event in order, as
// the dialect frames it (RawEvent Name and Data, and Frame where the event has its wire bytes). A
// RawStream is an EventScanner over the dialect's own framing of a reader.
//
// An event of the shape of one before it (the same bytes but for the text of its one text delta, as a
// stream's content events are) is not scanned again: it is what the event before was, and its patched
// bytes are that event's around its own text.
type EventScanner struct {
	name  string
	p     wire.Patcher
	rf    wire.Reframer // nil: a changed event loses its frame
	sc    eventScan
	ss    wire.StreamScanner // sc where the dialect's scanner keeps state across events (Unscan); else nil
	errs  eventErrors        // the API, reading its error events
	patch *patch.Patch

	cur      wire.RawEvent
	orig     wire.RawEvent // cur as it came, where the patch or AddUsage changed it (origSet; Original)
	facts    wire.Scan     // the current event's; its text spans where they are in cur
	usage    *neutral.Usage
	usageErr error                                       // the first usage the stream could not read (UsageErr)
	failed   *neutral.Error                              // the first error event's
	buf      scratch                                     // the buffer patched events are built in
	addBuf   scratch                                     // the buffer AddUsage builds in
	memo     *memo                                       // taken once the stream has had memoStart events
	spans    [wire.MaxTextSpans + 1 + maxHoles]wire.Span // the spans a patch moves: text, media, holes (PatchEvent takes them)
	events   int
	noMemo   bool // fullScan
	// rawMalformed: a malformed event is forwarded as it came, unpatched (WithForwardMalformed)
	rawMalformed bool
	answered     bool
	complete     bool
	ended        bool

	empty      bool // the patch changes nothing
	finalUsage bool // an event carried the final usage
	// usageAtEnd: the last event that carried usage said it is final if the stream ends cleanly
	// after it (wire.Scan.UsageAtEnd)
	usageAtEnd bool
	added      bool // AddUsage changed the current event
	origSet    bool // orig is set
	keys       bool // WithKeyFacts: Facts.KeysKnown, Escaped and UsageKey are read

	// waiting for the upstream (wait, resume): idle, between Idle and the next Scan; idleSince, when the
	// wait began; waited, that the last wait was long (over wire.Waited)
	idling    bool
	waited    bool
	idleSince time.Time
	// what the shapes reaper sees of the stream (reaper): its state while it holds shapes, the waits it
	// has begun holding them, and whether the reaper lists it
	ps     atomic.Int32
	parks  atomic.Uint32
	listed atomic.Bool
	// burst counts the events since the stream last waited for its upstream (forget): shapes are
	// remembered from the memoStart-th, where events come faster than they are read
	burst int32
}

// NewEventScanner starts scanning a stream whose events the caller frames (see EventScanner). Options:
// WithPatch. It fails with an error wrapping errors.ErrUnsupported where the dialect cannot forward its
// streams, and with the patch's own error.
func (a *API[Req, Resp, E]) NewEventScanner(opts ...ReadOption) (*EventScanner, error) {
	c := readOptions(opts)
	s := &EventScanner{}
	if err := a.initScanner(s, c); err != nil {
		return nil, err
	}
	return s, nil
}

func (a *API[Req, Resp, E]) initScanner(s *EventScanner, c readConfig) error {
	switch {
	case a.patcher == nil:
		return unsupported(a.info.name, "forwarding streams")
	case c.patch.Err() != nil:
		return c.patch.Err()
	}
	*s = EventScanner{name: a.info.name, p: a.patcher, rf: a.reframer, sc: a.patcher, errs: a,
		patch: c.patch, empty: patchcore.Of(c.patch).Empty(), noMemo: c.flags&readFullScan != 0, rawMalformed: c.flags&readRawMalformed != 0, keys: c.flags&readKeys != 0,
		buf: scratch{pool: c.pool}, addBuf: scratch{pool: c.pool}}
	if ss, ok := a.patcher.(wire.StreamScanners); ok {
		s.ss = ss.NewStreamScanner()
		s.sc = s.ss
	}
	return nil
}

// eventScan scans one event (wire.Patcher.ScanEvent, wire.StreamScanner.ScanEvent).
type eventScan interface {
	ScanEvent(ev wire.RawEvent, usage *neutral.Usage, sc *wire.Scan) error
}

// eventErrors reads error events (every API; an interface, so that keeping one allocates nothing).
type eventErrors interface {
	eventError(ev wire.RawEvent) *neutral.Error
}

// eventError reads the error an error event reports, from its bytes as they came, as the dialect's own
// stream reading reads it (ReadStream's error event), else as its error body; its Raw is a copy of the
// event's data.
func (a *API[Req, Resp, E]) eventError(ev wire.RawEvent) *neutral.Error {
	e := a.readEventError(ev)
	e.Raw, e.RawTruncated = slices.Clone(ev.Data), false
	return e
}

func (a *API[Req, Resp, E]) readEventError(ev wire.RawEvent) *neutral.Error {
	if a.streams != nil {
		var b bytes.Buffer
		if ev.Frame != nil {
			b.Write(ev.Frame)
		} else {
			_ = a.patcher.NewRawWriter(&b).Write(ev)
		}
		// the event was read under the stream's bound: decoding it again bounds it no more
		dec := a.streams.NewEventDecoder(&b, wire.StreamContext{}.Unbounded())
		for range 8 { // an error event decodes to its error, at most after an event or two it opens
			e, err := dec.Next()
			if err != nil {
				break
			}
			if ne := eventError(&e); ne != nil {
				return ne
			}
		}
	}
	if e := a.codec.DecodeError(&wire.Response{Headers: http.Header{}, Body: ev.Data}); e != nil {
		return e
	}
	return &neutral.Error{Kind: neutral.ErrOther, Message: "the stream reported an error", Origin: a.info.name}
}

// Scan scans one event, as the caller framed it (its Name and Data, and its Frame where it has its wire
// bytes), and returns the event as it is to be written: the scanner's own, patched, which AddUsage changes
// in place; valid until the next call. ev's bytes are not written to and must stay as they are until
// then (Facts().Model is read from them). Facts then tells what it is.
//
// An event that is not one its dialect sends (data that is not the dialect's JSON) is returned as it
// came, unpatched, with Facts().Malformed set and no other fact, the scanner as it was before it. Any
// other error scanning or patching the event leaves the scanner as it was before the call (the stream's
// usage, its facts, the shapes it remembers, what the dialect's scanner keeps across events), with no
// current event: a caller that drops the event goes on with the next one (WithSkipBadEvents).
func (s *EventScanner) Scan(ev RawEvent) (*RawEvent, error) {
	if s.idling {
		s.resume()
	}
	w := (*wire.RawEvent)(&ev) // scanned and patched in place, in the argument's room
	if err := s.next(w); err != nil {
		return s.scanFailed(*w, err)
	}
	return s.Event(), nil
}

// scanFailed is Scan's end for an event that failed: a malformed one forwarded where it can be, else the
// error.
//
//go:noinline
func (s *EventScanner) scanFailed(ev wire.RawEvent, err error) (*RawEvent, error) {
	if !errors.Is(err, ErrMalformedEvent) || !s.forwardMalformed(ev, s.rawMalformed) {
		return nil, err
	}
	return s.Event(), nil
}

// next scans and patches an event, making it the current one; an event that fails leaves the scanner as
// it was before it, with no current event. The error of an event that is not its dialect's JSON wraps
// ErrMalformedEvent.
func (s *EventScanner) next(ev *wire.RawEvent) error {
	s.added = false
	s.events++
	s.burst++
	if err := s.take(ev); err != nil {
		return s.undo(err)
	}
	return nil
}

// undo leaves the scanner as it was before an event that failed, with no current event, and returns
// its error, wrapping ErrMalformedEvent where the event is not its dialect's JSON. Kept out of next's
// frame, as every error path of the scan is: the stack a scan needs is its success path's.
//
//go:noinline
func (s *EventScanner) undo(err error) error {
	s.events--
	s.burst--
	s.clearCurrent()
	if s.ss != nil {
		s.ss.Unscan()
	}
	if malformed(err) && !errors.Is(err, ErrMalformedEvent) {
		err = fmt.Errorf("%w: %w", ErrMalformedEvent, err)
	}
	return err
}

// clearCurrent forgets the current event and its facts, in place.
func (s *EventScanner) clearCurrent() {
	s.cur, s.orig, s.origSet = wire.RawEvent{}, wire.RawEvent{}, false
	s.facts = wire.Scan{}
}

// jsonShaped reports whether data opens and closes as a JSON object or array does: what is not (a line
// of text, an HTML page, JSON cut short) is no event of a JSON dialect. Two bytes are read (and the white
// space around them), so that every event is checked at no cost: a scan reads only the members it needs,
// and would take a cut event's head ({"type":"message_stop",) for the event.
func jsonShaped(d []byte) bool {
	i, j := jsonscan.SkipSpace(d, 0), len(d)
	for j > i && (d[j-1] == ' ' || d[j-1] == '\t' || d[j-1] == '\r' || d[j-1] == '\n') {
		j--
	}
	return j-i >= 2 && (d[i] == '{' && d[j-1] == '}' || d[i] == '[' && d[j-1] == ']')
}

// commits reports whether a scanned event says what the stream commits to: usage (read or not), an error,
// its end or why it stopped, or anything the dialect's scanner keeps for the events after it (Stateful: a
// Gemini call that makes the stop one for tool results). Such an event is read whole by JSON's grammar
// (oneValue), a few in a stream; one that carries content only (a tool call's start among it) is taken
// by the value the scan read, at no cost, and changes nothing of the stream but its own content.
func commits(sc *wire.Scan) bool {
	return sc.Usage != nil || sc.UsageErr != nil || sc.UsageAt.End > 0 || sc.Failed || sc.Terminal || sc.Complete ||
		sc.Stop != "" || sc.Stateful
}

// oneValue reports whether an event's data is one JSON value (jsonscan.OneValue), or the sentinel that
// ends a Chat Completions-shaped stream ([DONE]), which is none.
//
//go:noinline
func oneValue(d []byte) bool {
	return len(d) < 16 && string(bytes.TrimSpace(d)) == "[DONE]" || jsonscan.OneValue(d)
}

// malformed reports whether an error scanning or patching an event says its data is not the JSON its
// dialect writes: a scanner said so, or reading its JSON failed.
func malformed(err error) bool {
	var se *json.SyntaxError
	return errors.Is(err, ErrMalformedEvent) || errors.Is(err, jsonscan.ErrSyntax) || errors.As(err, &se)
}

// forwardMalformed makes an event that is not its dialect's JSON the current one, with Facts.Malformed and
// no other fact, the stream as it was before it: patched (the patch's deletions and renames hold for it
// too), or as it came where the patch changes nothing or unpatched is asked for; false, and nothing is
// current, where the patch cannot be applied to it (it is then dropped).
func (s *EventScanner) forwardMalformed(ev wire.RawEvent, unpatched bool) bool {
	orig := ev
	if !s.empty && !unpatched {
		if _, err := s.patchEvent(&ev, s.patch, nil, nil, &s.buf); err != nil {
			return false
		}
	}
	s.clearCurrent()
	s.cur, s.orig, s.origSet = ev, orig, true
	s.facts.Malformed = true
	return true
}

// patches reports whether the stream's patch applies to an event (a malformed one, which forwardMalformed
// then forwards patched).
func (s *EventScanner) patches(ev wire.RawEvent) bool {
	_, err := s.patchEvent(&ev, s.patch, nil, nil, &s.buf)
	return err == nil
}

// take scans and patches an event; the stream's state changes only once it has succeeded.
func (s *EventScanner) take(ev *wire.RawEvent) error {
	if s.origSet {
		// the original is kept only where the patch changes the event (patchScanned, replay): the last
		// one's let go of, its bytes a build buffer's the stream gives back as it waits
		s.orig, s.origSet = wire.RawEvent{}, false
	}
	var sh *shape
	if s.memo != nil {
		sh = s.memo.match(ev, s.noMemo)
	}
	if sh != nil {
		s.replay(sh, ev)
	} else if err := s.scan(ev); err != nil {
		return err
	}
	if s.facts.Answer {
		s.facts.Answer, s.answered = !s.answered, true
	}
	s.cur = *ev
	if s.facts.Terminal {
		s.ended = true
	}
	return nil
}

// replay takes an event of a shape remembered: its facts the shape's, patched as the shape's event was
// around its own text.
//
//go:noinline
func (s *EventScanner) replay(sh *shape, ev *wire.RawEvent) {
	sh.facts.into(&s.facts)
	if s.keys {
		s.facts.KeysKnown, s.facts.Escaped, s.facts.UsageKey = sh.keys(ev.Data)
	}
	s.facts.Usage, s.facts.Error = nil, nil
	s.facts.Model, s.facts.StopDetail = sh.model(), sh.stopDetail()
	s.complete = s.complete || sh.facts.complete
	out := sh.apply(s, *ev, &s.facts.Facts)
	if !sameBytes(out.Data, ev.Data) || !sameBytes(out.Frame, ev.Frame) {
		s.orig, s.origSet = *ev, true
	}
	*ev = out
	// what is seen depends on the event's own text (a patch never changes it)
	s.facts.Visible = s.facts.Shows || s.facts.Texts > 0 && visibleSpans(ev.Data, s.facts.Text[:1], nil)
	s.facts.NameOnly = s.facts.ToolCall && !s.facts.Visible
	s.facts.Visible = s.facts.Visible || s.facts.ToolCall
}

// scan scans an event in full, reads its facts from its bytes as they came, then patches it, and
// remembers its shape when the next events may share it. The dialect's scan (observe) and the patch
// (patchScanned) run one after the other from this small frame, so that the stack a scan needs is the
// deeper of the two, not their sum.
func (s *EventScanner) scan(ev *wire.RawEvent) error {
	usage, err := s.observe(ev)
	if err != nil {
		return err
	}
	return s.patchScanned(ev, usage)
}

// observe has the dialect scan an event, and reads its facts from its bytes as they came: the usage it
// carries is returned, for commit.
//
//go:noinline
func (s *EventScanner) observe(ev *wire.RawEvent) (*neutral.Usage, error) {
	sc := &s.facts
	*sc = wire.Scan{}
	if err := s.sc.ScanEvent(*ev, s.usage, sc); err != nil {
		return nil, s.failedScan(err)
	}
	if !ev.Comment && sc.MediaEncoding != "raw" && (!jsonShaped(ev.Data) || commits(sc) && !oneValue(ev.Data)) {
		// data that is no JSON (a line of text, an HTML page, JSON cut short, even where what the scan
		// found in its head names an end), or, for an event that says what the stream commits to (its
		// usage, an error, its end), more than one value (two objects run together, whose first the
		// scan read): nothing of it is taken, its usage least of all. A comment and a raw byte stream's
		// chunk are no JSON by their framing; a sentinel ([DONE]) is shaped as one.
		return nil, s.notJSON(ev.Data)
	}
	if s.keys && !ev.Comment && sc.MediaEncoding != "raw" {
		sc.KeysKnown = true
		sc.Escaped, sc.UsageKey = rawKeys(ev.Data)
	}
	usage := sc.Usage
	sc.Visible = sc.Shows || sc.Media.End > sc.Media.Start || visibleSpans(ev.Data, sc.Text[:sc.Texts], sc.MoreText)
	sc.NameOnly = sc.ToolCall && !sc.Visible
	sc.Visible = sc.Visible || sc.ToolCall
	sc.Facts.Usage = sc.Usage != nil
	if sc.UsageErr != nil {
		sc.Facts.Usage, usage = false, nil // the object unread: the event's other facts are whole
	}
	if !sc.Facts.Usage {
		sc.UsageCountErr = nil
	}
	carries := sc.Facts.Usage || sc.UsageErr != nil
	sc.FinalUsage = sc.FinalUsage && carries
	sc.UsageAtEnd = sc.UsageAtEnd && carries
	sc.Usage = nil
	sc.Model, sc.StopDetail = nil, nil
	if m := sc.ModelAt; m.End > m.Start && m.End <= len(ev.Data) {
		sc.Model = ev.Data[m.Start:m.End:m.End] // the event's bytes as they came
	}
	if m := sc.StopAt; m.End > m.Start && m.End <= len(ev.Data) {
		sc.StopDetail = ev.Data[m.Start:m.End:m.End]
	}
	if u := sc.UsageAt; carries && u.End > u.Start && u.End <= len(ev.Data) {
		sc.RawUsage = ev.Data[u.Start:u.End:u.End]
	}
	return usage, nil
}

// patchScanned patches an event observed, commits what it says of the stream, and remembers its shape
// where the next events may share it: its holes (text, noise, numbers), moved by the patch with the
// text. Its parts are functions of their own, so that the patch's walk stacks on a small frame.
//
//go:noinline
func (s *EventScanner) patchScanned(ev *wire.RawEvent, usage *neutral.Usage) error {
	keep, nh := s.holesOf(ev)
	if s.empty {
		s.unpatchedKept(ev, usage, keep, nh)
		return nil
	}
	raw := *ev // as it came, for commit and the shape
	spans := s.patchSpans(nh)
	dep, err := s.patchEvent(ev, s.patch, spans, nil, &s.buf)
	if err != nil {
		return s.failedPatch(err)
	}
	if !sameBytes(ev.Data, raw.Data) || !sameBytes(ev.Frame, raw.Frame) {
		s.orig, s.origSet = raw, true
	}
	s.patched(&raw, ev, usage, spans, keep && !dep, nh)
	return nil
}

// unpatchedKept commits an event a patch does not change, and remembers its shape (keep).
//
//go:noinline
func (s *EventScanner) unpatchedKept(ev *wire.RawEvent, usage *neutral.Usage, keep bool, nh int) {
	s.commit(ev, usage)
	if keep {
		s.remember(*ev, *ev, s.memo.holes[:nh], false)
	}
}

// holesOf tells whether an event's shape may be remembered, with its holes (in the memo it is
// remembered in) where it may.
//
//go:noinline
func (s *EventScanner) holesOf(ev *wire.RawEvent) (keep bool, nh int) {
	sc := &s.facts
	keep = !s.noMemo && s.burst >= memoStart && memorable(ev, sc) && (sc.Texts > 0 || s.memo == nil || s.memo.othersPay())
	if keep {
		if s.memo == nil {
			s.memo = takeMemo()
		}
		nh = findHoles(ev.Data, sc, &s.memo.holes)
	}
	return keep, nh
}

// patchSpans are the spans the patch moves: the text spans (Text, More), the media, then the nh holes.
//
//go:noinline
func (s *EventScanner) patchSpans(nh int) []wire.Span {
	sc := &s.facts
	spans := s.spans[:0]
	for _, x := range sc.Text[:sc.Texts] {
		spans = append(spans, x)
	}
	spans = append(spans, sc.MoreText...)
	if sc.Media.End > sc.Media.Start {
		spans = append(spans, sc.Media)
	}
	for i := range nh {
		h := &s.memo.holes[i]
		spans = append(spans, wire.Span{Start: int(h.start), End: int(h.end)})
	}
	return spans
}

// patched commits a patched event's usage and facts (raw as it came, ev patched), moves its spans to
// where the patch put them, and remembers its shape (keep).
//
//go:noinline
func (s *EventScanner) patched(raw, ev *wire.RawEvent, usage *neutral.Usage, spans []wire.Span, keep bool, nh int) {
	sc := &s.facts
	s.commit(raw, usage)
	nt := sc.Texts + len(sc.MoreText)
	copy(sc.Text[:sc.Texts], spans)
	copy(sc.MoreText, spans[sc.Texts:nt])
	if sc.Media.End > sc.Media.Start {
		sc.Media = spans[nt]
		nt++
	}
	if keep {
		holes := s.memo.holes[:nh]
		for i := range holes {
			holes[i].pstart, holes[i].pend = int32(spans[nt+i].Start), int32(spans[nt+i].End)
		}
		s.remember(*raw, *ev, holes, true)
	}
}

// failedScan is the error of a dialect's scan of an event.
//
//go:noinline
func (s *EventScanner) failedScan(err error) error {
	return fmt.Errorf("%s: scanning the stream: %w", s.name, err)
}

// notJSON is the error of an event whose data is no JSON.
//
//go:noinline
func (s *EventScanner) notJSON(d []byte) error {
	return fmt.Errorf("%s: scanning the stream: %w: %.64q", s.name, ErrMalformedEvent, d)
}

// failedPatch is the error of a patch of an event.
//
//go:noinline
func (s *EventScanner) failedPatch(err error) error {
	return fmt.Errorf("%s: patching the stream: %w", s.name, err)
}

// commit takes what a scanned event (as it came) says of the stream, once it is scanned and patched:
// its usage (the stream's so far), its finish and its error.
func (s *EventScanner) commit(ev *wire.RawEvent, usage *neutral.Usage) {
	sc := &s.facts
	if usage != nil {
		// the event's usage is the stream's so far, as its dialect states it (ScanEvent)
		s.usage = usage
		own(s.usage)
	}
	s.complete = s.complete || sc.Complete
	s.finalUsage = s.finalUsage || sc.FinalUsage
	if sc.Facts.Usage || sc.UsageErr != nil {
		s.usageAtEnd = sc.UsageAtEnd && !sc.FinalUsage
	}
	if sc.UsageErr != nil && s.usageErr == nil {
		s.usageErr = sc.UsageErr
	}
	if sc.Failed {
		sc.Error = s.errs.eventError(*ev)
		if s.failed == nil {
			s.failed = sc.Error
		}
	}
}

// own copies what a stream's usage holds of its events' bytes (Raw, the members kept in Extra) into one
// buffer of its own: the usage outlives the event, whose bytes are in a buffer the stream gives back.
func own(u *neutral.Usage) {
	n := len(u.Raw)
	for _, m := range u.Extra {
		for _, v := range m {
			n += len(v)
		}
	}
	if n == 0 {
		return
	}
	b := make([]byte, 0, n)
	keep := func(v []byte) []byte {
		at := len(b)
		b = append(b, v...)
		return b[at:len(b):len(b)]
	}
	if u.Raw != nil {
		u.Raw = keep(u.Raw)
	}
	for _, m := range u.Extra {
		for k, v := range m {
			m[k] = keep(v)
		}
	}
}

// visibleSpans reports whether the text of any span of d is seen (wire.VisibleText).
func visibleSpans(d []byte, spans, more []wire.Span) bool {
	for _, x := range spans {
		if wire.VisibleText(d[x.Start:x.End]) {
			return true
		}
	}
	for _, x := range more {
		if wire.VisibleText(d[x.Start:x.End]) {
			return true
		}
	}
	return false
}

// remember keeps the shape of the event scanned last.
func (s *EventScanner) remember(raw, ev wire.RawEvent, holes []hole, patched bool) {
	if s.memo == nil {
		s.memo = takeMemo()
	}
	s.memo.keep(raw, ev, holes, &s.facts, !patched)
}

// patchEvent applies the patch (and members to add) to an event, in place: its data is patched into buf
// after the part of its frame before the data, and the frame is completed after it, so that the event is
// built in one copy; an event whose frame does not carry its data as it is (a base64 chunk) loses its
// frame, for the writer to frame it again. The spans (of the data) move with it. An event the patch does
// not change is left as it is. dep reports whether the change depends on the event's text.
func (s *EventScanner) patchEvent(ev *wire.RawEvent, p *patch.Patch, spans []wire.Span, add []patch.Member, buf *scratch) (dep bool, err error) {
	off, inFrame := s.dataOffset(*ev)
	if !inFrame {
		off = 0
	}
	b := buf.b
	if cap(b) < off+len(ev.Data) {
		b = buf.room(max(off+2*len(ev.Data), 1024))
	}
	// the patched data goes after room for the frame's part before it, which is copied there only when
	// the patch changes the event
	pt, err := s.p.PatchEvent(b[off:off], *ev, p, add, spans)
	if err != nil || pt.Data == nil {
		return pt.TextDependent, err
	}
	s.framePatched(ev, b, off, inFrame, pt.Data, buf)
	return pt.TextDependent, nil
}

// framePatched makes ev the event of the patched data, built at b[off:] (or past it), with its frame.
//
//go:noinline
func (s *EventScanner) framePatched(ev *wire.RawEvent, b []byte, off int, inFrame bool, data []byte, buf *scratch) {
	var out []byte
	if inPlace(b, off, data) {
		out = b[:off+len(data)]
	} else {
		// the data outgrew the buffer (the patch appended past its room, into an array of its own): the
		// frame's part and the data in a new one, which the scratch keeps in place of the one lent
		out = make([]byte, off, off+2*len(data))
		out = append(out, data...)
	}
	copy(out[:off], ev.Frame[:off])
	n := len(out)
	if inFrame {
		out = s.rf.Reframe(out, *ev)
		// capacities as a reader's: Data's offset in Frame is cap(Frame)-cap(Data) (dataOffset)
		l := len(out)
		ev.Frame, ev.Data = out[:l:l], out[off:n:l]
	} else {
		ev.Frame, ev.Data = nil, out
	}
	buf.keep(out)
}

// inPlace reports whether data was built at b[off:]: it starts there, and fits b's capacity.
func inPlace(b []byte, off int, data []byte) bool {
	if len(data) == 0 {
		return off <= cap(b)
	}
	return off < cap(b) && off+len(data) <= cap(b) && &data[0] == &b[:off+1][off]
}

// dataOffset is where an event's Data begins in its Frame, when it is a subslice of it and the dialect
// can complete a frame whose data changed: found by the slices' capacities and addresses, never by
// searching (a comment line may hold the same bytes).
func (s *EventScanner) dataOffset(ev wire.RawEvent) (int, bool) {
	if s.rf == nil || ev.Frame == nil || cap(ev.Data) == 0 {
		return 0, false
	}
	off := cap(ev.Frame) - cap(ev.Data)
	if off < 0 || off+len(ev.Data) > len(ev.Frame) || &ev.Frame[:off+1][off] != &ev.Data[:1][0] {
		return 0, false
	}
	return off, true
}

// Facts is what the current event is, observed on its bytes as they came; valid until the next event
// (a caller that keeps them copies them, and the bytes Model holds).
func (s *EventScanner) Facts() *Facts { return &s.facts.Facts }

// Event is the current event, patched; valid until the next event is scanned.
func (s *EventScanner) Event() *RawEvent { return (*RawEvent)(&s.cur) }

// Original is the current event as it came, before the patch (WithPatch) and AddUsage changed it: its
// name, data and frame as the reader framed them (Scan's argument), valid until the next event; the
// same bytes as Event where nothing patched it. What the stream decides of an event from its own bytes
// (its size, a duplicate, an estimate where the upstream states no usage) is decided on it, whatever a
// patch does. Zero where there is no current event.
//
// Where the patch left the event as it came, it is the current event itself (Event's): asked for before
// AddUsage, it shows the usage added after it (ask again after AddUsage for the event as it came), and a
// change the caller makes to Event's fields in place (a frame swapped while it is written) is Original's
// too while it lasts.
func (s *EventScanner) Original() *RawEvent {
	if s.origSet {
		return (*RawEvent)(&s.orig)
	}
	return (*RawEvent)(&s.cur)
}

// sameBytes reports whether a and b are the same slice: the same array, from the same byte, as long.
func sameBytes(a, b []byte) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// AddUsage adds members to the usage object of the current event, which must carry the final usage
// (Facts().FinalUsage), splicing them into it in place; once per event. Facts asked for after it span the
// text where it is in the event as it is now.
func (s *EventScanner) AddUsage(members ...patch.Member) error {
	if !s.facts.FinalUsage {
		return errors.New("dialect: AddUsage: the event does not carry the final usage")
	}
	if s.added {
		return errors.New("dialect: AddUsage: called twice on one event")
	}
	f := &s.facts.Facts
	spans := append(append(s.spans[:0], f.Text[:f.Texts]...), f.MoreText...)
	media := f.Media.End > f.Media.Start
	if media {
		spans = append(spans, f.Media)
	}
	ev := s.cur
	if _, err := s.patchEvent(&ev, nil, spans, members, &s.addBuf); err != nil {
		return err
	}
	if !s.origSet {
		s.orig, s.origSet = s.cur, true // the event as it came, before the usage added
	}
	copy(f.Text[:f.Texts], spans)
	copy(f.MoreText, spans[f.Texts:f.Texts+len(f.MoreText)])
	if media {
		f.Media = spans[f.Texts+len(f.MoreText)]
	}
	s.cur, s.added = ev, true
	return nil
}

// Usage is the stream's usage so far, read from the events as they came: the last event's that carried
// usage, which holds the reports before it as the dialect combines them (a report restating the whole
// replaces the one before; Anthropic's message_delta is merged into message_start's), as the decoded
// stream's last usage event does. An event's usage object as it came is its Facts().RawUsage, valid
// until the next event.
func (s *EventScanner) Usage() neutral.Usage {
	if s.usage == nil {
		return neutral.Usage{}
	}
	return *s.usage
}

// UsageStatus says how complete Usage is: unreadable once an event carried usage the dialect could not
// read at all (UsageErr), whatever came after (what was read is then not the call's usage: the
// upstream's own objects, Facts().RawUsage, are the record); else partial while the usage has a count an
// event stated that the dialect could not read and no later event read again (UsageCountErr: it is left
// out of Usage, the other counts read); else
// reported once an event carried the final usage, or the stream ended cleanly (its terminal event came,
// or it may end here: Complete; no event reported an error) after an event whose usage its dialect
// takes as final at a clean end
// (Chat Completions' last usage, on a chunk whose choice is still open); partial when events carried
// usage but none the final one (the stream was cut, or its dialect reports usage only as it goes);
// unavailable when none did. A caller that estimates usage itself says so with neutral.UsageEstimated.
func (s *EventScanner) UsageStatus() neutral.UsageStatus {
	switch {
	case s.usageErr != nil:
		return neutral.UsageUnreadable
	case s.usage != nil && len(s.usage.Unread) > 0:
		return neutral.UsagePartial
	case s.finalUsage, s.usageAtEnd && s.Complete() && s.failed == nil:
		return neutral.UsageReported
	case s.usage != nil:
		return neutral.UsagePartial
	}
	return neutral.UsageUnavailable
}

// UsageErr is why the first usage the stream carried that the dialect could not read at all was
// unreadable (Facts().UsageErr of its event); nil while every usage was read.
func (s *EventScanner) UsageErr() error { return s.usageErr }

// UsageCountErr is why counts of the stream's usage are left out of it: counts an event stated that the
// dialect could not read and no later event read again (Usage().Unread names them; Facts().UsageCountErr
// is an event's own); nil where there are none.
func (s *EventScanner) UsageCountErr() error { return s.usage.UnreadErr() }

// Failed is the error the first error event of the stream reported (as Facts().Error had it), nil when
// none did.
func (s *EventScanner) Failed() *neutral.Error { return s.failed }

// Ended reports whether the stream has had its dialect's terminal event.
func (s *EventScanner) Ended() bool { return s.ended }

// Complete reports whether the stream may end here without having been cut short: its terminal event
// came, or (a dialect whose terminal marker is optional) a finish reason did.
func (s *EventScanner) Complete() bool { return s.ended || s.complete }

// Release gives back what the scanner holds (its build buffers, to the pool WithBufferPool gave or the
// library's; the shapes it remembers, to the library's), once the caller is done with the stream: the
// current event and its facts are not valid after, and the scanner is not used again. A scanner never
// released leaves them to the collector. It may follow Idle.
func (s *EventScanner) Release() { s.release() }

// Idle says the caller is about to wait for its upstream: the scanner gives back what it holds that a
// stream waiting needs not, as a RawStream does in Next before the read that may wait (wait): its build
// buffers, at once; and the shapes it remembers, at once where the wait before was long (events that come
// one at a time gain nothing from them), else to the shapes reaper, which takes them back if the wait
// lasts (two of its looks), and which the next Scan takes back from where it did not.
//
// Call it between events (or before the first), after the caller is done with the current event
// (written, its facts read, AddUsage done): Event and Facts are not valid after it, until the next Scan. Usage, UsageStatus,
// Failed, Ended and Complete stay as they were. The next Scan resumes the stream: it scans its event as
// it would have without Idle (the same event, the same facts, the same patched bytes), only finding again
// what was given back. Calling Idle again before the next Scan does nothing; Release after it gives back
// the rest. Like Scan, it is not to be called concurrently with the scanner's other methods.
func (s *EventScanner) Idle() {
	if !s.idling {
		s.clearCurrent() // in buffers given back
		s.wait()
	}
}

// wait begins a wait for the upstream (Idle, and RawStream's park): nothing lent is held through it but
// the shapes a stream that came in a burst may need after, which are the reaper's while it lasts.
func (s *EventScanner) wait() {
	s.idling = true
	s.idle()
	if s.waited {
		s.forget()
	}
	if s.memo != nil {
		s.lend()
	}
	s.idleSince = time.Now()
}

// resume ends a wait: whether it was long, and the shapes made the stream's own again where the reaper
// may have had them.
func (s *EventScanner) resume() {
	s.idling = false
	s.waited = time.Since(s.idleSince) > wire.Waited
	if s.ps.Load() != psRunning {
		s.own()
	}
}

// release gives back the scanner's buffers and shapes, and its current event (whose bytes may be the
// reader's or a build buffer's) and facts (whose model may be in a shape's bytes); the reaper lets go of
// the stream.
func (s *EventScanner) release() {
	s.own()
	s.idle()
	giveMemo(&s.memo)
	s.clearCurrent()
	s.idling = false
	s.ps.Store(psClosed)
}

// forget gives back the shapes the stream remembers, before it waits for its upstream again after it
// waited the last time: a stream whose events come one at a time, each after a wait, gains nothing from
// them, and holds none while it waits. It remembers shapes again once events come in a burst.
func (s *EventScanner) forget() {
	giveMemo(&s.memo)
	s.burst = 0
}

// idle gives back the build buffers while the stream waits: the current event (built in one) is no
// longer valid once the next is asked for.
func (s *EventScanner) idle() {
	s.buf.give()
	s.addBuf.give()
}

// RawStream is an upstream's stream, read wire event by wire event without decoding, each event scanned
// once (its Facts observed on its bytes as they came) and then patched (WithPatch). Read it like a
// bufio.Scanner, and flush whenever Ready says the next event is not at hand:
//
//	raw := anthropic.Messages.ReadRaw(resp, dialect.WithPatch(p))
//	defer raw.Close()
//	for raw.Next() {
//		f := raw.Facts()
//		if f.Error != nil {
//			// the upstream's own error, as it came (not sanitised): decide what the caller sees
//			break
//		}
//		if f.FinalUsage {
//			raw.AddUsage(patch.Member{Name: "charge", Value: charge})
//		}
//		rw.Write(raw.Event())
//		if !raw.Ready() {
//			flush() // nothing more at hand: the next Next may wait for the network
//		}
//	}
//	flush() // Ready is true at the end of the stream: what the last events wrote is flushed here
//	if err := raw.Err(); err != nil { ... }
//
// An error event does not stop the stream: Next yields it (Facts().Error), and reads on while the upstream
// sends more; Err then reports it (a *neutral.Error) unless reading itself failed. An event that cannot be
// scanned or patched ends the stream with that error, or, with WithSkipBadEvents, is dropped and counted
// (Skipped), and the stream reads on.
type RawStream struct {
	sc EventScanner
	// in is the stream's input (closed by Close where it is an io.Closer), read through the stream
	// (rawInput)
	in     io.Reader
	r      wire.RawReader
	parker wire.Parker // r, where it leaves its waiting reads to Next
	err    error
	done   bool
	// WithSkipBadEvents: skip drops a bad event, reported to report; skipped counts them, reasons the
	// first maxSkipReasons errors
	skip    bool
	report  func(*SkippedEvent)
	index   int // the events read
	skipped int
	reasons []error
	// lr: the reader, where it reads large events as skeletons (WithLargeEvents); large, the current
	// event's skeleton, nil where it was read whole; lev, its LargeEvent
	lr    wire.LargeReader
	large *wire.Large
	lev   LargeEvent
	// largeSet: the stream was read with WithLargeEvents (AssembleRaw refuses it)
	largeSet bool
	// of is the dialect the stream was read in (ReadRawTo reuses its reader in it)
	of *info
}

// maxSkipReasons is how many of the errors of dropped events a RawStream keeps (Skipped).
const maxSkipReasons = 8

// ReadRaw starts reading an upstream's stream as it came (see RawStream); Close closes the body. An error
// status (not 2xx) is read whole (WithMaxBody bounds it) and comes back from Err as a *neutral.Error
// before any event; a dialect that cannot forward its streams makes Err an error wrapping
// errors.ErrUnsupported. Options: WithPatch, WithMaxEvent, WithMaxBody, WithBufferPool,
// WithSkipBadEvents, ForRequest (where the dialect frames streams in several ways, the request's framing
// chooses the reader's, else the Content-Type).
func (a *API[Req, Resp, E]) ReadRaw(resp *http.Response, opts ...ReadOption) *RawStream {
	s := new(RawStream)
	a.ReadRawTo(s, resp, opts...)
	return s
}

// ReadRawTo is ReadRaw reading into s, the zero RawStream or one read before, closed and Reusable, for a
// caller that reads many: what s held is given up, and its reader is read with again where the stream is
// of the same dialect and the dialect's reader can be (wire.RawReaderReuser). Nothing s held before (its
// events, Usage) may be used after.
func (a *API[Req, Resp, E]) ReadRawTo(s *RawStream, resp *http.Response, opts ...ReadOption) {
	if !ok2xx(resp.StatusCode) {
		*s = RawStream{in: resp.Body, err: a.ReadError(resp, opts...)}
		return
	}
	c := readOptions(opts)
	c.header = resp.Header
	a.initRawStream(s, resp.Body, c)
}

// CheckForward reports whether the dialect forwards its answers as they came, read with opts: its streams
// (ReadRaw) where stream is set, else its whole answers (ReadRawResponse). An error wrapping
// errors.ErrUnsupported where it does not; the patch's own error (WithPatch) where it has one. Nothing is
// read or allocated.
func (a *API[Req, Resp, E]) CheckForward(stream bool, opts ...ReadOption) error {
	switch c := readOptions(opts); {
	case stream && a.patcher == nil:
		return unsupported(a.info.name, "forwarding streams")
	case !stream && a.bodies == nil:
		return unsupported(a.info.name, "forwarding responses")
	case c.patch.Err() != nil:
		return c.patch.Err()
	}
	return nil
}

// IsStream reports whether a response's Content-Type is the framing of the dialect's streams of events
// (its codec's, as written for a caller who asked for events): text/event-stream for most dialects,
// application/vnd.amazon.eventstream for Bedrock's. False for a dialect that never streams, and for
// streams framed otherwise: as one JSON array or JSON objects (application/json, which a whole answer is
// too), or as raw audio, which a whole answer of audio is too.
func (a *API[Req, Resp, E]) IsStream(h http.Header) bool {
	if a.streams == nil {
		return false
	}
	want := a.streams.StreamContentType(wire.Events)
	ct := h.Get(wire.HeaderContentType)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.TrimSpace(ct)
	return ct != "" && strings.EqualFold(ct, want) && !strings.EqualFold(ct, "application/json")
}

// NewRawStream reads a stream in the dialect's framing from any reader (a body the caller stored or
// spilled, a test's bytes), as ReadRaw reads a response's; Close closes r when it is an io.Closer.
func (a *API[Req, Resp, E]) NewRawStream(r io.Reader, opts ...ReadOption) *RawStream {
	return a.newRawStream(r, readOptions(opts))
}

func (a *API[Req, Resp, E]) newRawStream(r io.Reader, c readConfig) *RawStream {
	s := new(RawStream)
	a.initRawStream(s, r, c)
	return s
}

// initRawStream starts s reading r, its reader reused where it can be (ReadRawTo).
func (a *API[Req, Resp, E]) initRawStream(s *RawStream, r io.Reader, c readConfig) {
	old, oldOf := s.r, s.of
	*s = RawStream{in: r, of: a.info}
	s.skip, s.report = c.flags&readSkip != 0, c.skipReport
	if s.err = a.initScanner(&s.sc, c); s.err == nil {
		b := wire.Buffers{MaxEvent: c.maxEvent, Pool: c.pool, Large: c.large, EOFTail: c.flags&readEOFTail != 0}
		sc := c.streamContext(c.header)
		in := (*rawInput)(s)
		if ru, ok := a.patcher.(wire.RawReaderReuser); ok && old != nil && oldOf == a.info && ru.ReuseRawReader(old, in, b, sc) {
			s.r = old
		} else {
			s.r = a.patcher.NewRawReader(in, b, sc)
		}
		if lr, ok := s.r.(wire.LargeReader); ok && c.large != nil {
			s.lr = lr
		}
		s.largeSet = c.large != nil
		if p, ok := s.r.(wire.Parker); ok {
			p.LeaveWaits()
			s.parker = p
		}
	}
}

// rawInput is a stream's input as its reader reads it: before each read, which may wait for the network,
// the stream gives back its build buffers (a reader reads its input only within Next, when the event
// before is no longer valid).
type rawInput RawStream

func (w *rawInput) Read(p []byte) (int, error) {
	w.sc.idle()
	return w.in.Read(p)
}

// Next reads the next wire event, scans and patches it; false at the end of the stream (Err tells
// whether it ended well) or after an error.
//
// The read that waits for the upstream happens here, in Next's own frame, at the shallowest depth of the
// caller's stack (where the dialect's reader leaves it to its caller, wire.Parker), and with nothing lent
// held: the build buffers and the read buffer are given back first.
func (s *RawStream) Next() bool {
	for {
		switch s.step() {
		case stepEvent:
			return true
		case stepEnd:
			return false
		case stepPark:
			s.park()
		}
	}
}

// What a step of Next came to.
const (
	stepEvent   = iota // an event to yield
	stepEnd            // the end of the stream (or an error)
	stepPark           // nothing buffered: the read that may wait is Next's (park)
	stepDropped        // an event dropped: read on
)

// step reads the next wire event and takes it. Kept out of Next's frame, so that the goroutine waiting in
// park holds Next's few words on its stack and nothing of reading or scanning.
//
//go:noinline
func (s *RawStream) step() int {
	if s.err != nil || s.done || s.sc.ended {
		s.finish()
		return stepEnd
	}
	ev, err := s.r.Next()
	if s.lr != nil {
		s.noteLarge()
	}
	switch {
	case err == wire.ErrPark:
		return stepPark
	case err != nil:
		s.readFailed(err)
		return stepEnd
	case s.take(ev):
		if s.large != nil {
			// a skeleton: its strings are in the store, their escapes unread
			f := &s.sc.facts
			f.KeysKnown, f.Escaped, f.UsageKey = false, false, false
		}
		return stepEvent
	}
	return stepDropped
}

// park reads with nothing buffered (the reader's Park), holding nothing lent while it waits (the
// scanner's wait: its build buffers given back, its shapes too where the read before waited, else the
// reaper's while it waits), and the stream resumed when the read returns.
func (s *RawStream) park() {
	s.sc.wait()
	s.parker.Park() // nothing on this frame points at the shapes, which the reaper may take meanwhile
	s.sc.resume()
}

// lend marks the stream parked with its shapes, the reaper's to take back while it waits (listing it
// with the reaper where it is not).
//
//go:noinline
func (s *EventScanner) lend() {
	s.parks.Add(1)
	s.ps.Store(psParked)
	if s.listed.CompareAndSwap(false, true) {
		reaper.list(s)
	}
}

// own makes the stream's shapes its own again, after a wait the reaper may have taken them back during
// (it waits for the reaper to be done with them).
func (s *EventScanner) own() {
	for {
		switch st := s.ps.Load(); st {
		case psReaping:
			runtime.Gosched()
		case psRunning, psClosed:
			return
		default:
			if s.ps.CompareAndSwap(st, psRunning) {
				return
			}
		}
	}
}

// take scans and patches an event read, making it the current one; false where it is dropped (or ends
// the stream, s.err). Kept out of Next's frame, which a stream's goroutine waits in.
//
//go:noinline
func (s *RawStream) take(ev wire.RawEvent) bool {
	s.index++
	err := s.sc.next(&ev)
	if err == nil {
		return true
	}
	malformed := errors.Is(err, ErrMalformedEvent)
	if !s.skip && !malformed {
		s.err = err
		s.finish()
		return false
	}
	// a malformed event is forwarded patched (or as it came, asked for or where the patch changes
	// nothing) unless the patch cannot be applied to it; the report decides otherwise
	if malformed && s.report == nil && s.sc.forwardMalformed(ev, s.sc.rawMalformed) {
		return true
	}
	if s.report != nil {
		be := SkippedEvent{Index: s.index - 1, Err: err, Event: RawEvent(ev), Forward: malformed}
		if malformed && !s.sc.rawMalformed && !s.sc.empty {
			be.Forward = s.sc.patches(ev)
		}
		s.report(&be)
		if be.Forward && s.sc.forwardMalformed(ev, s.sc.rawMalformed || !s.sc.patches(ev)) {
			return true
		}
	}
	s.dropped(err)
	return false
}

// readFailed ends the stream at a reader's error: at io.EOF it ended well where its end was seen.
func (s *RawStream) readFailed(err error) {
	switch {
	case err != io.EOF:
		s.err = err
	case s.sc.complete || s.sc.failed != nil:
		s.done = true
	default:
		s.err = wire.Truncated(s.sc.name, "the stream's last event")
	}
	s.finish()
}

// dropped counts an event the stream drops (WithSkipBadEvents).
func (s *RawStream) dropped(err error) {
	s.skipped++
	if len(s.reasons) < maxSkipReasons {
		s.reasons = append(s.reasons, err)
	}
}

// Skipped is the number of events the stream dropped (WithSkipBadEvents), and why: the errors of the
// first eight of them, in order.
func (s *RawStream) Skipped() (int, []error) { return s.skipped, s.reasons }

// finish gives up the stream's buffers once Next has said there is nothing more (the terminal event read,
// the input ended, an error): the reader's high-water buffer and the scanner's, and the last event, which
// is no longer valid. Usage, UsageStatus, Failed, Ended and Complete stay as they were.
func (s *RawStream) finish() {
	if r, ok := s.r.(releaser); ok {
		r.Close()
	}
	s.sc.release()
}

// Err is nil once the stream ended with its dialect's terminal event (or where the dialect lets input end
// after a finish reason); the *neutral.Error of the first error event the stream carried; an error
// wrapping ErrTruncated when the input was cut before its end; a *neutral.Error for an error status;
// else the error reading, scanning or patching.
func (s *RawStream) Err() error {
	switch {
	case s.err != nil:
		return s.err
	case s.sc.failed != nil:
		return s.sc.failed
	}
	return nil
}

// Event is the current wire event, patched; valid until the next call to Next.
func (s *RawStream) Event() *RawEvent { return s.sc.Event() }

// Original is the current event as the reader framed it from the upstream's bytes, before the patch and
// AddUsage changed it (EventScanner.Original), valid until the next Next: a server-sent event's name,
// data and frame (its lines as they came; blank lines outside any event, and a comment's blank line read
// after it, are no frame's); an AWS event-stream message's decoded payload as Data and the message as
// Frame (an InvokeModel chunk's model event, decoded from its base64, as Data); a JSON array's element as
// Data, with no Frame. An event read as a skeleton (WithLargeEvents) is its skeleton as read, its strings
// put back by LargeEvent.Expand.
func (s *RawStream) Original() *RawEvent { return s.sc.Original() }

// Facts is what the current event is, observed on its bytes as they came (see Facts); valid until the
// next call to Next.
func (s *RawStream) Facts() *Facts { return &s.sc.facts.Facts }

// AddUsage adds members to the usage object of the current event, which must carry the final usage
// (Facts().FinalUsage), splicing them into it in place; once per event.
func (s *RawStream) AddUsage(members ...patch.Member) error { return s.sc.AddUsage(members...) }

// Usage is the stream's usage so far, read from its events as they came (EventScanner.Usage).
func (s *RawStream) Usage() neutral.Usage { return s.sc.Usage() }

// UsageStatus says how complete Usage is (EventScanner.UsageStatus).
func (s *RawStream) UsageStatus() neutral.UsageStatus { return s.sc.UsageStatus() }

// UsageErr is EventScanner.UsageErr.
func (s *RawStream) UsageErr() error { return s.sc.UsageErr() }

// UsageCountErr is EventScanner.UsageCountErr.
func (s *RawStream) UsageCountErr() error { return s.sc.UsageCountErr() }

// Buffered is the number of bytes read from the body and not yet consumed.
func (s *RawStream) Buffered() int { return buffered(s.r) }

// Ready reports whether the next call to Next returns without reading the body: a complete event is
// buffered, or the stream has ended. When it is false, the next Next may wait for the network, so a
// writer flushes what it wrote before calling it. It reads nothing.
func (s *RawStream) Ready() bool {
	if s.err != nil || s.done || s.sc.ended {
		return true
	}
	return ready(s.r)
}

// Reusable reports whether a stream closed may be read into again (ReadRawTo): for a short time after its
// Close, where it parked holding buffers, the library's reaper of idle buffers may still look at it.
func (s *RawStream) Reusable() bool { return !s.sc.listed.Load() }

// Close closes the body and gives up the stream's buffers; the current event is not valid after.
func (s *RawStream) Close() error {
	s.finish()
	if c, ok := s.in.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// RawWriter writes wire events of a dialect to a caller: an event's Frame as it is, or the event framed
// as the dialect frames it. It never flushes.
type RawWriter struct {
	w  io.Writer
	p  wire.Patcher
	ww wire.Writer // made for the first event without a frame
}

// NewRawWriter writes wire events of the dialect to w; nil where the dialect does not forward streams.
func (a *API[Req, Resp, E]) NewRawWriter(w io.Writer) *RawWriter {
	if a.patcher == nil {
		return nil
	}
	return &RawWriter{w: w, p: a.patcher}
}

// Write writes one event.
func (w *RawWriter) Write(ev *RawEvent) error {
	if ev.Frame != nil {
		_, err := w.w.Write(ev.Frame)
		return err
	}
	if w.ww == nil {
		w.ww = w.p.NewRawWriter(w.w)
	}
	return w.ww.Write(wire.RawEvent(*ev))
}

// RawResponse is an upstream's whole answer, patched and not decoded, with what its bytes as they came
// said of it. One read as a skeleton (WithLargeEvents: Large is not nil) holds placeholders where its long
// strings were: it is written by Large().WriteTo only, never by its Body.
type RawResponse struct {
	large      *LargeBody // a body read as a skeleton; nil for one read whole
	p          wire.BodyPatcher
	orig       []byte // the body as it came
	body       []byte
	usage      *neutral.Usage
	usageErr   error  // why the body's usage cannot be read (UsageErr)
	unread     []byte // the usage object it was to be read from
	model      []byte
	seconds    []byte // the audio length a transcription answer states (Seconds)
	stop       neutral.StopReason
	stopDetail []byte
	added      bool
	status     int
}

// ReadRawResponse reads an upstream's whole answer (WithMaxBody bounds it) and closes the body; then as
// ScanResponse (a 2xx body that is not the dialect's is an error wrapping ErrNotDialectBody). An error
// status is a *neutral.Error.
func (a *API[Req, Resp, E]) ReadRawResponse(resp *http.Response, opts ...ReadOption) (*RawResponse, error) {
	r := new(RawResponse)
	if err := a.readRawResponse(r, resp, opts); err != nil {
		return nil, err
	}
	return r, nil
}

// ReadRawResponseTo is ReadRawResponse reading into r, a response read before (or the zero RawResponse),
// for a caller that reads many: what r held is given up, and its body's buffer is read into again where
// it is enough. r is the answer where the error is nil; nothing r held before (its Body, Model, Usage)
// may be used after, nor the Body (and Large) of a BodyError it returned before, which is r's buffer.
func (a *API[Req, Resp, E]) ReadRawResponseTo(r *RawResponse, resp *http.Response, opts ...ReadOption) error {
	return a.readRawResponse(r, resp, opts)
}

func (a *API[Req, Resp, E]) readRawResponse(r *RawResponse, resp *http.Response, opts []ReadOption) error {
	c := readOptions(opts)
	if !ok2xx(resp.StatusCode) {
		return a.ReadError(resp, opts...)
	}
	if a.bodies == nil {
		resp.Body.Close()
		return unsupported(a.info.name, "forwarding responses")
	}
	body, large, err := readBodyLarge(resp, c.maxBody, c.large, r.orig)
	if err != nil {
		return fmt.Errorf("%s: reading the response: %w", a.info.name, err)
	}
	if err := a.scanResponse(r, body, c); err != nil {
		bodyErrorOf(err, resp.StatusCode, large)
		return err
	}
	r.status = resp.StatusCode
	if large != nil {
		r.large = &LargeBody{r: r, l: large}
	}
	return nil
}

// bodyErrorOf gives the BodyError err is of the response's status, and its skeleton's pieces where it
// was read as one. Apart from the read, whose frame would keep its target.
//
//go:noinline
func bodyErrorOf(err error, status int, large *wire.Large) {
	var be *BodyError
	if errors.As(err, &be) {
		be.Status = status
		if large != nil {
			be.large = &LargeBody{body: be.Body, l: large}
		}
	}
}

// ScanResponse reads a whole answer the caller holds (body, of a 2xx response): its usage and the model
// it names are read from the bytes as they came, then the patch (WithPatch) is applied, without decoding
// the rest. body is not written to; the patched body is a new one where the patch changes it. A body that
// is not an answer of the dialect (not JSON, two values run together, an error object, another dialect's
// answer) is a *BodyError wrapping ErrNotDialectBody, told in the same scan that reads the usage: a body
// with no usage is told from one that is not the dialect's.
func (a *API[Req, Resp, E]) ScanResponse(body []byte, opts ...ReadOption) (*RawResponse, error) {
	r := new(RawResponse)
	if err := a.scanResponse(r, body, readOptions(opts)); err != nil {
		return nil, err
	}
	return r, nil
}

// scanResponse is ScanResponse into r.
func (a *API[Req, Resp, E]) scanResponse(r *RawResponse, body []byte, c readConfig) error {
	if a.bodies == nil {
		return unsupported(a.info.name, "forwarding responses")
	}
	bs, err := a.bodies.ScanBody(body)
	if err != nil {
		*r = RawResponse{orig: body} // its buffer, for a later read into r
		return &BodyError{Status: http.StatusOK, Body: body, err: fmt.Errorf("%s: reading the response: %w", a.info.name, err)}
	}
	*r = RawResponse{p: a.bodies, orig: body, body: body, usage: bs.Usage, usageErr: bs.UsageErr, unread: bs.UnreadUsage,
		status: http.StatusOK}
	if m := bs.Model; m.End > m.Start && m.End <= len(body) {
		r.model = body[m.Start:m.End:m.End]
	}
	if d := bs.Seconds; d.End > d.Start && d.End <= len(body) {
		r.seconds = body[d.Start:d.End:d.End]
	}
	r.stop = bs.Stop
	if d := bs.StopAt; d.End > d.Start && d.End <= len(body) {
		r.stopDetail = body[d.Start:d.End:d.End]
	}
	if !patchcore.Of(c.patch).Empty() {
		if r.body, err = a.bodies.PatchBody(nil, body, c.patch, nil); err != nil {
			return err
		}
	}
	return nil
}

// BodyError is the error ScanResponse and ReadRawResponse return for a 2xx body that is not an answer of
// the dialect (it wraps ErrNotDialectBody): the body as it came, for a caller that reads it as something
// else, such as an error object an upstream sent with a 2xx status (DecodeError reads it).
type BodyError struct {
	// Status is the response's status (200 from ScanResponse, which is not given one).
	Status int
	// Body is the body; a skeleton where Large is not nil (ReadRawResponse with WithLargeEvents), to be
	// written by Large().WriteTo, never as it is.
	Body  []byte
	err   error
	large *LargeBody
}

// Large is the body's LargeBody where it was read as a skeleton (WithLargeEvents), else nil: its WriteTo
// writes the body with its long strings put back.
func (e *BodyError) Large() *LargeBody { return e.large }

func (e *BodyError) Error() string { return e.err.Error() }

// Unwrap is the scan's error, which wraps ErrNotDialectBody.
func (e *BodyError) Unwrap() error { return e.err }

// Status is the response's status.
func (r *RawResponse) Status() int { return r.status }

// Body is the response body, patched. Where Large is not nil it is the skeleton, its long strings
// placeholders: write it with Large().WriteTo, never as it is.
func (r *RawResponse) Body() []byte { return r.body }

// LargeBody is a RawResponse read as a skeleton (WithLargeEvents): its long strings in the store, a
// placeholder in the body where each was.
type LargeBody struct {
	r    *RawResponse // the response whose body (patched) it writes; nil for a BodyError's
	body []byte       // a BodyError's body
	l    *wire.Large
	buf  []byte
}

// Large is the response's LargeBody where it was read as a skeleton (WithLargeEvents, a body over the
// threshold with a string over the string threshold), else nil.
func (r *RawResponse) Large() *LargeBody { return r.large }

// Pieces is the number of the body's strings in the store.
func (b *LargeBody) Pieces() int { return len(b.l.Pieces) }

// Size is the length of the body's strings in the store, as written.
func (b *LargeBody) Size() int64 {
	var n int64
	for _, p := range b.l.Pieces {
		n += p.Len
	}
	return n
}

// WriteTo writes the body as it is to be written (patched, with what AddUsage added) with each
// placeholder replaced by its string, read back from the store: the body's bytes as they came where
// nothing patched them. It holds no more than the skeleton and a copy buffer; the store must keep the
// pieces until it is done.
func (b *LargeBody) WriteTo(w io.Writer) (int64, error) {
	if b.r != nil {
		return b.Expand(w, b.r.body)
	}
	return b.Expand(w, b.body)
}

// Expand writes p to w with each placeholder of the body replaced by its string, read back from the
// store, as LargeEvent.Expand does for an event's.
func (b *LargeBody) Expand(w io.Writer, p []byte) (int64, error) {
	if b.buf == nil {
		b.buf = make([]byte, 32<<10)
	}
	return b.l.Expand(w, p, b.buf)
}

// Usage is the response's usage, as it came; zero when it has none. Its Raw is RawUsage.
func (r *RawResponse) Usage() neutral.Usage {
	if r.usage == nil {
		return neutral.Usage{}
	}
	return *r.usage
}

// UsageStatus is reported where the response carries usage, partial where counts of it could not be
// read (UsageCountErr: they are left out, the others read), unreadable where its usage cannot be read
// at all (UsageErr), else unavailable.
func (r *RawResponse) UsageStatus() neutral.UsageStatus {
	switch {
	case r.usageErr != nil:
		return neutral.UsageUnreadable
	case r.usage == nil:
		return neutral.UsageUnavailable
	case len(r.usage.Unread) > 0:
		return neutral.UsagePartial
	}
	return neutral.UsageReported
}

// UsageErr is why the response's usage cannot be read at all (its usage member is not an object, or not
// JSON): Usage is then zero, RawUsage the member as it came, and the response is whole all the same; nil
// where it was read or there is none.
func (r *RawResponse) UsageErr() error { return r.usageErr }

// UsageCountErr is why counts of the response's usage are left out of it (a count, a unit, a tool count
// or a charge written as none of them: Usage().Unread names them); nil where every count stated was read.
func (r *RawResponse) UsageCountErr() error { return r.usage.UnreadErr() }

// RawUsage is the response's usage object as it came (before any patch or AddUsage changes it), read or
// not (UsageErr): a subslice of the body given (ScanResponse) or read (ReadRawResponse), not copied,
// valid as long as those bytes are; nil where the response has no usage or its counts are not one JSON
// object.
func (r *RawResponse) RawUsage() []byte {
	if r.usage == nil {
		return r.unread
	}
	return r.usage.Raw
}

// Model is the model the response says answered, as written in it before any patch (JSON string text,
// escapes as they came); nil where it names none.
func (r *RawResponse) Model() []byte { return r.model }

// Seconds is the length in seconds of the audio a transcription answer states apart from its usage
// (OpenAI's top-level duration), the JSON number as written in it before any patch; nil where it states
// none, or one that is no length (Usage().Unread names it). It is the upstream's statement, never
// computed, and not its usage: Usage().Units holds what the usage object states (usage.seconds), which
// it may lack. A subslice of the body as it came, valid as long as it is.
func (r *RawResponse) Seconds() []byte { return r.seconds }

// Stop is why the answer stopped, read from the body as it came as the dialect's decoder reads it
// (neutral.Response.StopReason): a length limit, a filter, tool results; empty where the body says
// nothing of it, or the dialect's answers state none. StopDetail is the dialect's own word for it (a
// finish reason, a status), the JSON string's text as written, a subslice of the body, as the decoder's
// StopDetail is (a status that is no stop yet, a Responses in_progress, with no Stop); nil where none.
func (r *RawResponse) Stop() neutral.StopReason { return r.stop }

// StopDetail is the dialect's own word for why the answer stopped (Stop), as written in the body.
func (r *RawResponse) StopDetail() []byte { return r.stopDetail }

// Reasoning reports whether the response carries reasoning (a thinking or redacted thinking block, a
// reasoning item or member, a thought part), read from the body as it came by a narrow scan of where the
// dialect puts it, when asked for: a body is not walked for it otherwise (usage and the model come from
// its top level; reasoning sits inside its content, which only a caller that asks pays for).
func (r *RawResponse) Reasoning() (bool, error) { return r.p.BodyReasoning(r.orig) }

// AddUsage adds members to the body's usage object; once.
func (r *RawResponse) AddUsage(members ...patch.Member) error {
	if r.added {
		return errors.New("dialect: AddUsage: called twice")
	}
	out, err := r.p.PatchBody(nil, r.body, nil, members)
	if err != nil {
		return err
	}
	r.body, r.added = out, true
	return nil
}

func buffered(x any) int {
	if b, ok := x.(wire.Buffered); ok {
		return b.Buffered()
	}
	return 0
}

// ready is a reader's Ready; false for one that cannot tell.
func ready(x any) bool {
	b, ok := x.(wire.Buffered)
	return ok && b.Ready()
}

// reframerOf is the dialect's way to complete a frame whose data changed, from a reader of its framing
// (its Reframe depends on nothing it reads).
func reframerOf(p wire.Patcher) wire.Reframer {
	if p == nil {
		return nil
	}
	rf, _ := p.NewRawReader(strings.NewReader(""), wire.Buffers{}, wire.StreamContext{}).(wire.Reframer)
	return rf
}
