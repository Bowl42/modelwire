package tts

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// The server-sent event names of the objects.
const (
	eventSentence = "351" // TTSSentenceEnd
	eventAudio    = "352" // TTSResponse
	eventCancel   = "151" // SessionCancel
	eventFinish   = "152" // SessionFinish
	eventFailed   = "153" // SessionFailed
)

// obj is what one scan of an object tells.
type obj struct {
	code     int
	hasCode  bool      // the object has a code, as every object of the dialect has
	message  []byte    // the message's JSON value; nil where absent
	audio    []byte    // data's base64 text; nil where data is not a non-empty string
	audioAt  wire.Span // its span in the object
	sentence []byte    // the sentence object; nil where absent or null
	usage    []byte    // the usage object; nil where absent or null
	other    bool      // the object has members the codec does not know
}

// scan reads an object's members in one pass: data's base64 is skipped over, never decoded here.
func scan(d []byte) (obj, error) {
	var o obj
	_, err := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		v := d[m.Start:m.End]
		switch {
		case m.Is("code"):
			o.code, _ = jsonscan.Int(v)
			o.hasCode = true
		case m.Is("message"):
			o.message = v
		case m.Is("data"):
			if m.End-m.Start > 2 && d[m.Start] == '"' {
				o.audioAt = wire.Span{Start: m.Start + 1, End: m.End - 1}
				o.audio = d[m.Start+1 : m.End-1]
			}
		case m.Is("sentence"):
			if !jsonscan.IsNull(v) {
				o.sentence = v
			}
		case m.Is("usage"):
			o.usage = v // of one named twice the last, as a decoder reads it
			if jsonscan.IsNull(v) {
				o.usage = nil
			}
		default:
			o.other = true
		}
		return true
	})
	if err != nil {
		return obj{}, fmt.Errorf("%s: an object that is not JSON: %w", Name, err)
	}
	return o, nil
}

// failed reports whether an object (of event name, "" outside server-sent events) reports an error.
func (o *obj) failed(name string) bool {
	return o.code != 0 && o.code != vsapi.Success || name == eventFailed || name == eventCancel
}

// errorOf is the error an object reports.
func (o *obj) errorOf() *neutral.Error {
	var msg string
	if o.message != nil {
		msg, _ = jsonscan.String(o.message)
	}
	return vsapi.ErrorOf(Name, 0, o.code, msg)
}

// decodeAudio appends data's audio, decoded from base64, to dst.
func decodeAudio(dst, b64 []byte) ([]byte, error) {
	out, err := base64.StdEncoding.AppendDecode(dst, b64)
	if err != nil {
		return dst, fmt.Errorf("%s: data: %w", Name, err)
	}
	return out, nil
}

// ---------------------------------------------------------------- usage

// readUsage reads a usage object: text_words ("the number of billed characters") as
// Units["text_in_characters"] from its literal, other members kept in the usage's Extra; Raw the object.
// A text_words that is no count (a string, a fraction, a negative number) is left out of Units, named in
// Unread and kept in Extra as it came; only an object that cannot be read at all is an error.
func readUsage(raw []byte) (*neutral.Usage, error) {
	u := &neutral.Usage{Raw: raw[:len(raw):len(raw)]}
	_, serr := jsonscan.Each(raw, 0, func(m jsonscan.Member) bool {
		v := raw[m.Start:m.End]
		if m.Is("text_words") && !jsonscan.IsNull(v) {
			if n, ok := characters(v); ok {
				u.Units = map[string]neutral.Decimal{"text_in_characters": n}
				return true
			}
			u.AddUnread("text_words", v, neutral.CountIn(neutral.UsageUnits, "text_in_characters"))
		}
		u.Extra.Set(Name, m.Name(), append(json.RawMessage(nil), v...))
		return true
	})
	if serr != nil {
		return nil, fmt.Errorf("%s: usage: %w", Name, serr)
	}
	return u, nil
}

// characters reads a count of billed characters as written: a whole number of 0 or more.
func characters(v []byte) (neutral.Decimal, bool) {
	n, err := neutral.ParseDecimal(string(v))
	if err != nil || n.Sign() < 0 {
		return "", false
	}
	if _, whole := n.Int(); !whole {
		return "", false
	}
	return n, true
}

// usageLoss reports what of a usage the usage object has no place for: anything but whole billed
// characters (and the members it kept).
func usageLoss(lose func(code, path, format string, a ...any) error, u *neutral.Usage) error {
	if u == nil {
		return nil
	}
	// a scalar count the usage states (neutral.Usage.States), a map's key, a charge
	states := false
	for _, f := range [...]neutral.UsageFields{neutral.UsageInputTokens, neutral.UsageOutputTokens, neutral.UsageCacheReadTokens,
		neutral.UsageReasoningTokens, neutral.UsageToolInputTokens} {
		states = states || u.States(neutral.CountOf(f))
	}
	if states || len(u.CacheWriteTokens) > 0 || len(u.InputByModality) > 0 || len(u.OutputByModality) > 0 ||
		len(u.CacheReadByModality) > 0 || len(u.ToolUses) > 0 || u.Cost != nil || u.Calls > 1 {
		if err := lose("usage_field", "usage", "the usage object counts billed characters only"); err != nil {
			return err
		}
	}
	for _, k := range wire.SortedKeys(u.Units) {
		if _, whole := u.Units[k].Int(); k != "text_in_characters" || !whole {
			if err := lose("usage_field", "usage.units."+k, "the usage object counts whole billed characters only"); err != nil {
				return err
			}
		}
	}
	for _, k := range wire.SortedKeys(u.Extra) {
		if k != Name {
			if err := lose("usage_field", "usage.extra."+k, "the usage object has no place for another dialect's members"); err != nil {
				return err
			}
		}
	}
	return nil
}

// appendUsage appends the usage object of a usage CheckUsage passed.
func appendUsage(b []byte, u *neutral.Usage) []byte {
	b = append(b, '{')
	first := true
	if n, ok := u.Units["text_in_characters"]; ok {
		b = append(append(b, `"text_words":`...), string(n)...)
		first = false
	}
	kept := u.Extra.Of(Name)
	_, units := u.Units["text_in_characters"]
	for _, k := range wire.SortedKeys(kept) {
		if k == "text_words" && units {
			continue // a text_words read is written from Units; one unread, as it came
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = append(appendString(b, k), ':')
		b = append(b, kept[k]...)
	}
	return append(b, '}')
}

func appendString(b []byte, s string) []byte {
	q, _ := json.Marshal(s)
	return append(b, q...)
}

// ---------------------------------------------------------------- sentences

type wireWord struct {
	Word       string          `json:"word"`
	StartTime  float64         `json:"startTime"`
	EndTime    float64         `json:"endTime"`
	Confidence json.RawMessage `json:"confidence,omitempty"`
}

// sentences numbers a stream's sentences.
type sentences struct{ n int }

// timing reads a sentence object into a timing event: a Segment (start and end its first and last
// words'), its words, the members the codec does not know kept in the segment's Extra.
func (s *sentences) timing(raw []byte) (neutral.SpeechEvent, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return neutral.SpeechEvent{}, fmt.Errorf("%s: sentence: %w", Name, err)
	}
	seg := neutral.Segment{ID: "s" + strconv.Itoa(s.n)}
	s.n++
	if v, ok := m["text"]; ok {
		if err := json.Unmarshal(v, &seg.Text); err != nil {
			return neutral.SpeechEvent{}, fmt.Errorf("%s: sentence.text: %w", Name, err)
		}
		delete(m, "text")
	}
	e := neutral.SpeechEvent{Type: neutral.SpeechTiming}
	if v, ok := m["words"]; ok && !jsonscan.IsNull(v) {
		var ws []json.RawMessage
		if err := json.Unmarshal(v, &ws); err != nil {
			return neutral.SpeechEvent{}, fmt.Errorf("%s: sentence.words: %w", Name, err)
		}
		for _, wr := range ws {
			var x map[string]json.RawMessage
			var w wireWord
			if err := json.Unmarshal(wr, &x); err != nil {
				return neutral.SpeechEvent{}, fmt.Errorf("%s: sentence.words: %w", Name, err)
			}
			if err := json.Unmarshal(wr, &w); err != nil {
				return neutral.SpeechEvent{}, fmt.Errorf("%s: sentence.words: %w", Name, err)
			}
			word := neutral.Word{Text: w.Word, Start: w.StartTime, End: w.EndTime, SegmentID: seg.ID}
			for _, k := range wire.SortedKeys(x) {
				if k != "word" && k != "startTime" && k != "endTime" {
					word.Extra.Set(Name, k, x[k])
				}
			}
			e.Words = append(e.Words, word)
		}
		delete(m, "words")
		if len(e.Words) > 0 {
			seg.Start, seg.End = e.Words[0].Start, e.Words[len(e.Words)-1].End
		}
	}
	for _, k := range wire.SortedKeys(m) {
		seg.Extra.Set(Name, k, m[k])
	}
	e.Sentences = []neutral.Segment{seg}
	return e, nil
}

// segmentLoss reports what of a segment a sentence object has no place for: a speaker, channel,
// language or emotion, times other than its words', another dialect's fields.
func segmentLoss(lose func(code, path, format string, a ...any) error, s *neutral.Segment, words []neutral.Word) error {
	foreign := false
	for k := range s.Extra {
		foreign = foreign || k != Name
	}
	times := len(words) == 0 && (s.Start != 0 || s.End != 0) ||
		len(words) > 0 && (s.Start != words[0].Start || s.End != words[len(words)-1].End)
	for _, f := range [...]struct {
		name string
		set  bool
	}{{"speaker", s.Speaker != ""}, {"channel", s.Channel != nil}, {"language", s.Language != ""}, {"emotion", s.Emotion != ""},
		{"start", times}, {"extra", foreign}} {
		if f.set {
			if err := lose("segment_field", "sentences["+s.ID+"]."+f.name, "a sentence object has no %s of its own", f.name); err != nil {
				return err
			}
		}
	}
	for i := range words {
		for k := range words[i].Extra {
			if k != Name {
				if err := lose("segment_field", "words["+strconv.Itoa(i)+"].extra", "a word has no place for another dialect's fields"); err != nil {
					return err
				}
			}
		}
		if words[i].Speaker != "" {
			if err := lose("segment_field", "words["+strconv.Itoa(i)+"].speaker", "a word has no speaker"); err != nil {
				return err
			}
		}
	}
	return nil
}

// appendSentence appends a segment and its words as a sentence object: text, words (confidence,
// endTime, startTime, word, then kept members, as the page's examples order them), the segment's kept
// members.
func appendSentence(b []byte, s *neutral.Segment, words []neutral.Word) []byte {
	b = append(b, `{"text":`...)
	b = appendString(b, s.Text)
	b = append(b, `,"words":[`...)
	for i, w := range words {
		if i > 0 {
			b = append(b, ',')
		}
		kept := w.Extra.Of(Name)
		b = append(b, '{')
		if c, ok := kept["confidence"]; ok {
			b = append(append(b, `"confidence":`...), c...)
			b = append(b, ',')
		}
		b = append(b, `"endTime":`...)
		b = strconv.AppendFloat(b, w.End, 'f', -1, 64)
		b = append(b, `,"startTime":`...)
		b = strconv.AppendFloat(b, w.Start, 'f', -1, 64)
		b = append(b, `,"word":`...)
		b = appendString(b, w.Text)
		for _, k := range wire.SortedKeys(kept) {
			if k != "confidence" {
				b = append(appendString(append(b, ','), k), ':')
				b = append(b, kept[k]...)
			}
		}
		b = append(b, '}')
	}
	b = append(b, ']')
	kept := s.Extra.Of(Name)
	for _, k := range wire.SortedKeys(kept) {
		b = append(appendString(append(b, ','), k), ':')
		b = append(b, kept[k]...)
	}
	return append(b, '}')
}

// wordsOf are the words of segment s among ws: those naming it, or every word where the event has one
// segment and the words name none.
func wordsOf(s *neutral.Segment, ws []neutral.Word, one bool) []neutral.Word {
	var out []neutral.Word
	for _, w := range ws {
		if w.SegmentID == s.ID || one && w.SegmentID == "" {
			out = append(out, w)
		}
	}
	return out
}

// ---------------------------------------------------------------- objects

const (
	audioHead  = `{"code":0,"message":"","data":"`
	timingHead = `{"code":0,"message":"","data":null,"sentence":`
)

// appendAudio appends an audio object.
func appendAudio(b, audio []byte) []byte {
	b = append(b, audioHead...)
	b = base64.StdEncoding.AppendEncode(b, audio)
	return append(b, `"}`...)
}

// appendEnd appends the end object: code 20000000, the message (ok as the page's chunked example writes
// it, OK as its server-sent example does, unless given), the usage.
func appendEnd(b []byte, message []byte, sse bool, u *neutral.Usage) []byte {
	b = append(b, `{"code":20000000,"message":`...)
	switch {
	case message != nil:
		b = append(b, message...)
	case sse:
		b = append(b, `"OK"`...)
	default:
		b = append(b, `"ok"`...)
	}
	b = append(b, `,"data":null`...)
	if u != nil {
		b = appendUsage(append(b, `,"usage":`...), u)
	}
	return append(b, '}')
}

// eachObject calls f with each object of a body of JSON objects, in order, and where it starts.
func eachObject(body []byte, f func(at int, o []byte) error) error {
	for i := 0; ; {
		i = jsonscan.SkipSpace(body, i)
		if i == len(body) {
			return nil
		}
		if body[i] != '{' {
			return fmt.Errorf("%s: a byte %q where a JSON object belongs", Name, body[i])
		}
		j, err := jsonscan.Skip(body, i)
		if err != nil {
			return wire.Truncated(Name, "the end of the last object")
		}
		if err := f(i, body[i:j:j]); err != nil {
			return err
		}
		i = j
	}
}
