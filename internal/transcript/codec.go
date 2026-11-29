package transcript

import (
	"math"
	"strconv"
	"unicode/utf8"

	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// What the transcription stream codecs share: an event queue for decoders and JSON appenders for
// encoders.

// Queue holds decoded events in order, each with the wire event that produced it. Its storage is reused:
// once every event is popped, the next Emit starts over at the front.
type Queue struct {
	// Cur is the wire event being decoded; Emit records it with each event (zero for made-up events).
	Cur    wire.RawEvent
	events []neutral.TranscriptionEvent
	raws   []wire.RawEvent
	head   int
	last   wire.RawEvent
}

// Emit adds an event produced by Cur.
func (q *Queue) Emit(e neutral.TranscriptionEvent) {
	if q.head == len(q.events) {
		q.events, q.raws, q.head = q.events[:0], q.raws[:0], 0
	}
	q.events = append(q.events, e)
	q.raws = append(q.raws, q.Cur)
}

// Len is the number of events waiting.
func (q *Queue) Len() int { return len(q.events) - q.head }

// Pop removes the first event; Raw then returns the wire event that produced it.
func (q *Queue) Pop() neutral.TranscriptionEvent {
	e := q.events[q.head]
	q.last = q.raws[q.head]
	q.events[q.head], q.raws[q.head] = neutral.TranscriptionEvent{}, wire.RawEvent{}
	q.head++
	return e
}

// Raw is the wire event of the event Pop returned last.
func (q *Queue) Raw() wire.RawEvent { return q.last }

// AppendString appends s as a JSON string: quotes, backslashes and control characters escaped, invalid
// UTF-8 as U+FFFD (as encoding/json writes them), everything else as it is.
func AppendString(b []byte, s string) []byte {
	const hex = "0123456789abcdef"
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' && c < utf8.RuneSelf {
			i++
			continue
		}
		if c < utf8.RuneSelf {
			b = append(b, s[start:i]...)
			switch c {
			case '"', '\\':
				b = append(b, '\\', c)
			case '\n':
				b = append(b, '\\', 'n')
			case '\r':
				b = append(b, '\\', 'r')
			case '\t':
				b = append(b, '\\', 't')
			default:
				b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			b = append(append(b, s[start:i]...), `�`...)
			i += n
			start = i
			continue
		}
		if r == ' ' || r == ' ' {
			b = append(append(b, s[start:i]...), `\u202`...)
			b = append(b, hex[r&0xf])
			i += n
			start = i
			continue
		}
		i += n
	}
	return append(append(b, s[start:]...), '"')
}

// AppendFloat appends a presentation time (seconds) as a JSON number; NaN and infinities, which JSON has
// no form for, as 0.
func AppendFloat(b []byte, f float64) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return append(b, '0')
	}
	if a := math.Abs(f); a != 0 && (a < 1e-6 || a >= 1e21) {
		return strconv.AppendFloat(b, f, 'e', -1, 64)
	}
	return strconv.AppendFloat(b, f, 'f', -1, 64)
}

// CheckSegmentFields reports what of a segment version a dialect whose segment events carry only an id,
// text, times and a speaker loses: its words (segment_words), and its channel, language, emotion and Extra
// (segment_field).
func CheckSegmentFields(opt wire.ResponseOptions, s *neutral.Segment, words []neutral.Word) error {
	if len(words) > 0 {
		if err := Lose(opt, "segment_words", "segments["+s.ID+"].words", "the dialect's segment events carry no words"); err != nil {
			return err
		}
	}
	for _, f := range [...]struct {
		name, msg string
		set       bool
	}{{"channel", "the dialect's segment events have no channel", s.Channel != nil},
		{"language", "the dialect's segment events have no language", s.Language != ""},
		{"emotion", "the dialect's segment events have no emotion", s.Emotion != ""},
		{"extra", "the dialect's segment events carry no other API's fields", len(s.Extra) > 0}} {
		if f.set {
			if err := Lose(opt, "segment_field", "segments["+s.ID+"]."+f.name, f.msg); err != nil {
				return err
			}
		}
	}
	return nil
}
