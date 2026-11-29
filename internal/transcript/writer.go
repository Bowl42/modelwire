// Package transcript writes transcription streams to dialects that only append text (OpenAI, Mistral,
// MiniMax, Zhipu): the writer policies of the transcript state model (neutral.TranscriptionAccumulator's
// package doc states the model), between the neutral events and a dialect's Sink. It is Wave 0.5
// prototype code (P-3); Wave 1's transcription codecs use it.
//
// A Writer is chosen at construction (wire.ResponseOptions.TranscriptRevisions):
//
// HoldUntilStable (the default) never writes text that is later revised, provided the upstream keeps its
// own stability claims. Deltas are written as they come (they cannot be revised). Of a snapshot it writes
// only the text up to the snapshot's Stable boundary not written yet, as a delta; the rest is held, and
// without a stability signal the whole text is held until the end ("cat" then "car": "car" once, at the
// end). Text losses are the only losses of the policy itself that concern text: an upstream that changes
// text it declared stable, or an end whose authoritative text contradicts text written, is the loss
// stable_text_revised; besides it the policy reports segment_not_final at the end (below), and the Sink
// reports what its dialect has no place for.
//
// Speculative writes each snapshot's growth at once. It must be allowed the loss transcript_revised at
// construction, else every Write returns a *wire.Refused and nothing is written. A snapshot (or the end's
// authoritative text) that does not start with the text written is the loss transcript_revised.
//
// Under both, after a text revision loss the writer writes no further text, and the done event carries the
// authoritative text; the loss's path (wire.RevisionPath) gives the offset where the client's text and the
// revised text first differ, moved back to a UTF-8 rune boundary, and the segment the client's text
// belongs to there where known (deltas that name their segment).
//
// Segments (annotations of the text channel, or the source in a stream with no text channel) are
// written only as the dialect's segment events, never as text, and never more than once: in order of
// first appearance, each when it is final and every earlier one has been written (a final segment waits
// behind an open earlier one). At the end of the stream the held final segments are written in order, and
// a segment still open is written with its last version as the loss segment_not_final: the loss is
// decided before any byte of the end is written, so a refused segment_not_final writes nothing of it.
//
// The end (the end event, or Close without one) writes, after the held segments, the text not yet written
// (the authoritative text's rest, as one delta) and the done event, which carries the authoritative text:
// the end event's stated text (neutral.TranscriptionAccumulator), else the fold of the text channel. A
// stream whose start names the segments as its source writes no text before the end.
//
// Memory: the text written (kept once, to check later snapshots and the end against), the unwritten rest
// of the latest snapshot, and every held segment version with its words. What is held back from the client
// (the unwritten text, and the texts and word texts of held segment versions) is capped by MaxHeldBytes,
// and the segments seen and not final by MaxOpenSegments; past either the writer returns an error wrapping
// wire.ErrTranscriptHeldTooLarge and writes nothing more. The text written is not held back and is not
// capped.
//
// Any error ends the writer: every later Write and Close returns it.
package transcript

import (
	"fmt"
	"strconv"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// Sink is a dialect's half of a transcript stream encoder: the events it writes. A Check method reports
// what the dialect has no place for (Lose) and returns its refusal without writing; the writing methods
// write without reporting, after their Check passed. The Writer calls every Check an event needs before
// it writes anything of the event.
type Sink interface {
	// CheckDelta and Delta: text appended, with the segment it belongs to where the upstream named one.
	CheckDelta(segment string) error
	Delta(text, segment string) error
	// CheckSegment and Segment: a segment's version as the dialect writes a completed segment, with its
	// words (the Words slice is the Writer's, valid during the call).
	CheckSegment(s *neutral.Segment, words []neutral.Word) error
	Segment(s *neutral.Segment, words []neutral.Word) error
	// Language: the languages detected; a dialect that writes them only in the done event keeps them.
	Language(langs []string) error
	// CheckDone and Done: the done event.
	CheckDone(d *Done) error
	Done(d *Done) error
	// Heartbeat keeps the connection alive; Error writes an error event (or refuses it).
	Heartbeat() error
	Error(e *neutral.Error) error
}

// Done is what the done event says.
type Done struct {
	// Text is the authoritative transcript: the end's stated text, else the fold of the text channel.
	Text string
	// Model is the end's, else the start event's.
	Model string
	// Languages are the end's, else the last language event's.
	Languages []string
	// Usage is the end event's, else the last usage event's.
	Usage *neutral.Usage
	// Response is the end event's statement, nil where it made none: the fields a dialect's done event
	// carries beyond the above (Seconds), or reports as lost.
	Response *neutral.TranscriptionResponse
}

// Lose reports a loss of code at path to opt.Diag, and returns a *wire.Refused naming it unless the caller
// allowed the code.
func Lose(opt wire.ResponseOptions, code, path, message string) error {
	is := wire.Issue{Code: code, Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: path, Message: message}
	opt.Diag.Add(is)
	if opt.Allowed(code) {
		return nil
	}
	return &wire.Refused{Issues: []wire.Issue{is}}
}

// Writer applies the policy of opt to the events it is given and writes them to a Sink: a
// wire.EventEncoder[neutral.TranscriptionEvent].
type Writer struct {
	sink Sink
	opt  wire.ResponseOptions
	err  error

	maxHeld, maxOpen int

	started bool
	source  string
	model   string
	langs   []string
	usage   *neutral.Usage
	done    bool

	// fold is the text channel's text; its first sent bytes are written. stopped: a revision ended the
	// writing of text.
	fold    []byte
	sent    int
	stopped bool
	// runs name the segments of the text written: runs[i] from its start to the next run's
	runs []run

	segs  []heldSegment
	index map[string]int
	next  int // segs[:next] are written
	open  int // segments not final
	held  int // bytes of held segment versions (texts and word texts)
	// spare are word buffers of written segments, for the next segments to hold their words in
	spare [][]neutral.Word
}

type run struct {
	start   int
	segment string
}

type heldSegment struct {
	seg   neutral.Segment
	words []neutral.Word
	size  int
}

// NewWriter makes a writer of opt's policy to sink. A Speculative writer not allowed transcript_revised
// refuses every event.
func NewWriter(sink Sink, opt wire.ResponseOptions) *Writer {
	w := &Writer{sink: sink, opt: opt, maxHeld: opt.MaxHeldBytes, maxOpen: opt.MaxOpenSegments}
	if w.maxHeld <= 0 {
		w.maxHeld = wire.DefaultMaxHeldBytes
	}
	if w.maxOpen <= 0 {
		w.maxOpen = wire.DefaultMaxOpenSegments
	}
	if opt.TranscriptRevisions == wire.Speculative && !opt.Allowed(wire.LossTranscriptRevised) {
		w.err = SpeculativeRefused(opt)
	}
	return w
}

// SpeculativeRefused is the refusal of a Speculative writer whose caller did not allow transcript_revised,
// reported to opt.Diag.
func SpeculativeRefused(opt wire.ResponseOptions) error {
	is := wire.Issue{Code: wire.LossTranscriptRevised, Kind: wire.Unrepresentable, Scope: wire.ScopeDialect, Path: "text",
		Message: "a Speculative transcript writer revises text it has written; allow the loss transcript_revised to make one"}
	opt.Diag.Add(is)
	return &wire.Refused{Issues: []wire.Issue{is}}
}

// Write takes the next event.
func (w *Writer) Write(e neutral.TranscriptionEvent) error {
	if w.err != nil {
		return w.err
	}
	if err := w.write(&e); err != nil {
		w.err = err
		return err
	}
	return nil
}

func (w *Writer) write(e *neutral.TranscriptionEvent) error {
	if w.done {
		if e.Type == neutral.TranscriptHeartbeat {
			return nil
		}
		return fmt.Errorf("transcript writer: a %s event after the end", e.Type)
	}
	if !w.started && e.Type != neutral.TranscriptStart && e.Type != neutral.TranscriptHeartbeat && e.Type != neutral.TranscriptError {
		return &neutral.TranscriptProtocolError{Code: "start_event", Message: fmt.Sprintf("a %s event before the start event", e.Type)}
	}
	switch e.Type {
	case neutral.TranscriptStart:
		if w.started {
			return &neutral.TranscriptProtocolError{Code: "start_event", Message: "a second start event"}
		}
		w.started, w.source, w.model = true, e.TextSource, e.Model
	case neutral.TranscriptLanguage:
		w.langs = append(w.langs[:0], e.Languages...)
		return w.sink.Language(e.Languages)
	case neutral.TranscriptDelta:
		if w.source == neutral.TextFromSegments {
			return &neutral.TranscriptProtocolError{Code: "text_in_segments_stream", Message: "a delta in a stream whose start named segments as the text source"}
		}
		return w.delta(e)
	case neutral.TranscriptSnapshot:
		if w.source == neutral.TextFromSegments {
			return &neutral.TranscriptProtocolError{Code: "text_in_segments_stream", Message: "a snapshot in a stream whose start named segments as the text source"}
		}
		if err := neutral.CheckStable(e); err != nil {
			return err
		}
		return w.snapshot(e)
	case neutral.TranscriptSegment:
		if e.Segment == nil {
			return &neutral.TranscriptProtocolError{Code: "segment_id", Message: "a segment event without a segment"}
		}
		return w.segment(e.Segment, e.Words)
	case neutral.TranscriptUsage:
		if e.Usage != nil {
			w.usage = e.Usage
		}
	case neutral.TranscriptEnd:
		return w.end(e)
	case neutral.TranscriptHeartbeat:
		return w.sink.Heartbeat()
	case neutral.TranscriptError:
		return w.sink.Error(e.Error)
	default:
		return fmt.Errorf("transcript writer: unknown event type %q", e.Type)
	}
	return nil
}

// segmentOf is the segment a delta names (its Segment's ID), "" where it names none.
func segmentOf(e *neutral.TranscriptionEvent) string {
	if e.Segment != nil {
		return e.Segment.ID
	}
	return ""
}

// delta appends to the text: written at once where all text before it is written, else held behind the
// unwritten rest of a snapshot.
func (w *Writer) delta(e *neutral.TranscriptionEvent) error {
	if w.stopped || w.sent < len(w.fold) {
		w.fold = append(w.fold, e.Text...)
		return w.capped()
	}
	if e.Text == "" {
		return nil
	}
	seg := segmentOf(e)
	if err := w.sink.CheckDelta(seg); err != nil {
		return err
	}
	if err := w.sink.Delta(e.Text, seg); err != nil {
		return err
	}
	w.mark(seg)
	w.fold = append(w.fold, e.Text...)
	w.sent = len(w.fold)
	return nil
}

// mark records that text written from w.sent on belongs to seg.
func (w *Writer) mark(seg string) {
	if n := len(w.runs); n == 0 && seg == "" || n > 0 && w.runs[n-1].segment == seg {
		return
	}
	w.runs = append(w.runs, run{start: w.sent, segment: seg})
}

// segmentAt is the segment of the text written at byte off (the last written byte's where off is at the
// end), "" where unknown.
func (w *Writer) segmentAt(off int) string {
	if off >= w.sent && off > 0 {
		off = w.sent - 1
	}
	seg := ""
	for _, r := range w.runs {
		if r.start > off {
			break
		}
		seg = r.segment
	}
	return seg
}

// snapshot replaces the text.
func (w *Writer) snapshot(e *neutral.TranscriptionEvent) error {
	t := e.Text
	if w.stopped {
		w.fold = append(w.fold[:0], t...)
		return w.capped()
	}
	if !hasPrefix(t, w.fold[:w.sent]) {
		if err := w.revised(t); err != nil {
			return err
		}
		w.fold = append(w.fold[:0], t...)
		return w.capped()
	}
	release := len(t) // Speculative: all of its growth
	if w.opt.TranscriptRevisions != wire.Speculative {
		release = max(w.sent, e.Stable)
	}
	if held := len(t) - release + w.held; held > w.maxHeld {
		return w.tooLarge(held)
	}
	if release > w.sent {
		if err := w.sink.CheckDelta(""); err != nil {
			return err
		}
		if err := w.sink.Delta(t[w.sent:release], ""); err != nil {
			return err
		}
		w.mark("")
	}
	w.fold = append(w.fold[:w.sent], t[w.sent:]...)
	w.sent = release
	return nil
}

// revised reports that the text the client has is revised by t (a snapshot, or the end's authoritative
// text): the policy's revision loss, after which no text is written.
func (w *Writer) revised(t string) error {
	off := Divergence(string(w.fold[:w.sent]), t)
	code := wire.LossStableTextRevised
	if w.opt.TranscriptRevisions == wire.Speculative {
		code = wire.LossTranscriptRevised
	}
	if err := Lose(w.opt, code, wire.RevisionPath(off, w.segmentAt(off)), "the upstream revised text already written, from byte "+strconv.Itoa(off)+" on"); err != nil {
		return err
	}
	w.stopped = true
	return nil
}

// Divergence is where a and b first differ: the end of their longest common prefix, moved back to a
// UTF-8 rune boundary.
func Divergence(a, b string) int {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	for i > 0 && (i < len(a) && !utf8.RuneStart(a[i]) || i < len(b) && !utf8.RuneStart(b[i])) {
		i--
	}
	return i
}

// segment takes a version of a segment, and writes the segments it makes writable.
func (w *Writer) segment(s *neutral.Segment, words []neutral.Word) error {
	if err := w.hold(s, words); err != nil {
		return err
	}
	return w.release(false)
}

// hold checks and keeps a version of a segment, writing nothing: segment releases what it may after,
// the end writes what it holds only once every check of the end event has passed.
func (w *Writer) hold(s *neutral.Segment, words []neutral.Word) error {
	i, seen := w.index[s.ID]
	var prev *neutral.Segment
	if seen {
		prev = &w.segs[i].seg
	}
	if err := neutral.CheckSegmentVersion(prev, s); err != nil {
		return err
	}
	if !seen {
		if w.index == nil {
			w.index = map[string]int{}
		}
		i = len(w.segs)
		w.index[s.ID] = i
		w.segs = append(w.segs, heldSegment{})
		if n := len(w.spare); n > 0 {
			w.segs[i].words, w.spare = w.spare[n-1], w.spare[:n-1]
		}
		w.open++
	}
	h := &w.segs[i]
	if s.Final {
		w.open--
	}
	if w.open > w.maxOpen {
		return fmt.Errorf("%w: %d segments open, over the cap of %d", wire.ErrTranscriptHeldTooLarge, w.open, w.maxOpen)
	}
	size := len(s.Text)
	for j := range words {
		size += len(words[j].Text)
	}
	if held := w.heldBytes() - h.size + size; held > w.maxHeld {
		return w.tooLarge(held)
	}
	w.held += size - h.size
	h.seg, h.size = *s, size
	h.words = append(h.words[:0], words...)
	for j := range h.words {
		h.words[j].SegmentID = s.ID
	}
	return nil
}

// release writes the segments from w.next on that are final, up to the first open one; at the end, all
// of them, an open one as the loss segment_not_final. Every check comes before any write.
func (w *Writer) release(end bool) error {
	n := w.next
	for n < len(w.segs) && (end || w.segs[n].seg.Final) {
		n++
	}
	if n == w.next {
		return nil
	}
	if err := w.checkSegments(w.next, n); err != nil {
		return err
	}
	return w.writeSegments(n)
}

func (w *Writer) checkSegments(from, to int) error {
	for i := from; i < to; i++ {
		h := &w.segs[i]
		if !h.seg.Final {
			if err := Lose(w.opt, wire.LossSegmentNotFinal, "segments["+h.seg.ID+"]",
				"the segment had no final version at the end of the stream: its last version is written as completed"); err != nil {
				return err
			}
		}
		if err := w.sink.CheckSegment(&h.seg, h.words); err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) writeSegments(to int) error {
	for ; w.next < to; w.next++ {
		h := &w.segs[w.next]
		if err := w.sink.Segment(&h.seg, h.words); err != nil {
			return err
		}
		w.held -= h.size
		if cap(h.words) > 0 {
			clear(h.words)
			w.spare = append(w.spare, h.words[:0])
		}
		*h = heldSegment{seg: neutral.Segment{ID: h.seg.ID, Revision: h.seg.Revision, Final: true}} // what later versions are checked against
	}
	return nil
}

// heldBytes is what the writer holds back: the text not written (none of a snapshot shorter than the text
// written, after a revision) and the held segment versions.
func (w *Writer) heldBytes() int { return max(0, len(w.fold)-w.sent) + w.held }

func (w *Writer) capped() error {
	if held := w.heldBytes(); held > w.maxHeld {
		return w.tooLarge(held)
	}
	return nil
}

// hasPrefix reports whether t starts with b, without allocating.
func hasPrefix(t string, b []byte) bool { return len(t) >= len(b) && t[:len(b)] == string(b) }

func (w *Writer) tooLarge(held int) error {
	return fmt.Errorf("%w: %d bytes held, over the cap of %d", wire.ErrTranscriptHeldTooLarge, held, w.maxHeld)
}

// end writes the end of the stream: the held segments, the rest of the authoritative text, the done
// event. e is nil at Close without an end event.
func (w *Writer) end(e *neutral.TranscriptionEvent) error {
	d := Done{Model: w.model, Languages: w.langs, Usage: w.usage}
	authoritative := string(w.fold)
	if e != nil {
		if r := e.Response; r != nil {
			d.Response, authoritative = r, r.Text
			if r.Model != "" {
				d.Model = r.Model
			}
			if len(r.Languages) > 0 {
				d.Languages = r.Languages
			}
			if r.Usage != nil {
				d.Usage = r.Usage
			}
		}
		if e.Usage != nil {
			d.Usage = e.Usage
		}
	}
	d.Text = authoritative
	// the end's stated segments, where the stream sent none of its own, are final versions: held, not
	// written, until every check of the end event has passed (a refused end writes nothing)
	if r := d.Response; r != nil && len(w.segs) == 0 {
		for i := range r.Segments {
			s := r.Segments[i]
			s.Revision, s.Final = 0, true
			if s.ID == "" {
				s.ID = "s" + strconv.Itoa(i)
			}
			if err := w.hold(&s, wordsOf(r.Words, s.ID)); err != nil {
				return err
			}
		}
	}
	// every check, then every write
	tail := ""
	if !w.stopped {
		if !hasPrefix(authoritative, w.fold[:w.sent]) {
			if err := w.revised(authoritative); err != nil {
				return err
			}
		} else {
			tail = authoritative[w.sent:]
		}
	}
	if err := w.checkSegments(w.next, len(w.segs)); err != nil {
		return err
	}
	if tail != "" {
		if err := w.sink.CheckDelta(""); err != nil {
			return err
		}
	}
	if err := w.sink.CheckDone(&d); err != nil {
		return err
	}
	if err := w.writeSegments(len(w.segs)); err != nil {
		return err
	}
	if tail != "" {
		if err := w.sink.Delta(tail, ""); err != nil {
			return err
		}
	}
	w.done = true
	return w.sink.Done(&d)
}

// wordsOf are the words of a segment, by SegmentID.
func wordsOf(words []neutral.Word, id string) []neutral.Word {
	var out []neutral.Word
	for _, x := range words {
		if x.SegmentID == id {
			out = append(out, x)
		}
	}
	return out
}

// Close ends the stream: the end of the stream (as an end event that states nothing) where no end event
// came.
func (w *Writer) Close() error {
	if w.err != nil {
		return w.err
	}
	if !w.done {
		if err := w.end(nil); err != nil {
			w.err = err
			return err
		}
	}
	return nil
}

// Stats are what a writer held back, for measuring the latency the policy adds.
type Stats struct {
	// HeldBytes is what is held now: the unwritten text and the held segment versions' texts (what
	// MaxHeldBytes caps); HeldText the unwritten text alone.
	HeldBytes, HeldText int
	// OpenSegments are the segments seen and not final.
	OpenSegments int
	// Written is the bytes of text written so far.
	Written int
}

// Stats reports what the writer holds now.
func (w *Writer) Stats() Stats {
	return Stats{HeldBytes: w.heldBytes(), HeldText: max(0, len(w.fold)-w.sent), OpenSegments: w.open, Written: w.sent}
}
