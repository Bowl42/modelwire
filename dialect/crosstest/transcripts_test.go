package crosstest

// The transcript state model (P-3): the nine fixtures of testdata/transcripts, each decoded (from a
// dialect's stream, or from neutral events where no dialect documents the shape: files ending
// .events.jsonl) and run through neutral.TranscriptionAccumulator and through the OpenAI transcription
// stream writer (append-only, with segment events for annotations and a done event stating the text)
// under both policies (HoldUntilStable, Speculative); then the reviewer's
// criterion 3 (text contradictions at the end, the narrowed loss statement, permission before an open
// segment is written). What a writer wrote is read back with its own dialect's decoder.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/dialect"
	"github.com/Bowl42/modelwire/dialect/dashscope/audioasr"
	"github.com/Bowl42/modelwire/dialect/minimax/speechtotext"
	"github.com/Bowl42/modelwire/dialect/openai/transcriptions"
	"github.com/Bowl42/modelwire/internal/transcript"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

type transcriptAPI = dialect.API[neutral.TranscriptionRequest, neutral.TranscriptionResponse, neutral.TranscriptionEvent]

var (
	tsOpenAI    = transcriptions.Transcriptions
	tsMiniMax   = speechtotext.SpeechToText
	tsDashScope = audioasr.AudioASR
	// the writers every fixture is written to: the append-only writers with segment events and a done event
	// stating the text (MiniMax has neither: TestTranscriptMiniMaxTextChannel)
	tsWriters = []*transcriptAPI{tsOpenAI}
)

// annotationLosses are what the writers lose of segment annotations (words, channels) and usage (OpenAI's
// done event counts tokens only): allowed where a test is about text.
var annotationLosses = []string{"segment_words", "segment_field", "delta_segment", "usage_field"}

// readTranscript decodes a fixture: a dialect's stream (by the file's second extension) or neutral events.
func readTranscript(t testing.TB, name string) []neutral.TranscriptionEvent {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "transcripts", name))
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(name, ".events.jsonl") {
		var out []neutral.TranscriptionEvent
		sc := bufio.NewScanner(bytes.NewReader(b))
		for sc.Scan() {
			var e neutral.TranscriptionEvent
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			out = append(out, e)
		}
		return out
	}
	var api *transcriptAPI
	switch {
	case strings.HasSuffix(name, ".openai.sse"):
		api = tsOpenAI
	case strings.HasSuffix(name, ".dashscope.sse"):
		api = tsDashScope
	default:
		t.Fatalf("%s: no decoder for the file", name)
	}
	evs, err := decodeTranscript(api, b)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return evs
}

func decodeTranscript(api *transcriptAPI, b []byte) ([]neutral.TranscriptionEvent, error) {
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(bytes.NewReader(b))}
	s := api.ReadStream(resp, dialect.ForRequest(&neutral.TranscriptionRequest{Model: "test-model", Stream: neutral.FramingEvents}))
	defer s.Close()
	if _, err := s.Start(); err != nil {
		return nil, err
	}
	var out []neutral.TranscriptionEvent
	for s.Next() {
		out = append(out, s.Event())
	}
	return out, s.Err()
}

// accumulateTranscript folds events into a response.
func accumulateTranscript(t testing.TB, evs []neutral.TranscriptionEvent) (*neutral.TranscriptionResponse, *neutral.TranscriptionAccumulator) {
	t.Helper()
	var a neutral.TranscriptionAccumulator
	for i, e := range evs {
		if err := a.Add(e); err != nil {
			t.Fatalf("event %d (%s): %v", i, e.Type, err)
		}
	}
	r, ne := a.Response()
	if ne != nil {
		t.Fatalf("error event: %v", ne)
	}
	return r, &a
}

// written is what a writer wrote, read back with its dialect's decoder.
type written struct {
	out    []byte
	err    error // the first Write's (or Close's) error
	failed int   // the index of the event that failed; len(events) for Close; -1 for none
	losses []dialect.Issue
	// deltas are the text deltas written, in order; text their concatenation; done the done event's text
	deltas []string
	text   string
	done   string
	ended  bool
	// segments are the segment events written (text and, where the dialect has ids, id)
	segments []neutral.Segment
	// releases[i] is how many text bytes had been written after upstream event i
	releases []int
}

// writeTranscript writes events with a target's StreamWriter, stopping at the first error.
func writeTranscript(t testing.TB, target *transcriptAPI, evs []neutral.TranscriptionEvent, opts ...dialect.ResponseOption) written {
	t.Helper()
	var buf bytes.Buffer
	w := target.NewStreamWriter(&buf, wire.Events, opts...)
	res := written{failed: -1}
	for i, e := range evs {
		if err := w.Write(e); err != nil {
			res.err, res.failed = err, i
			break
		}
		res.releases = append(res.releases, buf.Len())
	}
	if res.err == nil {
		if err := w.Close(); err != nil {
			res.err, res.failed = err, len(evs)
		}
	}
	res.losses = w.Losses()
	res.out = buf.Bytes()
	if len(res.out) == 0 {
		return res
	}
	back, err := decodeTranscript(target, res.out)
	if err != nil && res.err == nil {
		t.Fatalf("%s: reading back what was written: %v\n%s", target.Name(), err, res.out)
	}
	for _, e := range back {
		switch e.Type {
		case neutral.TranscriptDelta:
			res.deltas = append(res.deltas, e.Text)
			res.text += e.Text
		case neutral.TranscriptSegment:
			res.segments = append(res.segments, *e.Segment)
		case neutral.TranscriptEnd:
			res.ended = true
			if e.Response != nil {
				res.done = e.Response.Text
			}
		}
	}
	return res
}

func lossCodes(is []dialect.Issue) []string {
	var out []string
	for _, x := range is {
		out = append(out, x.Code)
	}
	return out
}

func hasLoss(is []dialect.Issue, code string) (dialect.Issue, bool) {
	for _, x := range is {
		if x.Code == code {
			return x, true
		}
	}
	return dialect.Issue{}, false
}

// refusedCode is the code of the loss an error refused ("" for another error).
func refusedCode(err error) string {
	var ie *dialect.IssueError
	if errors.As(err, &ie) && len(ie.Issues) > 0 {
		return ie.Issues[0].Code
	}
	return ""
}

func speculative(extra ...string) []dialect.ResponseOption {
	return []dialect.ResponseOption{dialect.WithTranscriptRevisions(dialect.Speculative),
		dialect.WithResponseLoss(append([]string{dialect.LossTranscriptRevised}, extra...)...)}
}

func segmentTexts(ss []neutral.Segment) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Text)
	}
	return out
}

// textOnce checks what a writer wrote of a both-channel stream: the deltas are the authoritative text,
// exactly (no segment written as text), the done event carries it, and the segments are written once each,
// in order.
func textOnce(t *testing.T, w written, want string, segments []string) {
	t.Helper()
	if w.err != nil {
		t.Fatalf("error: %v", w.err)
	}
	if w.text != want || w.done != want {
		t.Errorf("deltas %q (%q), done %q; want %q written once", w.deltas, w.text, w.done, want)
	}
	if got := segmentTexts(w.segments); fmt.Sprint(got) != fmt.Sprint(segments) {
		t.Errorf("segments %q, want %q", got, segments)
	}
}

// ---------------------------------------------------------------- fixture 1: both channels

func TestTranscriptFixture1BothChannels(t *testing.T) {
	cases := []struct {
		file, text string
		segments   []string
		ids        []string
		units      neutral.Decimal
	}{
		{"1-both-channels.openai.sse", "Hello there. Hi.", []string{"Hello there.", " Hi."}, []string{"seg_0", "seg_1"}, ""},
		{"1-both-channels.dashscope.sse", "Hello world. How are you?", []string{"Hello world.", " How are you?"}, []string{"1", "2"}, "4"},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			evs := readTranscript(t, c.file)
			r, a := accumulateTranscript(t, evs)
			if a.TextSource() != neutral.TextFromText || a.Authority() != neutral.TextStated || r.Text != c.text {
				t.Errorf("accumulated: source %q, authority %q, text %q", a.TextSource(), a.Authority(), r.Text)
			}
			var ids []string
			for _, s := range r.Segments {
				ids = append(ids, s.ID)
				if !s.Final {
					t.Errorf("segment %s not final", s.ID)
				}
			}
			if fmt.Sprint(ids) != fmt.Sprint(c.ids) || fmt.Sprint(segmentTexts(r.Segments)) != fmt.Sprint(c.segments) {
				t.Errorf("accumulated segments %q %q", ids, segmentTexts(r.Segments))
			}
			if c.units != "" && (r.Usage == nil || r.Usage.Units["audio_in_duration"] != c.units) {
				t.Errorf("usage %+v, want audio_in_duration %s", r.Usage, c.units)
			}
			for _, target := range tsWriters {
				for _, pol := range []string{"hold", "speculative"} {
					t.Run(target.Name()+"/"+pol, func(t *testing.T) {
						opts := []dialect.ResponseOption{dialect.WithResponseLoss(annotationLosses...)}
						if pol == "speculative" {
							opts = append(opts, speculative()...)
						}
						w := writeTranscript(t, target, evs, opts...)
						textOnce(t, w, c.text, c.segments)
						if _, ok := hasLoss(w.losses, dialect.LossTranscriptRevised); ok {
							t.Errorf("losses %q", lossCodes(w.losses))
						}
					})
				}
			}
		})
	}
}

// The Qwen-Audio-shaped stream releases each sentence's text as it ends under HoldUntilStable, never a
// sentence in progress.
func TestTranscriptFixture1QwenReleasesAtSentenceEnds(t *testing.T) {
	evs := readTranscript(t, "1-both-channels.dashscope.sse")
	w := writeTranscript(t, tsOpenAI, evs, dialect.WithResponseLoss(annotationLosses...))
	if fmt.Sprint(w.deltas) != fmt.Sprint([]string{"Hello world.", " How are you?"}) {
		t.Errorf("deltas %q", w.deltas)
	}
}

// ---------------------------------------------------------------- fixture 2: out-of-order finalization

func TestTranscriptFixture2OutOfOrderFinalization(t *testing.T) {
	evs := readTranscript(t, "2-out-of-order.dashscope.sse")
	r, _ := accumulateTranscript(t, evs)
	if got := segmentTexts(r.Segments); fmt.Sprint(got) != fmt.Sprint([]string{"Hi there.", " Yes."}) || r.Segments[0].Revision != 2 || r.Segments[0].Speaker != "0" {
		t.Errorf("accumulated %+v", r.Segments)
	}
	// the event at which segment 2 is final, segment 1 still open
	s2final := -1
	for i, e := range evs {
		if e.Type == neutral.TranscriptSegment && e.Segment.ID == "2" && e.Segment.Final {
			s2final = i
			break
		}
	}
	if s2final < 0 {
		t.Fatal("no final version of segment 2")
	}
	for _, target := range tsWriters {
		for _, pol := range []string{"hold", "speculative"} {
			t.Run(target.Name()+"/"+pol, func(t *testing.T) {
				opts := []dialect.ResponseOption{dialect.WithResponseLoss(annotationLosses...)}
				if pol == "speculative" {
					opts = append(opts, speculative()...)
				}
				// written up to s2's final version: no segment yet
				var buf bytes.Buffer
				sw := target.NewStreamWriter(&buf, wire.Events, opts...)
				for _, e := range evs[:s2final+1] {
					if err := sw.Write(e); err != nil {
						t.Fatal(err)
					}
				}
				if bytes.Contains(buf.Bytes(), []byte("segment")) {
					t.Errorf("segment 2 written before segment 1 is final:\n%s", buf.Bytes())
				}
				w := writeTranscript(t, target, evs, opts...)
				if pol == "hold" {
					textOnce(t, w, "Hi there. Yes.", []string{"Hi there.", " Yes."})
					return
				}
				// Speculative wrote "Hi there" before the snapshot revised it into "Hi there. Yes."
				if w.err != nil || w.done != "Hi there. Yes." || fmt.Sprint(segmentTexts(w.segments)) != fmt.Sprint([]string{"Hi there.", " Yes."}) {
					t.Fatalf("err %v, done %q, segments %q", w.err, w.done, segmentTexts(w.segments))
				}
				l, _ := hasLoss(w.losses, dialect.LossTranscriptRevised)
				if off, _, ok := dialect.RevisedAt(l.Path); !ok || off != len("Hi there") {
					t.Errorf("loss %+v", l)
				}
			})
		}
	}
}

// ---------------------------------------------------------------- fixture 3: "cat" then "car"

func TestTranscriptFixture3RevisedNoSignal(t *testing.T) {
	evs := readTranscript(t, "3-revised-no-signal.events.jsonl")
	r, a := accumulateTranscript(t, evs)
	if r.Text != "car" || a.Authority() != neutral.TextStated {
		t.Errorf("accumulated %q (%s)", r.Text, a.Authority())
	}
	for _, target := range tsWriters {
		t.Run(target.Name()+"/hold", func(t *testing.T) {
			w := writeTranscript(t, target, evs)
			textOnce(t, w, "car", nil)
			if len(w.deltas) != 1 || len(w.losses) != 0 {
				t.Errorf("deltas %q, losses %q: want \"car\" once and no loss", w.deltas, lossCodes(w.losses))
			}
			// nothing is written before the end
			if w.releases[2] != 0 {
				t.Errorf("%d bytes written before the end", w.releases[2])
			}
		})
		t.Run(target.Name()+"/speculative", func(t *testing.T) {
			w := writeTranscript(t, target, evs, speculative()...)
			if w.err != nil || w.text != "cat" || w.done != "car" {
				t.Fatalf("err %v, deltas %q, done %q: want \"cat\" then nothing more, done \"car\"", w.err, w.deltas, w.done)
			}
			l, ok := hasLoss(w.losses, dialect.LossTranscriptRevised)
			if off, seg, okp := dialect.RevisedAt(l.Path); !ok || !okp || off != 2 || seg != "" {
				t.Errorf("loss %+v: want transcript_revised at text[2:]", l)
			}
		})
	}
}

func TestTranscriptFixture3RevisedWithSignal(t *testing.T) {
	evs := readTranscript(t, "3-revised-signal.dashscope.sse")
	r, _ := accumulateTranscript(t, evs)
	if r.Text != "It is. A car." {
		t.Errorf("accumulated %q", r.Text)
	}
	for _, target := range tsWriters {
		t.Run(target.Name()+"/hold", func(t *testing.T) {
			w := writeTranscript(t, target, evs, dialect.WithResponseLoss(annotationLosses...))
			textOnce(t, w, "It is. A car.", []string{"It is.", " A car."})
			if fmt.Sprint(w.deltas) != fmt.Sprint([]string{"It is.", " A car."}) {
				t.Errorf("deltas %q: want the stable sentence early, \"cat\" never", w.deltas)
			}
		})
		t.Run(target.Name()+"/speculative", func(t *testing.T) {
			w := writeTranscript(t, target, evs, speculative(annotationLosses...)...)
			if w.err != nil || w.text != "It is. A cat" || w.done != "It is. A car." {
				t.Fatalf("err %v, deltas %q, done %q", w.err, w.deltas, w.done)
			}
			l, _ := hasLoss(w.losses, dialect.LossTranscriptRevised)
			if off, _, ok := dialect.RevisedAt(l.Path); !ok || off != len("It is. A ca") {
				t.Errorf("loss %+v", l)
			}
		})
	}
}

// ---------------------------------------------------------------- fixture 4: a broken stability claim

func TestTranscriptFixture4StabilityBroken(t *testing.T) {
	evs := readTranscript(t, "4-stability-broken.dashscope.sse")
	const final = "Good mourning. How are you?"
	r, _ := accumulateTranscript(t, evs)
	if r.Text != final {
		t.Errorf("accumulated %q", r.Text)
	}
	for _, target := range tsWriters {
		t.Run(target.Name()+"/hold-refused", func(t *testing.T) {
			w := writeTranscript(t, target, evs, dialect.WithResponseLoss(annotationLosses...))
			if refusedCode(w.err) != dialect.LossStableTextRevised {
				t.Fatalf("err %v: want stable_text_revised refused", w.err)
			}
			if w.text != "Good morning." || w.ended {
				t.Errorf("deltas %q, ended %v: want only the first sentence, nothing of the refused event", w.deltas, w.ended)
			}
		})
		t.Run(target.Name()+"/hold-allowed", func(t *testing.T) {
			w := writeTranscript(t, target, evs, dialect.WithResponseLoss(append([]string{dialect.LossStableTextRevised}, annotationLosses...)...))
			if w.err != nil || w.text != "Good morning." || w.done != final {
				t.Fatalf("err %v, deltas %q, done %q: want no text after the break, done with the authoritative text", w.err, w.deltas, w.done)
			}
			l, _ := hasLoss(w.losses, dialect.LossStableTextRevised)
			if off, _, ok := dialect.RevisedAt(l.Path); !ok || off != len("Good mo") {
				t.Errorf("loss %+v", l)
			}
		})
		t.Run(target.Name()+"/speculative", func(t *testing.T) {
			w := writeTranscript(t, target, evs, speculative(annotationLosses...)...)
			if w.err != nil || w.text != "Good morning." || w.done != final {
				t.Fatalf("err %v, deltas %q, done %q", w.err, w.deltas, w.done)
			}
			if _, ok := hasLoss(w.losses, dialect.LossTranscriptRevised); !ok {
				t.Errorf("losses %q", lossCodes(w.losses))
			}
		})
	}
}

// ---------------------------------------------------------------- fixture 5: divergence inside a rune

func TestTranscriptFixture5RuneDivergence(t *testing.T) {
	cases := []struct {
		file, first, final string
		offset             int
	}{
		// 猫 (e7 8c ab) and 狗 (e7 8b 97) share their first byte: the divergence moves back to 6
		{"5-rune-divergence-cjk.dashscope.sse", "我的猫", "我的狗。", len("我的")},
		// é composed (c3 a9) and e + U+0301 (65 cc 81)
		{"5-rune-divergence-accent.dashscope.sse", "café", "café.", len("caf")},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			evs := readTranscript(t, c.file)
			if r, _ := accumulateTranscript(t, evs); r.Text != c.final {
				t.Errorf("accumulated %q", r.Text)
			}
			for _, target := range tsWriters {
				t.Run(target.Name()+"/hold", func(t *testing.T) {
					w := writeTranscript(t, target, evs, dialect.WithResponseLoss(annotationLosses...))
					textOnce(t, w, c.final, []string{c.final})
					if _, ok := hasLoss(w.losses, dialect.LossStableTextRevised); ok {
						t.Errorf("losses %q", lossCodes(w.losses))
					}
				})
				t.Run(target.Name()+"/speculative", func(t *testing.T) {
					w := writeTranscript(t, target, evs, speculative(annotationLosses...)...)
					if w.err != nil || w.text != c.first || w.done != c.final {
						t.Fatalf("err %v, deltas %q, done %q", w.err, w.deltas, w.done)
					}
					l, _ := hasLoss(w.losses, dialect.LossTranscriptRevised)
					if off, _, ok := dialect.RevisedAt(l.Path); !ok || off != c.offset {
						t.Errorf("loss %+v: want offset %d", l, c.offset)
					}
				})
			}
		})
	}
}

// ---------------------------------------------------------------- fixture 6: segments only

func TestTranscriptFixture6SegmentsOnly(t *testing.T) {
	evs := readTranscript(t, "6-segments-only.events.jsonl")
	r, a := accumulateTranscript(t, evs)
	if a.TextSource() != neutral.TextFromSegments || r.Text != "One. Two." || a.Authority() != neutral.TextStated || len(r.Segments) != 2 {
		t.Errorf("accumulated %+v (%s)", r, a.Authority())
	}
	// without the end's statement there is no text: segments are never joined
	var b neutral.TranscriptionAccumulator
	for _, e := range evs[:len(evs)-1] {
		_ = b.Add(e)
	}
	if r, _ := b.Response(); r.Text != "" || b.Authority() != neutral.TextFolded {
		t.Errorf("text %q joined from segments", r.Text)
	}
	if err := b.Add(neutral.TranscriptionEvent{Type: neutral.TranscriptDelta, Text: "x"}); err == nil {
		t.Error("a delta in a segments-only stream taken")
	}
	for _, target := range tsWriters {
		for _, pol := range []string{"hold", "speculative"} {
			t.Run(target.Name()+"/"+pol, func(t *testing.T) {
				var opts []dialect.ResponseOption
				if pol == "speculative" {
					opts = speculative()
				}
				w := writeTranscript(t, target, evs, opts...)
				textOnce(t, w, "One. Two.", []string{"One.", " Two."})
				if len(w.deltas) != 1 || bytes.Contains(w.out[:w.releases[len(evs)-2]], []byte("delta")) {
					t.Errorf("deltas %q: want the stated text once, at the end", w.deltas)
				}
			})
		}
	}
}

// ---------------------------------------------------------------- fixture 7: a segment open at the end

func TestTranscriptFixture7OpenAtEnd(t *testing.T) {
	evs := readTranscript(t, "7-open-at-end.events.jsonl")
	r, _ := accumulateTranscript(t, evs)
	if len(r.Segments) != 2 || r.Segments[1].Final {
		t.Errorf("accumulated %+v", r.Segments)
	}
	for _, target := range tsWriters {
		t.Run(target.Name()+"/allowed", func(t *testing.T) {
			w := writeTranscript(t, target, evs, dialect.WithResponseLoss(dialect.LossSegmentNotFinal))
			textOnce(t, w, "Yes. No", []string{"Yes.", " No"})
			if l, ok := hasLoss(w.losses, dialect.LossSegmentNotFinal); !ok || l.Path != "segments[s1]" {
				t.Errorf("losses %+v", w.losses)
			}
		})
	}
}

// ---------------------------------------------------------------- fixture 8: caps

func TestTranscriptFixture8Caps(t *testing.T) {
	evs := readTranscript(t, "8-held-past-caps.events.jsonl")
	for _, target := range tsWriters {
		t.Run(target.Name()+"/bytes", func(t *testing.T) {
			// 20 bytes of snapshot and 30 of segments are held; the 40-byte snapshot passes 64
			w := writeTranscript(t, target, evs, dialect.WithMaxHeldBytes(64), dialect.WithResponseLoss(dialect.LossSegmentNotFinal))
			if !errors.Is(w.err, dialect.ErrTranscriptHeldTooLarge) || w.failed != 6 || len(w.out) != 0 {
				t.Errorf("err %v at event %d, %d bytes written: want ErrTranscriptHeldTooLarge at event 6, nothing written", w.err, w.failed, len(w.out))
			}
		})
		t.Run(target.Name()+"/segments", func(t *testing.T) {
			w := writeTranscript(t, target, evs, dialect.WithMaxOpenSegments(2), dialect.WithResponseLoss(dialect.LossSegmentNotFinal))
			if !errors.Is(w.err, dialect.ErrTranscriptHeldTooLarge) || w.failed != 5 {
				t.Errorf("err %v at event %d: want ErrTranscriptHeldTooLarge at the third open segment (event 5)", w.err, w.failed)
			}
		})
		t.Run(target.Name()+"/within", func(t *testing.T) {
			w := writeTranscript(t, target, evs, dialect.WithResponseLoss(dialect.LossSegmentNotFinal))
			if w.err != nil || w.done != strings.Repeat("0123456789", 4) {
				t.Errorf("err %v, done %q", w.err, w.done)
			}
		})
	}
}

// ---------------------------------------------------------------- fixture 9: Speculative without the permission

func TestTranscriptFixture9SpeculativeUnpermitted(t *testing.T) {
	evs := readTranscript(t, "9-speculative-unpermitted.dashscope.sse")
	for _, target := range tsWriters {
		t.Run(target.Name(), func(t *testing.T) {
			var buf bytes.Buffer
			w := target.NewStreamWriter(&buf, wire.Events, dialect.WithTranscriptRevisions(dialect.Speculative), dialect.WithResponseLoss(annotationLosses...))
			for _, e := range evs {
				if err := w.Write(e); refusedCode(err) != dialect.LossTranscriptRevised {
					t.Fatalf("Write: %v, want the transcript_revised refusal", err)
				}
			}
			if err := w.Close(); refusedCode(err) != dialect.LossTranscriptRevised {
				t.Errorf("Close: %v", err)
			}
			if buf.Len() != 0 {
				t.Errorf("written: %s", buf.Bytes())
			}
		})
	}
	// the encoder itself refuses too, for a codec used without package dialect
	var buf bytes.Buffer
	enc := wire.MustCodec[wire.TranscriptionStreams](transcriptions.Name).NewEventEncoder(&buf, wire.ResponseOptions{TranscriptRevisions: wire.Speculative}, wire.Events)
	var r *wire.Refused
	if err := enc.Write(evs[0]); !errors.As(err, &r) || buf.Len() != 0 {
		t.Errorf("encoder: %v", err)
	}
}

// ---------------------------------------------------------------- criterion 3

// An end whose authoritative text contradicts deltas already written goes through the revision handling.
func TestTranscriptCriterion3DoneContradictsDeltas(t *testing.T) {
	evs := readTranscript(t, "c3-done-contradicts-deltas.openai.sse")
	for _, target := range tsWriters {
		t.Run(target.Name()+"/hold-refused", func(t *testing.T) {
			w := writeTranscript(t, target, evs, dialect.WithResponseLoss("delta_segment"))
			if refusedCode(w.err) != dialect.LossStableTextRevised || w.ended {
				t.Fatalf("err %v, ended %v: want stable_text_revised refused, no done event", w.err, w.ended)
			}
		})
		t.Run(target.Name()+"/hold-allowed", func(t *testing.T) {
			w := writeTranscript(t, target, evs, dialect.WithResponseLoss("delta_segment", dialect.LossStableTextRevised))
			if w.err != nil || w.text != "Their going." || w.done != "They're going." {
				t.Fatalf("err %v, deltas %q, done %q", w.err, w.deltas, w.done)
			}
			l, _ := hasLoss(w.losses, dialect.LossStableTextRevised)
			// "The" is common; the client's text there belongs to seg_0
			if off, seg, ok := dialect.RevisedAt(l.Path); !ok || off != 3 || seg != "seg_0" {
				t.Errorf("loss %+v", l)
			}
		})
		t.Run(target.Name()+"/speculative", func(t *testing.T) {
			w := writeTranscript(t, target, evs, speculative("delta_segment")...)
			if _, ok := hasLoss(w.losses, dialect.LossTranscriptRevised); w.err != nil || !ok || w.done != "They're going." {
				t.Fatalf("err %v, losses %q, done %q", w.err, lossCodes(w.losses), w.done)
			}
		})
	}
}

// An end whose authoritative text contradicts a stable prefix already released.
func TestTranscriptCriterion3DoneContradictsStablePrefix(t *testing.T) {
	evs := readTranscript(t, "c3-done-contradicts-stable.events.jsonl")
	for _, target := range tsWriters {
		t.Run(target.Name()+"/refused", func(t *testing.T) {
			w := writeTranscript(t, target, evs)
			if refusedCode(w.err) != dialect.LossStableTextRevised || w.failed != 3 || w.text != "Good morning." || w.ended {
				t.Fatalf("err %v at %d, deltas %q, ended %v", w.err, w.failed, w.deltas, w.ended)
			}
		})
		t.Run(target.Name()+"/allowed", func(t *testing.T) {
			w := writeTranscript(t, target, evs, dialect.WithResponseLoss(dialect.LossStableTextRevised))
			if w.err != nil || w.text != "Good morning." || w.done != "Good mourning. See you." {
				t.Fatalf("err %v, deltas %q, done %q", w.err, w.deltas, w.done)
			}
			l, _ := hasLoss(w.losses, dialect.LossStableTextRevised)
			if off, _, ok := dialect.RevisedAt(l.Path); !ok || off != len("Good mo") {
				t.Errorf("loss %+v", l)
			}
		})
	}
}

// The policy's losses: under HoldUntilStable the only text loss is stable_text_revised, and
// segment_not_final is the other loss of the policy itself; Speculative's text loss is
// transcript_revised. Every loss or refusal any fixture produces is one of these, or a dialect's own (what
// its events have no place for).
func TestTranscriptCriterion3PolicyLosses(t *testing.T) {
	hold := []string{dialect.LossStableTextRevised, dialect.LossSegmentNotFinal}
	own := []string{"segment_words", "segment_field", "delta_segment", "languages", "usage_field", "response_field"}
	known := map[string]bool{dialect.LossTranscriptRevised: true}
	for _, c := range append(hold, own...) {
		known[c] = true
	}
	files, _ := filepath.Glob(filepath.Join("testdata", "transcripts", "*"))
	for _, f := range files {
		name := filepath.Base(f)
		evs := readTranscript(t, name)
		for _, target := range tsWriters {
			for _, spec := range []bool{false, true} {
				opts := []dialect.ResponseOption{dialect.WithResponseLoss(append(hold, own...)...)}
				if spec {
					opts = append(opts, speculative()...)
				}
				var buf bytes.Buffer
				w := target.NewStreamWriter(&buf, wire.Events, opts...)
				var err error
				for _, e := range evs {
					if err = w.Write(e); err != nil {
						break
					}
				}
				if err == nil {
					err = w.Close()
				}
				if err != nil && !errors.Is(err, dialect.ErrTranscriptHeldTooLarge) {
					t.Errorf("%s %s speculative=%v: %v", name, target.Name(), spec, err)
				}
				for _, l := range w.Losses() {
					switch {
					case !known[l.Code]:
						t.Errorf("%s %s: loss %q is neither the policy's nor the dialect's", name, target.Name(), l.Code)
					case l.Code == dialect.LossTranscriptRevised && !spec:
						t.Errorf("%s %s: transcript_revised under HoldUntilStable", name, target.Name())
					case l.Code == dialect.LossStableTextRevised && spec:
						t.Errorf("%s %s: stable_text_revised under Speculative", name, target.Name())
					}
				}
			}
		}
	}
}

// An open segment at the end is not written at all unless segment_not_final is allowed: the refusal comes
// before any byte of the end (the held final segment, the rest of the text, the done event).
func TestTranscriptCriterion3PermissionBeforeOpenSegment(t *testing.T) {
	evs := readTranscript(t, "7-open-at-end.events.jsonl")
	for _, target := range tsWriters {
		t.Run(target.Name(), func(t *testing.T) {
			var buf bytes.Buffer
			w := target.NewStreamWriter(&buf, wire.Events)
			for _, e := range evs[:len(evs)-1] {
				if err := w.Write(e); err != nil {
					t.Fatal(err)
				}
			}
			before := buf.Len()
			err := w.Write(evs[len(evs)-1])
			if refusedCode(err) != dialect.LossSegmentNotFinal {
				t.Fatalf("end: %v, want segment_not_final refused", err)
			}
			if buf.Len() != before {
				t.Errorf("the refused end wrote %q", buf.Bytes()[before:])
			}
			if n := strings.Count(buf.String(), `segment","`); n != 1 {
				t.Errorf("%d segment events written, want the final one only:\n%s", n, buf.Bytes())
			}
		})
	}
	// the same at Close without an end event
	for _, target := range tsWriters {
		var buf bytes.Buffer
		w := target.NewStreamWriter(&buf, wire.Events)
		for _, e := range evs[:len(evs)-1] {
			_ = w.Write(e)
		}
		before := buf.Len()
		if err := w.Close(); refusedCode(err) != dialect.LossSegmentNotFinal || buf.Len() != before {
			t.Errorf("%s Close: %v, %d bytes written", target.Name(), err, buf.Len()-before)
		}
	}
}

// ---------------------------------------------------------------- decoders

// A stream cut before its end is truncated, not ended: OpenAI before its done event,
// DashScope before an event whose sentences have all ended.
func TestTranscriptDecodersTruncated(t *testing.T) {
	cases := []struct {
		api  *transcriptAPI
		body string
	}{
		{tsOpenAI, "data: {\"type\":\"transcript.text.delta\",\"delta\":\"a\"}\n\n"},
		{tsDashScope, "id:1\nevent:result\n:HTTP_STATUS/200\ndata:{\"output\":{\"sentence\":{\"sentence_id\":1,\"sentence_end\":false,\"text\":\"a\"},\"text\":\"a\"}}\n\n"},
	}
	for _, c := range cases {
		if _, err := decodeTranscript(c.api, []byte(c.body)); !errors.Is(err, wire.ErrTruncated) {
			t.Errorf("%s: %v, want truncated", c.api.Name(), err)
		}
	}
}

// ---------------------------------------------------------------- benchmarks

// qwenStream is a Qwen-Audio-shaped stream of n snapshots: sentences of ten words, each snapshot adding a
// word and a version of the sentence's segment with its words; the tenth ends the sentence, declaring the
// text so far stable where signal is set (else only the end states it).
func qwenStream(n int, signal bool) []neutral.TranscriptionEvent {
	evs := []neutral.TranscriptionEvent{{Type: neutral.TranscriptStart, Model: "m", TextSource: neutral.TextFromText}}
	var text, sentence strings.Builder
	var words []neutral.Word
	sid, rev := 0, 0
	for i := 0; i < n; i++ {
		w := fmt.Sprintf(" word%d", i)
		text.WriteString(w)
		sentence.WriteString(w)
		words = append(words, neutral.Word{Text: w, Start: float64(i), End: float64(i) + 0.5})
		end := i%10 == 9 || i == n-1
		snap := neutral.TranscriptionEvent{Type: neutral.TranscriptSnapshot, Text: text.String()}
		if end && signal {
			snap.Stable = len(snap.Text)
		}
		id := fmt.Sprint(sid)
		evs = append(evs, snap, neutral.TranscriptionEvent{Type: neutral.TranscriptSegment,
			Segment: &neutral.Segment{ID: id, Text: sentence.String(), Revision: rev, Final: end}, Words: slices.Clone(words)})
		rev++
		if end {
			sid, rev = sid+1, 0
			sentence.Reset()
			words = words[:0]
		}
	}
	return append(evs, neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Response: &neutral.TranscriptionResponse{Text: text.String()}})
}

// holdStats measures what holding costs over a stream: the upstream events after which the writer held
// text back, the most bytes it held (text and segment versions), and the mean delay of a byte of the final
// text, in upstream events, from the event its text first came in to the event it was written.
func holdStats(evs []neutral.TranscriptionEvent, opt wire.ResponseOptions) (heldEvents, maxHeld int, meanDelay float64) {
	w := wire.MustCodec[wire.TranscriptionStreams](transcriptions.Name).NewEventEncoder(io.Discard, opt, wire.Events).(*transcript.Writer)
	var known, sent []int // per event: upstream text length, text written
	fold := 0
	for _, e := range evs {
		switch e.Type {
		case neutral.TranscriptDelta:
			fold += len(e.Text)
		case neutral.TranscriptSnapshot:
			fold = len(e.Text)
		case neutral.TranscriptEnd:
			if e.Response != nil {
				fold = len(e.Response.Text)
			}
		}
		if w.Write(e) != nil {
			break
		}
		s := w.Stats()
		if s.HeldText > 0 {
			heldEvents++
		}
		maxHeld = max(maxHeld, s.HeldBytes)
		known = append(known, fold)
		written := s.Written
		if e.Type == neutral.TranscriptEnd {
			written = fold
		}
		sent = append(sent, written)
	}
	total, n := 0, 0
	for k := 0; k < fold; k++ {
		in, out := -1, -1
		for i := range known {
			if in < 0 && known[i] > k {
				in = i
			}
			if out < 0 && sent[i] > k {
				out = i
				break
			}
		}
		if in >= 0 && out >= 0 {
			total += out - in
			n++
		}
	}
	if n > 0 {
		meanDelay = float64(total) / float64(n)
	}
	return heldEvents, maxHeld, meanDelay
}

func BenchmarkTranscriptWriter(b *testing.B) {
	type shape struct {
		name string
		evs  []neutral.TranscriptionEvent
	}
	shapes := []shape{{"qwen1000-signal", qwenStream(1000, true)}, {"qwen1000-nosignal", qwenStream(1000, false)}}
	for _, f := range []string{"1-both-channels.openai.sse", "1-both-channels.dashscope.sse",
		"2-out-of-order.dashscope.sse", "3-revised-no-signal.events.jsonl", "3-revised-signal.dashscope.sse",
		"5-rune-divergence-cjk.dashscope.sse", "6-segments-only.events.jsonl", "7-open-at-end.events.jsonl"} {
		shapes = append(shapes, shape{strings.TrimSuffix(strings.TrimSuffix(f, ".sse"), ".jsonl"), readTranscript(b, f)})
	}
	allow := append([]string{dialect.LossSegmentNotFinal, "transcript_segment"}, annotationLosses...)
	for _, s := range shapes {
		for _, target := range []struct {
			name string
			enc  func(io.Writer, wire.ResponseOptions) wire.EventEncoder[neutral.TranscriptionEvent]
		}{
			{"openai", func(w io.Writer, o wire.ResponseOptions) wire.EventEncoder[neutral.TranscriptionEvent] {
				return wire.MustCodec[wire.TranscriptionStreams](transcriptions.Name).NewEventEncoder(w, o, wire.Events)
			}},
			{"minimax", func(w io.Writer, o wire.ResponseOptions) wire.EventEncoder[neutral.TranscriptionEvent] {
				return wire.MustCodec[wire.TranscriptionStreams](speechtotext.Name).NewEventEncoder(w, o, wire.Events)
			}},
		} {
			for _, pol := range []wire.TranscriptPolicy{wire.HoldUntilStable, wire.Speculative} {
				codes := append([]string{dialect.LossStableTextRevised, dialect.LossTranscriptRevised}, allow...)
				slices.Sort(codes)
				opt := wire.ResponseOptions{TranscriptRevisions: pol, AllowLoss: codes}
				b.Run(s.name+"/"+target.name+"/"+pol.String(), func(b *testing.B) {
					held, maxHeld, delay := holdStats(s.evs, opt)
					b.ReportAllocs()
					var d wire.Diagnosis
					for b.Loop() {
						d.Issues = d.Issues[:0]
						o := opt
						o.Diag = &d
						enc := target.enc(io.Discard, o)
						for _, e := range s.evs {
							if err := enc.Write(e); err != nil {
								b.Fatal(err)
							}
						}
						_ = enc.Close()
					}
					b.ReportMetric(float64(len(s.evs)), "events/op")
					b.ReportMetric(float64(held), "text-held-events")
					b.ReportMetric(float64(maxHeld), "max-held-B")
					b.ReportMetric(delay, "mean-delay-events")
				})
			}
		}
	}
}

// The writer path allocates nothing per event once warm: deltas and snapshots written through reused
// buffers (what the benchmarks allocate is per segment: its slot, and the paths of its losses).
func TestTranscriptWriterAllocsPerEvent(t *testing.T) {
	for _, enc := range []wire.EventEncoder[neutral.TranscriptionEvent]{
		wire.MustCodec[wire.TranscriptionStreams](transcriptions.Name).NewEventEncoder(io.Discard, wire.ResponseOptions{}, wire.Events),
		wire.MustCodec[wire.TranscriptionStreams](speechtotext.Name).NewEventEncoder(io.Discard, wire.ResponseOptions{}, wire.Events),
	} {
		_ = enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, TextSource: neutral.TextFromText})
		delta := neutral.TranscriptionEvent{Type: neutral.TranscriptDelta, Text: " a word"}
		for range 1 << 12 { // the fold grown to its size
			_ = enc.Write(delta)
		}
		if n := testing.AllocsPerRun(1000, func() { _ = enc.Write(delta) }); n != 0 {
			t.Errorf("%T: %v allocations per delta", enc, n)
		}
	}
	enc := wire.MustCodec[wire.TranscriptionStreams](transcriptions.Name).NewEventEncoder(io.Discard, wire.ResponseOptions{}, wire.Events)
	_ = enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptStart, TextSource: neutral.TextFromText})
	text := strings.Repeat("word ", 2000)
	n := 0
	if a := testing.AllocsPerRun(1000, func() {
		n += 5
		_ = enc.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptSnapshot, Text: text[:n], Stable: n - 5})
	}); a != 0 {
		t.Errorf("%v allocations per snapshot", a)
	}
}

// A refused end writes nothing: the text "cat" written, then an end whose authoritative text is "car" with
// a final segment the dialect can write; under HoldUntilStable without the loss allowed the end is
// refused for stable_text_revised, and not one byte of it (not its segment) reaches the client.
func TestTranscriptRefusedEndWritesNothing(t *testing.T) {
	for _, target := range tsWriters {
		t.Run(target.Name(), func(t *testing.T) {
			d, err := target.DescribeStream(&neutral.TranscriptionRequest{Stream: neutral.FramingEvents}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			sw := target.NewStreamWriter(&out, d)
			for _, e := range []neutral.TranscriptionEvent{{Type: neutral.TranscriptStart, TextSource: neutral.TextFromText},
				{Type: neutral.TranscriptDelta, Text: "cat"}} {
				if err := sw.Write(e); err != nil {
					t.Fatal(err)
				}
			}
			before := out.Len()
			end := neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Response: &neutral.TranscriptionResponse{Text: "car",
				Segments: []neutral.Segment{{ID: "s0", Text: "car", Start: 0, End: 0.5}}}}
			err = sw.Write(end)
			if refusedCode(err) != dialect.LossStableTextRevised {
				t.Fatalf("end: %v, want stable_text_revised refused", err)
			}
			if out.Len() != before {
				t.Errorf("the refused end wrote %d bytes: %q", out.Len()-before, out.Bytes()[before:])
			}
		})
	}
}

// MiniMax's stream is a text channel only ({index, delta, finish, duration}): under HoldUntilStable the
// deltas written are the authoritative text, once; a segment annotation is refused (transcript_segment)
// unless allowed, and never written as text.
func TestTranscriptMiniMaxTextChannel(t *testing.T) {
	evs := readTranscript(t, "1-both-channels.openai.sse")
	w := writeTranscript(t, tsMiniMax, evs, dialect.WithResponseLoss(annotationLosses...))
	if refusedCode(w.err) != "transcript_segment" {
		t.Fatalf("segments written without the loss allowed: %v", w.err)
	}
	r, _ := accumulateTranscript(t, evs)
	w = writeTranscript(t, tsMiniMax, evs, dialect.WithResponseLoss(append([]string{"transcript_segment"}, annotationLosses...)...))
	if w.err != nil || w.text != r.Text || len(w.segments) != 0 {
		t.Errorf("err %v, deltas %q (%q), segments %v; want %q once", w.err, w.deltas, w.text, w.segments, r.Text)
	}
	if _, ok := hasLoss(w.losses, "transcript_segment"); !ok {
		t.Errorf("losses %v", lossCodes(w.losses))
	}
}
