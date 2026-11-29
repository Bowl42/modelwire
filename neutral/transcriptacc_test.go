package neutral

import (
	"errors"
	"testing"
)

func addAll(t *testing.T, a *TranscriptionAccumulator, evs ...TranscriptionEvent) error {
	t.Helper()
	for _, e := range evs {
		if err := a.Add(e); err != nil {
			return err
		}
	}
	return nil
}

func protocolCode(err error) string {
	var pe *TranscriptProtocolError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func TestTranscriptionAccumulatorFold(t *testing.T) {
	var a TranscriptionAccumulator
	err := addAll(t, &a,
		TranscriptionEvent{Type: TranscriptStart, Model: "m", TextSource: TextFromText},
		TranscriptionEvent{Type: TranscriptSnapshot, Text: "cat"},
		TranscriptionEvent{Type: TranscriptSnapshot, Text: "car"},
		TranscriptionEvent{Type: TranscriptDelta, Text: "s"},
		TranscriptionEvent{Type: TranscriptLanguage, Languages: []string{"en"}},
		TranscriptionEvent{Type: TranscriptUsage, Usage: &Usage{Units: map[string]Decimal{"audio_in_duration": "1.5"}}},
		TranscriptionEvent{Type: TranscriptEnd},
	)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := a.Response()
	if r.Text != "cars" || a.Authority() != TextFolded || r.Model != "m" || r.Languages[0] != "en" || r.Usage.Units["audio_in_duration"] != "1.5" || !a.Ended() {
		t.Errorf("%+v (%s)", r, a.Authority())
	}
}

func TestTranscriptionAccumulatorStatedText(t *testing.T) {
	var a TranscriptionAccumulator
	err := addAll(t, &a,
		TranscriptionEvent{Type: TranscriptStart},
		TranscriptionEvent{Type: TranscriptDelta, Text: "Their"},
		TranscriptionEvent{Type: TranscriptEnd, Response: &TranscriptionResponse{Text: "They're"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := a.Response(); r.Text != "They're" || a.Authority() != TextStated {
		t.Errorf("%q (%s)", r.Text, a.Authority())
	}
	// a stated empty text is stated
	var b TranscriptionAccumulator
	_ = addAll(t, &b, TranscriptionEvent{Type: TranscriptStart}, TranscriptionEvent{Type: TranscriptDelta, Text: "noise"},
		TranscriptionEvent{Type: TranscriptEnd, Response: &TranscriptionResponse{}})
	if r, _ := b.Response(); r.Text != "" || b.Authority() != TextStated {
		t.Errorf("%q (%s)", r.Text, b.Authority())
	}
}

func TestTranscriptionAccumulatorSegments(t *testing.T) {
	var a TranscriptionAccumulator
	err := addAll(t, &a,
		TranscriptionEvent{Type: TranscriptStart, TextSource: TextFromText},
		TranscriptionEvent{Type: TranscriptSegment, Segment: &Segment{ID: "b", Text: "x"}, Words: []Word{{Text: "x"}}},
		TranscriptionEvent{Type: TranscriptSegment, Segment: &Segment{ID: "a", Text: "y", Final: true}},
		TranscriptionEvent{Type: TranscriptSegment, Segment: &Segment{ID: "b", Text: "xz", Revision: 1, Final: true}, Words: []Word{{Text: "x"}, {Text: "z"}}},
	)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := a.Response()
	if len(r.Segments) != 2 || r.Segments[0].ID != "b" || r.Segments[0].Text != "xz" || r.Segments[1].ID != "a" {
		t.Errorf("segments %+v: want b (its last version) then a, by first appearance", r.Segments)
	}
	if len(r.Words) != 2 || r.Words[1].SegmentID != "b" {
		t.Errorf("words %+v: want the last version's, tied to b", r.Words)
	}
	if r.Text != "" {
		t.Errorf("text %q joined from segments", r.Text)
	}
}

func TestTranscriptionAccumulatorProtocolErrors(t *testing.T) {
	start := TranscriptionEvent{Type: TranscriptStart, TextSource: TextFromText}
	cases := []struct {
		code string
		evs  []TranscriptionEvent
	}{
		{"segment_reopened", []TranscriptionEvent{start,
			{Type: TranscriptSegment, Segment: &Segment{ID: "s0", Final: true}},
			{Type: TranscriptSegment, Segment: &Segment{ID: "s0", Revision: 1}}}},
		{"segment_revision", []TranscriptionEvent{start,
			{Type: TranscriptSegment, Segment: &Segment{ID: "s0"}},
			{Type: TranscriptSegment, Segment: &Segment{ID: "s0", Revision: 2}}}},
		{"segment_revision", []TranscriptionEvent{start, {Type: TranscriptSegment, Segment: &Segment{ID: "s0", Revision: 1}}}},
		{"segment_id", []TranscriptionEvent{start, {Type: TranscriptSegment, Segment: &Segment{}}}},
		{"stable_boundary", []TranscriptionEvent{start, {Type: TranscriptSnapshot, Text: "猫", Stable: 1}}},
		{"stable_boundary", []TranscriptionEvent{start, {Type: TranscriptSnapshot, Text: "a", Stable: 2}}},
		{"text_in_segments_stream", []TranscriptionEvent{{Type: TranscriptStart, TextSource: TextFromSegments}, {Type: TranscriptDelta, Text: "a"}}},
		{"start_event", []TranscriptionEvent{{Type: TranscriptDelta, Text: "a"}}},
		{"start_event", []TranscriptionEvent{start, start}},
	}
	for _, c := range cases {
		var a TranscriptionAccumulator
		if err := addAll(t, &a, c.evs...); protocolCode(err) != c.code {
			t.Errorf("%s: got %v", c.code, err)
		}
	}
}
