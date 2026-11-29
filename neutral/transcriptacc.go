package neutral

import (
	"fmt"
	"unicode/utf8"
)

// The transcript state model. A transcription stream has up to two channels, and exactly one of them is
// the source of transcript text:
//
//   - The text channel: delta events append to the text, snapshot events replace it; the text at any
//     point is the fold of these events in order. A snapshot's Stable is the byte length of a prefix the
//     API declares will not change, set only from a documented signal and on a UTF-8 rune boundary.
//     Stability claims accumulate: a later snapshot with a smaller Stable does not withdraw an earlier
//     claim (Stable 0 states no new claim).
//   - The segment channel: segment events carry whole versions of segments. A segment's ID is stable for
//     the stream's life; segments are ordered by first appearance; Revision is 0 for a segment's first
//     version and one more for each next one, and a version replaces the previous one (text, times,
//     words); Final marks the last version. Words belong to their segment by SegmentID.
//
// The start event names the source (TextSource): the text channel whenever the stream has one, segment
// events then only annotating it; the segments only in a stream with no text channel, whose transcript is
// then the end event's stated text. Text is never joined from segments: the joining rules (spaces,
// punctuation, normalization) are each API's own.
//
// An end event whose Response is set states the whole answer as the API gives it, its Text included:
// that text is authoritative. A decoder whose dialect's last event states no whole answer puts its
// usage in the end event's Usage and leaves Response nil; the transcript is then the fold of the text
// channel.

// TranscriptProtocolError is a transcription stream that breaks the state model: a segment version after
// its final one (Code segment_reopened), a version whose Revision is not the one after the last
// (segment_revision), a segment without an ID (segment_id), a snapshot's Stable past its text or inside a
// rune (stable_boundary), text events in a stream whose start named segments as the source
// (text_in_segments_stream), or an event before the start event or a second start (start_event).
type TranscriptProtocolError struct {
	Code    string
	Segment string
	Message string
}

func (e *TranscriptProtocolError) Error() string {
	if e.Segment != "" {
		return "transcription stream: segment " + e.Segment + ": " + e.Message + " (" + e.Code + ")"
	}
	return "transcription stream: " + e.Message + " (" + e.Code + ")"
}

// CheckSegmentVersion checks that next may follow prev, the last version of the same segment (nil for its
// first): next has an ID, its Revision is 0 for a first version and prev's plus one otherwise, and prev is
// not final. It is the rule accumulators and writers share.
func CheckSegmentVersion(prev, next *Segment) error {
	switch {
	case next.ID == "":
		return &TranscriptProtocolError{Code: "segment_id", Message: "a segment version without an id"}
	case prev == nil && next.Revision != 0:
		return &TranscriptProtocolError{Code: "segment_revision", Segment: next.ID,
			Message: fmt.Sprintf("its first version has revision %d, not 0", next.Revision)}
	case prev != nil && prev.Final:
		return &TranscriptProtocolError{Code: "segment_reopened", Segment: next.ID,
			Message: fmt.Sprintf("version %d after the final version %d", next.Revision, prev.Revision)}
	case prev != nil && next.Revision != prev.Revision+1:
		return &TranscriptProtocolError{Code: "segment_revision", Segment: next.ID,
			Message: fmt.Sprintf("version %d after version %d", next.Revision, prev.Revision)}
	}
	return nil
}

// CheckStable checks a snapshot's Stable: within its text and on a rune boundary.
func CheckStable(e *TranscriptionEvent) error {
	if e.Stable < 0 || e.Stable > len(e.Text) || e.Stable < len(e.Text) && !utf8.RuneStart(e.Text[e.Stable]) {
		return &TranscriptProtocolError{Code: "stable_boundary",
			Message: fmt.Sprintf("stable length %d is not a rune boundary of a %d-byte snapshot", e.Stable, len(e.Text))}
	}
	return nil
}

// TextAuthority says where a transcript's text came from.
type TextAuthority string

const (
	// TextStated: the API stated the whole text (a stream's end event, a whole response).
	TextStated TextAuthority = "stated"
	// TextFolded: the fold of the stream's text channel (the end stated no text).
	TextFolded TextAuthority = "folded"
)

// TranscriptionAccumulator builds a TranscriptionResponse from stream events by the state model above:
// the text channel folded, each segment's last version in first-appearance order with its words, the
// languages last reported, the last usage, and what the end event states over what the events built.
// Add rejects events that break the model with a *TranscriptProtocolError.
type TranscriptionAccumulator struct {
	resp    TranscriptionResponse
	started bool
	source  string
	text    []byte
	segs    []accSegment
	index   map[string]int
	stated  bool
	ended   bool
	err     *Error
}

type accSegment struct {
	seg   Segment
	words []Word
}

// Add takes the next event. The first must be the start event; heartbeats may come before it.
func (a *TranscriptionAccumulator) Add(e TranscriptionEvent) error {
	if e.Type == TranscriptHeartbeat {
		return nil
	}
	if !a.started && e.Type != TranscriptStart && e.Type != TranscriptError {
		return &TranscriptProtocolError{Code: "start_event", Message: fmt.Sprintf("a %s event before the start event", e.Type)}
	}
	switch e.Type {
	case TranscriptStart:
		if a.started {
			return &TranscriptProtocolError{Code: "start_event", Message: "a second start event"}
		}
		a.started = true
		a.resp.Model = e.Model
		a.source = e.TextSource
	case TranscriptLanguage:
		a.resp.Languages = append(a.resp.Languages[:0], e.Languages...)
	case TranscriptDelta, TranscriptSnapshot:
		if a.source == TextFromSegments {
			return &TranscriptProtocolError{Code: "text_in_segments_stream", Message: "a text event in a stream whose start named segments as the text source"}
		}
		if e.Type == TranscriptDelta {
			a.text = append(a.text, e.Text...)
			break
		}
		if err := CheckStable(&e); err != nil {
			return err
		}
		a.text = append(a.text[:0], e.Text...)
	case TranscriptSegment:
		if e.Segment == nil {
			return &TranscriptProtocolError{Code: "segment_id", Message: "a segment event without a segment"}
		}
		return a.segment(e.Segment, e.Words)
	case TranscriptUsage:
		if e.Usage != nil {
			u := *e.Usage
			a.resp.Usage = &u
		}
	case TranscriptEnd:
		a.ended = true
		if r := e.Response; r != nil {
			a.end(r)
		}
		if e.Usage != nil {
			u := *e.Usage
			a.resp.Usage = &u
		}
	case TranscriptError:
		a.err = e.Error
	default:
		return fmt.Errorf("transcription stream: unknown event type %q", e.Type)
	}
	return nil
}

// segment takes a version of a segment.
func (a *TranscriptionAccumulator) segment(s *Segment, words []Word) error {
	i, seen := a.index[s.ID]
	var prev *Segment
	if seen {
		prev = &a.segs[i].seg
	}
	if err := CheckSegmentVersion(prev, s); err != nil {
		return err
	}
	if !seen {
		if a.index == nil {
			a.index = map[string]int{}
		}
		i = len(a.segs)
		a.index[s.ID] = i
		a.segs = append(a.segs, accSegment{})
	}
	as := &a.segs[i]
	as.seg = *s
	as.words = append(as.words[:0], words...)
	for j := range as.words {
		as.words[j].SegmentID = s.ID
	}
	return nil
}

// end takes what the end event states: its text is authoritative, and every other field it sets wins
// over what the events built.
func (a *TranscriptionAccumulator) end(r *TranscriptionResponse) {
	a.stated = true
	a.resp.Text = r.Text
	if r.Model != "" {
		a.resp.Model = r.Model
	}
	if len(r.Languages) > 0 {
		a.resp.Languages = r.Languages
	}
	if r.Seconds != nil {
		a.resp.Seconds = r.Seconds
	}
	if len(r.Segments) > 0 {
		a.resp.Segments = r.Segments
	}
	if len(r.Words) > 0 {
		a.resp.Words = r.Words
	}
	if r.Result != nil {
		a.resp.Result = r.Result
	}
	if r.Job != nil {
		a.resp.Job = r.Job
	}
	if r.Usage != nil {
		u := *r.Usage
		a.resp.Usage = &u
	}
	if r.Origin != "" {
		a.resp.Origin = r.Origin
	}
	a.resp.Extra = mergeExtra(a.resp.Extra, r.Extra)
}

// Response returns what the events built, and the stream's error event if there was one. Text is the end
// event's stated text where it stated one, else the fold of the text channel (Authority says which);
// Segments and Words are the end's where it states them, else each segment's last version in order of
// first appearance and their words.
func (a *TranscriptionAccumulator) Response() (*TranscriptionResponse, *Error) {
	r := a.resp
	if !a.stated {
		r.Text = string(a.text)
	}
	if r.Segments == nil && len(a.segs) > 0 {
		r.Segments = make([]Segment, len(a.segs))
		for i := range a.segs {
			r.Segments[i] = a.segs[i].seg
		}
	}
	if r.Words == nil {
		for i := range a.segs {
			r.Words = append(r.Words, a.segs[i].words...)
		}
	}
	return &r, a.err
}

// Authority says whether Response's Text is the end's stated text or the fold of the text channel.
func (a *TranscriptionAccumulator) Authority() TextAuthority {
	if a.stated {
		return TextStated
	}
	return TextFolded
}

// TextSource is the channel the start event named as the source of text ("" where it named none).
func (a *TranscriptionAccumulator) TextSource() string { return a.source }

// Ended reports whether the end event came.
func (a *TranscriptionAccumulator) Ended() bool { return a.ended }
