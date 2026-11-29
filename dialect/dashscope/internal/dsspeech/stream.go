package dsspeech

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"strconv"

	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsapi"
	"github.com/Bowl42/modelwire/dialect/dashscope/internal/dsaudio"
	"github.com/Bowl42/modelwire/internal/jsonscan"
	"github.com/Bowl42/modelwire/internal/speechwire"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/internal/wirejson"
	"github.com/Bowl42/modelwire/neutral"
)

// Dialect is one of the speech dialects: its name, whether its stream names sentences (output.type,
// original_text, sentence), and the format its stream's audio is in (the start event's), from the stream's
// context: what the stream does not state.
type Dialect struct {
	Name      string
	Sentences bool
	Start     func(ctx wire.StreamContext) neutral.AudioFormat
	// Decode reads a whole answer where the dialect's answer has members beyond the shared shape; nil:
	// DecodeResponse.
	Decode func(body []byte) (*neutral.SpeechResponse, error)
}

// ---------------------------------------------------------------- decoding

// NewDecoder reads a stream: the start event first (made up, with the format d.Start resolves; the stream
// itself states none), then per wire event its audio (decoded into a buffer reused for every event), its
// timings, its usage where it changed, and the end at the event whose finish_reason is "stop".
func (d Dialect) NewDecoder(r io.Reader, ctx wire.StreamContext) *Decoder {
	f := d.Start(ctx)
	return &Decoder{d: d, r: sse.NewFrameReader(r, ctx.Buffers()), start: f}
}

// Decoder is a speech stream decoder.
type Decoder struct {
	d       Dialect
	r       *sse.Reader
	start   neutral.AudioFormat
	started bool
	done    bool
	ev      sse.Event
	audio   []byte
	usage   []byte // the last usage object emitted, a copy
	last    *neutral.Usage
	text    map[int]string // original_text of sentences begun, by index
	q       []neutral.SpeechEvent
	head    int
	raw     wire.RawEvent
	queued  wire.RawEvent
}

func (s *Decoder) emit(e neutral.SpeechEvent) { s.q = append(s.q, e) }

func (s *Decoder) Next() (neutral.SpeechEvent, error) {
	if !s.started {
		s.started = true
		f := s.start
		s.raw = wire.RawEvent{}
		return neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &f}, nil
	}
	for s.head == len(s.q) {
		s.q, s.head = s.q[:0], 0
		if s.done {
			s.raw = wire.RawEvent{}
			return neutral.SpeechEvent{}, io.EOF
		}
		if err := s.step(); err != nil {
			return neutral.SpeechEvent{}, err
		}
	}
	e := s.q[s.head]
	s.q[s.head] = neutral.SpeechEvent{}
	s.head++
	s.raw = s.queued
	return e, nil
}

func (s *Decoder) Raw() wire.RawEvent { return s.raw }

// Close gives the reader's buffer up.
func (s *Decoder) Close() { s.r.Close() }

func (s *Decoder) step() error {
	ev, err := s.r.Next()
	if err == io.EOF {
		s.r.Close()
		return wire.Truncated(s.d.Name, `the event whose finish_reason is "stop"`)
	}
	if err != nil {
		return err
	}
	s.ev, s.queued = ev, ev.Raw()
	if ev.Comment {
		s.emit(neutral.SpeechEvent{Type: neutral.SpeechHeartbeat})
		return nil
	}
	if ev.Name == dsapi.ErrorEvent {
		s.done = true
		s.emit(neutral.SpeechEvent{Type: neutral.SpeechError, Error: dsaudio.StreamError(s.d.Name, ev.Data)})
		s.r.Close()
		return nil
	}
	c, err := scanChunk(ev.Data)
	if err != nil {
		return fmt.Errorf("%s: %w", s.d.Name, err)
	}
	if c.code != "" && c.output == nil {
		s.done = true
		s.emit(neutral.SpeechEvent{Type: neutral.SpeechError, Error: dsapi.StreamError(s.d.Name, ev.Data)})
		s.r.Close()
		return nil
	}
	if len(c.data) > 0 {
		if s.audio, err = base64.StdEncoding.AppendDecode(s.audio[:0], c.data); err != nil {
			return fmt.Errorf("%s: audio.data: %w", s.d.Name, err)
		}
		s.emit(neutral.SpeechEvent{Type: neutral.SpeechAudio, Audio: s.audio})
	}
	if s.d.Sentences && c.sentence != nil {
		if err := s.timing(&c); err != nil {
			return err
		}
	}
	if c.usage != nil && !bytes.Equal(c.usage, s.usage) {
		o, err := wirejson.Parse(c.usage)
		if err != nil {
			return fmt.Errorf("%s: usage: %w", s.d.Name, err)
		}
		s.usage = append(s.usage[:0], c.usage...)
		// each event's usage is the usage so far, the last the whole: it replaces the one before, as the
		// forwarded stream's does
		s.last = Usage(s.d.Name, o, append([]byte(nil), c.usage...))
		s.emit(neutral.SpeechEvent{Type: neutral.SpeechUsage, Usage: s.last})
	}
	if c.stop {
		s.done = true
		resp := &neutral.SpeechResponse{Origin: s.d.Name, Usage: s.last}
		if c.audio != nil {
			a, err := wirejson.Parse(c.audio)
			if err != nil {
				return fmt.Errorf("%s: audio: %w", s.d.Name, err)
			}
			if err := takeAudio(s.d.Name, a, &resp.Audio); err != nil {
				return err
			}
			resp.Audio.Data = nil // the last event's data is empty; any audio in it was emitted above
			delete(a, "data")
			if len(a) > 0 {
				resp.Extra.Set(s.d.Name, keyAudio, mustObject(a))
			}
		}
		s.emit(neutral.SpeechEvent{Type: neutral.SpeechEnd, Response: resp, Usage: s.last})
		s.r.Close()
	}
	return nil
}

// timing emits the sentence's words, and the sentence at its end.
func (s *Decoder) timing(c *chunk) error {
	idxRaw, _ := jsonscan.Find(c.sentence, "index")
	idx, ok := jsonscan.Int(bytes.TrimSpace(idxRaw))
	if !ok {
		return fmt.Errorf("%s: sentence without an index", s.d.Name)
	}
	id := strconv.Itoa(idx)
	text := c.originalText
	if c.typ == "sentence-begin" && c.hasOriginal {
		if s.text == nil {
			s.text = map[int]string{}
		}
		s.text[idx] = text
	}
	var words []neutral.Word
	if raw, ok := jsonscan.Find(c.sentence, "words"); ok && !jsonscan.IsNull(raw) {
		var err error
		if words, err = Words(s.d.Name, raw, id); err != nil {
			return err
		}
	}
	e := neutral.SpeechEvent{Type: neutral.SpeechTiming, Words: words}
	if c.typ == "sentence-end" {
		if !c.hasOriginal {
			text = s.text[idx]
		}
		delete(s.text, idx)
		e.Sentences = []neutral.Segment{{ID: id, Text: text, Final: true}}
	}
	if len(e.Words) > 0 || len(e.Sentences) > 0 {
		s.emit(e)
	}
	return nil
}

// chunk is what one scan of a stream event tells.
type chunk struct {
	output       []byte
	typ          string
	stop         bool
	originalText string
	hasOriginal  bool
	sentence     []byte
	audio        []byte
	data         []byte    // the text of audio.data (base64), nil when empty
	dataAt       wire.Span // where it is in the event
	usage        []byte
	code         string
}

// scanChunk reads an event's members in one pass; the audio's base64 is spanned, never copied.
func scanChunk(d []byte) (chunk, error) {
	var c chunk
	var top, out, au jsonscan.Cursor
	top.Reset(d, jsonscan.SkipSpace(d, 0))
	for {
		k, at, ok := top.Next()
		if !ok {
			break
		}
		switch {
		case jsonscan.Is(k, "output"):
			c.stop = false // of an output named twice the last holds, as a decoder reads it
			if d[at] != '{' {
				top.Skip()
				break
			}
			out.Reset(d, at)
			for {
				ok2, os, ok := out.Next()
				if !ok {
					break
				}
				end := out.Skip()
				v := d[os:end]
				switch {
				case jsonscan.Is(ok2, "type"):
					c.typ, _ = jsonscan.String(v)
				case jsonscan.Is(ok2, "finish_reason"):
					c.stop = string(v) == `"stop"`
				case jsonscan.Is(ok2, "original_text"):
					c.originalText, c.hasOriginal = jsonscan.String(v)
				case jsonscan.Is(ok2, "sentence"):
					if v[0] == '{' {
						c.sentence = v
					}
				case jsonscan.Is(ok2, "audio"):
					if v[0] != '{' {
						break
					}
					c.audio = v
					au.Reset(d, os)
					for {
						ak, as, ok := au.Next()
						if !ok {
							break
						}
						aend := au.Skip()
						if jsonscan.Is(ak, "data") && aend-as > 2 && d[as] == '"' {
							c.data = d[as+1 : aend-1]
							c.dataAt = wire.Span{Start: as + 1, End: aend - 1}
						}
					}
					if err := au.Err(); err != nil {
						return c, err
					}
				}
			}
			if err := out.Err(); err != nil {
				return c, err
			}
			c.output = d[at:out.End()]
			top.Past(out.End())
		case jsonscan.Is(k, "usage"):
			end := top.Skip()
			c.usage = d[at:end] // of one named twice the last, as a decoder reads it
			if jsonscan.IsNull(c.usage) {
				c.usage = nil
			}
		case jsonscan.Is(k, "code"):
			end := top.Skip()
			c.code, _ = jsonscan.String(d[at:end])
		default:
			top.Skip()
		}
	}
	if err := top.Err(); err != nil {
		return c, err
	}
	return c, nil
}

// ---------------------------------------------------------------- encoding

// NewEncoder writes a stream as the dialect's events: an audio event as an event of base64 audio, timings
// (SpeechSynthesizer) as sentence-end events with their words, usage on the events after it (each event
// carries the usage so far), the end as the event whose finish_reason is "stop" (with the whole audio's
// URL where the end states one), an error as an error event, a heartbeat as a comment. What the dialect
// has no place for is a loss, refused before anything of the event is written unless allowed.
func (d Dialect) NewEncoder(w io.Writer, opt wire.ResponseOptions, desc wire.StreamDescriptor) *Encoder {
	return &Encoder{d: d, w: dsaudio.NewWriter(w), opt: opt, desc: desc}
}

// Encoder is a speech stream encoder.
type Encoder struct {
	d     Dialect
	w     *dsaudio.Writer
	opt   wire.ResponseOptions
	desc  wire.StreamDescriptor
	usage *neutral.Usage
	b     []byte
	done  bool
}

func (e *Encoder) Write(ev neutral.SpeechEvent) error {
	if e.done {
		if ev.Type == neutral.SpeechHeartbeat {
			return nil
		}
		return fmt.Errorf("%s: a %s event after the end", e.d.Name, ev.Type)
	}
	switch ev.Type {
	case neutral.SpeechStart:
		return speechwire.CheckStart(e.desc, &ev)
	case neutral.SpeechAudio:
		b := append(e.b[:0], `{"output":{"finish_reason":"null",`...)
		if e.d.Sentences {
			b = append(b, `"type":"sentence-synthesis",`...)
		}
		b = append(b, `"audio":{"data":"`...)
		b = base64.StdEncoding.AppendEncode(b, ev.Audio)
		b = append(b, `"}}`...)
		b = e.appendUsage(b)
		e.b = append(b, '}')
		return e.w.Result(e.b)
	case neutral.SpeechTiming:
		return e.timing(&ev)
	case neutral.SpeechUsage:
		if ev.Usage != nil {
			if err := e.checkUsage(ev.Usage); err != nil {
				return err
			}
			e.usage = ev.Usage
		}
	case neutral.SpeechEnd:
		return e.end(&ev)
	case neutral.SpeechError:
		if ev.Error == nil {
			return fmt.Errorf("%s: an error event without an error", e.d.Name)
		}
		e.done = true
		return e.w.Error(e.d.Name, ev.Error)
	case neutral.SpeechHeartbeat:
		return e.w.Comment()
	default:
		return fmt.Errorf("%s: unknown speech event %q", e.d.Name, ev.Type)
	}
	return nil
}

// checkUsage reports the counts the usage object has no member for.
func (e *Encoder) checkUsage(u *neutral.Usage) error {
	for k := range u.Units {
		if k != "text_in_characters" {
			return speechwire.Lose(e.opt, "usage_field", "usage.units."+k, "the usage counts characters and tokens only")
		}
	}
	if u.States(neutral.CountOf(neutral.UsageCacheReadTokens)) || u.States(neutral.CountOf(neutral.UsageReasoningTokens)) ||
		len(u.InputByModality) > 0 || len(u.OutputByModality) > 0 || len(u.CacheWriteTokens) > 0 {
		return speechwire.Lose(e.opt, "usage_field", "usage", "the usage has no place for cache, reasoning or modality counts")
	}
	return nil
}

func (e *Encoder) appendUsage(b []byte) []byte {
	if e.usage == nil {
		return b
	}
	b = append(b, `,"usage":`...)
	return AppendUsage(b, e.d.Name, e.usage)
}

// timing writes a sentence-end event per sentence, with the words of it; words of no sentence given go in
// an event of the sentence their segment names.
func (e *Encoder) timing(ev *neutral.SpeechEvent) error {
	if !e.d.Sentences {
		return speechwire.Lose(e.opt, "speech_timing", "words", "the dialect's stream carries no timings")
	}
	type group struct {
		idx   int
		text  string
		end   bool
		words []neutral.Word
	}
	var gs []group
	find := func(id string) (int, error) {
		idx, ok := segmentIndex(id)
		if !ok {
			return 0, speechwire.Lose(e.opt, "speech_timing", "sentences["+id+"]", "a sentence's index is a whole number")
		}
		for i := range gs {
			if gs[i].idx == idx {
				return i, nil
			}
		}
		gs = append(gs, group{idx: idx})
		return len(gs) - 1, nil
	}
	for i := range ev.Sentences {
		s := &ev.Sentences[i]
		g, err := find(s.ID)
		if err != nil {
			return err
		}
		gs[g].text, gs[g].end = s.Text, true
		if s.Speaker != "" || s.Channel != nil || s.Language != "" || s.Emotion != "" || len(s.Extra) > 0 {
			if err := speechwire.Lose(e.opt, "speech_timing", "sentences["+s.ID+"]", "a sentence has its index and text only"); err != nil {
				return err
			}
		}
	}
	for _, w := range ev.Words {
		g, err := find(w.SegmentID)
		if err != nil {
			return err
		}
		gs[g].words = append(gs[g].words, w)
	}
	for _, g := range gs {
		b := append(e.b[:0], `{"output":{"finish_reason":"null","type":`...)
		if g.end {
			b = append(b, `"sentence-end","original_text":`...)
			b = dsaudio.AppendString(b, g.text)
		} else {
			b = append(b, `"sentence-synthesis"`...)
		}
		b = strconv.AppendInt(append(b, `,"sentence":{"index":`...), int64(g.idx), 10)
		b = AppendWords(append(b, `,"words":`...), e.d.Name, g.words)
		b = append(b, `}}`...)
		b = e.appendUsage(b)
		e.b = append(b, '}')
		if err := e.w.Result(e.b); err != nil {
			return err
		}
	}
	return nil
}

func (e *Encoder) end(ev *neutral.SpeechEvent) error {
	u := ev.Usage
	if u == nil && ev.Response != nil {
		u = ev.Response.Usage
	}
	if u != nil {
		if err := e.checkUsage(u); err != nil {
			return err
		}
		e.usage = u
	}
	if r := ev.Response; r != nil {
		if r.Seconds != nil {
			if err := speechwire.Lose(e.opt, "response_field", "seconds", "the stream states no duration"); err != nil {
				return err
			}
		}
		if r.Subtitles != nil {
			if err := speechwire.Lose(e.opt, "response_field", "subtitles", "the stream carries no subtitles"); err != nil {
				return err
			}
		}
	}
	e.done = true
	var a wirejson.Builder
	a.Set("data", "")
	if r := ev.Response; r != nil {
		if r.Audio.URL != "" {
			a.Set("url", r.Audio.URL)
		}
		if raw, ok := r.Extra.Of(e.d.Name)[keyAudio]; ok {
			if o, err := wirejson.Parse(raw); err == nil {
				a.Merge(o)
			}
		}
	}
	b := append(e.b[:0], `{"output":{"finish_reason":"stop","audio":`...)
	b = append(append(b, a.Bytes()...), '}')
	b = e.appendUsage(b)
	e.b = append(b, '}')
	return e.w.Result(e.b)
}

// Close ends the stream with the end event, if none was written.
func (e *Encoder) Close() error {
	if e.done {
		return nil
	}
	return e.end(&neutral.SpeechEvent{Type: neutral.SpeechEnd})
}

// ---------------------------------------------------------------- passthrough

// ScanEvent tells what a wire event is, in one scan: audio (content, its base64 spanned as Facts.Media), the
// usage so far on every event that carries it, the end (Terminal, with the final usage) at finish_reason
// "stop"; an error event fails and ends the stream. The answer names no model.
func ScanEvent(name string, ev wire.RawEvent, sc *wire.Scan) error {
	switch {
	case ev.Comment:
		sc.Heartbeat = true
		return nil
	case ev.Name == dsapi.ErrorEvent:
		sc.Failed, sc.Terminal = true, true
		return nil
	}
	c, err := scanChunk(ev.Data)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if c.code != "" && c.output == nil {
		sc.Failed, sc.Terminal = true, true
		return nil
	}
	if len(c.data) > 0 {
		sc.Content = true
		sc.Media, sc.MediaEncoding = c.dataAt, "base64"
	}
	if c.stop {
		sc.Terminal, sc.Complete = true, true
	}
	if c.usage != nil {
		// unreadable at all, the usage is the event's UsageErr: the event is whole
		var usage *neutral.Usage
		o, err := wirejson.Parse(c.usage)
		if err == nil {
			usage = Usage(name, o, c.usage)
		} else {
			err = fmt.Errorf("%s: usage: %w", name, err)
		}
		if usage != nil {
			usage.Extra = nil
		}
		sc.TakeUsage(ev.Data, c.usage, usage, err)
		sc.FinalUsage = c.stop
	}
	return nil
}
