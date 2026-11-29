package transcript

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// recorder is a Sink that records what it is asked to write.
type recorder struct {
	log []string
}

func (r *recorder) CheckDelta(string) error { return nil }
func (r *recorder) Delta(text, seg string) error {
	r.log = append(r.log, "delta "+text+"|"+seg)
	return nil
}
func (r *recorder) CheckSegment(*neutral.Segment, []neutral.Word) error { return nil }
func (r *recorder) Segment(s *neutral.Segment, w []neutral.Word) error {
	r.log = append(r.log, fmt.Sprintf("segment %s r%d %q words=%d", s.ID, s.Revision, s.Text, len(w)))
	return nil
}
func (r *recorder) Language(l []string) error {
	r.log = append(r.log, "language "+strings.Join(l, ","))
	return nil
}
func (r *recorder) CheckDone(*Done) error { return nil }
func (r *recorder) Done(d *Done) error    { r.log = append(r.log, "done "+d.Text); return nil }
func (r *recorder) Heartbeat() error      { r.log = append(r.log, "heartbeat"); return nil }
func (r *recorder) Error(*neutral.Error) error {
	r.log = append(r.log, "error")
	return nil
}

func writeAll(t *testing.T, opt wire.ResponseOptions, evs ...neutral.TranscriptionEvent) ([]string, error) {
	t.Helper()
	r := &recorder{}
	w := NewWriter(r, opt)
	for _, e := range evs {
		if err := w.Write(e); err != nil {
			return r.log, err
		}
	}
	return r.log, w.Close()
}

var start = neutral.TranscriptionEvent{Type: neutral.TranscriptStart, TextSource: neutral.TextFromText}

func seg(id string, rev int, final bool, text string) neutral.TranscriptionEvent {
	return neutral.TranscriptionEvent{Type: neutral.TranscriptSegment, Segment: &neutral.Segment{ID: id, Revision: rev, Final: final, Text: text}}
}

func TestDivergence(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"cat", "car", 2},
		{"cat", "cat", 3},
		{"cat", "cats", 3},
		{"cats", "cat", 3},
		{"", "x", 0},
		{"我的猫", "我的狗", 6},                 // 猫 e7 8c ab, 狗 e7 8b 97: one shared byte
		{"café", "café", 3},              // composed vs decomposed
		{"café", "cafè", 3},               // c3 a9 vs c3 a8: inside the rune
		{"a\U0001F600", "a\U0001F601", 1}, // four-byte runes sharing three bytes
		{"a\U0001F600b", "a\U0001F600c", 5},
	}
	for _, c := range cases {
		if got := Divergence(c.a, c.b); got != c.want {
			t.Errorf("Divergence(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestAppendStringMatchesEncodingJSON(t *testing.T) {
	for _, s := range []string{"", "plain", "quote\" back\\slash", "\n\r\t\x00\x1f\x7f", "猫 é é", "  ", "bad \xff utf8 \xc3", "<&>"} {
		got := AppendString(nil, s)
		var back string
		if err := json.Unmarshal(got, &back); err != nil {
			t.Errorf("%q: %s is not JSON: %v", s, got, err)
			continue
		}
		want, _ := json.Marshal(s)
		var wantBack string
		_ = json.Unmarshal(want, &wantBack)
		if back != wantBack {
			t.Errorf("%q: reads back %q, encoding/json's %q", s, back, wantBack)
		}
	}
}

func TestWriterHoldReleasesStablePrefix(t *testing.T) {
	log, err := writeAll(t, wire.ResponseOptions{},
		start,
		neutral.TranscriptionEvent{Type: neutral.TranscriptSnapshot, Text: "The ca", Stable: 4},
		neutral.TranscriptionEvent{Type: neutral.TranscriptSnapshot, Text: "The cat sat", Stable: 0}, // no new claim
		neutral.TranscriptionEvent{Type: neutral.TranscriptSnapshot, Text: "The car sat.", Stable: 12},
		neutral.TranscriptionEvent{Type: neutral.TranscriptEnd},
	)
	want := []string{"delta The |", "delta car sat.|", "done The car sat."}
	if err != nil || fmt.Sprint(log) != fmt.Sprint(want) {
		t.Errorf("%q, %v; want %q", log, err, want)
	}
}

func TestWriterDeltaHeldBehindUnstableSnapshot(t *testing.T) {
	log, err := writeAll(t, wire.ResponseOptions{},
		start,
		neutral.TranscriptionEvent{Type: neutral.TranscriptSnapshot, Text: "ab"},
		neutral.TranscriptionEvent{Type: neutral.TranscriptDelta, Text: "c"},
		neutral.TranscriptionEvent{Type: neutral.TranscriptEnd},
	)
	want := []string{"delta abc|", "done abc"}
	if err != nil || fmt.Sprint(log) != fmt.Sprint(want) {
		t.Errorf("%q, %v; want %q", log, err, want)
	}
}

func TestWriterSegmentOrder(t *testing.T) {
	log, err := writeAll(t, wire.ResponseOptions{ListLoss: true},
		start,
		seg("a", 0, false, "x"),
		seg("b", 0, true, "y"), // waits behind a
		seg("c", 0, false, "z"),
		seg("a", 1, true, "x."), // releases a, b; c is open
		seg("d", 0, true, "w"),  // waits behind c
		neutral.TranscriptionEvent{Type: neutral.TranscriptEnd},
	)
	want := []string{`segment a r1 "x." words=0`, `segment b r0 "y" words=0`, `segment c r0 "z" words=0`, `segment d r0 "w" words=0`, "done "}
	if err != nil || fmt.Sprint(log) != fmt.Sprint(want) {
		t.Errorf("%q, %v; want %q", log, err, want)
	}
}

func TestWriterSegmentReopened(t *testing.T) {
	_, err := writeAll(t, wire.ResponseOptions{}, start, seg("a", 0, true, "x"), seg("a", 1, false, "y"))
	var pe *neutral.TranscriptProtocolError
	if !errors.As(err, &pe) || pe.Code != "segment_reopened" {
		t.Errorf("%v", err)
	}
}

func TestWriterAfterErrorWritesNothing(t *testing.T) {
	r := &recorder{}
	w := NewWriter(r, wire.ResponseOptions{MaxHeldBytes: 2})
	_ = w.Write(start)
	err := w.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptSnapshot, Text: "abc"})
	if !errors.Is(err, wire.ErrTranscriptHeldTooLarge) {
		t.Fatal(err)
	}
	if w.Write(neutral.TranscriptionEvent{Type: neutral.TranscriptHeartbeat}) != err || w.Close() != err || len(r.log) != 0 {
		t.Errorf("wrote %q after the error", r.log)
	}
}

func TestWriterEndStatedSegments(t *testing.T) {
	log, err := writeAll(t, wire.ResponseOptions{},
		neutral.TranscriptionEvent{Type: neutral.TranscriptStart, TextSource: neutral.TextFromSegments},
		neutral.TranscriptionEvent{Type: neutral.TranscriptEnd, Response: &neutral.TranscriptionResponse{Text: "A B",
			Segments: []neutral.Segment{{ID: "x", Text: "A"}, {Text: " B"}}, Words: []neutral.Word{{Text: "A", SegmentID: "x"}}}},
	)
	want := []string{`segment x r0 "A" words=1`, `segment s1 r0 " B" words=0`, "delta A B|", "done A B"}
	if err != nil || fmt.Sprint(log) != fmt.Sprint(want) {
		t.Errorf("%q, %v; want %q", log, err, want)
	}
}
