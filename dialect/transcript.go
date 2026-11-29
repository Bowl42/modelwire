package dialect

import "github.com/Bowl42/modelwire/internal/wire"

// Transcripts written to dialects that only append text (OpenAI, Mistral, MiniMax, Zhipu). An upstream
// may revise the transcript as it streams (DashScope Qwen-Audio resends the whole text so far, and changes
// words it has not declared stable); such a dialect has no way to take text back. A StreamWriter for one
// is made with a policy for that text:
//
//   - HoldUntilStable (the default) writes deltas as they come, a snapshot's text only up to the boundary
//     the upstream declares stable (as a delta of the newly stable part), and the rest at the end: the
//     client never receives text that is later revised, provided the upstream keeps its own claims. With
//     no stability signal, no text is written before the end ("cat", then "car": "car" once). An upstream
//     that changes text it declared stable, or an end whose authoritative text contradicts text written,
//     is the loss stable_text_revised; these are the policy's only losses of text.
//   - Speculative writes each snapshot's growth at once. It is made only with
//     WithResponseLoss("transcript_revised"): NewStreamWriter without it makes a writer whose every Write
//     returns an *IssueError, nothing written. A snapshot that does not start with the text written is the
//     loss transcript_revised.
//
// After a text revision loss no further text is written, and the done event carries the authoritative
// text; the loss's Path is text[offset:] (RevisedAt), with ",segments[id]" where the segment of the text
// there is known. Under both policies segments are written only as the dialect's segment events, in order
// of first appearance, each once it is final and every earlier one is written; at the end, a segment
// still open is written with its last version as the loss segment_not_final, decided before any byte of
// the end is written.

// TranscriptPolicy is how a transcription StreamWriter treats text the upstream may revise.
type TranscriptPolicy = wire.TranscriptPolicy

// The transcript policies.
const (
	HoldUntilStable = wire.HoldUntilStable
	Speculative     = wire.Speculative
)

// The losses of the transcript policies (WithResponseLoss).
const (
	LossStableTextRevised = wire.LossStableTextRevised
	LossTranscriptRevised = wire.LossTranscriptRevised
	LossSegmentNotFinal   = wire.LossSegmentNotFinal
)

// WithTranscriptRevisions chooses a transcription StreamWriter's policy for text the upstream may revise
// (HoldUntilStable when not given). Speculative needs WithResponseLoss("transcript_revised") too.
func WithTranscriptRevisions(p TranscriptPolicy) ResponseOption { return transcriptRevisions(p) }

type transcriptRevisions TranscriptPolicy

func (o transcriptRevisions) applyResponse(c *wire.ResponseOptions) {
	c.TranscriptRevisions = TranscriptPolicy(o)
}

// WithMaxHeldBytes caps what a transcription StreamWriter holds back from the client, in bytes: the
// unwritten text of the latest snapshot, and the texts and word texts of the segment versions it holds
// (1 MiB when not given). Past it the writer fails with ErrTranscriptHeldTooLarge before writing more.
// WithMaxEvent bounds single upstream events, not what a writer holds.
func WithMaxHeldBytes(n int) ResponseOption { return maxHeldBytes(n) }

type maxHeldBytes int

func (o maxHeldBytes) applyResponse(c *wire.ResponseOptions) { c.MaxHeldBytes = int(o) }

// WithMaxOpenSegments caps the segments a transcription StreamWriter has seen and not seen final (64
// when not given). Past it the writer fails with ErrTranscriptHeldTooLarge before writing more.
func WithMaxOpenSegments(n int) ResponseOption { return maxOpenSegments(n) }

type maxOpenSegments int

func (o maxOpenSegments) applyResponse(c *wire.ResponseOptions) { c.MaxOpenSegments = int(o) }

// ErrTranscriptHeldTooLarge is wrapped by the error of a transcription StreamWriter that would hold more
// than WithMaxHeldBytes or WithMaxOpenSegments allow.
var ErrTranscriptHeldTooLarge = wire.ErrTranscriptHeldTooLarge

// RevisedAt reads the path of a text revision loss (stable_text_revised, transcript_revised): the byte
// offset in the transcript where the client's text and the revised text first differ, on a UTF-8 rune
// boundary, and the segment of the client's text there ("" where unknown). ok is false for another path.
func RevisedAt(path string) (offset int, segment string, ok bool) { return wire.RevisedAt(path) }
