package t2a

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmspeech"
	"github.com/Bowl42/modelwire/dialect/minimax/internal/mmwire"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/speechwire"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// ---------------------------------------------------------------- chunks

// chunk is what one scan of a stream chunk tells.
type chunk struct {
	audio     []byte    // the hex text of data.audio; nil where absent or empty
	audioAt   wire.Span // its span in the chunk
	status    int
	subtitle  []byte // data.subtitle; nil where absent or null
	subtitles []byte // data.subtitles; nil where absent or null
	info      []byte // extra_info; nil where absent or null
	errCode   int    // base_resp.status_code
	errMsg    string
}

// parseChunk reads a chunk's members in one pass: the audio's hex is skipped over (an index search for its
// closing quote), never decoded here.
func parseChunk(d []byte) (chunk, error) {
	var c chunk
	var inner error
	value := func(start, end int) []byte {
		v := d[start:end]
		if jsonscan.IsNull(v) {
			return nil
		}
		return v
	}
	_, err := jsonscan.Each(d, 0, func(m jsonscan.Member) bool {
		switch {
		case m.Is("data"):
			c.status = 0 // of a data named twice, the last
			if value(m.Start, m.End) == nil {
				return true
			}
			_, inner = jsonscan.Each(d, m.Start, func(n jsonscan.Member) bool {
				switch {
				case n.Is("audio"):
					if n.End-n.Start > 2 && d[n.Start] == '"' {
						c.audioAt = wire.Span{Start: n.Start + 1, End: n.End - 1}
						c.audio = d[n.Start+1 : n.End-1]
					}
				case n.Is("status"):
					c.status, _ = jsonscan.Int(d[n.Start:n.End])
				case n.Is("subtitle"):
					c.subtitle = value(n.Start, n.End)
				case n.Is("subtitles"):
					c.subtitles = value(n.Start, n.End)
				}
				return true
			})
		case m.Is("extra_info"):
			c.info = value(m.Start, m.End)
		case m.Is("base_resp"):
			b := d[m.Start:m.End]
			c.errCode, c.errMsg = 0, "" // of a base_resp named twice, the last
			if v, ok := jsonscan.Find(b, "status_code"); ok {
				c.errCode, _ = jsonscan.Int(v)
			}
			if c.errCode != 0 {
				if v, ok := jsonscan.Find(b, "status_msg"); ok {
					c.errMsg, _ = jsonscan.String(v)
				}
			}
		}
		return true
	})
	if err == nil {
		err = inner
	}
	if err != nil {
		return chunk{}, fmt.Errorf("%s: a chunk that is not a JSON object: %w", Name, err)
	}
	return c, nil
}

// ---------------------------------------------------------------- subtitles

type wireWord struct {
	Word      string          `json:"word"`
	WordBegin json.RawMessage `json:"word_begin,omitempty"`
	WordEnd   json.RawMessage `json:"word_end,omitempty"`
	TimeBegin float64         `json:"time_begin"`
	TimeEnd   float64         `json:"time_end"`
}

type wireSubtitle struct {
	Text      string          `json:"text"`
	TextBegin json.RawMessage `json:"text_begin,omitempty"`
	TextEnd   json.RawMessage `json:"text_end,omitempty"`
	TimeBegin float64         `json:"time_begin"`
	TimeEnd   float64         `json:"time_end"`
	Words     json.RawMessage `json:"timestamped_words,omitempty"`
}

// seconds is a time in milliseconds as seconds (a presentation value).
func seconds(ms float64) float64 { return ms / 1000 }

// millis is a time in seconds as milliseconds, rounded where float arithmetic left a residue below a
// microsecond's thousandth.
func millis(s float64) float64 {
	ms := s * 1000
	if r := math.Round(ms); math.Abs(ms-r) < 1e-6 {
		return r
	}
	return ms
}

// segments numbers a stream's subtitles: a subtitle with the text_begin of the one before is a new version
// of it.
type segments struct {
	n     int
	last  string
	rev   int
	begun bool
}

// timing reads subtitles (one object, or an array of them) into a timing event.
func (s *segments) timing(raw []byte) (neutral.SpeechEvent, error) {
	var subs []wireSubtitle
	if len(raw) > 0 && raw[0] == '[' {
		if err := json.Unmarshal(raw, &subs); err != nil {
			return neutral.SpeechEvent{}, fmt.Errorf("%s: data.subtitles: %w", Name, err)
		}
	} else {
		subs = make([]wireSubtitle, 1)
		if err := json.Unmarshal(raw, &subs[0]); err != nil {
			return neutral.SpeechEvent{}, fmt.Errorf("%s: data.subtitle: %w", Name, err)
		}
	}
	e := neutral.SpeechEvent{Type: neutral.SpeechTiming}
	for i := range subs {
		w := &subs[i]
		begin := string(w.TextBegin)
		if s.begun && begin == s.last && begin != "" {
			s.rev++
		} else {
			if s.begun {
				s.n++
			}
			s.begun, s.last, s.rev = true, begin, 0
		}
		seg := neutral.Segment{ID: "s" + strconv.Itoa(s.n), Text: w.Text, Start: seconds(w.TimeBegin), End: seconds(w.TimeEnd), Revision: s.rev}
		if w.TextBegin != nil {
			seg.Extra.Set(Name, "text_begin", w.TextBegin)
		}
		if w.TextEnd != nil {
			seg.Extra.Set(Name, "text_end", w.TextEnd)
		}
		if string(w.Words) == "null" {
			seg.Extra.Set(Name, "timestamped_words", w.Words)
		} else if len(w.Words) > 0 {
			var ws []wireWord
			if err := json.Unmarshal(w.Words, &ws); err != nil {
				return neutral.SpeechEvent{}, fmt.Errorf("%s: timestamped_words: %w", Name, err)
			}
			for _, x := range ws {
				word := neutral.Word{Text: x.Word, Start: seconds(x.TimeBegin), End: seconds(x.TimeEnd), SegmentID: seg.ID}
				if x.WordBegin != nil {
					word.Extra.Set(Name, "word_begin", x.WordBegin)
				}
				if x.WordEnd != nil {
					word.Extra.Set(Name, "word_end", x.WordEnd)
				}
				e.Words = append(e.Words, word)
			}
		}
		e.Sentences = append(e.Sentences, seg)
	}
	return e, nil
}

// subtitleOf writes a segment and its words (those naming it, or all where only one segment is written)
// as a subtitle object.
func subtitleOf(s *neutral.Segment, words []neutral.Word, all bool) json.RawMessage {
	w := wireSubtitle{Text: s.Text, TimeBegin: millis(s.Start), TimeEnd: millis(s.End)}
	x := s.Extra.Of(Name)
	w.TextBegin, w.TextEnd = x["text_begin"], x["text_end"]
	var ws []wireWord
	for _, word := range words {
		if !all && word.SegmentID != s.ID {
			continue
		}
		y := word.Extra.Of(Name)
		ws = append(ws, wireWord{Word: word.Text, WordBegin: y["word_begin"], WordEnd: y["word_end"], TimeBegin: millis(word.Start), TimeEnd: millis(word.End)})
	}
	switch {
	case ws != nil:
		w.Words, _ = json.Marshal(ws)
	case x["timestamped_words"] != nil:
		w.Words = x["timestamped_words"]
	}
	b, _ := json.Marshal(w)
	return b
}

// ---------------------------------------------------------------- decode

func (codec) StreamContentType(wire.StreamDescriptor) string { return wire.ContentTypeSSE }

// NewEventDecoder reads the stream. The first chunk gives the start event (its extra_info's format, else
// the asked audio_setting through the table) and the events of its own content, kept for the next Next:
// Start reads no more than that one chunk.
func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.SpeechEvent] {
	d := &decoder{r: sse.NewFrameReader(r, sc.Buffers())}
	if req, ok := sc.Request.(*neutral.SpeechRequest); ok && req != nil {
		d.asked = mmspeech.Described(req.Output, sc.Model)
	}
	return d
}

type decoder struct {
	r       *sse.Reader
	asked   neutral.AudioFormat
	started bool
	ended   bool
	sent    bool // audio was sent
	timed   bool // a timing event was sent
	audio   []byte
	segs    segments
	q       [5]neutral.SpeechEvent
	qraw    [5]wire.RawEvent
	head, n int
	raw     wire.RawEvent
	cur     wire.RawEvent // the chunk being read, given to the first event it produces
}

func (d *decoder) push(e neutral.SpeechEvent) {
	d.q[d.n], d.qraw[d.n] = e, d.cur
	d.cur = wire.RawEvent{}
	d.n++
}

func (d *decoder) Next() (neutral.SpeechEvent, error) {
	for d.head == d.n {
		d.head, d.n = 0, 0
		if d.ended {
			d.raw = wire.RawEvent{}
			return neutral.SpeechEvent{}, io.EOF
		}
		if err := d.step(); err != nil {
			return neutral.SpeechEvent{}, err
		}
	}
	e := d.q[d.head]
	d.raw = d.qraw[d.head]
	d.q[d.head], d.qraw[d.head] = neutral.SpeechEvent{}, wire.RawEvent{}
	d.head++
	return e, nil
}

func (d *decoder) step() error {
	ev, err := d.r.Next()
	if err == io.EOF {
		return wire.Truncated(Name, "the chunk of status 2")
	}
	if err != nil {
		return err
	}
	d.cur = ev.Raw()
	if ev.Comment {
		d.push(neutral.SpeechEvent{Type: neutral.SpeechHeartbeat})
		return nil
	}
	c, err := parseChunk(ev.Data)
	if err != nil {
		return err
	}
	if c.errCode != 0 {
		d.ended = true
		d.push(neutral.SpeechEvent{Type: neutral.SpeechError, Error: mmwire.FromCode(Name, 0, c.errCode, c.errMsg)})
		return nil
	}
	if !d.started {
		d.started = true
		f := d.asked
		if g, ok := mmspeech.AudioFormat(c.info); ok {
			f = g.Fill(d.asked)
		}
		raw := d.cur
		d.cur = wire.RawEvent{}
		d.push(neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &f})
		d.cur = raw
	}
	final := c.status == 2
	if len(c.audio) > 0 && (!final || !d.sent) {
		if d.audio, err = hex.AppendDecode(d.audio[:0], c.audio); err != nil {
			return fmt.Errorf("%s: data.audio: %w", Name, err)
		}
		d.sent = true
		d.push(neutral.SpeechEvent{Type: neutral.SpeechAudio, Audio: d.audio})
	}
	if c.subtitle != nil {
		if err := d.timing(c.subtitle); err != nil {
			return err
		}
	}
	if !final {
		if d.cur.Frame != nil || d.cur.Data != nil {
			d.push(neutral.SpeechEvent{Type: neutral.SpeechHeartbeat}) // a chunk of nothing the stream carries
		}
		return nil
	}
	if c.subtitles != nil && !d.timed {
		if err := d.timing(c.subtitles); err != nil {
			return err
		}
	}
	end := neutral.SpeechEvent{Type: neutral.SpeechEnd}
	if c.info != nil {
		// a copy: the reader reuses the event's bytes, and the usage's Raw and Extra outlive the event
		// (Stream.RawUsage)
		in, err := readInfo(append([]byte(nil), c.info...))
		if err != nil {
			return fmt.Errorf("%s: extra_info: %w", Name, err)
		}
		end.Usage = in.usage
		end.Response = &neutral.SpeechResponse{Format: in.format, Seconds: in.seconds, Usage: in.usage, Origin: Name}
		if in.rest != nil {
			end.Response.Extra.Set(Name, "@extra_info", mustJSON(in.rest))
		}
	}
	d.ended = true
	d.push(end)
	return nil
}

func (d *decoder) timing(raw []byte) error {
	e, err := d.segs.timing(raw)
	if err != nil {
		return err
	}
	d.timed = true
	d.push(e)
	return nil
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func (d *decoder) Raw() wire.RawEvent { return d.raw }

// Close gives up the decoder's buffers.
func (d *decoder) Close() {
	d.r.Close()
	d.audio = nil
}

// ---------------------------------------------------------------- encode

// NewEventEncoder writes the stream as server-sent data lines of the dialect's chunks.
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.SpeechEvent] {
	return &encoder{w: w, opt: opt, d: d}
}

// encoder holds the last audio chunk until the next event, so that a timing event's subtitle goes on the
// audio chunk it annotates (as the API sends it).
type encoder struct {
	w       io.Writer
	opt     wire.ResponseOptions
	d       wire.StreamDescriptor
	buf     []byte // the pending audio chunk's frame, open after its audio
	pending bool
	format  neutral.AudioFormat
	usage   *neutral.Usage
	audio   bool // audio was written
	subs    []json.RawMessage
	subIDs  []string
	done    bool
	err     error
}

const (
	okBase   = `"base_resp":{"status_code":0,"status_msg":""}`
	doneBase = `"base_resp":{"status_code":0,"status_msg":"success"}`
)

func (e *encoder) Write(ev neutral.SpeechEvent) error {
	if e.err != nil {
		return e.err
	}
	if e.done {
		return fmt.Errorf("%s: an event after the end of the stream", Name)
	}
	err := e.write(&ev)
	if err != nil {
		e.err = err
	}
	return err
}

func (e *encoder) write(ev *neutral.SpeechEvent) error {
	switch ev.Type {
	case neutral.SpeechStart:
		if err := speechwire.CheckStart(e.d, ev); err != nil {
			return err
		}
		if ev.Format != nil {
			e.format = *ev.Format
		}
	case neutral.SpeechAudio:
		if err := e.flush(nil); err != nil {
			return err
		}
		b := append(e.buf[:0], `data: {"data":{"audio":"`...)
		b = hex.AppendEncode(b, ev.Audio)
		e.buf = append(b, '"')
		e.pending, e.audio = true, true
	case neutral.SpeechTiming:
		subs, err := e.subtitles(ev)
		if err != nil {
			return err
		}
		for i, s := range subs {
			if i == 0 && e.pending {
				if err := e.flush(s); err != nil {
					return err
				}
				continue
			}
			b := append(e.buf[:0], `data: {"data":{"subtitle":`...)
			e.buf = append(b, s...)
			e.pending = true
			if err := e.flush(nil); err != nil {
				return err
			}
		}
	case neutral.SpeechUsage:
		e.usage = ev.Usage
	case neutral.SpeechEnd:
		if err := e.flush(nil); err != nil {
			return err
		}
		return e.end(ev)
	case neutral.SpeechHeartbeat:
		if err := e.flush(nil); err != nil {
			return err
		}
		_, err := io.WriteString(e.w, ":\n\n")
		return err
	case neutral.SpeechError:
		if err := e.flush(nil); err != nil {
			return err
		}
		x := ev.Error
		if x == nil {
			x = &neutral.Error{Kind: neutral.ErrOther}
		}
		base, _ := json.Marshal(mmwire.BaseOf(Name, x))
		b := append(e.buf[:0], `data: {"base_resp":`...)
		b = append(append(b, base...), "}\n\n"...)
		e.buf, e.done = b, true
		_, err := e.w.Write(b)
		return err
	}
	return nil
}

// subtitles are a timing event's segments as subtitle objects, after checking what they lose; each version
// of a segment replaces the one before in the end's subtitles.
func (e *encoder) subtitles(ev *neutral.SpeechEvent) ([]json.RawMessage, error) {
	if len(ev.Sentences) == 0 {
		if len(ev.Words) > 0 {
			return nil, speechwire.Lose(e.opt, "speech_timing", "words", "the dialect's subtitles carry words only within a segment")
		}
		return nil, nil
	}
	if len(ev.Sentences) > 1 {
		for _, w := range ev.Words {
			if !hasSegment(ev.Sentences, w.SegmentID) {
				return nil, speechwire.Lose(e.opt, "speech_timing", "words", "a word that names no segment of the event has no subtitle to go in")
			}
		}
	}
	for i := range ev.Sentences {
		if err := segmentLoss(e.opt, &ev.Sentences[i]); err != nil {
			return nil, err
		}
	}
	for i := range ev.Words {
		if w := &ev.Words[i]; w.Speaker != "" || foreignExtra(w.Extra) {
			if err := speechwire.Lose(e.opt, "segment_field", "words["+strconv.Itoa(i)+"]", "the dialect's subtitle words have no speaker or other API's fields"); err != nil {
				return nil, err
			}
		}
	}
	out := make([]json.RawMessage, len(ev.Sentences))
	for i := range ev.Sentences {
		s := &ev.Sentences[i]
		out[i] = subtitleOf(s, ev.Words, len(ev.Sentences) == 1)
		if k := indexOf(e.subIDs, s.ID); k >= 0 && s.ID != "" {
			e.subs[k] = out[i]
		} else {
			e.subs, e.subIDs = append(e.subs, out[i]), append(e.subIDs, s.ID)
		}
	}
	return out, nil
}

// segmentLoss reports what of a segment a subtitle has no place for: a speaker, channel, language or
// emotion, and another dialect's fields.
func segmentLoss(opt wire.ResponseOptions, s *neutral.Segment) error {
	foreign := foreignExtra(s.Extra)
	for _, f := range [...]struct {
		name string
		set  bool
	}{{"speaker", s.Speaker != ""}, {"channel", s.Channel != nil}, {"language", s.Language != ""}, {"emotion", s.Emotion != ""}, {"extra", foreign}} {
		if f.set {
			if err := speechwire.Lose(opt, "segment_field", "sentences["+s.ID+"]."+f.name, "the dialect's subtitles have no %s", f.name); err != nil {
				return err
			}
		}
	}
	return nil
}

// foreignExtra reports whether x holds another dialect's fields.
func foreignExtra(x neutral.Extra) bool {
	for k := range x {
		if k != Name {
			return true
		}
	}
	return false
}

func hasSegment(ss []neutral.Segment, id string) bool {
	for i := range ss {
		if ss[i].ID == id {
			return true
		}
	}
	return false
}

func indexOf(ids []string, id string) int {
	for i, x := range ids {
		if x == id {
			return i
		}
	}
	return -1
}

// flush writes the pending chunk, with a subtitle where given.
func (e *encoder) flush(sub json.RawMessage) error {
	if !e.pending {
		return nil
	}
	e.pending = false
	b := e.buf
	if sub != nil {
		b = append(append(b, `,"subtitle":`...), sub...)
	}
	b = append(b, `,"status":1},`+okBase+"}\n\n"...)
	e.buf = b
	_, err := e.w.Write(b)
	return err
}

// end writes the chunk of status 2: the subtitles written, extra_info from the end's usage and response;
// what the dialect has no place for, and the aggregate audio it does not repeat, are checked first.
func (e *encoder) end(ev *neutral.SpeechEvent) error {
	u := e.usage
	if ev.Usage != nil {
		u = ev.Usage
	}
	r := ev.Response
	if r != nil && r.Usage != nil && ev.Usage == nil {
		u = r.Usage
	}
	if err := usageLoss(e.opt, u); err != nil {
		return err
	}
	if r != nil && (r.Subtitles != nil || len(r.Words) > 0 || len(r.Sentences) > 0 || r.Job != nil) {
		if err := speechwire.Lose(e.opt, "response_field", "response", "the dialect's last chunk carries no subtitle link, timings or job"); err != nil {
			return err
		}
	}
	if e.audio {
		if err := speechwire.Lose(e.opt, "aggregated_audio", "audio",
			"the last chunk does not repeat the whole audio (the encoder keeps no copy of it): a client reading it from there gets none"); err != nil {
			return err
		}
	}
	f := e.format
	var secs *neutral.Decimal
	var rest map[string]json.RawMessage
	if r != nil {
		f = r.Format.Fill(f)
		secs = r.Seconds
		rest = mmspeech.Object(r.Extra, Name, "@extra_info")
	}
	b := append(e.buf[:0], `data: {"data":{`...)
	if len(e.subs) > 0 {
		b = append(b, `"subtitles":[`...)
		for i, s := range e.subs {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, s...)
		}
		b = append(b, "],"...)
	}
	b = append(b, `"status":2}`...)
	if rest != nil || !f.IsZero() || secs != nil || u != nil {
		var in wirejson.Builder
		writeInfo(&in, f, secs, u, rest)
		b = append(append(b, `,"extra_info":`...), in.Bytes()...)
	}
	b = append(b, ","+doneBase+"}\n\n"...)
	e.buf, e.done = b, true
	_, err := e.w.Write(b)
	return err
}

// usageLoss reports what of a usage extra_info has no place for: anything but the billed characters and
// voices.
func usageLoss(opt wire.ResponseOptions, u *neutral.Usage) error {
	if u == nil {
		return nil
	}
	// a scalar count the usage states is Reported (neutral.Usage.States)
	if u.Reported != 0 || len(u.CacheWriteTokens) > 0 || len(u.InputByModality) > 0 || len(u.OutputByModality) > 0 ||
		len(u.CacheReadByModality) > 0 || len(u.ToolUses) > 0 || u.Cost != nil || u.Calls > 1 {
		if err := speechwire.Lose(opt, "usage_field", "usage", "extra_info counts billed characters and voices only"); err != nil {
			return err
		}
	}
	for _, k := range slices.Sorted(maps.Keys(u.Units)) {
		_, whole := u.Units[k].Int()
		if k != "text_in_characters" && k != "voices_created" || !whole {
			if err := speechwire.Lose(opt, "usage_field", "usage.units."+k, "extra_info counts whole billed characters and voices only"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Close ends the stream with the chunk of status 2, if the end event did not write it.
func (e *encoder) Close() error {
	if e.err != nil {
		return e.err
	}
	if err := e.flush(nil); err != nil {
		return err
	}
	if e.done {
		return nil
	}
	return e.end(&neutral.SpeechEvent{Type: neutral.SpeechEnd})
}
