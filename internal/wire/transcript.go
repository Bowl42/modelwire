package wire

import (
	"errors"
	"slices"
	"strconv"
	"strings"
)

// Transcripts written to append-only dialects: what a writer does with text that the upstream may still
// revise (snapshots of the whole transcript so far) and with segment annotations that arrive in versions.
// The options are ResponseOptions fields; the behavior is internal/transcript's.

// TranscriptPolicy is how a transcription stream writer for a dialect that only appends text (OpenAI,
// Mistral, MiniMax, Zhipu) treats text the upstream may revise.
type TranscriptPolicy uint8

const (
	// HoldUntilStable (the default) writes text only once it cannot change: deltas as they come, a
	// snapshot's text up to the boundary the upstream declares stable, the rest at the end. The client
	// never receives text that is later revised, provided the upstream keeps its own stability claims.
	HoldUntilStable TranscriptPolicy = iota
	// Speculative writes a snapshot's growth at once. A revision of text already written is the loss
	// LossTranscriptRevised, which the caller must allow before the writer is made.
	Speculative
)

// String is the policy's name.
func (p TranscriptPolicy) String() string {
	switch p {
	case HoldUntilStable:
		return "hold_until_stable"
	case Speculative:
		return "speculative"
	}
	return "transcript_policy(" + strconv.Itoa(int(p)) + ")"
}

// Writer caps: what a transcript writer holds back from the client at most, unless told otherwise
// (ResponseOptions.MaxHeldBytes, MaxOpenSegments).
const (
	// DefaultMaxHeldBytes bounds the bytes held: the unreleased text of the latest snapshot, and the texts
	// and word texts of the segment versions held.
	DefaultMaxHeldBytes = 1 << 20
	// DefaultMaxOpenSegments bounds the segments seen and not final.
	DefaultMaxOpenSegments = 64
)

// ErrTranscriptHeldTooLarge is wrapped by the error of a transcript writer that would hold more than its
// caps (MaxHeldBytes, MaxOpenSegments): it writes nothing of the event that would pass them, nor anything
// after.
var ErrTranscriptHeldTooLarge = errors.New("transcript writer: held more than its cap")

// The losses a transcript writer reports for text it cannot keep from being revised, and for segments it
// cannot write final.
const (
	// LossStableTextRevised: under HoldUntilStable, the upstream changed text it had declared stable (or
	// the end's authoritative text contradicts text written): the writer writes no further text, and the
	// done event carries the authoritative text.
	LossStableTextRevised = "stable_text_revised"
	// LossTranscriptRevised: under Speculative, a snapshot (or the end's authoritative text) does not start
	// with the text written: the writer writes no further text, and the done event carries the
	// authoritative text.
	LossTranscriptRevised = "transcript_revised"
	// LossSegmentNotFinal: at the end of the stream a segment had no final version; its last version is
	// written as the dialect writes a completed segment.
	LossSegmentNotFinal = "segment_not_final"
)

// Allowed reports whether the caller allows losses of a code: AllowLoss names it, or ListLoss is set.
func (o ResponseOptions) Allowed(code string) bool {
	if o.ListLoss {
		return true
	}
	_, ok := slices.BinarySearch(o.AllowLoss, code)
	return ok
}

// RevisionPath is the issue path of a text revision loss: text[offset:], the transcript from the byte the
// client's text and the revised text first differ at (on a UTF-8 rune boundary), followed by
// ",segments[id]" where the segment that text belongs to is known.
func RevisionPath(offset int, segment string) string {
	p := "text[" + strconv.Itoa(offset) + ":]"
	if segment != "" {
		p += ",segments[" + segment + "]"
	}
	return p
}

// RevisedAt reads a text revision loss's path (RevisionPath): the byte offset and the segment id ("" where
// unknown); ok is false for any other path.
func RevisedAt(path string) (offset int, segment string, ok bool) {
	rest, ok := strings.CutPrefix(path, "text[")
	if !ok {
		return 0, "", false
	}
	num, rest, ok := strings.Cut(rest, ":]")
	if !ok {
		return 0, "", false
	}
	offset, err := strconv.Atoi(num)
	if err != nil || offset < 0 {
		return 0, "", false
	}
	if rest == "" {
		return offset, "", true
	}
	seg, ok := strings.CutPrefix(rest, ",segments[")
	if !ok || !strings.HasSuffix(seg, "]") {
		return 0, "", false
	}
	return offset, seg[:len(seg)-1], true
}
