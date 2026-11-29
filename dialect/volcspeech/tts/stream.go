package tts

import (
	"bytes"
	"fmt"
	"io"

	"github.com/Bowl42/modelwire/dialect/volcspeech/internal/vsapi"
	"github.com/Bowl42/modelwire/internal/jsonobjects"
	"github.com/Bowl42/modelwire/internal/speechwire"
	"github.com/Bowl42/modelwire/internal/sse"
	"github.com/Bowl42/modelwire/internal/wire"
	"github.com/Bowl42/modelwire/neutral"
)

// contentTypeObjects is the Content-Type the encoder writes JSON objects under (the page names none).
const contentTypeObjects = "application/json"

// names are the server-sent event names of the dialect.
var names = sse.NewNames(eventSentence, eventAudio, eventCancel, eventFinish, eventFailed)

var framings = []neutral.StreamFraming{neutral.FramingJSONObjects, neutral.FramingEvents}

// Framings: JSON objects (the unidirectional path) and server-sent events (.../sse).
func (codec) Framings() []neutral.StreamFraming { return framings }

// StreamContentType is text/event-stream for events, application/json for JSON objects.
func (codec) StreamContentType(d wire.StreamDescriptor) string {
	if d.Resolved == neutral.FramingEvents {
		return wire.ContentTypeSSE
	}
	return contentTypeObjects
}

// ---------------------------------------------------------------- framing

// framing is the framing a stream comes in, as its context says: the request's, else the Content-Type's
// (text/event-stream); "" where neither tells (the first byte does).
func framing(sc wire.StreamContext) neutral.StreamFraming {
	switch sc.Framing {
	case neutral.FramingEvents, neutral.FramingJSONObjects:
		return sc.Framing
	}
	if wire.FramingOf(sc.Header) == neutral.FramingEvents {
		return neutral.FramingEvents
	}
	return ""
}

func space(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// sniff reads the input up to its first byte that is not white space: '{' starts JSON objects, anything
// else server-sent events. The reader returned reads the input from that byte on.
func sniff(r io.Reader) (neutral.StreamFraming, io.Reader, error) {
	var b [1]byte
	for empty := 0; empty < 100; {
		n, err := r.Read(b[:])
		if n == 1 {
			if space(b[0]) {
				continue
			}
			f := neutral.FramingEvents
			if b[0] == '{' {
				f = neutral.FramingJSONObjects
			}
			return f, io.MultiReader(bytes.NewReader([]byte{b[0]}), r), nil
		}
		if err != nil {
			return "", r, err
		}
		empty++
	}
	return "", r, io.ErrNoProgress
}

// frames reads the events of either framing.
type frames struct {
	r   io.Reader
	f   neutral.StreamFraming
	buf wire.Buffers
	sse *sse.Reader
	jo  *jsonobjects.Reader
}

// frame is one event as frames reads it.
type frame struct {
	name    string
	data    []byte
	comment bool
	raw     wire.RawEvent
}

func newFrames(r io.Reader, sc wire.StreamContext, buf wire.Buffers) *frames {
	return &frames{r: r, f: framing(sc), buf: buf}
}

func (f *frames) open() error {
	if f.sse != nil || f.jo != nil {
		return nil
	}
	if f.f == "" {
		var err error
		if f.f, f.r, err = sniff(f.r); err != nil {
			return err
		}
	}
	if f.f == neutral.FramingEvents {
		f.sse = sse.NewFrameReader(f.r, f.buf)
		f.sse.Known(names)
	} else {
		f.jo = jsonobjects.NewReader(f.r, f.buf)
	}
	f.r = nil
	return nil
}

func (f *frames) next() (frame, error) {
	if err := f.open(); err != nil {
		return frame{}, err
	}
	if f.sse != nil {
		ev, err := f.sse.Next()
		if err != nil {
			return frame{}, err
		}
		return frame{name: ev.Name, data: ev.Data, comment: ev.Comment, raw: ev.Raw()}, nil
	}
	ev, err := f.jo.Next()
	if err != nil {
		return frame{}, err
	}
	return frame{data: ev.Data, raw: ev}, nil
}

func (f *frames) close() {
	if f.sse != nil {
		f.sse.Close()
	}
	if f.jo != nil {
		f.jo.Close()
	}
}

// ---------------------------------------------------------------- decode

// startFormat is the format of a stream's audio: the asked format through the table, with the documented
// defaults where the request leaves them open; nothing without the request.
func startFormat(sc wire.StreamContext) neutral.AudioFormat {
	req, ok := sc.Request.(*neutral.SpeechRequest)
	if !ok || req == nil {
		return neutral.AudioFormat{}
	}
	v, fit, _ := pick(req.Output, sc.Model)
	if fit == wire.AudioFitNone {
		return neutral.AudioFormat{}
	}
	if v == "" {
		return neutral.AudioFormat{} // the format's default is disputed: unknown, never claimed
	}
	f, _ := wire.AudioFormatValueOf(v, wire.OutputAudioFormats(sc.Model, Formats))
	rate := DefaultSampleRate
	if req.Output.SampleRate != nil {
		rate = *req.Output.SampleRate
	}
	if f.SampleRate == nil {
		f.SampleRate = &rate
	}
	if f.Bitrate == nil && req.Output.Bitrate != nil {
		b := *req.Output.Bitrate
		f.Bitrate = &b
	}
	return f
}

// NewEventDecoder reads the stream in its framing (see framing). The first object gives the start event
// before the events of its own content.
func (codec) NewEventDecoder(r io.Reader, sc wire.StreamContext) wire.EventDecoder[neutral.SpeechEvent] {
	return &decoder{f: newFrames(r, sc, sc.Buffers()), start: startFormat(sc)}
}

type decoder struct {
	f       *frames
	start   neutral.AudioFormat
	started bool
	ended   bool
	audio   []byte
	sents   sentences
	q       [3]neutral.SpeechEvent
	qraw    [3]wire.RawEvent
	head, n int
	raw     wire.RawEvent
	cur     wire.RawEvent // the object being read, given to the first event it produces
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
			d.Close()
			return neutral.SpeechEvent{}, io.EOF
		}
		if err := d.step(); err != nil {
			d.Close()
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
	fr, err := d.f.next()
	if err == io.EOF {
		return wire.Truncated(Name, "the object of code 20000000")
	}
	if err != nil {
		return err
	}
	d.cur = fr.raw
	if fr.comment {
		d.push(neutral.SpeechEvent{Type: neutral.SpeechHeartbeat})
		return nil
	}
	o, err := scan(fr.data)
	if err != nil {
		return err
	}
	if o.failed(fr.name) {
		d.ended = true
		d.push(neutral.SpeechEvent{Type: neutral.SpeechError, Error: o.errorOf()})
		return nil
	}
	if !d.started {
		d.started = true
		f := d.start
		raw := d.cur
		d.cur = wire.RawEvent{}
		d.push(neutral.SpeechEvent{Type: neutral.SpeechStart, Format: &f})
		d.cur = raw
	}
	switch {
	case o.code == vsapi.Success:
		end := neutral.SpeechEvent{Type: neutral.SpeechEnd}
		if o.usage != nil {
			u, err := readUsage(o.usage)
			if err != nil {
				return err
			}
			end.Usage = u
			end.Response = &neutral.SpeechResponse{Usage: u, Origin: Name}
		}
		d.ended = true
		d.push(end)
	case o.audio != nil:
		if d.audio, err = decodeAudio(d.audio[:0], o.audio); err != nil {
			return err
		}
		d.push(neutral.SpeechEvent{Type: neutral.SpeechAudio, Audio: d.audio})
	case o.sentence != nil:
		e, err := d.sents.timing(o.sentence)
		if err != nil {
			return err
		}
		d.push(e)
	default:
		d.push(neutral.SpeechEvent{Type: neutral.SpeechHeartbeat}) // an object of nothing the stream carries
	}
	return nil
}

func (d *decoder) Raw() wire.RawEvent { return d.raw }

// Close gives up the decoder's buffers.
func (d *decoder) Close() {
	d.f.close()
	d.audio = nil
}

// ---------------------------------------------------------------- encode

// NewEventEncoder writes the stream in the descriptor's framing: JSON objects one per line, or server-sent
// events named as the page names them.
func (codec) NewEventEncoder(w io.Writer, opt wire.ResponseOptions, d wire.StreamDescriptor) wire.EventEncoder[neutral.SpeechEvent] {
	return &encoder{w: w, opt: opt, d: d, sse: d.Resolved == neutral.FramingEvents}
}

type encoder struct {
	w     io.Writer
	opt   wire.ResponseOptions
	d     wire.StreamDescriptor
	sse   bool
	buf   []byte
	obj   []byte
	usage *neutral.Usage
	done  bool
	err   error
}

func (e *encoder) lose(code, path, format string, a ...any) error {
	return speechwire.Lose(e.opt, code, path, format, a...)
}

func (e *encoder) Write(ev neutral.SpeechEvent) error {
	if e.err != nil {
		return e.err
	}
	if e.done {
		return fmt.Errorf("%s: an event after the end of the stream", Name)
	}
	if err := e.write(&ev); err != nil {
		if _, refused := err.(*wire.Refused); !refused {
			e.err = err
		}
		return err
	}
	return nil
}

// emit writes one object (in e.obj) as the framing frames it, under an event name.
func (e *encoder) emit(name string) error {
	b := e.buf[:0]
	if e.sse {
		b = sse.AppendEvent(b, name, nil, e.obj)
	} else {
		b = append(append(b, e.obj...), '\n')
	}
	e.buf = b
	_, err := e.w.Write(b)
	return err
}

func (e *encoder) write(ev *neutral.SpeechEvent) error {
	switch ev.Type {
	case neutral.SpeechStart:
		return speechwire.CheckStart(e.d, ev)
	case neutral.SpeechAudio:
		e.obj = appendAudio(e.obj[:0], ev.Audio)
		return e.emit(eventAudio)
	case neutral.SpeechTiming:
		return e.timing(ev)
	case neutral.SpeechUsage:
		e.usage = ev.Usage
	case neutral.SpeechEnd:
		return e.end(ev)
	case neutral.SpeechHeartbeat:
		b := "\n"
		if e.sse {
			b = ":\n\n"
		}
		_, err := io.WriteString(e.w, b)
		return err
	case neutral.SpeechError:
		x := ev.Error
		if x == nil {
			x = &neutral.Error{Kind: neutral.ErrOther}
		}
		e.obj = vsapi.AppendObject(e.obj[:0], Name, x)
		e.done = true
		return e.emit(eventFailed)
	}
	return nil
}

// timing writes a timing event's segments as sentence objects, after checking what they lose.
func (e *encoder) timing(ev *neutral.SpeechEvent) error {
	one := len(ev.Sentences) == 1
	for i, w := range ev.Words {
		if !hasSegment(ev.Sentences, w.SegmentID) && !(one && w.SegmentID == "") {
			if err := e.lose("speech_timing", fmt.Sprintf("words[%d]", i), "a word goes in the sentence object of its segment; this one names none of the event's"); err != nil {
				return err
			}
		}
	}
	for i := range ev.Sentences {
		if err := segmentLoss(e.lose, &ev.Sentences[i], wordsOf(&ev.Sentences[i], ev.Words, one)); err != nil {
			return err
		}
	}
	for i := range ev.Sentences {
		s := &ev.Sentences[i]
		e.obj = appendSentence(append(e.obj[:0], timingHead...), s, wordsOf(s, ev.Words, one))
		e.obj = append(e.obj, '}')
		if err := e.emit(eventSentence); err != nil {
			return err
		}
	}
	return nil
}

func hasSegment(ss []neutral.Segment, id string) bool {
	for i := range ss {
		if ss[i].ID == id && id != "" {
			return true
		}
	}
	return false
}

// end writes the end object with the usage; what the dialect has no place for is checked first.
func (e *encoder) end(ev *neutral.SpeechEvent) error {
	u := e.usage
	if ev.Usage != nil {
		u = ev.Usage
	} else if r := ev.Response; r != nil && r.Usage != nil {
		u = r.Usage
	}
	if err := usageLoss(e.lose, u); err != nil {
		return err
	}
	if r := ev.Response; r != nil && (r.Subtitles != nil || len(r.Words) > 0 || len(r.Sentences) > 0 || r.Job != nil || r.Seconds != nil || r.Model != "") {
		if err := e.lose("response_field", "response", "the end object carries no model, length, subtitle link, timings or job"); err != nil {
			return err
		}
	}
	e.obj = appendEnd(e.obj[:0], nil, e.sse, u)
	e.done = true
	return e.emit(eventFinish)
}

// Close ends the stream with the end object, if the end event did not write it.
func (e *encoder) Close() error {
	if e.err != nil {
		return e.err
	}
	if e.done {
		return nil
	}
	return e.end(&neutral.SpeechEvent{Type: neutral.SpeechEnd})
}
